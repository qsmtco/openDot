// Package runtime is the Version 2 tool loop. One audio model hears the
// person and calls tools. A separate speech model speaks the tool result.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/turn"
	"github.com/wilbowes/EchoMuse/internal/v2/dav"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/mail"
	"github.com/wilbowes/EchoMuse/internal/v2/mem"
	"github.com/wilbowes/EchoMuse/internal/v2/phone"
	"github.com/wilbowes/EchoMuse/internal/v2/redact"
	"github.com/wilbowes/EchoMuse/internal/v2/remind"
	"github.com/wilbowes/EchoMuse/internal/v2/settings"
	"github.com/wilbowes/EchoMuse/internal/v2/update"
)

// Runtime wires the tool registry to the settings file and the stores.
type Runtime struct {
	ConfigPath string
	Mem        *mem.Store
	History    func() []turn.Turn
	Updates    *update.Client
	Remind     *remind.Book
	LLM        func(opendotcfg.File) *llm.Client
	MailSearch func(ctx context.Context, q string) ([]string, error)
	MailRead   func(ctx context.Context, q string) ([]string, error)
	MailSend   func(ctx context.Context, to, subject, body string) error
	Contacts   func(ctx context.Context, name string) ([]dav.Person, error)
	PutContact func(ctx context.Context, p dav.Person) error
	Events     func(ctx context.Context, start, end time.Time) ([]dav.Event, error)
	PutEvent   func(ctx context.Context, e dav.Event) error
	DelEvent   func(ctx context.Context, uid string) error
	Phone      *phone.Client
	AlertsPath string
	LogPath    string
	Now        func() time.Time
	Volume     func(int)

	mu          sync.Mutex
	alertMu     sync.Mutex
	pending     *staged
	thisTurn    bool
	after       func()
	interrupted bool
	prefetch    map[string]prefOutcome
	prefGen     uint64
	prefDone    map[string]prefRecord
	toolBusy    bool
}

// prefRecord is one in-flight prefetch, owned by the generation that
// started it (3.3 rev 15). A goroutine from an earlier turn must close
// only its own record: a record whose gen differs belongs to a later
// turn and is left alone.
type prefRecord struct {
	ch  chan struct{}
	gen uint64
}

// prefOutcome is a stored prefetch result together with the generation
// that produced it (3.3 rev 16). A waiter consumes an outcome only when
// its gen matches the record it waited on, so a waiter can never return
// a later turn's data.
type prefOutcome struct {
	out outcome
	gen uint64
}

type staged struct {
	readback string
	run      func(context.Context) (string, error)
	after    func()
}

func (rt *Runtime) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

func (rt *Runtime) cfg() opendotcfg.File {
	if rt.ConfigPath == "" {
		return opendotcfg.Defaults()
	}
	return opendotcfg.Read(rt.ConfigPath)
}

// TurnBegin starts a turn: it clears the prefetch cache and closes any
// in-flight records it drops, so a waiter on the old turn is always
// released (3.3 rev 15). Their stores are discarded by the generation
// check. respond calls it before launching runAck, so the clear is ordered
// before the prefetch store (3.3).
func (rt *Runtime) TurnBegin() {
	rt.mu.Lock()
	rt.prefetch = nil
	rt.prefGen++
	rt.toolBusy = false
	for _, rec := range rt.prefDone {
		close(rec.ch)
	}
	rt.prefDone = nil
	rt.mu.Unlock()
}

// ToolBusy reports whether a tool call has started this turn. speakCalls sets
// it before each exec (inside the loop, so a turn that runs no call stays
// false); TurnBegin clears it. It takes rt.mu, so a caller holding the gate
// mutex acquires rt.mu (never the other way round).
func (rt *Runtime) ToolBusy() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.toolBusy
}

// invalidatePrefetch drops every prefetched outcome, closes every in-flight
// record it drops (releasing its waiter, 3.3 rev 15), and bumps the
// generation so a prefetch that started earlier and stores later is
// discarded. A call that commits a reminder/calendar change invokes it
// (3.3 rev 14).
func (rt *Runtime) invalidatePrefetch() {
	rt.mu.Lock()
	rt.prefetch = nil
	rt.prefGen++
	for _, rec := range rt.prefDone {
		close(rec.ch)
	}
	rt.prefDone = nil
	rt.mu.Unlock()
}

// Prefetch starts the no-argument lookups for a lookup turn. It reads the
// config itself (rt.cfg()) because the hook signature carries no cfg. It does
// not block: each read runs in its own goroutine, and an outcome is stored
// only when ok is true and the ctx is still live — the ctx check is inside the
// same rt.mu critical section as the store (3.3).
func (rt *Runtime) Prefetch(ctx context.Context, label string) {
	cfg := rt.cfg()
	loc, err := cfg.Zone()
	if err != nil {
		loc = time.Local
	}
	// ONE rangeOrToday call: the key and the read must come from the same
	// computation, or a turn that straddles local midnight would store day
	// D+1's events under the day D key. The RFC3339 strings are passed to
	// listEvents, which parses them back to the same instants. Both ends
	// are formatted in UTC so the key names instants, not spellings: the
	// same instant written with a different zone offset must produce the
	// same key (3.3, audit #7).
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	start, end := s.UTC().Format(time.RFC3339), e.UTC().Format(time.RFC3339)
	eKey := "list_events|" + start + "|" + end
	gen := rt.prefetchGen()
	if rt.Remind != nil {
		rt.beginPrefetch("list_reminders", gen)
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					rt.logTool("list_reminders", "panicked", false)
					rt.discardPrefetch("list_reminders", gen)
				}
			}()
			out, err := rt.listReminders()
			rt.storePrefetchGen(ctx, "list_reminders", out, err, gen)
		}()
	}
	// rt.Events is wired unconditionally in production, so it cannot mean
	// "calendar configured"; cfg.CalReady() is the configured check (§8).
	if rt.Events != nil && cfg.CalReady() {
		rt.beginPrefetch(eKey, gen)
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					rt.logTool("list_events", "panicked", false)
					rt.discardPrefetch(eKey, gen)
				}
			}()
			out, err := rt.listEvents(ctx, cfg, start, end)
			rt.storePrefetchGen(ctx, eKey, out, err, gen)
		}()
	}
}

// prefetchGen reads the current prefetch generation.
func (rt *Runtime) prefetchGen() uint64 {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.prefGen
}

// beginPrefetch registers an in-flight record for key, stamped with the
// CAPTURED generation gen — the one the goroutine will store under
// (3.3 rev 16). Stamping rt.prefGen here instead would orphan the record
// whenever an invalidation lands between Prefetch's gen capture and this
// registration: the goroutine's gen would never match, nobody would ever
// close the channel, and a waiter would block forever. A live record for
// the key is closed before it is replaced, so its waiter is released
// rather than orphaned (3.3 rev 16). exec waits on the record's channel
// instead of starting a second, overlapping read (3.3 rev 14).
func (rt *Runtime) beginPrefetch(key string, gen uint64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.prefDone == nil {
		rt.prefDone = map[string]prefRecord{}
	}
	if old, ok := rt.prefDone[key]; ok {
		close(old.ch)
	}
	rt.prefDone[key] = prefRecord{ch: make(chan struct{}), gen: gen}
}

// storePrefetch keeps an outcome only when the read succeeded (ok) and the
// ctx is still live, in a direct store with no generation to check. The
// prefetch goroutines use storePrefetchGen.
func (rt *Runtime) storePrefetch(ctx context.Context, key string, out outcome, err error) {
	rt.storePrefetchGen(ctx, key, out, err, rt.prefetchGen())
}

// storePrefetchGen keeps an outcome only when the read succeeded (ok), the
// ctx is still live, and the generation still matches the one captured at
// Prefetch start — a same-turn write (or TurnBegin) bumps it, discarding a
// snapshot that would otherwise store after the write (3.3 rev 14). All
// checks share one rt.mu critical section with the store, so a cancelled or
// invalidated prefetch cannot store late. Only the record whose gen equals
// the captured gen is closed and deleted: a record with a different gen
// belongs to a later turn — closing it would release that turn's waiter
// early and let exec start a second read (3.3 rev 15). The record is
// closed even when this store is stale (gen != rt.prefGen): it stores
// nothing, but the waiter must be released or it blocks forever
// (3.3 rev 16).
func (rt *Runtime) storePrefetchGen(ctx context.Context, key string, out outcome, err error, gen uint64) {
	rt.mu.Lock()
	if rec, ok := rt.prefDone[key]; ok && rec.gen == gen {
		delete(rt.prefDone, key)
		close(rec.ch)
	}
	if err != nil || !out.ok || ctx == nil || ctx.Err() != nil || gen != rt.prefGen {
		rt.mu.Unlock()
		return
	}
	if rt.prefetch == nil {
		rt.prefetch = map[string]prefOutcome{}
	}
	rt.prefetch[key] = prefOutcome{out: out, gen: gen}
	rt.mu.Unlock()
}

// discardPrefetch closes and drops key's in-flight record without storing
// (the prefetch goroutine panicked), but only when the record's gen equals
// the captured gen — a later turn's record is left alone (3.3 rev 15).
func (rt *Runtime) discardPrefetch(key string, gen uint64) {
	rt.mu.Lock()
	if rec, ok := rt.prefDone[key]; ok && rec.gen == gen {
		delete(rt.prefDone, key)
		close(rec.ch)
	}
	rt.mu.Unlock()
}

// prefetchWaitBound bounds the ctx-done escape in waitPrefetch: a waiter
// whose ctx has ended still waits for the record to close (so it never
// starts a second, overlapping read), but never longer than this. With the
// captured-gen stamp and close-on-replace, the goroutine always closes its
// record when it finishes; the bound is only a backstop against a record
// nothing can close (3.3 rev 16).
const prefetchWaitBound = 30 * time.Second

