// Package memory is the on-device conversation store. One JSON file, one process.
package memory

import (
	"encoding/json"
	"errors"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/turn"
)

const (
	maxBytes       = 1500000
	maxFacts       = 32
	maxFactLen     = 200
	summaryCap     = 1200
	assembleBudget = 12000
	defaultWindow  = 16
	// RecallTurns is how many exchanges the next tool request keeps.
	// A newer exchange pushes the oldest of these into the week file.
	RecallTurns = 16
)

// Quality is how a stored side was produced.
type Quality string

const (
	QualityClean   Quality = "clean"
	QualityRaw     Quality = "raw"
	QualityMissing Quality = "missing"
)

// Exchange is one spoken turn, oldest-first in the file.
type Exchange struct {
	At        time.Time `json:"at"`
	User      string    `json:"user"`
	UserQ     Quality   `json:"userQuality"`
	Assistant string    `json:"assistant"`
	AssistQ   Quality   `json:"assistantQuality"`
}

// Fact is one household note.
type Fact struct {
	Key     string    `json:"key"`
	Value   string    `json:"value"`
	Updated time.Time `json:"updated"`
}

// File is the on-disk document.
type File struct {
	Version int        `json:"version"`
	Summary string     `json:"summary"`
	Since   int        `json:"since"`
	Facts   []Fact     `json:"facts"`
	Turns   []Exchange `json:"turns"`
}

// Store is the mutex around File.
type Store struct {
	mu    sync.Mutex
	path  string
	file  File
	bytes int
	snap  File
}

// Open reads path. A missing file is an empty version-1 document and is not
// created. Invalid JSON returns the error and does not overwrite the file.
func Open(path string) (*Store, error) {
	s := &Store{path: path, file: File{Version: 1}}
	b, err := osRead(path)
	if err != nil {
		if errors.Is(err, errNotExist) {
			return s, nil
		}
		return nil, err
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Version == 0 {
		f.Version = 1
	}
	s.file = f
	s.bytes = len(b)
	s.snap = clone(f)
	return s, nil
}

// Assemble builds the voice-loop context. memoryOn false leaves the file
// in place and returns no history.
func (s *Store) Assemble(system string, memoryOn bool, n int) turn.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !memoryOn {
		return turn.Context{System: system}
	}
	if n <= 0 {
		n = defaultWindow
	}
	var hist []turn.Turn
	turns := s.file.Turns
	for _, ex := range turns {
		if ex.UserQ == QualityMissing && ex.AssistQ == QualityMissing && ex.User == "" && ex.Assistant == "" {
			continue
		}
		hist = append(hist, turn.Turn{Role: "user", Text: ex.User}, turn.Turn{Role: "assistant", Text: ex.Assistant})
	}
	if len(hist)/2 > n {
		hist = hist[len(hist)-n*2:]
	}
	facts := newestFacts(s.file.Facts)
	ctx := turn.Context{System: system, Summary: s.file.Summary, Facts: factLines(facts), History: hist}
	for len(ctx.History) >= 2 && assembledLen(ctx) > assembleBudget {
		ctx.History = ctx.History[2:]
	}
	for len(ctx.Facts) > 0 && assembledLen(ctx) > assembleBudget {
		ctx.Facts = ctx.Facts[:len(ctx.Facts)-1]
	}
	return ctx
}

func assembledLen(c turn.Context) int {
	n := len(c.System) + len(c.Summary)
	for _, f := range c.Facts {
		n += len(f) + 1
	}
	for _, h := range c.History {
		n += len(h.Text)
	}
	return n
}

func factLines(facts []Fact) []string {
	out := make([]string, 0, len(facts))
	for _, f := range facts {
		out = append(out, f.Key+": "+f.Value)
	}
	return out
}

