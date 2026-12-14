// Package mem is the streamlined memory store: one capped CORE.md and a
// folder of weekly Markdown files. There is no 7-day raw transcript buffer
// and no persisted rolling summary.
package mem

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

const (
	DefaultDir      = "/data/opendot/memory"
	DefaultCore     = "/data/opendot/CORE.md"
	DefaultHalfLife = 60 * 24 * time.Hour
)

// Entry is one dated line in CORE.md or a weekly file.
type Entry struct {
	ID    string
	Date  time.Time
	Until time.Time
	Text  string
	File  string
	Core  bool
	Hits  int
}

// Store is the Markdown files plus a rebuildable index.
type Store struct {
	mu       sync.Mutex
	gen      uint64
	Dir      string
	CorePath string
	Index    string
	MaxTok   int
	HalfLife time.Duration
	Now      func() time.Time
	Loc      *time.Location
	Embed    Embedder
}

// Embedder turns text into a vector. A nil Embedder, or an error, leaves
// search on the keyword leg.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) loc() *time.Location {
	if s.Loc != nil {
		return s.Loc
	}
	return time.Local
}

func (s *Store) maxTok() int {
	if s.MaxTok <= 0 {
		return 2000
	}
	return s.MaxTok
}

// SetMaxTok sets the CORE cap, read once per turn by the runtime rather
// than per fit under the lock. A non-positive value keeps the last good
// cap, so a bad read never silently changes it.
func (s *Store) SetMaxTok(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	s.MaxTok = n
	s.mu.Unlock()
}

func (s *Store) corePath() string {
	if s.CorePath != "" {
		return s.CorePath
	}
	return DefaultCore
}

func (s *Store) dir() string {
	if s.Dir != "" {
		return s.Dir
	}
	return DefaultDir
}

func (s *Store) indexPath() string {
	if s.Index != "" {
		return s.Index
	}
	return filepath.Join(s.dir(), "index.bm25.json")
}

// Tokens estimates tokens as runes/4, the cap the core file is held to.
func Tokens(s string) int {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

// WeekStart is the Sunday that opens the week containing t, in that clock's location.
func WeekStart(t time.Time) time.Time {
	loc := t.Location()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return day.AddDate(0, 0, -int(day.Weekday()))
}

// WeekFile is the Markdown file for the Sunday week that contains t.
func (s *Store) WeekFile(t time.Time) string { return s.weekPath(t) }

func (s *Store) weekPath(t time.Time) string {
	start := WeekStart(t.In(s.loc()))
	return filepath.Join(s.dir(), start.Format("2006-01-02")+".md")
}

// CoreText is the capped file injected into every turn. Missing is empty.
func (s *Store) CoreText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.corePath())
	if err != nil {
		return ""
	}
	return string(b)
}

// Append adds a dated line to the current week's file. It does not write CORE.md.
func (s *Store) Append(text string, until time.Time) (Entry, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Entry{}, errors.New("mem: empty entry")
	}
	if strings.ContainsAny(text, "\n\r") {
		return Entry{}, errors.New("mem: an entry is one line")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().In(s.loc())
	e := Entry{Date: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc()), Until: until, Text: text}
	e.File = s.weekPath(now)
	e.ID = idOf(e)
	line, err := format(e)
	if err != nil {
		return Entry{}, err
	}
	if err := appendLine(e.File, line); err != nil {
		return Entry{}, err
	}
	s.gen++
	return e, nil
}

// Replace removes the entry with id and writes the new text in its place.
// A core entry stays in CORE.md. A log entry is written to the current week.
// Identical same-file lines share an id, so Replace replaces the FIRST
// match; ReplaceAt replaces a named match.
func (s *Store) Replace(id, text string) (Entry, error) {
	e, _, err := s.ReplaceAt(id, text, 0)
	return e, err
}

