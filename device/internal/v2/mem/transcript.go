package mem

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

// This file is the v2 transcript: the 16-exchange recall window plus the
// Sink adapter that records into it (SPEC §4.5). It replaces v1's
// internal/memory Sink recording path (§2.1): NoteHeard / NoteAnswer /
// OnReplyFinished → Append, with the week-note bridge inside the gated
// Append. There is NO transcription here — a nil WAV never triggers
// anything, because there is no transcribe path at all. The turn.Sink
// interface lives in internal/turn; this package must not import it, so
// Recent returns the store's own Exchange type and the conversion to
// []turn.Turn stays in cmd/server.go's History closure. The adapter below
// satisfies turn.Sink structurally (same method set); cmd binds it as
// turn.Sink.

// DefaultRecentTurns is the recall window size when config names none.
const DefaultRecentTurns = 16

// RecentMaxTurns bounds the persisted window (stats/export consistency).
const transcriptMaxBytes = 1500000

// Exchange is one spoken turn, oldest-first in the file. The v1
// per-side grading markers are dropped (§4.5): nothing reads them once
// the summariser is gone, so the v2 type has no such fields.
type Exchange struct {
	At        time.Time `json:"at"`
	User      string    `json:"user"`
	Assistant string    `json:"assistant"`
}

// turnsDoc is the on-disk turns.json document.
type turnsDoc struct {
	Version     int        `json:"version"`
	Exchanges   []Exchange `json:"exchanges"`
	EmittedUpTo int        `json:"emittedUpTo"`
}

func (s *Store) turnsPath() string { return filepath.Join(s.dir(), "turns.json") }

// loadTurns reads turns.json. A missing or unreadable file yields an
// empty document (memory is off-and-says-so at a higher layer; here a
// corrupt transcript must not take the whole store down — R-12).
func (s *Store) loadTurns() turnsDoc {
	b, err := os.ReadFile(s.turnsPath())
	if err != nil {
		return turnsDoc{Version: 1}
	}
	var d turnsDoc
	if json.Unmarshal(b, &d) != nil {
		log.Printf("[mem] turns.json unreadable, starting empty: %v", err)
		return turnsDoc{Version: 1}
	}
	if d.Version == 0 {
		d.Version = 1
	}
	if d.EmittedUpTo < 0 {
		d.EmittedUpTo = 0
	}
	if d.EmittedUpTo > len(d.Exchanges) {
		d.EmittedUpTo = len(d.Exchanges)
	}
	return d
}

func (s *Store) writeTurns(d turnsDoc) error {
	if d.Version == 0 {
		d.Version = 1
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return atomicfile.Write(s.turnsPath(), b, 0o600)
}

// Recent returns the last n exchanges (the default window when n<=0),
// oldest-first.
func (s *Store) Recent(n int) []Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.loadTurns()
	if n <= 0 {
		n = DefaultRecentTurns
	}
	if n >= len(d.Exchanges) {
		return append([]Exchange(nil), d.Exchanges...)
	}
	return append([]Exchange(nil), d.Exchanges[len(d.Exchanges)-n:]...)
}