// takePrefetch consumes a prefetched outcome. It takes rt.mu: storePrefetch
// writes the same map, and an unsynchronised read would be a Go "concurrent
// map read and map write" panic, not a wrong answer. The delete is what makes
// the entry single-use. With genCheck, an outcome whose stored gen differs
// is left in place and reported as a miss — a waiter consumes only its own
// generation's outcome (3.3 rev 16).
func (rt *Runtime) takePrefetch(key string) (outcome, bool) {
	return rt.takePrefetchGen(key, 0, false)
}

func (rt *Runtime) takePrefetchGen(key string, gen uint64, genCheck bool) (outcome, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	po, ok := rt.prefetch[key]
	if !ok {
		return outcome{}, false
	}
	if genCheck && po.gen != gen {
		return outcome{}, false
	}
	delete(rt.prefetch, key)
	return po.out, true
}

// inflightPrefetch returns key's in-flight record, if any. The caller waits
// on its channel WITHOUT holding rt.mu (storePrefetch needs the lock to
// close it).
func (rt *Runtime) inflightPrefetch(key string) (prefRecord, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rec, ok := rt.prefDone[key]
	return rec, ok
}

// waitPrefetch waits for key's in-flight prefetch and then consumes its
// outcome. It reports false when no prefetch is in flight, or when the
// prefetch stored nothing — the caller then does its own read, which cannot
// overlap the finished prefetch. When ctx ends during the wait it still
// waits for the record to close before consuming (3.3 rev 15): listReminders
// ignores ctx, so cancelling cannot be relied on to stop the goroutine, and
// returning early would let exec start a second read while the prefetch is
// still running. That post-ctx wait is BOUNDED (prefetchWaitBound) so a
// waiter can never block forever on a record nothing closes (3.3 rev 16).
// The outcome is consumed only when its stored gen matches the record
// waited on — never a later turn's data (3.3 rev 16).
func (rt *Runtime) waitPrefetch(ctx context.Context, key string) (outcome, bool) {
	if out, ok := rt.takePrefetch(key); ok {
		return out, true
	}
	rec, ok := rt.inflightPrefetch(key)
	if !ok {
		return outcome{}, false
	}
	select {
	case <-rec.ch:
	case <-ctx.Done():
		// The wait must not start a second read while the goroutine runs,
		// and it must not report a miss while an outcome is landing: wait
		// for the record to close (bounded — see prefetchWaitBound), then
		// fall through and consume what the goroutine stored (3.3 rev 15).
		// Returning false at once would leave the landed outcome for the
		// NEXT lookup to take (a stale hit), and would send exec to read
		// on a dead ctx.
		timer := time.NewTimer(prefetchWaitBound)
		select {
		case <-rec.ch:
		case <-timer.C:
		}
		timer.Stop()
	}
	// The record closed (or the bound expired): consume only this gen's
	// outcome. A store from an older gen stored nothing (gen check in
	// storePrefetchGen), and TurnBegin/invalidatePrefetch close the channel
	// without storing — the gen-checked take then misses (or leaves a later
	// turn's entry untouched) and the caller re-reads.
	return rt.takePrefetchGen(key, rec.gen, true)
}

// CancelPending drops an unanswered confirmation. Silence and the button call it.
func (rt *Runtime) CancelPending() {
	rt.mu.Lock()
	rt.pending = nil
	rt.mu.Unlock()
}

// Decide sends the WAV to the audio tool model. Heard is what the person
// said. Say is the tool result, or the model's answer when it called nothing.
// Those two strings are never the same field. Whisper is not called.
func (rt *Runtime) Decide(ctx context.Context, wav []byte) (turn.Decision, error) {
	cfg := rt.cfg()
	rt.mu.Lock()
	rt.thisTurn = false
	rt.after = nil
	interrupted := rt.interrupted
	rt.interrupted = false
	rt.mu.Unlock()
	client := rt.client(cfg)
	if client == nil {
		return turn.Decision{}, errors.New("llm: no token")
	}
	model := strings.TrimSpace(cfg.V2.TextModel)
	if model == "" {
		model = opendotcfg.DefaultTextModel
	}
	// The CORE cap is read once per turn, not per fit under the store
	// lock. Only a successfully-read config pushes: Read falls back to
	// defaults on failure, which must not silently reset a custom cap.
	if rt.Mem != nil {
		if cfgOK, ok := opendotcfg.ReadOK(rt.ConfigPath); ok {
			rt.Mem.SetMaxTok(cfgOK.V2.CoreMaxTokens)
		}
	}
	var hist []llm.Message
	if cfg.MemoryOn && rt.History != nil {
		for _, h := range rt.History() {
			if h.Role == "user" || h.Role == "assistant" {
				hist = append(hist, llm.Message{Role: h.Role, Content: h.Text})
			}
		}
	}
	msg, err := client.Hear(ctx, model, rt.hearingSystem(cfg, interrupted), hist, wav, rt.visible(cfg))
	if err != nil {
		// A post-internal timeout is a REAL failure, not a cancel: the
		// deadline lived inside post, so this ctx is still live and the
		// ctx.Err() check below would misread it. The sentinel is
		// returned as-is; turn responds to a live-ctx failure with the
		// log line and the red LED, and there is no retry (§2.1).
		if errors.Is(err, llm.ErrHearTimeout) {
			return turn.Decision{}, llm.ErrHearTimeout
		}
		// llm.Hear flattens its error ("llm: ..."), so a cancel of ctx
		// during the request is indistinguishable from a real failure
		// by value. ctx.Err() still tells the truth here, inside Decide:
		// a cancel that caused the failure returns context.Canceled,
		// and a real failure with a live ctx keeps llm's own message
		// (3.2).
		if ctx.Err() != nil {
			return turn.Decision{}, context.Canceled // the cancel caused it
		}
		return turn.Decision{}, err // a real failure: keep the message
	}
	if ctx.Err() != nil {
		return turn.Decision{}, context.Canceled // Hear returned, but the turn was claimed
	}
	heard, answer, ok := splitHeardAnswer(msg.Content)
	if !ok && len(msg.Calls) == 0 {
		// Raw model content is never spoken: a non-JSON reply with no
		// tool calls may be protocol debris (Heard:/Answer: scaffolding),
		// so only a conservatively salvaged answer — or the sorry line —
		// reaches the speaker.
		answer = salvageAnswer(msg.Content)
		if answer == "" {
			answer = "Sorry, I didn't get that."
		}
		heard = ""
	}
	secrets := cfg.Secrets()
	if len(msg.Calls) == 0 {
		return turn.Decision{Heard: heard, Say: speakable(answer, secrets)}, nil
	}
	say, end := rt.speakCalls(ctx, cfg, msg.Calls, secrets)
	if say == "" {
		say = rt.pendingReadback()
	}
	say = speakable(say, secrets)
	if strings.Contains(say, update.ReflashConfirm) {
		say = update.ReflashConfirm
	}
	d := turn.Decision{Heard: heard, Say: say, End: end}
	rt.mu.Lock()
	d.After = rt.after
	rt.mu.Unlock()
	return d, nil
}

// speakCalls runs every tool call in order; the LAST non-empty exact wins
// the spoken text; a call with end ends the session. A terminal utterance
// (an end call's exact) is never overwritten by a later call. Never returns
// early on exact — every call executes. An exec error stops the list and
// is spoken as its redacted text, preserving an already-collected end.
func (rt *Runtime) speakCalls(ctx context.Context, cfg opendotcfg.File, calls []llm.Call, secrets []string) (string, bool) {
	var texts []string
	var lastExact, endExact string
	anyEnd := false
	for _, call := range calls {
		if ctx.Err() != nil {
			break // the turn was claimed (or barged): start no further call
		}
		rt.mu.Lock()
		rt.toolBusy = true // ToolBusy() is true from here on this turn
		rt.mu.Unlock()
		started := time.Now()
		out, err := rt.exec(ctx, cfg, call)
		ms := time.Since(started).Milliseconds()
		if err != nil {
			safe := redact.Apply(err.Error(), secrets)
			rt.logTool(call.Name, safe, false, ms)
			return safe, anyEnd
		}
		rt.logTool(call.Name, out.log, out.ok, ms)
		if out.end {
			anyEnd = true
			if out.exact != "" {
				endExact = out.exact
			}
			continue
		}
		if out.exact != "" {
			lastExact = out.exact
			continue
		}
		if strings.TrimSpace(out.text) != "" {
			texts = append(texts, out.text)
		}
	}
	if endExact != "" {
		return endExact, true
	}
	if lastExact != "" {
		return lastExact, anyEnd
	}
	return strings.Join(texts, "\n"), anyEnd
}

func speakable(s string, secrets []string) string {
	return stripSpokenURLs(redact.Apply(strings.TrimSpace(s), secrets))
}

