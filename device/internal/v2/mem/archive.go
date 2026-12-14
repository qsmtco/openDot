package mem

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

// This file is the page/backup surface of the v2 store (SPEC §4.4):
// Stats/Export/Import/Clear/CoreTokens. The archive is a zip of CORE.md,
// every memory/*.md week file, and — when it exists — memory/turns.json
// (step 5 adds the transcript; including it here is a one-line walk entry).
// index.bm25.json is deliberately EXCLUDED: it is rebuildable from the
// Markdown, and after export→clear→import it is rebuilt on the next
// Rebuild/first search. Byte-identical restore therefore applies to the
// exported artefacts only, not the index.

// archiveCaps bound Import input so a hostile or corrupt archive cannot
// exhaust memory or disk.
const (
	maxArchiveBytes = 16 << 20
	maxEntryBytes   = 8 << 20
	maxEntries      = 4096
)

// archiveEntry is one validated file ready to apply.
type archiveEntry struct {
	name string // CORE.md, <date>.md, or turns.json
	data []byte
}

func isWeekName(name string) bool {
	if len(name) != len("2006-01-02.md") || !strings.HasSuffix(name, ".md") {
		return false
	}
	for i, c := range name[:10] {
		switch i {
		case 4, 7:
			if c != '-' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	// Shape alone would accept 2026-99-99.md; require a real calendar date.
	_, err := time.Parse("2006-01-02", name[:10])
	return err == nil
}

// archiveNames returns the archive-relative names Export includes: CORE
// (basename), every week .md in Dir, and turns.json when present (step 5).
// The index and .consolidated markers are never exported.
func (s *Store) archiveNames() ([]string, error) {
	names := []string{filepath.Base(s.corePath())}
	entries, err := os.ReadDir(s.dir())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		if isWeekName(de.Name()) {
			names = append(names, de.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(s.dir(), "turns.json")); err == nil {
		names = append(names, "turns.json")
	}
	sort.Strings(names)
	return names, nil
}

func (s *Store) archivePath(name string) (string, error) {
	if path.Base(name) == filepath.Base(s.corePath()) {
		return s.corePath(), nil
	}
	return filepath.Join(s.dir(), name), nil
}

// Export zips CORE.md + every week file (+ turns.json when present) under
// the store lock, so a concurrent Append either lands fully or not at all.
func (s *Store) Export() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.archiveNames()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range names {
		p, err := s.archivePath(name)
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// validateArchive reads and validates the ENTIRE archive before anything
// is applied: zip must open, every entry name must be sane (CORE.md, a
// week .md, or turns.json; no '..', no absolute, no nested paths), and
// sizes must be within caps. A rejection here leaves the store untouched.
func validateArchive(data []byte) ([]archiveEntry, error) {
	if len(data) == 0 || len(data) > maxArchiveBytes {
		return nil, errors.New("mem: import archive size out of range")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.New("mem: import is not a valid memory archive")
	}
	if len(zr.File) == 0 || len(zr.File) > maxEntries {
		return nil, errors.New("mem: import archive entry count out of range")
	}
	var out []archiveEntry
	seen := map[string]bool{}
	for _, f := range zr.File {
		name := f.Name
		if strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || path.IsAbs(name) {
			return nil, errors.New("mem: import archive has an unsafe path")
		}
		base := path.Base(name)
		if base != name || name == "." || name == ".." {
			return nil, errors.New("mem: import archive has an unsafe path")
		}
		if base != "CORE.md" && base != "turns.json" && !isWeekName(base) {
			return nil, errors.New("mem: import archive has an unexpected entry")
		}
		if f.FileInfo().IsDir() {
			return nil, errors.New("mem: import archive has a directory entry")
		}
		if seen[base] {
			return nil, errors.New("mem: import archive has a duplicate entry")
		}
		seen[base] = true
		rc, err := f.Open()
		if err != nil {
			return nil, errors.New("mem: import archive is corrupt")
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxEntryBytes+1))
		_ = rc.Close()
		if err != nil || len(b) > maxEntryBytes {
			return nil, errors.New("mem: import archive entry too large or corrupt")
		}
		out = append(out, archiveEntry{name: base, data: b})
	}
	return out, nil
}

// Import replaces the store with the archive's contents. The whole archive
// is validated first (validateArchive); a rejection applies nothing. Apply
// is snapshot-restore: the current files are held in memory (bounded in
// practice by the store's own growth — CORE is token-capped; week files
// grow by appends — not by the archive caps) and restored if any write
// fails, so a mid-apply failure
// (disk full, power loss) leaves the store as it was, not half-swapped.
// gen advances BEFORE the write loop so even a failed apply invalidates
// the search index. On success, existing week files not in the archive are
// removed so the restore is byte-identical to the exported set, the index
// is removed (rebuildable), and gen advances again.
func (s *Store) Import(data []byte) error {
	entries, err := validateArchive(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.corePath()), 0o755); err != nil {
		return err
	}
	// Snapshot current artefacts for restore-on-failure. Bounded: the
	// archive that created them was itself capped.
	type snapEntry struct {
		path string
		data []byte // nil means the file did not exist
	}
	var snap []snapEntry
	snapshot := func(p string) {
		b, err := os.ReadFile(p)
		if err != nil {
			snap = append(snap, snapEntry{path: p})
		} else {
			snap = append(snap, snapEntry{path: p, data: b})
		}
	}
	want := map[string]bool{}
	for _, e := range entries {
		want[e.name] = true
		p, err := s.archivePath(e.name)
		if err != nil {
			return err
		}
		snapshot(p)
	}
	// Files Import may remove: CORE/turns absent from the archive, weeks
	// not in the archive, index, markers. Snapshot those too.
	existing, err := os.ReadDir(s.dir())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, de := range existing {
		name := de.Name()
		p := filepath.Join(s.dir(), name)
		if name == filepath.Base(s.indexPath()) || strings.HasSuffix(name, ".consolidated") ||
			(isWeekName(name) && !want[name]) {
			snapshot(p)
		}
	}
	if !want[filepath.Base(s.corePath())] {
		snapshot(s.corePath())
	}
	if !want["turns.json"] {
		snapshot(filepath.Join(s.dir(), "turns.json"))
	}
	restore := func() error {
		var firstErr error
		for _, se := range snap {
			var err error
			if se.data == nil {
				err = os.Remove(se.path)
				if os.IsNotExist(err) {
					err = nil
				}
			} else {
				err = atomicfile.Write(se.path, se.data, 0o600)
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	}
	// Invalidate the index up front: even a failed apply must not leave a
	// stale index describing files that may have changed.
	s.gen++
	applyErr := func() error {
		for _, e := range entries {
			p, err := s.archivePath(e.name)
			if err != nil {
				return err
			}
			if err := atomicfile.Write(p, e.data, 0o600); err != nil {
				return err
			}
		}
		if !want[filepath.Base(s.corePath())] {
			if err := os.Remove(s.corePath()); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if !want["turns.json"] {
			if err := os.Remove(filepath.Join(s.dir(), "turns.json")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		for _, de := range existing {
			name := de.Name()
			if name == filepath.Base(s.indexPath()) || strings.HasSuffix(name, ".consolidated") {
				if err := os.Remove(filepath.Join(s.dir(), name)); err != nil && !os.IsNotExist(err) {
					return err
				}
				continue
			}
			if isWeekName(name) && !want[name] {
				if err := os.Remove(filepath.Join(s.dir(), name)); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		return nil
	}()
	if applyErr != nil {
		if rerr := restore(); rerr != nil {
			return fmt.Errorf("%w (restore incomplete: %v)", applyErr, rerr)
		}
		return applyErr
	}
	s.gen++
	return nil
}

// Clear removes CORE, every week file, the index, and turns.json when
// present — every store that exists — and advances gen. Staged ordinal
// re-validation (step 1) then refuses a clear-then-confirm.
func (s *Store) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.corePath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(s.indexPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir(), "turns.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Week files and their .consolidated markers.
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		if os.IsNotExist(err) {
			s.gen++
			return nil
		}
		return err
	}
	for _, de := range entries {
		name := de.Name()
		if isWeekName(name) || strings.HasSuffix(name, ".consolidated") {
			if err := os.Remove(filepath.Join(s.dir(), name)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	s.gen++
	return nil
}

// Stats returns total bytes and entry count across CORE and week files
// (the index is excluded — it is a cache, not memory).
func (s *Store) Stats() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return 0, 0
	}
	bytesTotal := 0
	if b, err := os.ReadFile(s.corePath()); err == nil {
		bytesTotal += len(b)
	}
	if entries, err := os.ReadDir(s.dir()); err == nil {
		for _, de := range entries {
			if isWeekName(de.Name()) {
				if info, err := de.Info(); err == nil {
					bytesTotal += int(info.Size())
				}
			}
		}
	}
	return bytesTotal, len(all)
}

// CoreTokens is Tokens(join(CORE entries)) — the cap figure the page shows
// against Cfg.V2.CoreMaxTokens.
func (s *Store) CoreTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	core, err := readFileEntries(s.corePath(), true)
	if err != nil && !os.IsNotExist(err) {
		return 0
	}
	return Tokens(join(core))
}