func newestFacts(in []Fact) []Fact {
	cp := append([]Fact(nil), in...)
	for i := 0; i < len(cp); i++ {
		for j := i + 1; j < len(cp); j++ {
			if cp[j].Updated.After(cp[i].Updated) {
				cp[i], cp[j] = cp[j], cp[i]
			}
		}
	}
	return cp
}

// Append stores one exchange, prunes, and writes. User quality clean bumps Since.
func (s *Store) Append(ex Exchange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = clone(s.file)
	s.file.Turns = append(s.file.Turns, ex)
	if ex.UserQ == QualityClean {
		s.file.Since++
	}
	s.prune()
	if err := s.write(); err != nil {
		s.file = s.snap
		return err
	}
	return nil
}

// NoteClean increments Since and writes. Append already does this for a clean user side.
func (s *Store) NoteClean() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = clone(s.file)
	s.file.Since++
	if err := s.write(); err != nil {
		s.file = s.snap
		return err
	}
	return nil
}

// SummaryDue is true after 10 clean user turns.
func (s *Store) SummaryDue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Since >= 10
}

// PutSummary replaces the summary and the fact list and zeroes Since.
func (s *Store) PutSummary(text string, facts []Fact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = clone(s.file)
	s.file.Summary = trimRunes(text, summaryCap)
	if len(facts) > maxFacts {
		facts = facts[:maxFacts]
	}
	for i := range facts {
		facts[i].Value = trimRunes(facts[i].Value, maxFactLen)
	}
	s.file.Facts = facts
	s.file.Since = 0
	if err := s.write(); err != nil {
		s.file = s.snap
		return err
	}
	return nil
}

// Stats is the settings page's size line.
func (s *Store) Stats() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytes, len(s.file.Turns)
}

// Export is the file JSON. The API token is not in this document.
func (s *Store) Export() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.Marshal(s.file)
}

// Import replaces the file when version is 1.
func (s *Store) Import(data []byte) error {
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	if f.Version != 1 {
		return errors.New("memory: version")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = clone(s.file)
	s.file = f
	if err := s.write(); err != nil {
		s.file = s.snap
		return err
	}
	return nil
}

// Clear leaves an empty version-1 file. It does not touch config.json.
func (s *Store) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap = clone(s.file)
	s.file = File{Version: 1, Facts: []Fact{}, Turns: []Exchange{}}
	if err := s.write(); err != nil {
		s.file = s.snap
		return err
	}
	return nil
}

// Since is the clean-turn count since the last summary.
func (s *Store) Since() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.Since
}

// Turns returns a copy for tests.
func (s *Store) Turns() []Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Exchange(nil), s.file.Turns...)
}

// LeftRecall is the exchange that just fell outside the last RecallTurns.
// Fewer than RecallTurns+1 exchanges means none have left.
func (s *Store) LeftRecall() (Exchange, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.file.Turns) <= RecallTurns {
		return Exchange{}, false
	}
	return s.file.Turns[len(s.file.Turns)-1-RecallTurns], true
}

func (s *Store) prune() {
	for {
		b, err := json.Marshal(s.file)
		if err != nil || len(b) <= maxBytes {
			return
		}
		if len(s.file.Turns) > 1 {
			s.file.Turns = s.file.Turns[1:]
			continue
		}
		if len(s.file.Facts) > 0 {
			s.file.Facts = s.file.Facts[1:]
			continue
		}
		s.file.Summary = trimRunes(s.file.Summary, summaryCap)
		return
	}
}

func (s *Store) write() error {
	if s.file.Version == 0 {
		s.file.Version = 1
	}
	b, err := json.Marshal(s.file)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.path, b, 0o600); err != nil {
		return err
	}
	s.bytes = len(b)
	s.snap = clone(s.file)
	return nil
}

func clone(f File) File {
	b, err := json.Marshal(f)
	if err != nil {
		return f
	}
	var out File
	_ = json.Unmarshal(b, &out)
	return out
}

func trimRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for r := 0; r < n; r++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}