// appendTurns persists one exchange: append, prune (dropping oldest while
// over the byte cap, decrementing emittedUpTo by the same count in the
// SAME lock acquisition so the watermark cannot drift), then emit
// week notes for every exchange beyond the watermark that now sits
// outside the recent-turns window — the crossing bridge, which replaces
// v1's len-1-RecallTurns index arithmetic. The bridge notes are written
// AFTER writeTurns succeeds and OUTSIDE the lock (Append re-acquires it —
// emitting inside would deadlock); the watermark advances under lock
// before emission, so a crash in between loses those notes. That window
// is inherited from v1's bridge (deliberate: the transcript write must
// not fail because a week note could not be written). Callers must gate
// on MemoryOn (the Sink does); this function does not check.
func (s *Store) appendTurns(ex Exchange, recent int) error {
	if recent <= 0 {
		recent = DefaultRecentTurns
	}
	s.mu.Lock()
	d := s.loadTurns()
	d.Exchanges = append(d.Exchanges, ex)
	// Prune: drop oldest while over budget; watermark decrements in step.
	for len(d.Exchanges) > 1 {
		b, err := json.Marshal(d)
		if err != nil || len(b) <= transcriptMaxBytes {
			break
		}
		d.Exchanges = d.Exchanges[1:]
		if d.EmittedUpTo > 0 {
			d.EmittedUpTo--
		}
	}
	// Crossing: exchanges beyond emittedUpTo that are now outside the
	// window (index < len-recent) become week notes, once each.
	var notes []Exchange
	for i := d.EmittedUpTo; i < len(d.Exchanges)-recent; i++ {
		notes = append(notes, d.Exchanges[i])
	}
	if len(notes) > 0 {
		d.EmittedUpTo += len(notes)
	}
	if err := s.writeTurns(d); err != nil {
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	for _, n := range notes {
		line := TurnNote(n.User, n.Assistant)
		if line == "" {
			continue
		}
		if _, err := s.Append(line, time.Time{}); err != nil {
			log.Printf("[mem] week note: %v", err)
		}
	}
	return nil
}

// importTurns replaces turns.json with the given exchanges (migration,
// §4.5 transcript migration). The imported exchanges are the CURRENT
// window — lines v1 had not yet emitted (it only noted exchanges that
// left the window) — so EmittedUpTo seeds at 0 and the crossing bridge
// gives each imported exchange its first, single week note as it leaves.
// Seeding at len(exchanges) would suppress those notes AND the first
// len(exchanges) post-migration notes. Deterministic overwrite —
// re-running after a crash mid-migration is clean.
func (s *Store) importTurns(exchanges []Exchange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir(), 0o755); err != nil {
		return err
	}
	return s.writeTurns(turnsDoc{Version: 1, Exchanges: exchanges, EmittedUpTo: 0})
}

// TurnsCount reports how many exchanges are persisted (tests/page stats).
func (s *Store) TurnsCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.loadTurns().Exchanges)
}

// Sink is the v2 adapter implementing turn.Sink. The write predicate is
// OnReplyFinished's PARAMETER hadAudio (not a field — the empty-WAV
// branch clears fields and would disable recording if transcribed as a
// field check): writes iff MemoryOn && !writtenThisTurn && hadAudio &&
// userReady. Every entry point checks cfg().MemoryOn and writes nothing
// when off. No transcription exists in this adapter.
type Sink struct {
	st  *Store
	cfg func() bool // MemoryOn, read fresh at every entry point

	mu          sync.Mutex
	userReady   bool
	userNoted   bool
	userText    string
	answerText  string
	assistReady bool
	assistText  string
	written     bool
	recent      func() int // recall window size; nil → DefaultRecentTurns
}

// NewSink binds the adapter to the store. memoryOn is read at every entry
// point; recent, when non-nil, supplies the live window size.
func NewSink(st *Store, memoryOn func() bool, recent func() int) *Sink {
	return &Sink{st: st, cfg: memoryOn, recent: recent}
}

func (s *Sink) memoryOn() bool { return s.cfg == nil || s.cfg() }

func (s *Sink) recentTurns() int {
	if s.recent != nil {
		if n := s.recent(); n > 0 {
			return n
		}
	}
	return DefaultRecentTurns
}

// NoteHeard stores what the person said. An empty note clears a line that
// never played; it does not look like a heard sentence (v1 semantics).
func (s *Sink) NoteHeard(text string) {
	if !s.memoryOn() {
		return
	}
	text = strings.TrimSpace(text)
	s.mu.Lock()
	s.userText = text
	s.userReady = true
	s.userNoted = true
	s.mu.Unlock()
}

// NoteAnswer stores the tool model's answer for the turn about to play.
func (s *Sink) NoteAnswer(text string) {
	if !s.memoryOn() {
		return
	}
	s.mu.Lock()
	s.answerText = strings.TrimSpace(text)
	s.mu.Unlock()
}