var (
	// salvageAnswerField extracts a JSON string value after an "answer"
	// key from broken JSON. The capture is decoded with json.Unmarshal
	// (JSON unescaping), never strconv.Unquote.
	salvageAnswerField = regexp.MustCompile(`"answer"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	// salvageScaffold detects transcript-shaped debris at a line start,
	// allowing leading spaces/tabs (^[ \t]*) on any line, not just line 1 —
	// the whole-string TrimSpace only de-indents the first line. Gate and
	// the line-start strip share the [:.,;!?\-] separator class: a narrower
	// gate would never admit dot/bang/question-form debris ("Answer. Got
	// it.", "Answer! Got it.", "Answer? Got it.") to the strip, and a
	// narrower separator would leave those labels uncompleted. Parentheses
	// are deliberately NOT separators or anchors: in prose they are
	// grouping, and "(heard:" after a paren is a real word, not a label.
	// Trade-off: a plain-prose reply beginning "Answer.", "Answer!" or
	// "Answer?" loses that word — accepted, because speaking a protocol
	// label is the fault this prevents. "Answer:" (a colon with nothing
	// after it) IS a scaffold here — the colon is a separator — so the
	// label is dropped and the reply salvages to "" (the caller speaks
	// the sorry line). "Answer" with no punctuation at all stays prose.
	salvageScaffold = regexp.MustCompile(`(?im)^[ \t]*(heard|answer)\s*[:.,;!?\-]`)
	// salvageLabel strips a line-start Heard:/Answer: label (leading
	// spaces/tabs tolerated, as in the gate), keeping the captured prefix
	// ($1). Its separator class carries '!'/'?' so bang/question debris
	// strips at a line start.
	salvageLabel = regexp.MustCompile(`(?im)(^[ \t]*)(heard|answer)\s*[:.,;!?\-]\s*`)
	// salvageLabelInner strips labels anchored after sentence punctuation
	// (. ! ?) or , : ; - plus optional whitespace, keeping $1. Its
	// separator class is symmetric with the gate and the line-start
	// strip — [:.,;!?\-] (round 7, superseding round 6's line-start-only
	// '!'/'?' rule): an internal label followed by '?'/'!' must complete
	// ("Answer: q. Heard? what is my name? Answer? Your name is Jason."
	// strips both labels) instead of matching the anchor class and
	// leaving the label spoken. Both patterns are anchored, which is
	// what stops real mid-sentence words being deleted ("The answer. It
	// is nine." keeps "answer"). ';' IS an inner anchor (audit round 3):
	// debris like "Answer; answer; Got it." must strip; the cost is that
	// prose "yes; answer: no" loses "answer:" too (accepted — the gate
	// already saw a protocol label in that reply). Likewise '!'/'?' as
	// inner separators cost a label-shaped word after ". "/"! "/"? " in
	// an already-scaffold reply ("Answer: You asked. Answer? yes." ->
	// "You asked. yes."; "Answer: Yes! answer: no" -> "Yes! no") —
	// accepted, like ';', because the gate already saw a protocol label.
	salvageLabelInner = regexp.MustCompile(`(?im)([.!?:;,\-]\s*)(heard|answer)\s*[:.,;!?\-]\s*`)
	// salvageLabelOnly matches a line reduced to nothing but a label.
	salvageLabelOnly = regexp.MustCompile(`(?i)^\s*(heard|answer)\s*[:,-]?\s*$`)
)

// salvageAnswer recovers speakable text from a model reply that was not
// valid JSON and carried no tool calls. Raw model content must never be
// spoken — it may be protocol debris ("Heard:"/"Answer:" scaffolding) —
// so extraction is anchored and conservative, in order: JSON-shaped
// content (starts with "{") yields only its "answer" value (struct
// unmarshal, then regex-extract + JSON decode), never prose; scaffold-
// shaped content has its label tokens stripped; anything else is plain
// prose and kept. "answer" is never extracted from non-JSON prose. All
// paths collapse whitespace and cap at 40 words. Empty means the caller
// speaks the sorry line.
func salvageAnswer(content string) string {
	s := strings.TrimSpace(content)
	// Code fences are stripped for shape detection only: the JSON branch
	// works on the fence-free shape, but prose keeps its fences.
	shape := s
	shape = strings.TrimPrefix(shape, "```json")
	shape = strings.TrimPrefix(shape, "```")
	shape = strings.TrimSuffix(strings.TrimSpace(shape), "```")
	shape = strings.TrimSpace(shape)

	var out string
	switch {
	case strings.HasPrefix(shape, "{"):
		var v struct {
			Answer string `json:"answer"`
		}
		if err := json.Unmarshal([]byte(shape), &v); err == nil && strings.TrimSpace(v.Answer) != "" {
			out = v.Answer
		} else if m := salvageAnswerField.FindStringSubmatch(shape); m != nil {
			var decoded string
			if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &decoded); err == nil {
				out = decoded
			}
		}
	case salvageScaffold.MatchString(s):
		var kept []string
		for _, line := range strings.Split(s, "\n") {
			// Repeat until the line stops changing (one pass can expose
			// a second debris label), bounded by the rune count: every
			// changing pass strips >=1 rune, so RuneCount+1 always
			// suffices at any nesting depth.
			for range utf8.RuneCountInString(line) + 1 {
				next := salvageLabelInner.ReplaceAllString(salvageLabel.ReplaceAllString(line, "$1"), "$1")
				if next == line {
					break
				}
				line = next
			}
			if strings.TrimSpace(line) == "" || salvageLabelOnly.MatchString(line) {
				continue
			}
			kept = append(kept, line)
		}
		out = strings.Join(kept, " ")
	default:
		out = s
	}

	words := strings.Fields(out)
	if len(words) > 40 {
		words = words[:40]
	}
	return strings.Join(words, " ")
}

// withFullStop returns s trimmed, with a "." appended only when it does
// not already end in sentence-final punctuation.
func withFullStop(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

func stripSpokenURLs(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		var keep []string
		for _, w := range strings.Fields(line) {
			if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") {
				continue
			}
			keep = append(keep, w)
		}
		if len(keep) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Join(keep, " "))
	}
	return strings.TrimSpace(b.String())
}

