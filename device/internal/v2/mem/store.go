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
	"os"
	"path/filepath"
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
	if err := appendLine(e.File, format(e)); err != nil {
		return Entry{}, err
	}
	s.gen++
	return e, nil
}

// Replace removes the entry with id and writes the new text in its place.
// A core entry stays in CORE.md. A log entry is written to the current week.
func (s *Store) Replace(id, text string) (Entry, error) {
	text = strings.TrimSpace(text)
	if id == "" || text == "" {
		return Entry{}, errors.New("mem: replace needs an id and text")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return Entry{}, err
	}
	var old Entry
	found := false
	for _, e := range all {
		if e.ID == id {
			old = e
			found = true
			break
		}
	}
	if !found {
		return Entry{}, errors.New("mem: no entry with that id")
	}
	if err := s.removeID(all, id); err != nil {
		return Entry{}, err
	}
	now := s.now().In(s.loc())
	e := Entry{Date: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc()), Text: text, Core: old.Core}
	if old.Core {
		e.File = s.corePath()
	} else {
		e.File = s.weekPath(now)
	}
	e.ID = idOf(e)
	if e.Core {
		return e, s.writeCore(append(filterID(all, id), e))
	}
	if err := appendLine(e.File, format(e)); err != nil {
		return Entry{}, err
	}
	s.gen++
	return e, nil
}