// ReplaceAt replaces the nth (0-based) entry matching id, and only that
// one. nth out of range is an error, never a clamp. The replacement goes
// to the END of CORE (position change is load-bearing for the runtime's
// staleness check — do not preserve position).
func (s *Store) ReplaceAt(id, text string, nth int) (Entry, int, error) {
	text = strings.TrimSpace(text)
	if id == "" || text == "" {
		return Entry{}, 0, errors.New("mem: replace needs an id and text")
	}
	if nth < 0 {
		return Entry{}, 0, errors.New("mem: replace ordinal out of range")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return Entry{}, 0, err
	}
	var old Entry
	found := false
	seen := 0
	for _, e := range all {
		if e.ID == id {
			if seen == nth {
				old = e
				found = true
				break
			}
			seen++
		}
	}
	if !found {
		return Entry{}, 0, errors.New("mem: no entry with that id")
	}
	now := s.now().In(s.loc())
	e := Entry{Date: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc()), Text: text, Core: old.Core}
	if old.Core {
		e.File = s.corePath()
	} else {
		e.File = s.weekPath(now)
	}
	e.ID = idOf(e)
	// Validate the new entry through format BEFORE removeNth runs, so a
	// hard-fail leaves the store untouched (old entry still present).
	// The replacement has no expiry, so the until:-prefix guard applies
	// unconditionally here.
	newLine, err := format(e)
	if err != nil {
		return Entry{}, 0, err
	}
	if e.Core {
		// Single write: the new entry was pre-validated above, so
		// writeCore can only quarantine OTHER (pre-existing) bad lines.
		kept := append(filterNth(all, id, nth), e)
		dropped, werr := s.writeCore(kept)
		if werr != nil {
			return Entry{}, 0, werr
		}
		s.gen++
		return e, dropped, nil
	}
	dropped, err := s.removeNth(all, id, nth)
	if err != nil {
		return Entry{}, 0, err
	}
	if err := appendLine(e.File, newLine); err != nil {
		return Entry{}, 0, err
	}
	s.gen++
	return e, dropped, nil
}

// Delete removes one entry by id from whichever file holds it. Identical
// same-file lines share an id (idOf hashes file|date|text), so Delete
// removes the FIRST match; DeleteAt removes a named match.
func (s *Store) Delete(id string) error {
	_, err := s.DeleteAt(id, 0)
	return err
}

// DeleteAt removes the nth (0-based) entry matching id, and only that one.
// Two identical lines on the same day share an id; deleting by id alone
// would remove both. nth out of range is an error, never a clamp. The
// returned int counts pre-existing unreadable lines dropped while
// rewriting the file (quarantine, see writeCore/rewriteWeek).
func (s *Store) DeleteAt(id string, nth int) (int, error) {
	if id == "" {
		return 0, errors.New("mem: delete needs an id")
	}
	if nth < 0 {
		return 0, errors.New("mem: delete ordinal out of range")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return 0, err
	}
	if !hasNth(all, id, nth) {
		return 0, errors.New("mem: no entry with that id")
	}
	dropped, err := s.removeNth(all, id, nth)
	if err != nil {
		return 0, err
	}
	s.gen++
	return dropped, nil
}

// hasNth reports whether at least nth+1 entries match id.
func hasNth(all []Entry, id string, nth int) bool {
	seen := 0
	for _, e := range all {
		if e.ID == id {
			if seen == nth {
				return true
			}
			seen++
		}
	}
	return false
}

// removeNth drops only the nth entry matching id, rewriting only the file
// that held it (and CORE only when that entry was a core entry). The
// returned int counts unreadable lines quarantined during the rewrite.
func (s *Store) removeNth(all []Entry, id string, nth int) (int, error) {
	seen := 0
	var files []string
	byFile := map[string][]Entry{}
	for _, e := range all {
		if e.ID == id {
			if seen == nth {
				files = append(files, e.File)
				seen++
				continue
			}
			seen++
		}
		byFile[e.File] = append(byFile[e.File], e)
	}
	dropped := 0
	for _, f := range files {
		if f == s.corePath() || strings.HasSuffix(f, "CORE.md") {
			d, err := s.writeCore(byFile[f])
			if err != nil {
				return 0, err
			}
			dropped += d
			continue
		}
		d, err := rewriteWeek(f, byFile[f])
		if err != nil {
			return 0, err
		}
		dropped += d
	}
	return dropped, nil
}

