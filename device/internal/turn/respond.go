package turn

import (
	"context"
	"errors"
	"time"

	v2session "github.com/wilbowes/EchoMuse/internal/v2/session"
)

// respond plays either the voice model's audio or the tool loop's text.
// A nil Decider is the original one-request path.
func (s *session) respond(cfg Config, wav []byte) bool {
	// Drop a heard line and an answer that never reached playback, so the
	// next reply cannot store the previous turn.
	s.noteHeard("")
	s.noteAnswer("")
	if s.hooks.Announce != nil {
		if ann := s.hooks.Announce(); ann != "" {
			_ = s.playText(cfg, ann)
		}
	}
	if s.hooks.Decide == nil {
		// playText's guard, reused: Play's ctx reaches wait's ctx.Done(),
		// and a nil ctx would panic there.
		parent := s.ctx
		if parent == nil {
			parent = context.Background()
		}
		src, err := exchange(parent, cfg, contextFor(cfg, s.asm), wav)
		if err != nil {
			// The request runs on the loop ctx itself (there is no
			// turnCtx on this path), so that ctx is the cancel signal:
			// a cancelled ctx or a button close is not a failure.
			if parent.Err() == nil && !s.endReq.Load() && !errors.Is(err, errBadToken) {
				logf("turn: %v", err)
				s.errorLED()
			}
			return false
		}
		if _, err := Play(parent, s.spk, s.sink, s.ring, &s.playing, wav, src); err != nil {
			if parent.Err() == nil && !s.endReq.Load() {
				logf("turn: playback: %v", err)
				s.errorLED()
			}
		}
		return false
	}
	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}
	turnCtx, cancelTurn := context.WithCancel(parent)
	s.playCancel.Store(&cancelTurn)
	defer func() {
		cancelTurn()
		s.playCancel.Store(nil)
	}()
	decisionCtx, cancelDecision := context.WithCancel(turnCtx)
	defer cancelDecision()
	decideCtx, cancelDecide := context.WithCancel(turnCtx)
	defer cancelDecide()
	if s.hooks.TurnBegin != nil {
		s.hooks.TurnBegin() // clears the prefetch cache for this turn
	}
	gate := newAckGate()
	go s.runAck(decisionCtx, turnCtx, cfg, wav, gate, cancelDecide)

	d, err := s.hooks.Decide.Decide(decideCtx, wav)
	gate.answerReturned() // from here no claim is possible
	if s.endReq.Load() {
		return true
	}
	if gate.claimed() { // the decision model answered the turn
		// Decide normalises a cancel to context.Canceled (3.2), so this
		// test is exact: a cancel is not logged, a real failure is.
		if err != nil && !errors.Is(err, context.Canceled) {
			logf("turn: tools: %v", err) // real failures stay visible
		}
		if gate.claimKind() == claimClip {
			gate.skipAndWait(turnCtx)
		}
		s.markSpeaking()
		return gate.claimEnd()
	}
	if err != nil {
		// A cancelled turnCtx is a barge or a button close, not a
		// failure: no log line, no red LED (§2.6.3). The sentinel from
		// llm.ErrHearTimeout arrives here only as a plain error — turn
		// cannot import v2/llm — but its caller-side ctx is still live,
		// so a timeout is correctly treated as a real failure.
		if turnCtx.Err() == nil && !s.endReq.Load() {
			logf("turn: tools: %v", err)
			s.errorLED()
		}
		s.markSpeaking()
		return false
	}
	if d.Heard != "" {
		s.noteHeard(d.Heard)
	}
	s.markSpeaking()
	if s.endReq.Load() {
		return true
	}
	spoke := false
	if d.Say == "" {
		gate.skipAndWait(turnCtx)
		cancelDecision()
	} else {
		src, err := exchangeSay(turnCtx, cfg, d.Say)
		if err != nil {
			// Snapshot BEFORE cancelTurn: the cancel below would make
			// turnCtx.Err() non-nil and the guard would swallow real
			// failures as well as barges.
			cancelled := turnCtx.Err() != nil
			cancelTurn()
			s.noteAnswer("")
			if !cancelled && !s.endReq.Load() {
				logf("turn: say: %v", err)
				s.errorLED()
			}
			s.markSpeaking()
			return false
		}
		gate.skipAndWait(turnCtx)
		cancelDecision()
		if s.endReq.Load() || turnCtx.Err() != nil {
			src.Close()
			return true
		}
		s.noteAnswer(d.Say)
		if _, err := Play(turnCtx, s.spk, s.sink, s.ring, &s.playing, nil, src); err != nil && turnCtx.Err() == nil && !s.endReq.Load() {
			cancelTurn()
			s.noteAnswer("")
			logf("turn: say: %v", err)
			s.errorLED()
		} else if err == nil {
			spoke = true
		}
	}
	if d.After != nil && spoke && !s.endReq.Load() {
		d.After()
	}
	return d.End
}