func splitHeardAnswer(content string) (heard, answer string, ok bool) {
	raw := strings.TrimSpace(content)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "{") {
		return "", "", false
	}
	var p struct {
		Heard  string `json:"heard"`
		Answer string `json:"answer"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil {
		return "", "", false
	}
	if strings.TrimSpace(p.Heard) == "" && strings.TrimSpace(p.Answer) == "" {
		return "", "", false
	}
	return strings.TrimSpace(p.Heard), strings.TrimSpace(p.Answer), true
}

type outcome struct {
	text  string
	exact string
	log   string
	ok    bool
	end   bool
}

func (rt *Runtime) exec(ctx context.Context, cfg opendotcfg.File, call llm.Call) (out outcome, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			rt.logTool(call.Name, "panicked", false)
			err = fmt.Errorf("tool %s failed", call.Name)
			out = outcome{}
		}
	}()
	switch call.Name {
	case "confirm_action":
		return rt.confirm(ctx, arg(call.Args, "yes"))
	case "end_session":
		line := strings.TrimSpace(arg(call.Args, "line"))
		if line == "" {
			line = "Anytime."
		}
		return outcome{text: line, exact: line, log: "end", ok: true, end: true}, nil
	case "self_update":
		return rt.selfUpdate(ctx)
	case "update_settings":
		return rt.updateSettings(cfg, arg(call.Args, "key"), arg(call.Args, "value"))
	case "undo_settings":
		return rt.undo()
	case "memory_search":
		return rt.memorySearch(ctx, arg(call.Args, "query"))
	case "memory_write":
		return rt.memoryWriteCall(call.Args)
	case "web_search":
		return rt.web(ctx, cfg, arg(call.Args, "query"))
	case "read_email":
		return rt.readMail(ctx, arg(call.Args, "query"))
	case "search_email":
		return rt.searchMail(ctx, arg(call.Args, "query"))
	case "send_email":
		return rt.sendMail(arg(call.Args, "to"), arg(call.Args, "subject"), arg(call.Args, "body"))
	case "search_contacts", "get_contact":
		return rt.searchContacts(ctx, arg(call.Args, "name"))
	case "add_contact":
		return rt.addContact(arg(call.Args, "name"), arg(call.Args, "email"), arg(call.Args, "phone"))
	case "update_contact":
		return rt.updateContact(ctx, arg(call.Args, "name"), arg(call.Args, "email"), arg(call.Args, "phone"))
	case "list_events":
		start, end := arg(call.Args, "start"), arg(call.Args, "end")
		loc, lerr := cfg.Zone()
		if lerr != nil {
			loc = time.Local
		}
		s, e, rerr := rangeOrToday(rt.now(), loc, start, end)
		if rerr == nil {
			key := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
			if out, ok := rt.waitPrefetch(ctx, key); ok {
				return out, nil
			}
		}
		return rt.listEvents(ctx, cfg, start, end)
	case "create_event", "update_event":
		return rt.createEvent(arg(call.Args, "title"), arg(call.Args, "start"), arg(call.Args, "end"), arg(call.Args, "alarm_minutes"))
	case "delete_event":
		return rt.deleteEvent(arg(call.Args, "uid"), arg(call.Args, "title"))
	case "set_reminder":
		return rt.setReminder(cfg, arg(call.Args, "text"), arg(call.Args, "when"))
	case "list_reminders":
		if out, ok := rt.waitPrefetch(ctx, "list_reminders"); ok {
			return out, nil
		}
		return rt.listReminders()
	case "get_time":
		return rt.getTime(cfg)
	case "get_date":
		return rt.getDate(cfg)
	case "cancel_reminder":
		return rt.cancelReminder(arg(call.Args, "text"))
	case "send_sms":
		return rt.sendSMS(arg(call.Args, "to"), arg(call.Args, "body"))
	case "make_call":
		return rt.makeCall(cfg, arg(call.Args, "to"))
	default:
		return outcome{}, fmt.Errorf("unknown tool %s", call.Name)
	}
}

func (rt *Runtime) visible(cfg opendotcfg.File) []llm.Tool {
	// The device zone is config, so the offsets in the list_events
	// description are computed, never hardcoded: a baked-in "-08:00"
	// tells a Berlin or Tokyo device to send wrong offsets (audit r13 #5).
	note := deviceZoneNote(cfg, rt.now())
	listDesc := "List calendar events between start and end. Omit start and end for today. If you give dates, use device-local times with the device offset"
	if note != "" {
		listDesc += " (device zone offsets: " + note + ")"
	}
	listDesc += "; a bound spelled at UTC midnight (Z or +00:00) is read as that calendar date in the device zone."
	out := []llm.Tool{
		{Name: "confirm_action", Description: "Answer the pending yes or no. Do not call this in the same turn as the action.", Parameters: toolParams([]string{"yes"}, []string{"yes"})},
		{Name: "end_session", Description: "End the conversation. line is a short goodbye.", Parameters: toolParams([]string{"line"}, nil)},
		{Name: "self_update", Description: "Check for a program update and install a daemon update.", Parameters: toolParams(nil, nil)},
		{Name: "update_settings", Description: "Change one device setting.", Parameters: toolParams([]string{"key", "value"}, []string{"key", "value"})},
		{Name: "undo_settings", Description: "Undo the last settings change.", Parameters: toolParams(nil, nil)},
		{Name: "web_search", Description: "Look up a current fact on the web. Use this when the person asks to search, look up, or check today's information.", Parameters: toolParams([]string{"query"}, []string{"query"})},
		{Name: "read_email", Description: "Read matching email, including the body text.", Parameters: toolParams([]string{"query"}, []string{"query"})},
		{Name: "search_email", Description: "Search the mailbox by topic. Returns sender, subject and date.", Parameters: toolParams([]string{"query"}, []string{"query"})},
		{Name: "send_email", Description: "Send an email. The send waits for a later yes.", Parameters: toolParams([]string{"to", "subject", "body"}, []string{"to", "subject", "body"})},
		{Name: "search_contacts", Description: "Find a contact by name.", Parameters: toolParams([]string{"name"}, []string{"name"})},
		{Name: "get_contact", Description: "Find a contact by name.", Parameters: toolParams([]string{"name"}, []string{"name"})},
		{Name: "add_contact", Description: "Add a contact. Saving waits for a later yes.", Parameters: toolParams([]string{"name", "email", "phone"}, []string{"name"})},
		{Name: "update_contact", Description: "Change a contact. Saving waits for a later yes.", Parameters: toolParams([]string{"name", "email", "phone"}, []string{"name"})},
		{Name: "list_events", Description: listDesc, Parameters: toolParams([]string{"start", "end"}, nil)},
		{Name: "create_event", Description: "Create a calendar event. Writing waits for a later yes.", Parameters: toolParams([]string{"title", "start", "end", "alarm_minutes"}, []string{"title", "start"})},
		{Name: "update_event", Description: "Change a calendar event. Writing waits for a later yes.", Parameters: toolParams([]string{"title", "start", "end", "alarm_minutes"}, []string{"title"})},
		{Name: "delete_event", Description: "Delete a calendar event. uid or title names it. Deleting waits for a later yes.", Parameters: toolParams([]string{"uid", "title"}, nil)},
		{Name: "set_reminder", Description: "Set a reminder. when is when it should fire.", Parameters: toolParams([]string{"text", "when"}, []string{"text", "when"})},
		{Name: "list_reminders", Description: "List reminders.", Parameters: toolParams(nil, nil)},
		{Name: "get_time", Description: "Tell the current time. Use this when the person asks what time it is or asks for the clock time.", Parameters: toolParams(nil, nil)},
		{Name: "get_date", Description: "Tell today's date. Use this when the person asks what day or date it is, or what today is.", Parameters: toolParams(nil, nil)},
		{Name: "cancel_reminder", Description: "Cancel a reminder by its text.", Parameters: toolParams([]string{"text"}, []string{"text"})},
	}
	// Memory tools are advertised only while memory is on. A disabled
	// feature must not be offered for the model to call and be refused.
	if cfg.MemoryOn && cfg.V2.MemorySearch {
		out = append(out, llm.Tool{Name: "memory_search", Description: "Search notes and long-term memory.", Parameters: toolParams([]string{"query"}, []string{"query"})})
	}
	if cfg.MemoryOn {
		out = append(out, llm.Tool{Name: "memory_write", Description: "Save, pin, replace, or delete a note. op is append, core, replace, or delete. core pins a durable note into long-term memory and asks for a yes first. target names the existing note for replace or delete.", Parameters: toolParams([]string{"op", "text", "target", "until", "ordinal"}, []string{"op", "text"})})
	}
	if cfg.SMSReady() {
		out = append(out, llm.Tool{Name: "send_sms", Description: "Send a text message. Sending waits for a later yes.", Parameters: toolParams([]string{"to", "body"}, []string{"to", "body"})})
	}
	if cfg.VoIPReady() {
		out = append(out, llm.Tool{Name: "make_call", Description: "Place a phone call. Calling waits for a later yes.", Parameters: toolParams([]string{"to"}, []string{"to"})})
	}
	return out
}

// deviceZoneNote renders the config zone's UTC offsets for the prompt.
// Monthly probes collect every offset the zone uses in the current year,
// so half-year DST schemes (Africa/Casablanca's Ramadan shift) are not
// missed by a two-probe sample. Offsets are computed, never baked into a
// static string, so the description follows the device's config. On a
// zone error it returns "" and the description keeps its generic wording.
func deviceZoneNote(cfg opendotcfg.File, now time.Time) string {
	loc, err := cfg.Zone()
	if err != nil {
		return ""
	}
	var offsets []string
	for m := 1; m <= 12; m++ {
		o := time.Date(now.Year(), time.Month(m), 15, 12, 0, 0, 0, loc).Format("-07:00")
		known := false
		for _, k := range offsets {
			if k == o {
				known = true
				break
			}
		}
		if !known {
			offsets = append(offsets, o)
		}
	}
	return strings.Join(offsets, " or ")
}

func toolParams(props, required []string) json.RawMessage {
	properties := map[string]any{}
	for _, p := range props {
		properties[p] = map[string]string{"type": "string"}
	}
	body := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		body["required"] = required
	}
	b, err := json.Marshal(body)
	if err != nil {
		return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	}
	return b
}

func (rt *Runtime) hearingSystem(cfg opendotcfg.File, interrupted bool) string {
	var b strings.Builder
	if text := opendotcfg.InstructionText(cfg.Instructions); text != "" {
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	b.WriteString("You hear the person and call tools. The message content is a JSON object with heard and answer. heard is always what they said, in their words, even when you call a tool. answer is what to say only when you do not call a tool. Never put the reply in heard. Never claim an action happened unless a tool result says it did. Confirmations are a later turn: do not call confirm_action in the same breath as the action. To end the session, call end_session. Do not put URLs in answer.")
	if name, _ := opendotcfg.AssistantNameText(cfg.AssistantName); name != "" {
		b.WriteString("\n\nYour name is ")
		b.WriteString(name)
		b.WriteString(".")
	}
	if cfg.MemoryOn && rt.Mem != nil {
		if core := rt.Mem.CoreText(); core != "" {
			b.WriteString("\n\nCORE:\n")
			b.WriteString(core)
		}
	}
	if interrupted {
		b.WriteString("\n\nThe previous reply was interrupted and was not fully heard.")
	}
	rt.mu.Lock()
	if rt.pending != nil {
		b.WriteString("\n\nWaiting for a yes or no to: ")
		b.WriteString(rt.pending.readback)
	}
	rt.mu.Unlock()
	return b.String()
}

func (rt *Runtime) client(cfg opendotcfg.File) *llm.Client {
	if rt.LLM != nil {
		return rt.LLM(cfg)
	}
	if cfg.Token == "" {
		return nil
	}
	return &llm.Client{
		Token:           cfg.Token,
		Endpoint:        strings.TrimSpace(cfg.ToolEndpoint),
		ReasoningEffort: strings.TrimSpace(cfg.V2.ReasoningEffort),
		MaxTokens:       cfg.V2.HearMaxTokens,
		Timeout:         time.Duration(cfg.V2.HearTimeoutSeconds) * time.Second,
	}
}

func (rt *Runtime) stage(readback string, run func(context.Context) (string, error), after func()) outcome {
	rt.mu.Lock()
	rt.pending = &staged{readback: readback, run: run, after: after}
	rt.thisTurn = true
	rt.mu.Unlock()
	exact := readback
	if !strings.HasSuffix(exact, "Say yes to save, or no to cancel.") {
		exact += " Say yes to save, or no to cancel."
	}
	return outcome{text: readback, exact: exact, log: "waiting", ok: true}
}

func (rt *Runtime) pendingReadback() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.pending == nil {
		return ""
	}
	return rt.pending.readback
}

func (rt *Runtime) confirm(ctx context.Context, yes string) (outcome, error) {
	on, err := yesNo(yes)
	if err != nil {
		return outcome{}, err
	}
	rt.mu.Lock()
	if rt.thisTurn {
		rt.mu.Unlock()
		return outcome{}, errors.New("wait for the person to answer")
	}
	p := rt.pending
	rt.pending = nil
	rt.mu.Unlock()
	if p == nil {
		return outcome{text: "Nothing is waiting for confirmation.", exact: "Nothing is waiting for confirmation.", log: "nothing-waiting", ok: true}, nil
	}
	if !on {
		return outcome{text: "Cancelled. Nothing was changed.", exact: "Cancelled. Nothing was changed.", log: "cancelled", ok: true}, nil
	}
	text, err := p.run(ctx)
	if err != nil {
		if strings.TrimSpace(text) == "" {
			text = "That did not work."
		}
		return outcome{text: text, exact: text, log: err.Error(), ok: false}, nil
	}
	if p.after != nil {
		rt.mu.Lock()
		rt.after = p.after
		rt.mu.Unlock()
	}
	return outcome{text: text, exact: text, log: "confirmed", ok: true}, nil
}

func (rt *Runtime) selfUpdate(ctx context.Context) (outcome, error) {
	if rt.Updates == nil {
		return outcome{}, errors.New("update is not available")
	}
	res, err := rt.Updates.Manual(ctx)
	if err != nil {
		return outcome{text: "The update failed.", exact: "The update failed.", log: err.Error(), ok: false}, nil
	}
	if res.Staged {
		return rt.stage(update.ReflashConfirm, func(context.Context) (string, error) {
			rt.mu.Lock()
			rt.after = func() {
				if err := rt.Updates.CommitReflash(context.Background()); err != nil {
					_ = turn.Say(context.Background(), update.ReflashRollback)
					return
				}
				if rt.Updates.Reboot != nil {
					_ = rt.Updates.Reboot()
				}
			}
			rt.mu.Unlock()
			return update.ReflashQuiet, nil
		}, nil), nil
	}
	if res.NeedsRestart {
		rt.mu.Lock()
		rt.after = func() {
			_ = rt.Updates.TakeAnnounce()
			_ = rt.Updates.FinishDaemon()
		}
		rt.mu.Unlock()
	}
	return outcome{text: res.Say, exact: res.Say, log: res.Action, ok: true}, nil
}

func (rt *Runtime) updateSettings(cfg opendotcfg.File, key, value string) (outcome, error) {
	ch, err := settings.Plan(cfg, key, value)
	if err != nil {
		return outcome{text: err.Error(), log: "refused", ok: false}, err
	}
	apply := func(context.Context) (string, error) {
		cur := rt.cfg()
		old := currentValue(cur, ch.Key)
		next, err := settings.Commit(cur, ch)
		if err != nil {
			return err.Error(), err
		}
		_ = Backup(rt.ConfigPath)
		if err := opendotcfg.Save(rt.ConfigPath, next); err != nil {
			return "I could not save that.", err
		}
		if ch.Key == "volume" && rt.Volume != nil {
			rt.Volume(next.Volume)
		}
		if rt.Mem != nil && cur.MemoryOn {
			_ = rt.Mem.AuditLine(settings.Audit(rt.now().Format("2006-01-02"), ch.Key, old, ch.Value))
		}
		return ch.Readback, nil
	}
	if ch.Confirm {
		return rt.stage(ch.Readback, apply, nil), nil
	}
	text, err := apply(context.Background())
	if err != nil {
		return outcome{text: text, log: "failed", ok: false}, err
	}
	return outcome{text: text, exact: text, log: ch.Key, ok: true}, nil
}

func (rt *Runtime) undo() (outcome, error) {
	bak := rt.ConfigPath + ".bak"
	b, err := os.ReadFile(bak)
	if err != nil {
		return outcome{}, errors.New("there is nothing to undo")
	}
	cur, err := os.ReadFile(rt.ConfigPath)
	if err != nil {
		return outcome{}, err
	}
	if err := os.WriteFile(rt.ConfigPath, b, 0o600); err != nil {
		return outcome{}, err
	}
	_ = os.WriteFile(bak, cur, 0o600)
	return outcome{text: "Undone.", exact: "Undone.", log: "undo", ok: true}, nil
}

func (rt *Runtime) memorySearch(ctx context.Context, q string) (outcome, error) {
	cfg := rt.cfg()
	// A refusal outcome, not an error: a stale model call must not fail
	// the turn when the switch is off.
	if !cfg.MemoryOn || !cfg.V2.MemorySearch {
		return outcome{text: "Memory is off.", exact: "Memory is off.", log: "refused", ok: false}, nil
	}
	if rt.Mem == nil {
		return outcome{}, errors.New("memory is not available")
	}
	hits, err := rt.Mem.Search(ctx, q, 5)
	if err != nil {
		return outcome{}, err
	}
	if len(hits) == 0 {
		return outcome{text: "I don't have anything remembered about that.", exact: "I don't have anything remembered about that.", log: "none", ok: true}, nil
	}
	// First hit only: mem.Search ranks by score desc with a date
	// tie-break (mem/search.go), so hits[0] is the deterministic best
	// answer. SpeechText strips any week-note scaffold; text == exact so
	// the speech model speaks the cleaned line verbatim instead of
	// paraphrasing raw memory hits.
	line := truncate240(strings.TrimSpace(mem.SpeechText(hits[0].Text)))
	if line == "" {
		return outcome{text: "I don't have anything remembered about that.", exact: "I don't have anything remembered about that.", log: "none", ok: true}, nil
	}
	return outcome{text: line, exact: line, log: "hits", ok: true}, nil
}

// truncate240 caps s at 240 runes, cutting at the preceding space when one
// exists (no partial word, no ellipsis — the text is spoken). With no
// space in the first 240 runes it hard-cuts at 240.
func truncate240(s string) string {
	if utf8.RuneCountInString(s) <= 240 {
		return s
	}
	r := []rune(s)
	cut := r[:240]
	for i := len(cut) - 1; i >= 0; i-- {
		if cut[i] == ' ' {
			return strings.TrimSpace(string(cut[:i]))
		}
	}
	return string(cut)
}

// memoryWriteCall is the exec entry for memory_write. It parses the
// optional ordinal from the raw args (arg alone cannot tell an absent
// ordinal from a null one) and hands the ordinal decision to memoryWrite.
func (rt *Runtime) memoryWriteCall(raw string) (outcome, error) {
	op := arg(raw, "op")
	ordinal, present, null, err := parseOrdinal(raw)
	if err != nil {
		return outcome{}, err
	}
	return rt.memoryWrite(op, arg(raw, "text"), arg(raw, "target"), arg(raw, "until"), ordinal, present, null)
}

// parseOrdinal reads the optional memory_write ordinal. Absent is (0,
// false, false); a present JSON number or integer string is parsed with
// strconv.Atoi over arg's %g form. A present but unparseable, fractional,
// or negative value is an error. A JSON null reports null so the caller
// can refuse it when more than one entry matches; with a single match it
// names that entry. A string "null" parses as the word null. Any other
// JSON type (bool, object, array) is an error.
func parseOrdinal(raw string) (n int, present, null bool, err error) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &m) != nil {
		return 0, false, false, nil
	}
	v, ok := m["ordinal"]
	if !ok {
		return 0, false, false, nil
	}
	s := strings.TrimSpace(string(v))
	if s == "null" {
		return 0, true, true, nil
	}
	text := arg(raw, "ordinal")
	if text == "" {
		return 0, true, false, errors.New("ordinal must be a whole number")
	}
	n, err = strconv.Atoi(text)
	if err != nil || n < 0 {
		return 0, true, false, errors.New("ordinal must be a whole number")
	}
	return n, true, false, nil
}

func (rt *Runtime) memoryWrite(op, text, target, until string, ordinal int, ordinalPresent, ordinalNull bool) (outcome, error) {
	cfg := rt.cfg()
	// Refuse before any store call while memory is off. This is an
	// outcome, not an error, so a stale call cannot fail the turn.
	if !cfg.MemoryOn {
		return outcome{text: "Memory is off.", exact: "Memory is off.", log: "refused", ok: false}, nil
	}
	if rt.Mem == nil {
		return outcome{}, errors.New("memory is not available")
	}
	var u time.Time
	if until != "" {
		var err error
		u, err = time.Parse("2006-01-02", until)
		if err != nil {
			return outcome{}, errors.New("until must be YYYY-MM-DD")
		}
	}
	switch op {
	case "", "append":
		e, err := rt.Mem.Append(text, u)
		if err != nil {
			return outcome{}, err
		}
		return outcome{text: "Saved: " + e.Text, exact: "Got it. I'll remember " + withFullStop(e.Text), log: "append", ok: true}, nil
	case "core":
		text = strings.TrimSpace(text)
		if text == "" {
			return outcome{}, errors.New("mem: empty entry")
		}
		if strings.ContainsAny(text, "\n\r") {
			return outcome{}, errors.New("mem: an entry is one line")
		}
		read := "Pin this as a core memory: \"" + text + "\"?"
		run := func(context.Context) (string, error) {
			if !rt.cfg().MemoryOn {
				return "Memory is off.", errors.New("memory is off")
			}
			loc := rt.Mem.Loc
			if loc == nil {
				loc = time.Local
			}
			now := rt.now().In(loc)
			entry := mem.Entry{
				Date:  time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc),
				Until: u,
				Text:  text,
				Core:  true,
			}
			if err := rt.Mem.Promote([]mem.Entry{entry}); err != nil {
				return "I could not pin that.", err
			}
			return "Pinned.", nil
		}
		return rt.stage(read, run, nil), nil
	case "replace", "delete":
		if target == "" {
			return outcome{}, errors.New("which entry should change")
		}
		found, err := rt.Mem.Find(target)
		if err != nil {
			return outcome{}, err
		}
		if len(found) == 0 {
			return outcome{}, errors.New("I don't have anything remembered about that")
		}
		if len(found) > 1 && ordinalNull {
			return outcome{}, errors.New("which entry should change")
		}
		// An explicit ordinal picks the named duplicate directly; without
		// one the model is asked which entry it meant.
		if len(found) > 1 && !ordinalPresent {
			var b strings.Builder
			b.WriteString("Which one? ")
			for i, e := range found {
				if i > 0 {
					b.WriteString(" or ")
				}
				b.WriteString(e.Text)
			}
			return outcome{text: b.String(), exact: b.String(), log: "ask", ok: true}, nil
		}
		if ordinal >= len(found) {
			return outcome{}, errors.New("which entry should change")
		}
		nth := ordinal
		id := found[nth].ID
		until := found[nth].Until
		read := "Forget this: " + found[nth].Text + "?"
		// The staged run re-reads config at execution time and re-finds
		// the target: a switch-off, a clear that emptied the store, or a
		// renumbering since staging refuses instead of deleting whatever
		// now sits at position nth. Position alone is not identity, and
		// neither is the ID alone (idOf excludes Until) — verify the
		// (ID, Until) tuple.
		run := func(context.Context) (string, error) {
			if !rt.cfg().MemoryOn {
				return "Memory is off.", errors.New("memory is off")
			}
			cur, err := rt.Mem.Find(target)
			if err != nil || nth >= len(cur) || cur[nth].ID != id || !cur[nth].Until.Equal(until) {
				return "That entry is no longer there.", errors.New("entry no longer there")
			}
			dropped, err := rt.Mem.DeleteAt(id, nth)
			if err != nil {
				return "I could not forget that.", err
			}
			if dropped > 0 {
				return fmt.Sprintf("Forgotten, and dropped %d unreadable line(s).", dropped), nil
			}
			return "Forgotten.", nil
		}
		if op == "replace" {
			read = "Replace \"" + found[nth].Text + "\" with \"" + text + "\"?"
			run = func(context.Context) (string, error) {
				if !rt.cfg().MemoryOn {
					return "Memory is off.", errors.New("memory is off")
				}
				cur, err := rt.Mem.Find(target)
				if err != nil || nth >= len(cur) || cur[nth].ID != id || !cur[nth].Until.Equal(until) {
					return "That entry is no longer there.", errors.New("entry no longer there")
				}
				_, dropped, err := rt.Mem.ReplaceAt(id, text, nth)
				if err != nil {
					return "I could not change that.", err
				}
				if dropped > 0 {
					return fmt.Sprintf("Updated, and dropped %d unreadable line(s).", dropped), nil
				}
				return "Updated.", nil
			}
		}
		return rt.stage(read, run, nil), nil
	default:
		return outcome{}, errors.New("memory op must be append, core, replace, or delete")
	}
}

func (rt *Runtime) web(ctx context.Context, cfg opendotcfg.File, q string) (outcome, error) {
	if !cfg.V2.WebSearchEnabled {
		return outcome{}, errors.New("web search is off")
	}
	client := rt.client(cfg)
	if client == nil {
		return outcome{}, errors.New("web search has no key")
	}
	// Citations are intentionally not spoken: the answer is one short
	// spoken line, and Web() already pins the model to that shape.
	// cites stays computed by Web() for callers that want it; web()
	// discards it here.
	text, _, err := client.Web(ctx, cfg.V2.TextModel, q, cfg.V2.WebSearchEngine, cfg.V2.WebSearchMaxResults)
	if err != nil {
		return outcome{text: "I couldn't find that.", exact: "I couldn't find that.", log: err.Error(), ok: false}, nil
	}
	clean := spokenWebText(text)
	if clean == "" {
		return outcome{text: "I couldn't find that.", exact: "I couldn't find that.", log: "empty", ok: false}, nil
	}
	return outcome{text: clean, exact: clean, log: "search", ok: true}, nil
}

var (
	// Markdown link/image: [label](url) or ![alt](url). One pass with
	// the image form first so '!' is consumed with the bracket.
	mdLinkRe = regexp.MustCompile(`!?\[([^\]]*)\]\(([^)]*)\)`)
	// Bold/italic/code/heading markers; inner text survives.
	mdMarkRe = regexp.MustCompile("[*_`]+|(?m)^#+[ \\t]*")
)