// OnReplyStarted resets per-turn state. There is no transcription: the
// WAV is never read. This assumes the v2 reply path always passes a nil
// WAV (respond.go passes nil since the tool-model reply carries its own
// heard line; §2.9 established the non-empty-WAV path is dead because
// server.go always sets Decide). If that path is ever revived, a
// non-empty WAV must be transcribed here — silently ignoring it would
// record the model's paraphrase instead of the person's words. An empty
// WAV must NOT clear a line NoteHeard just stored (v1 guarded this with
// userNoted; preserved here).
func (s *Sink) OnReplyStarted(audioWAV []byte, _ string) {
	if !s.memoryOn() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assistReady = false
	s.written = false
	if !s.userNoted {
		s.userText = ""
		s.userReady = true
	}
	s.userNoted = false
}

// OnReplyFinished stores the turn once, when the parameter hadAudio is
// true, the user side is ready, and nothing was written this turn. A
// noted answer replaces the speech transcript.
func (s *Sink) OnReplyFinished(replyTranscript string, hadAudio bool) {
	s.mu.Lock()
	answer := s.answerText
	s.answerText = ""
	s.mu.Unlock()
	if !s.memoryOn() {
		return
	}
	if !hadAudio {
		return
	}
	if answer != "" {
		replyTranscript = answer
	}
	s.mu.Lock()
	s.assistText = replyTranscript
	s.assistReady = true
	ready := s.userReady
	text := s.userText
	s.mu.Unlock()
	if ready {
		s.write(text, replyTranscript)
	}
}

func (s *Sink) write(user, assistant string) {
	s.mu.Lock()
	if s.written {
		s.mu.Unlock()
		return
	}
	s.written = true
	s.mu.Unlock()
	if err := s.st.appendTurns(Exchange{At: time.Now(), User: user, Assistant: assistant}, s.recentTurns()); err != nil {
		log.Printf("[mem] append turn: %v", err)
	}
}

// TurnNote is one week-file line for a turn that left the short store:
// 'Heard: <user>. Answer: <assistant>', trimmed to 500 runes. An empty
// answer is not a note. The user segment is passed through
// neutraliseMarker so a user-supplied ". Answer:" cannot be mistaken for
// the scaffold's own marker by SpeechText (which cuts at the LAST marker);
// the assistant segment is left untouched so an answer containing
// ". Answer:" is still cut there. Neutralisation is length-preserving,
// which the >=499 trim-damaged-scaffold guard in SpeechText depends on.
func TurnNote(user, assistant string) string {
	user = neutraliseMarker(noteLine(user))
	assistant = noteLine(assistant)
	if assistant == "" {
		return ""
	}
	note := "Answer: " + assistant
	if user != "" {
		note = "Heard: " + user + ". " + note
	}
	return trimRunes(note, 500)
}