func (s *session) noteHeard(text string) {
	if s.sink == nil {
		return
	}
	s.sink.NoteHeard(text)
}

func (s *session) noteAnswer(text string) {
	if s.sink == nil {
		return
	}
	s.sink.NoteAnswer(text)
}

func (s *session) markSpeaking() {
	// turnMu is a leaf lock: held only for this state check, never across
	// a network call or a Play.
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.hooks.Follow.Enabled && s.sm.State == v2session.Processing {
		_ = s.sm.AnswerReady()
	}
}

func (s *session) playText(cfg Config, text string) error {
	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	s.playCancel.Store(&cancel)
	defer func() {
		cancel()
		s.playCancel.Store(nil)
	}()
	src, err := exchangeSay(ctx, cfg, text)
	if err != nil {
		return err
	}
	_, err = Play(ctx, s.spk, s.sink, s.ring, &s.playing, nil, src)
	return err
}

func (s *session) sayFixed(text string) {
	cfg := applyDefaults(s.cfg())
	if cfg.Token == "" {
		return
	}
	if err := s.playText(cfg, text); err != nil {
		logf("turn: say: %v", err)
	}
	s.holdEar()
}

func (s *session) feedFollow(mono []byte, angle float64) {
	if s.playing.Load() {
		// A sayFixed line is playing (e.g. a reminder's Say during an
		// open follow-up window): its bleed must not open a capture —
		// the same self-barge defect as onBatch's turnBusy branch,
		// reached here because the FollowUp route precedes it.
		return
	}
	if len(mono) == 0 {
		return
	}
	s.turnMu.Lock()
	s.followBuf = append(s.followBuf, mono...)
	if len(s.followBuf) > 64000 {
		s.followBuf = append([]byte(nil), s.followBuf[len(s.followBuf)-64000:]...)
	}
	pushed := s.gate.Push(batchRMS(mono), angle, audioDuration(mono))
	if !pushed {
		s.turnMu.Unlock()
		return
	}
	buf := append([]byte(nil), s.followBuf...)
	s.followBuf = nil
	s.gate.Reset()
	// Heard() inside the lock: it is leaf-safe (takes no other locks), and
	// outside admits a race with barge/closeButton's locked sm writes
	// (Debugger BUG #3a).
	heardErr := s.sm.Heard()
	s.turnMu.Unlock()
	if heardErr != nil {
		return
	}
	s.mach = machine{lin: 1, start: time.Now(), utt: buf, opened: true}
	s.capturing.Store(true)
	paint(s.ring, 0, 80, 180)
}