// spokenWebText reduces a search answer to speakable plain text: link
// labels (image alt text) kept, URLs and Markdown dropped, whitespace
// collapsed, then truncated to the first two sentences and 40 words.
// Sentence splitting is naive on '. ' / '! ' / '? ' boundaries after
// collapsing, so abbreviations ("St.") may cut early — acceptable for
// speech. Decimals and domains are safe: '.' not followed by a space
// is not a boundary.
// Limitation: ']' inside a Markdown label is not handled; fields
// containing '](' are dropped, but unmatched label fragments may
// survive. '(530)' style parentheticals survive as-is.
func spokenWebText(text string) string {
	// ReplaceAllString never rescans its own replacements, so a nested
	// link [[x](u1)](u2) only sheds one layer per pass. Repeat until
	// stable, capped so pathological nesting can't loop forever;
	// leftovers past the cap are dropped field-wise below.
	for range 8 {
		next := mdLinkRe.ReplaceAllString(text, "$1")
		if next == text {
			break
		}
		text = next
	}
	text = mdMarkRe.ReplaceAllString(text, "")
	// Drop leftover bare URLs and any field still containing ']('
	// (link residue past the rescan cap, or a malformed link) field-wise
	// (stripSpokenURLs' pattern, single line after collapsing below).
	var keep []string
	for _, w := range strings.Fields(text) {
		if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") || strings.Contains(w, "](") {
			continue
		}
		keep = append(keep, w)
	}
	text = strings.Join(keep, " ")
	if text == "" {
		return ""
	}
	// First two sentences: count '.', '!', '?' terminators (followed
	// by space/EOS), slice only after the second one. Assigning cut on
	// the first terminator would drop an unterminated second sentence
	// ("One here. Two here" -> "One here."). Fewer than two terminators
	// keeps the whole text.
	sents, cut := 0, len(text)
	for i := 0; i < len(text) && sents < 2; i++ {
		if (text[i] == '.' || text[i] == '!' || text[i] == '?') && (i+1 == len(text) || text[i+1] == ' ') {
			sents++
			if sents == 2 {
				cut = i + 1
				break
			}
		}
	}
	text = text[:cut]
	// Word cap: cut at the last space before 40 words, end with '.'.
	words := strings.Fields(text)
	if len(words) > 40 {
		text = strings.Join(words[:40], " ")
		text = strings.TrimRight(text, ",;:")
		if !strings.HasSuffix(text, ".") {
			text += "."
		}
	}
	text = strings.TrimSpace(text)
	if text != "" && !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "!") && !strings.HasSuffix(text, "?") {
		text += "."
	}
	return text
}