// Delete removes one entry by id from whichever file holds it.
func (s *Store) Delete(id string) error {
	if id == "" {
		return errors.New("mem: delete needs an id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return err
	}
	found := false
	for _, e := range all {
		if e.ID == id {
			found = true
			break
		}
	}
	if !found {
		return errors.New("mem: no entry with that id")
	}
	if err := s.removeID(all, id); err != nil {
		return err
	}
	s.gen++
	return nil
}

func (s *Store) removeID(all []Entry, id string) error {
	byFile := map[string][]Entry{}
	for _, e := range all {
		if e.ID == id {
			continue
		}
		byFile[e.File] = append(byFile[e.File], e)
	}
	seen := map[string]bool{}
	for _, e := range all {
		if seen[e.File] {
			continue
		}
		seen[e.File] = true
		if e.File == s.corePath() || strings.HasSuffix(e.File, "CORE.md") {
			if err := s.writeCore(byFile[e.File]); err != nil {
				return err
			}
			continue
		}
		if err := rewriteWeek(e.File, byFile[e.File]); err != nil {
			return err
		}
	}
	return nil
}

func filterID(all []Entry, id string) []Entry {
	var out []Entry
	for _, e := range all {
		if e.ID != id && e.Core {
			out = append(out, e)
		}
	}
	return out
}

// SessionNote appends at most five short lines about a closed session.
// It is not a transcript. Empty input writes nothing.
func (s *Store) SessionNote(lines []string) error {
	var keep []string
	for _, ln := range lines {
		ln = strings.TrimSpace(strings.ReplaceAll(ln, "\n", " "))
		if ln == "" {
			continue
		}
		if len(ln) > 240 {
			ln = ln[:240]
		}
		keep = append(keep, ln)
		if len(keep) == 5 {
			break
		}
	}
	if len(keep) == 0 {
		return nil
	}
	_, err := s.Append("session: "+strings.Join(keep, " / "), time.Time{})
	return err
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

func rewriteWeek(path string, entries []Entry) error {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(strings.TrimSuffix(filepath.Base(path), ".md"))
	b.WriteByte('\n')
	for _, e := range entries {
		b.WriteString(format(e))
		b.WriteByte('\n')
	}
	return atomicfile.Write(path, []byte(b.String()), 0o600)
}

func (s *Store) writeCore(entries []Entry) error {
	entries = s.fit(entries)
	var b strings.Builder
	b.WriteString("# Core\n")
	for _, e := range entries {
		e.Core = true
		b.WriteString(format(e))
		b.WriteByte('\n')
	}
	return atomicfile.Write(s.corePath(), []byte(b.String()), 0o600)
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

func format(e Entry) string {
	date := e.Date.Format("2006-01-02")
	if !e.Until.IsZero() {
		return date + " | until: " + e.Until.Format("2006-01-02") + " | " + e.Text
	}
	return date + " | " + e.Text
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
		if len(name) != len("2006-01-02.md") || !strings.HasSuffix(name, ".md") {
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
	if len(parts) == 3 && strings.HasPrefix(strings.TrimSpace(parts[1]), "until:") {
		u, err := time.Parse("2006-01-02", strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(parts[1]), "until:")))
		if err != nil {
			return Entry{}, false
		}
		e.Until = u
		rest = parts[2]
	}
	e.Text = strings.TrimSpace(rest)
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

// Migrate copies legacy facts into CORE.md and notes into the current week,
// once. The JSON turn file is left in place for the 16-turn window.
func Migrate(corePath, dir, legacyJSON, notesPath, memoryMD string, now time.Time) error {
	marker := filepath.Join(dir, "migrated")
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	s := &Store{Dir: dir, CorePath: corePath, Now: func() time.Time { return now }}
	var core []Entry
	if b, err := os.ReadFile(legacyJSON); err == nil {
		var doc struct {
			Summary string `json:"summary"`
			Facts   []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"facts"`
		}
		if json.Unmarshal(b, &doc) == nil {
			day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			for _, f := range doc.Facts {
				text := strings.TrimSpace(f.Key + ": " + f.Value)
				if text == ":" || text == "" {
					continue
				}
				e := Entry{Date: day, Text: text, Core: true, File: corePath}
				e.ID = idOf(e)
				core = append(core, e)
			}
			if strings.TrimSpace(doc.Summary) != "" {
				if _, err := s.Append("migrated summary: "+oneLine(doc.Summary), time.Time{}); err != nil {
					return err
				}
			}
		}
	}
	if len(core) > 0 {
		s.mu.Lock()
		err := s.writeCore(core)
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	for _, p := range []string{notesPath, memoryMD} {
		if err := foldFile(s, p, now); err != nil {
			return err
		}
	}
	return atomicfile.Write(marker, []byte("ok\n"), 0o600)
}

func foldFile(s *Store, path string, now time.Time) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		line := oneLine(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, err := s.Append(line, time.Time{}); err != nil {
			return err
		}
	}
	return atomicfile.Move(path, path+".migrated")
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
	cur = mergeCore(cur, entries)
	if err := s.writeCore(cur); err != nil {
		return err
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
func (s *Store) Expire(now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.load()
	if err != nil {
		return 0, err
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var drop []string
	for _, e := range all {
		if !e.Until.IsZero() && e.Until.Before(day) {
			drop = append(drop, e.ID)
		}
	}
	for _, id := range drop {
		if err := s.removeID(all, id); err != nil {
			return 0, err
		}
		all, err = s.load()
		if err != nil {
			return 0, err
		}
	}
	s.gen++
	return len(drop), nil
}

// Consolidate expires time-bound lines, keeps CORE.md under the cap, and
// appends an audit note. model may rewrite CORE.md; a bad rewrite is ignored.
func (s *Store) Consolidate(now time.Time, model func(core, week string) (string, error)) (string, error) {
	n, err := s.Expire(now)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	core := ""
	b, err := os.ReadFile(s.corePath())
	if err == nil {
		core = string(b)
	}
	weekPath := s.weekPath(now.AddDate(0, 0, -1))
	weekb, _ := os.ReadFile(weekPath)
	s.mu.Unlock()
	note := fmt.Sprintf("consolidation: expired %d", n)
	if model != nil {
		next, err := model(core, string(weekb))
		if err != nil {
			note += "; model skipped"
		} else if err := s.applyModelCore(next); err != nil {
			note += "; model rejected"
		} else {
			note += "; core rewritten"
		}
	}
	if err := s.AuditLine(note); err != nil {
		return note, err
	}
	return note, nil
}

func (s *Store) applyModelCore(text string) error {
	var entries []Entry
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, ok := parseLine(line, s.corePath(), true)
		if !ok {
			return errors.New("mem: model core is not dated lines")
		}
		entries = append(entries, e)
	}
	if Tokens(join(entries)) > s.maxTok() {
		return errors.New("mem: model core is over the cap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeCore(entries); err != nil {
		return err
	}
	s.gen++
	return nil
}