func (s *session) barge(mono []byte) {
	if p := s.playCancel.Load(); p != nil {
		(*p)()
	}
	if s.hooks.OnBarge != nil {
		s.hooks.OnBarge()
	}
	// The old turn must not run holdEar/afterSpeak on the capture this
	// barge opens, and a stale async error paint must not black out the
	// ring this barge paints.
	s.turnGen.Add(1)
	// A barge guarantees only a CAPTURE, not a successor turn: if the
	// capture times out without speech, no speak() will re-arm turnBusy.
	// The superseded turn's guarded clear was suppressed by the bump
	// above, so clear here — at the bump site — or turnBusy leaks true
	// forever and the Dot goes deaf to wake/button (Debugger r2 BUG #1).
	// speak() re-arms Store(true) when a real turn starts.
	s.turnBusy.Store(false)
	// Kill up to ~5.5s already queued on-device. Order matters: playCancel
	// first, so Play is returning while Flush drains; Play's unconditional
	// cancelled-path EndStream then disarms the discard Flush armed here.
	s.spk.Flush()
	s.turnMu.Lock()
	if s.sm.State == v2session.Processing {
		// A barge during Decide: no Machine method performs
		// Processing -> Listening, and adding one is out of scope, so
		// the state moves by a direct write. Safe because turnMu is
		// held and the old turn's markSpeaking — the only other
		// writer — takes the same lock and is a no-op once the state
		// left Processing: its guard sees Listening and does nothing,
		// and its afterSpeak's PlaybackDone in Listening returns not
		// closed (and turnGen already made it stale anyway). The new
		// turn's speak() then transitions normally from Listening.
		s.sm.State = v2session.Listening
		s.sm.Deadline = time.Time{}
	} else {
		// Legal in Speaking and FollowUp.
		_ = s.sm.BargeIn()
	}
	s.gate.Reset()
	s.followBuf = nil
	s.turnMu.Unlock()
	s.playing.Store(false)
	s.mach = machine{start: time.Now(), utt: append([]byte(nil), mono...), opened: true}
	s.capturing.Store(true)
	paint(s.ring, 0, 80, 180)
}

func (s *session) refreshFollow() {
	if s.hooks.Follow.Live == nil {
		return
	}
	timeout, maxAge, maxTurns := s.hooks.Follow.Live()
	if timeout > 0 {
		s.sm.Timeout = timeout
	}
	if maxAge > 0 {
		s.sm.MaxAge = maxAge
	}
	if maxTurns > 0 {
		s.sm.MaxTurns = maxTurns
	}
}

func (s *session) afterSpeak(end bool) {
	if s.endReq.Load() {
		s.closeButton()
		return
	}
	// turnMu is a leaf lock and afterSpeak may reach sayFixed, a TTS round
	// trip: the lock must be released before any speech (§2.6.4).
	s.turnMu.Lock()
	s.refreshFollow()
	if s.sm.State == v2session.Listening {
		s.turnMu.Unlock()
		return
	}
	line, closed, reason := s.sm.PlaybackDone(end)
	s.turnMu.Unlock()
	if !closed {
		paint(s.ring, 0, 80, 180)
		return
	}
	if line != "" {
		s.sayFixed(line) // no lock held
	}
	s.finishClose(string(reason))
}

func (s *session) closeButton() {
	// Reached from both the loop and the turn goroutine: the state write
	// takes turnMu, and turnGen stops the turn goroutine's own teardown
	// from racing this close.
	s.turnGen.Add(1)
	// Same ownership argument as barge (Debugger r2 BUG #1): the bump
	// suppresses the running turn's guarded clear, so clear here or
	// turnBusy leaks if no speak() follows the close.
	s.turnBusy.Store(false)
	if p := s.playCancel.Load(); p != nil {
		(*p)()
	}
	s.endReq.Store(false)
	s.turnMu.Lock()
	_, _ = s.sm.Button()
	s.capturing.Store(false)
	s.playing.Store(false)
	s.followBuf = nil
	s.turnMu.Unlock()
	s.finishClose("button")
}

func (s *session) finishClose(reason string) {
	s.turnMu.Lock()
	s.followBuf = nil
	s.turnMu.Unlock()
	s.inSession.Store(false) // atomic
	s.idle()
	// OnClose takes rt.mu (via hooks); turnMu is NOT held here (§2.6.1
	// lock ordering).
	if s.hooks.OnClose != nil {
		s.hooks.OnClose(reason)
	}
}