func (rt *Runtime) readMail(ctx context.Context, q string) (outcome, error) {
	if rt.MailRead != nil {
		return rt.mailResult(ctx, q, rt.MailRead)
	}
	return rt.searchMail(ctx, q)
}

func (rt *Runtime) searchMail(ctx context.Context, q string) (outcome, error) {
	return rt.mailResult(ctx, q, rt.MailSearch)
}

func (rt *Runtime) mailResult(ctx context.Context, q string, fn func(context.Context, string) ([]string, error)) (outcome, error) {
	if fn == nil {
		return outcome{}, errors.New("email is not set up")
	}
	// An empty or whitespace query is the model calling without a topic,
	// not a mailbox failure. Ask for a topic instead of speaking the
	// unreachable line for what is a validation failure.
	if strings.TrimSpace(q) == "" {
		return outcome{text: "What topic should I search for in your email?", exact: "What topic should I search for in your email?", log: "empty query", ok: true}, nil
	}
	lines, err := fn(ctx, q)
	if err != nil {
		// Partial read: the bodies were fetched, only the mark-read or
		// the tail failed. Speak what we got and log the error.
		if len(lines) > 0 {
			return outcome{text: strings.Join(lines, "\n"), log: "partial: " + err.Error(), ok: true}, nil
		}
		// Defensive: the transport rejects an empty query before any
		// network call, so the guard above fires first. Mapped to the same
		// ask outcome if a future call site passes an untrimmed query.
		if errors.Is(err, mail.ErrEmptyQuery) {
			return outcome{text: "What topic should I search for in your email?", exact: "What topic should I search for in your email?", log: "empty query", ok: true}, nil
		}
		return outcome{text: "I could not reach the mailbox.", exact: "I could not reach the mailbox.", log: err.Error(), ok: false}, nil
	}
	if len(lines) == 0 {
		return outcome{text: "No matching email.", exact: "No matching email.", log: "none", ok: true}, nil
	}
	return outcome{text: strings.Join(lines, "\n"), log: "read", ok: true}, nil
}

func (rt *Runtime) sendMail(to, subject, body string) (outcome, error) {
	if rt.MailSend == nil {
		return outcome{}, errors.New("email is not set up")
	}
	if !strings.Contains(to, "@") {
		return outcome{}, errors.New("that is not an email address; look up the contact first")
	}
	read := "Email " + to + ", subject " + subject + ". " + body + ". Send it?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if err := rt.MailSend(ctx, to, subject, body); err != nil {
			// The outcome may be unknown: the server may have committed
			// the send before the answer was lost. Never say "was not
			// sent" then — say what the person must check.
			if errors.Is(err, mail.ErrOutcomeUnknown) {
				return "I may have sent that — please check your Sent folder before asking again.", err
			}
			// The daily cap is not a failure to explain: say what
			// happened and when it lifts.
			if errors.Is(err, mail.ErrCapReached) {
				return "I cannot send more email today — the daily limit is reached.", err
			}
			return "The email was not sent.", err
		}
		return "Sent.", nil
	}, nil), nil
}

func (rt *Runtime) searchContacts(ctx context.Context, name string) (outcome, error) {
	if rt.Contacts == nil {
		return outcome{}, errors.New("contacts are not set up")
	}
	// An empty or whitespace name is the model calling without anything
	// to look up, not an address-book failure. Ask for a name instead of
	// speaking the unreachable line for what is a validation failure.
	if strings.TrimSpace(name) == "" {
		return outcome{text: "Who do you want me to look up?", exact: "Who do you want me to look up?", log: "empty name", ok: true}, nil
	}
	people, err := rt.Contacts(ctx, name)
	if err != nil {
		// Defensive, not reachable in practice: the TrimSpace guard above
		// fires first, and SearchContacts rejects empty queries before any
		// network call. Kept so a future call site that passes an
		// already-trimmed name can never speak the unreachable line for a
		// validation failure. Real connection or auth failures keep the
		// unreachable text.
		if errors.Is(err, dav.ErrEmptyQuery) {
			return outcome{text: "Who do you want me to look up?", exact: "Who do you want me to look up?", log: "empty name", ok: true}, nil
		}
		return outcome{text: "I cannot reach the address book.", exact: "I cannot reach the address book.", log: err.Error(), ok: false}, nil
	}
	if len(people) == 0 {
		return outcome{text: "I don't have a contact by that name.", exact: "I don't have a contact by that name.", log: "none", ok: true}, nil
	}
	if len(people) > 1 {
		var b strings.Builder
		b.WriteString("Which one? ")
		for i, p := range people {
			if i > 0 {
				b.WriteString(" or ")
			}
			b.WriteString(p.Name)
			if p.Email != "" {
				b.WriteString(" (" + p.Email + ")")
			}
		}
		return outcome{text: b.String(), exact: b.String(), log: "ask", ok: true}, nil
	}
	p := people[0]
	// Deterministic exact line: without exact, speakCalls hands text to
	// the model for paraphrase, which drops the email. Build labeled
	// parts so the spoken answer keeps every field that is set.
	var parts []string
	if p.Name != "" {
		parts = append(parts, p.Name)
	}
	if p.Email != "" {
		parts = append(parts, "email "+p.Email)
	}
	if p.Phone != "" {
		parts = append(parts, "phone "+p.Phone)
	}
	line := strings.Join(parts, ", ")
	// A person with no name and no fields yields line == "": speakCalls
	// then speaks nothing that turn. Accepted — SearchContacts filters
	// on name/email substring, so a fieldless hit only arrives via cache
	// fallback, and spoken silence beats a leading ", email ...".
	return outcome{text: line, exact: line, log: "one", ok: true}, nil
}