// SpeechText returns the part of a week-file line that should be spoken.
// TurnNote writes "Heard: <user>. Answer: <assistant>"; the answer part is
// the assistant's own words. The function is LINEAR in the input length and
// idempotent: SpeechText(SpeechText(x)) == SpeechText(x).
//
// Algorithm:
//
//  1. Trim leading Unicode whitespace (a trailing space must survive the
//     "Answer: " prefix check, so "Answer: " stays distinguishable from
//     "Answer:"). If the result starts with neither "Answer: " nor
//     "Heard: ", the line is plain and is returned trimmed, untouched —
//     even if it contains ". Answer:" (a bare label still returns "").
//  2. ONE marker cut (a single O(n) scan): if the LAST ". Answer:" marker
//     is present, take the trimmed text after it. The marker need not be
//     followed by a space: TurnNote's 500-rune trim and the store's
//     TrimSpace both remove it. The remainder contains no further marker,
//     so all later work is prefix-only.
//  3. Prefix loop, O(1) per turn, bounded by RuneCount/7+2 turns (each turn
//     strips >=7 runes): "Answer: " prefix → strip it and continue;
//     "Heard: " prefix → if the remainder is >=499 runes return ""
//     (trim-damaged scaffold), else strip the label and continue. The
//     >=499 rule fires for ANY "Heard: "-prefixed remainder at any depth,
//     including one exposed by an earlier "Answer: " strip — it is not
//     scoped to the first branch.
//  4. A bare label — "Answer:" or "Heard:" in any case — returns "":
//     a stripped scaffold must never speak a label.
//  5. Return the remainder, trimmed.
//
// The >=499 derivation: the 9-rune needle starts at index 7+len(user), so
// the 500-rune cut destroys it once len(user) >= 485; the shortest
// resulting markerless line is 499 runes. The user's Heard text is never
// spoken.
//
// Accepted trade-offs (documented, not fixed): a plain model-written note
// beginning "Answer: " loses that prefix; an assistant answer containing
// ". Answer: " is cut at the last marker (also defends against a
// user-spoofed marker); "Answer:" without a following space is not a
// scaffold, but a bare label left after stripping returns ""; a
// model-written note of >=499 runes beginning "Heard: " with no marker is
// treated as a damaged scaffold and returns ""; the "Heard: " label is
// stripped from markerless short notes (content kept); a plain line
// containing ". Answer:" but not starting with "Answer: " or "Heard: " is
// returned untouched; USER text is stored with ". Answer:" written as
// ".<ZWSP>Answer:" (length-preserving neutralisation in TurnNote);
// ASSISTANT text is not neutralised, so an answer containing ". Answer:"
// is still cut at the last marker; and an assistant answer truncated by
// TurnNote's 500-rune cut (user segment longer than 464 runes) is spoken
// as the fragment that survived — 17+len(user)+len(assistant) <= 500 keeps
// the answer whole.
func SpeechText(line string) string {
	t := strings.TrimLeftFunc(line, unicode.IsSpace)
	if !strings.HasPrefix(t, "Answer: ") && !strings.HasPrefix(t, "Heard: ") {
		return bareOrTrim(strings.TrimSpace(line))
	}
	s := t
	if i := strings.LastIndex(t, ". Answer:"); i >= 0 {
		s = strings.TrimSpace(t[i+len(". Answer:"):])
	}
	for range utf8.RuneCountInString(s)/7 + 2 {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		switch {
		case strings.HasPrefix(s, "Answer: "):
			s = strings.TrimSpace(s[len("Answer: "):])
		case strings.HasPrefix(s, "Heard: "):
			if utf8.RuneCountInString(s) >= 499 {
				return ""
			}
			s = strings.TrimSpace(s[len("Heard: "):])
		default:
			return bareOrTrim(s)
		}
	}
	return bareOrTrim(s)
}

// bareOrTrim maps a bare label ("Answer:" or "Heard:", any case) to "";
// anything else is returned trimmed.
func bareOrTrim(s string) string {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "Answer:") || strings.EqualFold(s, "Heard:") {
		return ""
	}
	return s
}

// noteLine is sink's oneLine (v1 sink.go:99-105): newlines and the
// separator " | " become single spaces, fields rejoined. This is NOT
// the v2 store's oneLine (400-rune truncation, no pipe handling) — the
// rename keeps the bridge from writing unencoded pipes (§2.7).
func noteLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, " | ", " / ")
	return strings.Join(strings.Fields(s), " ")
}

// neutraliseMarker breaks the ". Answer:" needle without changing the
// rune count (the >=499 trim-damaged-scaffold guard depends on it).
// ZWSP (U+200B) is not whitespace for strings.Fields, so it survives the
// join and TTS ignores it.
func neutraliseMarker(s string) string {
	return strings.ReplaceAll(s, ". Answer:", ".\u200bAnswer:")
}

// trimRunes truncates to at most n runes. Ported from v1 store.go.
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