// dropExpired rewrites each affected file once, dropping every entry at a
// (file, index) position in drop — positional, so identical expired lines
// are all removed and unexpired identical lines survive. The returned int
// counts unreadable lines quarantined during the rewrites.
func (s *Store) dropExpired(all []Entry, drop map[int]bool) (int, error) {
	byFile := map[string][]Entry{}
	var files []string
	seen := map[string]bool{}
	for i, e := range all {
		if drop[i] {
			if !seen[e.File] {
				seen[e.File] = true
				files = append(files, e.File)
			}
			continue
		}
		byFile[e.File] = append(byFile[e.File], e)
	}
	dropped := 0
	for _, f := range files {
		if f == s.corePath() || strings.HasSuffix(f, "CORE.md") {
			d, err := s.writeCore(byFile[f])
			if err != nil {
				return 0, err
			}
			dropped += d
			continue
		}
		d, err := rewriteWeek(f, byFile[f])
		if err != nil {
			return 0, err
		}
		dropped += d
	}
	return dropped, nil
}

// filterNth returns every core entry except the nth (0-based) match of id.
// nth counts within the core subsequence, which equals the global nth
// because idOf includes File (collisions are same-file only). Do not reuse
// for week entries.
func filterNth(all []Entry, id string, nth int) []Entry {
	var out []Entry
	seen := 0
	for _, e := range all {
		if e.ID == id {
			if seen == nth {
				seen++
				continue
			}
			seen++
		}
		if e.Core {
			out = append(out, e)
		}
	}
	return out
}

// EnsureWeek creates this Sunday's file when it is missing.
func (s *Store) EnsureWeek(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.weekPath(now)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return atomicfile.Write(p, []byte("# "+WeekStart(now.In(s.loc())).Format("2006-01-02")+"\n"), 0o600)
}

func appendLine(path, line string) error {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(b) == 0 {
		b = []byte("# " + strings.TrimSuffix(filepath.Base(path), ".md") + "\n")
	}
	if !strings.HasSuffix(string(b), "\n") {
		b = append(b, '\n')
	}
	b = append(b, line...)
	b = append(b, '\n')
	return atomicfile.Write(path, b, 0o600)
}