// normalizePhone trims raw, strips formatting characters (space, dash,
// parentheses, dot), keeps at most one leading '+', and requires the rest to
// be 7-15 ASCII digits. Callers skip it when raw is empty; it errors on empty.
func normalizePhone(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("that is not a phone number")
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '-', '(', ')', '.':
			// formatting: drop
		default:
			b.WriteRune(r)
		}
	}
	s = b.String()
	plus := strings.HasPrefix(s, "+")
	if plus {
		s = s[1:]
	}
	if strings.Contains(s, "+") || len(s) < 7 || len(s) > 15 {
		return "", errors.New("that is not a phone number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", errors.New("that is not a phone number")
		}
	}
	if plus {
		return "+" + s, nil
	}
	return s, nil
}

func (rt *Runtime) addContact(name, email, number string) (outcome, error) {
	if rt.PutContact == nil {
		return outcome{}, errors.New("contacts are not set up")
	}
	if strings.TrimSpace(name) == "" {
		return outcome{}, errors.New("a contact needs a name")
	}
	if number != "" {
		norm, err := normalizePhone(number)
		if err != nil {
			return outcome{text: "I could not save the contact.", exact: "I could not save the contact.", log: err.Error(), ok: false}, nil
		}
		number = norm
	}
	read := "Add " + name
	if email != "" {
		read += ", email " + email
	}
	if number != "" {
		read += ", number " + number
	}
	read += "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		err := rt.PutContact(ctx, dav.Person{UID: slug(name), Name: name, Email: email, Phone: number})
		if err != nil {
			return "I could not save the contact.", err
		}
		return "Saved " + name + ".", nil
	}, nil), nil
}

func (rt *Runtime) updateContact(ctx context.Context, name, email, number string) (outcome, error) {
	if rt.Contacts == nil || rt.PutContact == nil {
		return outcome{}, errors.New("contacts are not set up")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return outcome{}, errors.New("a contact needs a name")
	}
	if number != "" {
		norm, err := normalizePhone(number)
		if err != nil {
			return outcome{text: "I could not save the contact.", exact: "I could not save the contact.", log: err.Error(), ok: false}, nil
		}
		number = norm
	}
	read := "Update " + name
	if email != "" {
		read += ", email " + email
	}
	if number != "" {
		read += ", number " + number
	}
	read += "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		// Lookup may serve a stale cache fallback; merge preserves-or-refuses, refusal direction is safe.
		people, err := rt.Contacts(ctx, name)
		if err != nil {
			return "I could not save the contact.", fmt.Errorf("update contact: %w", err)
		}
		existing, ok := pickUpdateTarget(people, name)
		if !ok {
			return "I could not save the contact.", fmt.Errorf("update contact: %d matches for %q", len(people), name)
		}
		merged := dav.Person{
			UID:   existing.UID,
			Name:  existing.Name,
			Email: existing.Email,
			Phone: existing.Phone,
		}
		if merged.UID == "" {
			merged.UID = slug(name)
		}
		if merged.Name == "" {
			merged.Name = name
		}
		if email != "" {
			merged.Email = email
		}
		if number != "" {
			merged.Phone = number
		}
		if err := rt.PutContact(ctx, merged); err != nil {
			return "I could not save the contact.", err
		}
		return "Saved " + merged.Name + ".", nil
	}, nil), nil
}

// pickUpdateTarget prefers a unique exact-name match (case-insensitive,
// trimmed) among lookup hits. It refuses when there is no exact match or
// more than one, so an ambiguous update never guesses.
func pickUpdateTarget(people []dav.Person, name string) (dav.Person, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	var exact []dav.Person
	for _, p := range people {
		if strings.ToLower(strings.TrimSpace(p.Name)) == want {
			exact = append(exact, p)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], true
	case len(people) == 1 && len(exact) == 0:
		// Single hit from a contains-lookup (e.g. cache fallback): the
		// model's name is what the person said, so accept it.
		return people[0], true
	default:
		return dav.Person{}, false
	}
}

func (rt *Runtime) listEvents(ctx context.Context, cfg opendotcfg.File, start, end string) (outcome, error) {
	if rt.Events == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	loc, err := cfg.Zone()
	if err != nil {
		loc = time.Local
	}
	s, e, err := rangeOrToday(rt.now(), loc, start, end)
	if err != nil {
		return outcome{}, err
	}
	events, err := rt.Events(ctx, s, e)
	if err != nil {
		return outcome{text: "I cannot reach the calendar.", exact: "I cannot reach the calendar.", log: err.Error(), ok: false}, nil
	}
	if len(events) == 0 {
		return outcome{text: "Nothing on then.", exact: "Nothing on then.", log: "none", ok: true}, nil
	}
	var b strings.Builder
	for _, ev := range events {
		// Weekday, month, day, and time: without the day of month the
		// model cannot see when a list does not match the day asked for.
		fmt.Fprintf(&b, "%s %s", ev.Start.In(loc).Format("Mon Jan 2, 3:04 PM"), ev.Title)
		if ev.Location != "" {
			b.WriteString(" at " + ev.Location)
		}
		b.WriteByte('\n')
	}
	return outcome{text: b.String(), log: "list " + s.In(loc).Format(time.RFC3339) + ".." + e.In(loc).Format(time.RFC3339), ok: true}, nil
}

func (rt *Runtime) createEvent(title, start, end, alarm string) (outcome, error) {
	if rt.PutEvent == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(start) == "" {
		return outcome{}, errors.New("an event needs a title and a start")
	}
	st, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return outcome{}, errors.New("start must be an RFC3339 time")
	}
	var en time.Time
	if end != "" {
		en, err = time.Parse(time.RFC3339, end)
		if err != nil {
			return outcome{}, errors.New("end must be an RFC3339 time")
		}
	}
	mins := 0
	if alarm != "" {
		fmt.Sscanf(alarm, "%d", &mins)
		if mins < 0 {
			return outcome{}, errors.New("alarm minutes cannot be negative")
		}
	}
	read := title + " at " + st.Format("Monday 3:04 PM")
	if mins > 0 {
		read += fmt.Sprintf(", remind %d minutes before", mins)
	}
	read += "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		uid := slug(title + st.Format(time.RFC3339))
		ev := dav.Event{UID: uid, Title: title, Start: st, End: en, Origin: "dot", Alarm: time.Duration(mins) * time.Minute}
		if err := rt.PutEvent(ctx, ev); err != nil {
			return "I could not save the event.", err
		}
		rt.invalidatePrefetch()
		if mins > 0 {
			rt.noteAlert(uid, title, st.Add(-ev.Alarm))
		}
		return "Saved " + title + ".", nil
	}, nil), nil
}

func (rt *Runtime) deleteEvent(uid, title string) (outcome, error) {
	if rt.DelEvent == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	if uid == "" {
		return outcome{}, errors.New("which event should be deleted")
	}
	label := title
	if label == "" {
		label = uid
	}
	return rt.stage("Delete "+label+"?", func(ctx context.Context) (string, error) {
		if err := rt.DelEvent(ctx, uid); err != nil {
			return "I could not delete that.", err
		}
		rt.invalidatePrefetch()
		return "Deleted " + label + ".", nil
	}, nil), nil
}

func (rt *Runtime) setReminder(cfg opendotcfg.File, text, when string) (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return outcome{}, errors.New("when must be an RFC3339 time")
	}
	every := time.Duration(cfg.V2.ReminderInterval) * time.Second
	if every <= 0 {
		every = time.Minute
	}
	item, err := rt.Remind.Add(text, at, cfg.V2.ReminderRepeats, every)
	if err != nil {
		return outcome{}, err
	}
	rt.invalidatePrefetch()
	return outcome{text: "Reminder set: " + item.Text, exact: "I'll remind you: " + withFullStop(item.Text), log: "set", ok: true}, nil
}

// remindList reads the reminder book. Tests replace it to panic (the
// prefetch panic-recover guard). Same seam idiom as sayLine in start.go.
var remindList = func(b *remind.Book) ([]remind.Item, error) { return b.List() }

func (rt *Runtime) listReminders() (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	items, err := remindList(rt.Remind)
	if err != nil {
		return outcome{}, err
	}
	if len(items) == 0 {
		return outcome{text: "No reminders.", exact: "No reminders.", log: "none", ok: true}, nil
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "%s at %s\n", it.Text, it.At.Format(time.RFC3339))
	}
	return outcome{text: b.String(), log: "list", ok: true}, nil
}

func (rt *Runtime) getTime(cfg opendotcfg.File) (outcome, error) {
	loc, err := cfg.Zone()
	if err != nil {
		return outcome{log: "failed", ok: false}, errors.New("I don't know the time right now.")
	}
	now := rt.now().In(loc)
	return outcome{text: "It's " + spokenClock(now) + ".", log: "time", ok: true}, nil
}

func (rt *Runtime) getDate(cfg opendotcfg.File) (outcome, error) {
	loc, err := cfg.Zone()
	if err != nil {
		return outcome{log: "failed", ok: false}, errors.New("I don't know the date right now.")
	}
	now := rt.now().In(loc)
	return outcome{text: fmt.Sprintf("Today is %s, %s %d, %d.", now.Weekday(), now.Month(), now.Day(), now.Year()), log: "date", ok: true}, nil
}

// spokenClock renders t as "2:05 PM" (minutes omitted at :00, e.g. "2 PM").
// Seconds are never spoken.
func spokenClock(t time.Time) string {
	suffix := "AM"
	if t.Hour() >= 12 {
		suffix = "PM"
	}
	h := t.Hour() % 12
	if h == 0 {
		h = 12
	}
	if t.Minute() == 0 {
		return fmt.Sprintf("%d %s", h, suffix)
	}
	return fmt.Sprintf("%d:%02d %s", h, t.Minute(), suffix)
}

func (rt *Runtime) cancelReminder(text string) (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	it, err := rt.Remind.Cancel(text)
	if err != nil {
		return outcome{text: err.Error(), log: "failed", ok: false}, err
	}
	rt.invalidatePrefetch()
	return outcome{text: "Cancelled " + it.Text, exact: "Cancelled " + withFullStop(it.Text), log: "cancel", ok: true}, nil
}

func (rt *Runtime) sendSMS(to, body string) (outcome, error) {
	cfg := rt.cfg()
	client := rt.Phone
	if client == nil && cfg.SMSReady() {
		client = &phone.Client{Account: cfg.V2.SMSAccount, Token: cfg.V2.SMSToken, From: cfg.V2.SMSFrom}
	}
	if client == nil || !cfg.SMSReady() {
		return outcome{}, errors.New("texting is not set up")
	}
	read := "Text " + to + ": " + body + ". Send it?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if _, err := client.SendSMS(ctx, to, body); err != nil {
			return "The text was not sent.", err
		}
		return "Text sent.", nil
	}, nil), nil
}

func (rt *Runtime) makeCall(cfg opendotcfg.File, to string) (outcome, error) {
	client := rt.Phone
	if client == nil && cfg.VoIPReady() {
		client = &phone.Client{Account: cfg.V2.VoIPAccount, Token: cfg.V2.VoIPToken, From: cfg.V2.VoIPFrom}
	}
	if client == nil || !cfg.VoIPReady() {
		return outcome{}, errors.New("calling is not set up")
	}
	if err := phone.PublicWebhook(cfg.V2.WebhookBase); err != nil {
		return outcome{text: err.Error(), exact: err.Error(), log: "refused", ok: false}, nil
	}
	read := "Call " + to + "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if _, err := client.PlaceCall(ctx, to, cfg.V2.WebhookBase); err != nil {
			return "The call was not placed.", err
		}
		return "Calling.", nil
	}, nil), nil
}

func (rt *Runtime) noteAlert(uid, title string, at time.Time) {
	if rt.AlertsPath == "" {
		return
	}
	rt.alertMu.Lock()
	defer rt.alertMu.Unlock()
	all := rt.readAlerts()
	all = append(all, alert{UID: uid, Title: title, At: at})
	rt.writeAlerts(all)
}

// DueAlerts returns reminders the Dot itself created whose time has come.
// Events created elsewhere are not spoken.
func (rt *Runtime) DueAlerts(now time.Time) []string {
	rt.alertMu.Lock()
	defer rt.alertMu.Unlock()
	all := rt.readAlerts()
	var said []string
	changed := false
	for i := range all {
		if all[i].Spoken || all[i].At.After(now) {
			continue
		}
		all[i].Spoken = true
		changed = true
		said = append(said, all[i].Title)
	}
	if changed {
		rt.writeAlerts(all)
	}
	return said
}

type alert struct {
	UID    string    `json:"uid"`
	Title  string    `json:"title"`
	At     time.Time `json:"at"`
	Spoken bool      `json:"spoken"`
}

func (rt *Runtime) readAlerts() []alert {
	if rt.AlertsPath == "" {
		return nil
	}
	b, err := os.ReadFile(rt.AlertsPath)
	if err != nil {
		return nil
	}
	var all []alert
	_ = json.Unmarshal(b, &all)
	return all
}

func (rt *Runtime) writeAlerts(all []alert) {
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(rt.AlertsPath, append(raw, '\n'), 0o600)
}

func (rt *Runtime) logTool(name, summary string, ok bool, ms ...int64) {
	if rt.LogPath == "" {
		return
	}
	summary = redact.Apply(summary, rt.cfg().Secrets())
	var elapsed int64
	if len(ms) > 0 {
		elapsed = ms[0]
	}
	line := fmt.Sprintf("{\"at\":%q,\"tool\":%q,\"ok\":%t,\"summary\":%q,\"ms\":%d}\n", rt.now().Format(time.RFC3339), name, ok, summary, elapsed)
	f, err := os.OpenFile(rt.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

// MarkInterrupted records that the user did not hear the rest of a reply.
func (rt *Runtime) MarkInterrupted() {
	rt.mu.Lock()
	rt.interrupted = true
	rt.mu.Unlock()
}

func arg(raw, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%g", v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func yesNo(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "1", "y":
		return true, nil
	case "no", "false", "0", "n":
		return false, nil
	default:
		return false, errors.New("yes or no")
	}
}

func currentValue(f opendotcfg.File, key string) string {
	switch key {
	case "volume":
		return fmt.Sprintf("%d", f.Volume)
	case "auto_update":
		return fmt.Sprintf("%t", f.V2.AutoUpdate)
	case "model":
		return f.Model
	case "text_model":
		return f.V2.TextModel
	case "voice":
		return f.Voice
	case "assistant_name":
		return f.AssistantName
	default:
		return ""
	}
}

// rangeOrToday resolves the list_events window. Rule for date-shaped
// bounds: an RFC3339 bound is read as a DATE, not an instant, only when
// BOTH hold — its instant is exactly midnight UTC, and it is written at
// offset zero (Z, +00:00, -00:00). The offset gate matters both ways:
// time.Parse maps "...Z" to time.UTC but "...+00:00" to an equivalent
// FixedZone, so the location must never be compared; and an ordinary
// device-offset time that merely coincides with midnight UTC (16:00-08:00)
// is an ordinary time and passes through untouched. A date-shaped bound
// becomes local midnight of the same calendar date (its UTC date fields);
// where that local midnight does not exist (America/Santiago starts DST
// at 24:00, so time.Date normalises backward), nextLocalMidnight walks
// forward to the first local midnight that does. Every derived end is the
// TRUE next local midnight, not a 24h add, so DST days still name one
// window and the prefetch key matches exec. A date-shaped end on the SAME
// calendar date as a date-shaped start is widened to the next local
// midnight; any other reversed range — explicit times or a reversed date
// pair — passes through so dav reports "the range is empty" honestly.
// The empty-start "today" path uses the same next-local-midnight rule.
func rangeOrToday(now time.Time, loc *time.Location, start, end string) (time.Time, time.Time, error) {
	if start == "" {
		d := now.In(loc)
		day := firstInstantOfDate(d.Year(), d.Month(), d.Day(), loc)
		return day, nextLocalMidnight(day), nil
	}
	s, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("start must be an RFC3339 time")
	}
	startDate := false
	if u := s.UTC(); u.Hour() == 0 && u.Minute() == 0 && u.Second() == 0 && u.Nanosecond() == 0 {
		if _, off := s.Zone(); off == 0 {
			s = firstInstantOfDate(u.Year(), u.Month(), u.Day(), loc)
			startDate = true
		}
	}
	if end == "" {
		if startDate {
			return s, nextLocalMidnight(s), nil
		}
		return s, s.Add(24 * time.Hour), nil
	}
	e, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("end must be an RFC3339 time")
	}
	endDate := false
	if u := e.UTC(); u.Hour() == 0 && u.Minute() == 0 && u.Second() == 0 && u.Nanosecond() == 0 {
		if _, off := e.Zone(); off == 0 {
			e = firstInstantOfDate(u.Year(), u.Month(), u.Day(), loc)
			endDate = true
		}
	}
	// Widen only when both bounds are date-shaped and name the same
	// calendar day — the plausible model slip. Reversed explicit times
	// and reversed date pairs pass through so dav errors honestly.
	if startDate && endDate && !e.After(s) &&
		s.Year() == e.Year() && s.Month() == e.Month() && s.Day() == e.Day() {
		e = nextLocalMidnight(s)
	}
	return s, e, nil
}

// firstInstantOfDate returns the earliest instant whose local calendar
// date is the intended date (y,m,d) in loc. time.Date resolves a missing
// local midnight by normalising, and Go labels the result with the
// pre-transition offset: Havana springs forward AT 00:00, so Mar 8's
// midnight comes back labelled Mar 7 23:00-05:00 (instant 04:00Z) while
// the first instant actually labelled Mar 8 is the transition instant
// Mar 8 01:00-04:00; Santiago springs at 24:00, so Sep 6's midnight comes
// back labelled Sep 5 23:00-04:00 and the first instant labelled Sep 6 is
// the transition instant Sep 6 01:00-03:00; Apia skipped 2011-12-30
// entirely, so no instant is labelled Dec 30 and the first labelled on
// or after it is Dec 31 00:00+14:00. When the normalised candidate is
// already labelled with the intended date it is the day start; otherwise
// scan forward to the offset transition, which is that first instant.
// Ambiguous midnight (00:00 twice, fall-back at midnight) resolves to the
// LATER occurrence — Go's own convention for ambiguous local times,
// matching the base behaviour; intentional, do not "fix".
func firstInstantOfDate(y int, m time.Month, d int, loc *time.Location) time.Time {
	cand := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if cy, cm, cd := cand.In(loc).Date(); cy == y && cm == m && cd == d {
		return cand
	}
	_, off0 := cand.Zone()
	for step := 15 * time.Minute; step <= 72*time.Hour; step += 15 * time.Minute {
		p := cand.Add(step)
		if _, off := p.Zone(); off != off0 {
			for q := p.Add(-15 * time.Minute); q.Before(p); q = q.Add(time.Second) {
				if _, off := q.Zone(); off != off0 {
					return q
				}
			}
			return p
		}
	}
	return cand
}

// nextLocalMidnight returns the first instant starting the local
// calendar day after t's local date. The intended next date is derived
// from t's labelled local date, then resolved through
// firstInstantOfDate, so every path (today, explicit date-shaped, clamp)
// names the same window for the same calendar day.
func nextLocalMidnight(t time.Time) time.Time {
	loc := t.Location()
	y, m, d := t.In(loc).Date()
	next := time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC) // calendar arithmetic only
	ny, nm, nd := next.Date()
	return firstInstantOfDate(ny, nm, nd, loc)
}

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "item"
	}
	out := b.String()
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// Backup copies the settings file before a voice write when a path is set.
func Backup(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".bak", b, 0o600)
}