// rewriteWeek rewrites a week file from entries. A format() failure on a
// pre-existing entry is quarantine: the line is dropped, counted, and the
// count returned so callers can report it. Callers writing a NEW target
// entry pre-validate it through format (ReplaceAt, applyModelCore) so the
// target itself never reaches here as a hard-fail surprise; any failure
// here is by construction on a non-target entry.
func rewriteWeek(path string, entries []Entry) (int, error) {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(strings.TrimSuffix(filepath.Base(path), ".md"))
	b.WriteByte('\n')
	dropped := 0
	for _, e := range entries {
		line, err := format(e)
		if err != nil {
			dropped++
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return dropped, atomicfile.Write(path, []byte(b.String()), 0o600)
}

// writeCore rewrites CORE.md from entries (fit-capped). Like rewriteWeek,
// a format() failure on an entry is quarantine: dropped, counted, count
// returned. Every caller that writes a new target entry pre-validates it
// through format first (ReplaceAt, applyModelCore, Promote, Migrate), so
// the target hard-fails before any file is touched there; here only
// pre-existing bad lines are quarantined.
func (s *Store) writeCore(entries []Entry) (int, error) {
	entries = s.fit(entries)
	var b strings.Builder
	b.WriteString("# Core\n")
	dropped := 0
	for _, e := range entries {
		e.Core = true
		line, err := format(e)
		if err != nil {
			dropped++
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return dropped, atomicfile.Write(s.corePath(), []byte(b.String()), 0o600)
}

func (s *Store) fit(entries []Entry) []Entry {
	for Tokens(join(entries)) > s.maxTok() && len(entries) > 0 {
		entries = entries[1:]
	}
	return entries
}

func join(entries []Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// encodeText escapes text for the line format: '%' first, then the
// separator. Decoding reverses that order (see decodeText), so round-trip
// is identity for every text, including literal %7C/%25/%%7C and bare %.
func encodeText(text string) string {
	text = strings.ReplaceAll(text, "%", "%25")
	text = strings.ReplaceAll(text, " | ", "%7C")
	return text
}

func decodeText(text string) string {
	text = strings.ReplaceAll(text, "%7C", " | ")
	text = strings.ReplaceAll(text, "%25", "%")
	return text
}

// format renders one entry as a dated line. It is the single choke point
// for all five writers (Append, ReplaceAt, writeCore, Migrate,
// applyModelCore): an entry whose text begins "until: " with no expiry of
// its own is refused unconditionally when no expiry is set, because such a
// line would read back dropped or as a false expiry. Callers that write a
// new target entry pre-validate through format so a refusal there leaves
// the store untouched (see ReplaceAt, applyModelCore, Promote).
func format(e Entry) (string, error) {
	if e.Until.IsZero() && strings.HasPrefix(e.Text, "until: ") {
		return "", errors.New("mem: entry text begins \"until: \" with no expiry")
	}
	date := e.Date.Format("2006-01-02")
	text := encodeText(e.Text)
	if !e.Until.IsZero() {
		return date + " | until: " + e.Until.Format("2006-01-02") + " | " + text, nil
	}
	return date + " | " + text, nil
}

func idOf(e Entry) string {
	sum := sha256.Sum256([]byte(e.File + "|" + e.Date.Format("2006-01-02") + "|" + e.Text))
	return hex.EncodeToString(sum[:6])
}

func (s *Store) load() ([]Entry, error) {
	var out []Entry
	core, err := readFileEntries(s.corePath(), true)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	out = append(out, core...)
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, de := range entries {
		name := de.Name()
		if !isWeekName(name) {
			continue
		}
		if filepath.Clean(filepath.Join(s.dir(), name)) == filepath.Clean(s.corePath()) {
			continue
		}
		got, err := readFileEntries(filepath.Join(s.dir(), name), false)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

func readFileEntries(path string, core bool) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, ok := parseLine(line, path, core)
		if !ok {
			continue
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

func parseLine(line, file string, core bool) (Entry, bool) {
	parts := strings.SplitN(line, " | ", 3)
	if len(parts) < 2 {
		return Entry{}, false
	}
	date, err := time.Parse("2006-01-02", strings.TrimSpace(parts[0]))
	if err != nil {
		return Entry{}, false
	}
	e := Entry{Date: date, File: file, Core: core}
	rest := parts[1]
	// `until:` is an expiry only when a third segment exists AND segment 2
	// parses as a date; otherwise the whole remainder is text. This keeps a
	// legacy "until: 2027-01-02 some note" line readable as text instead of
	// dropping the entry, and a "until: 2027-01-02 | vet closed" mirror line
	// reading back as a false expiry is refused at write time by format.
	if len(parts) == 3 && strings.HasPrefix(strings.TrimSpace(parts[1]), "until:") {
		u, err := time.Parse("2006-01-02", strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(parts[1]), "until:")))
		if err == nil {
			e.Until = u
			rest = parts[2]
		} else {
			rest = parts[1] + " | " + parts[2]
		}
	}
	e.Text = strings.TrimSpace(decodeText(rest))
	if e.Text == "" {
		return Entry{}, false
	}
	e.ID = idOf(e)
	return e, true
}

// Find returns entries whose text contains q, case-insensitive. Used before a delete.
func (s *Store) Find(q string) ([]Entry, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil, errors.New("mem: empty query")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range all {
		if strings.Contains(strings.ToLower(e.Text), q) {
			out = append(out, e)
		}
	}
	return out, nil
}

// AuditLine appends a settings or consolidation note to the current week.
func (s *Store) AuditLine(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("mem: empty audit")
	}
	_, err := s.Append("audit: "+text, time.Time{})
	return err
}

// Migrate copies legacy facts into CORE.md, notes into the current week,
// and the last RecentTurns legacy exchanges into turns.json — once, with
// the marker written LAST so a crash mid-migration re-runs cleanly (the
// turns import overwrites deterministically). The legacy JSON file is
// left in place. recentTurns <= 0 means DefaultRecentTurns.
func Migrate(corePath, dir, legacyJSON, notesPath, memoryMD string, recentTurns int, now time.Time) (int, error) {
	marker := filepath.Join(dir, "migrated")
	if _, err := os.Stat(marker); err == nil {
		return 0, nil
	}
	if recentTurns <= 0 {
		recentTurns = DefaultRecentTurns
	}
	dropped := 0
	s := &Store{Dir: dir, CorePath: corePath, Now: func() time.Time { return now }}
	var core []Entry
	var legacyTurns []legacyTurn
	if b, err := os.ReadFile(legacyJSON); err == nil {
		var doc legacyFile
		if json.Unmarshal(b, &doc) == nil {
			legacyTurns = doc.Turns
			day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			for _, f := range doc.Facts {
				text := strings.TrimSpace(f.Key + ": " + f.Value)
				if text == ":" || text == "" {
					continue
				}
				e := Entry{Date: day, Text: text, Core: true, File: corePath}
				// A fact that fails format (e.g. text beginning
				// "until: ") is skipped and counted, never fatal:
				// Migrate must always reach the marker.
				if _, err := format(e); err != nil {
					dropped++
					continue
				}
				e.ID = idOf(e)
				core = append(core, e)
			}
			if strings.TrimSpace(doc.Summary) != "" {
				if _, err := s.Append("migrated summary: "+oneLine(doc.Summary), time.Time{}); err != nil {
					return dropped, err
				}
			}
		}
	}
	if len(core) > 0 {
		s.mu.Lock()
		d, err := s.writeCore(core)
		s.mu.Unlock()
		dropped += d
		if err != nil {
			return dropped, err
		}
	}
	for _, p := range []string{notesPath, memoryMD} {
		d, err := foldFile(s, p, now)
		dropped += d
		if err != nil {
			return dropped, err
		}
	}
	// Transcript migration (§4.5): import ONLY the last recentTurns legacy
	// exchanges (the window History would post today — still inside v1's
	// window, so never yet noted), grading markers discarded. importTurns seeds
	// emittedUpTo=0 so each is noted exactly once as it crosses out.
	// Older exchanges were already covered by the week files they emitted
	// (or never emitted) and are not imported. Written BEFORE the marker.
	if len(legacyTurns) > 0 {
		take := legacyTurns
		if len(take) > recentTurns {
			take = take[len(take)-recentTurns:]
		}
		exchanges := make([]Exchange, len(take))
		for i, t := range take {
			exchanges[i] = t.exchange()
		}
		if err := s.importTurns(exchanges); err != nil {
			return dropped, err
		}
	}
	return dropped, atomicfile.Write(marker, []byte("ok\n"), 0o600)
}

func foldFile(s *Store, path string, now time.Time) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	dropped := 0
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := oneLine(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, err := s.Append(line, time.Time{}); err != nil {
			// A line that fails format (e.g. begins "until: ") is
			// skipped and counted, never fatal to the migration.
			dropped++
			continue
		}
	}
	return dropped, atomicfile.Move(path, path+".migrated")
}

func oneLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > 400 {
		s = s[:400]
	}
	return s
}

// Promote writes entries into CORE.md, dropping the oldest until the cap holds.
// A fact line "key: value" replaces an older core line with the same key.
// An empty list does not rewrite the file. Weekly consolidation is not consulted.
func (s *Store) Promote(entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := readFileEntries(s.corePath(), true)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	// New target entries hard-fail here, before any file is touched;
	// writeCore then only quarantines pre-existing bad lines. A promoted
	// "key: value" fact replaces an older core line with the same key
	// (mergeCore, salvaged from PR #40); the quarantine count is logged
	// since Promote's only production caller is gone with the v1 sink.
	for _, e := range entries {
		if _, err := format(e); err != nil {
			return err
		}
	}
	cur = mergeCore(cur, entries)
	if dropped, err := s.writeCore(cur); err != nil {
		return err
	} else if dropped > 0 {
		log.Printf("[mem] promote quarantined %d unreadable core line(s)", dropped)
	}
	s.gen++
	return nil
}

func mergeCore(cur, add []Entry) []Entry {
	for _, n := range add {
		text := strings.TrimSpace(n.Text)
		if text == "" {
			continue
		}
		n.Text = text
		if key, ok := factKey(text); ok {
			kept := make([]Entry, 0, len(cur))
			for _, e := range cur {
				if k, yes := factKey(e.Text); yes && k == key {
					continue
				}
				kept = append(kept, e)
			}
			cur = kept
		}
		cur = append(cur, n)
	}
	return cur
}

func factKey(text string) (string, bool) {
	i := strings.Index(text, ": ")
	if i <= 0 {
		return "", false
	}
	key := strings.ToLower(strings.TrimSpace(text[:i]))
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return "", false
	}
	return key, true
}

// Expire removes core and log lines whose until date is before now.
// Positional: every expired entry is dropped by index in one pass per
// file, so identical expired lines all go and an unexpired identical
// line survives. Returns (expired, quarantined, err): quarantined counts
// pre-existing unreadable lines dropped during the rewrites, so callers
// can surface them instead of silently losing them.
func (s *Store) Expire(now time.Time) (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return 0, 0, err
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	drop := map[int]bool{}
	for i, e := range all {
		if !e.Until.IsZero() && e.Until.Before(day) {
			drop[i] = true
		}
	}
	dropped, err := s.dropExpired(all, drop)
	if err != nil {
		return 0, 0, err
	}
	s.gen++
	return len(drop), dropped, nil
}

// ConsolidateResult is the structured outcome of a ConsolidateBatch run
// (SPEC §4.5 "Consolidate reporting"): the runtime logs SkipReason at
// log.Printf level instead of dropping it into an audit line nobody reads.
type ConsolidateResult struct {
	Expired       int
	Quarantined   int
	WeeksDone     []string // week file paths consolidated this run, oldest first
	WeeksSkipped  int      // unprocessed weeks left for a later run (batch cap)
	CoreRewritten bool
	SkipReason    string // "model skipped: …" / "model rejected: …" / "" on success
}

// weekFiles lists week .md files in Dir, oldest first (names sort by date).
func (s *Store) weekFiles() ([]string, error) {
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, de := range entries {
		if isWeekName(de.Name()) {
			names = append(names, de.Name())
		}
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = filepath.Join(s.dir(), n)
	}
	return out, nil
}

// ConsolidateBatch expires time-bound lines, then consolidates every
// unprocessed week file oldest-first (§4.5 catch-up): a week with a
// "<week>.consolidated" marker is skipped (never re-consolidated), and at
// most maxWeeks are processed per call so a long outage cannot fire one
// model call per week in one boot. model may rewrite CORE for each week;
// a model failure or a rejected rewrite leaves CORE unchanged, records
// the reason in SkipReason, and does NOT mark that week done — the marker
// is written only after a week is fully processed, so a skipped/rejected
// week is retried next rollover rather than silently lost. An audit note
// summarising the run (including any quarantined lines) is appended.
func (s *Store) ConsolidateBatch(now time.Time, maxWeeks int, model func(core, week string) (string, error)) (ConsolidateResult, error) {
	var res ConsolidateResult
	n, quarantined, err := s.Expire(now)
	if err != nil {
		return res, err
	}
	res.Expired, res.Quarantined = n, quarantined
	weeks, err := s.weekFiles()
	if err != nil {
		return res, err
	}
	if maxWeeks <= 0 {
		maxWeeks = 8
	}
	processed := 0
	for _, wf := range weeks {
		// The current (in-progress) week is not consolidated: it is still
		// being written. Catch-up means PAST weeks (boot Wednesday →
		// the missed Sunday's week, not the current one).
		if wf >= s.weekPath(now) {
			continue
		}
		if _, err := os.Stat(wf + ".consolidated"); err == nil {
			continue
		}
		if processed >= maxWeeks {
			res.WeeksSkipped++
			continue
		}
		processed++
		s.mu.Lock()
		core := ""
		if b, err := os.ReadFile(s.corePath()); err == nil {
			core = string(b)
		}
		weekb, _ := os.ReadFile(wf)
		s.mu.Unlock()
		reason := ""
		if model != nil {
			next, merr := model(core, string(weekb))
			if merr != nil {
				reason = "model skipped: " + merr.Error()
			} else if err := s.applyModelCore(next); err != nil {
				reason = "model rejected: " + err.Error()
			} else {
				res.CoreRewritten = true
			}
		}
		if reason != "" {
			// Not marked done: retried next rollover. CORE is unchanged
			// for a rejected/skipped rewrite (applyModelCore is atomic).
			if res.SkipReason == "" {
				res.SkipReason = reason
			}
			continue
		}
		if err := os.WriteFile(wf+".consolidated", []byte("ok\n"), 0o600); err != nil {
			return res, err
		}
		res.WeeksDone = append(res.WeeksDone, wf)
	}
	note := fmt.Sprintf("consolidation: expired %d, weeks %d", res.Expired, len(res.WeeksDone))
	if res.Quarantined > 0 {
		note += fmt.Sprintf(", quarantined %d unreadable", res.Quarantined)
	}
	if res.SkipReason != "" {
		note += "; " + res.SkipReason
	} else if res.CoreRewritten {
		note += "; core rewritten"
	}
	if err := s.AuditLine(note); err != nil {
		return res, err
	}
	return res, nil
}

func (s *Store) applyModelCore(text string) error {
	var entries []Entry
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		e, ok := parseLine(raw, s.corePath(), true)
		if !ok {
			return errors.New("mem: model core is not dated lines")
		}
		// Model output is UNENCODED input. Reject a line whose RAW text
		// segment (before decoding) contains the separator — encoding
		// would ratify a truncation — or whose re-encode→re-parse does
		// not reproduce the same Text/Until (decode-stability, NOT byte
		// equality with the input). Matches are the raw segments of the
		// 3-part expiry form and the 2-part no-expiry form.
		parts := strings.SplitN(raw, " | ", 3)
		rawText := parts[len(parts)-1]
		if len(parts) == 3 && e.Until.IsZero() {
			rawText = parts[1] + " | " + parts[2]
		}
		if strings.Contains(rawText, " | ") {
			return errors.New("mem: model core is not dated lines")
		}
		line, err := format(e)
		if err != nil {
			return errors.New("mem: model core is not dated lines")
		}
		again, ok := parseLine(line, s.corePath(), true)
		if !ok || again.Text != e.Text || !again.Until.Equal(e.Until) {
			return errors.New("mem: model core is not dated lines")
		}
		entries = append(entries, e)
	}
	if Tokens(join(entries)) > s.maxTok() {
		return errors.New("mem: model core is over the cap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.writeCore(entries); err != nil {
		return err
	}
	s.gen++
	return nil
}
