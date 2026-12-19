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
		src, err := exchange(s.ctx, cfg, contextFor(cfg, s.asm), wav)
		if err != nil {
			if !errors.Is(err, errBadToken) {
				logf("turn: %v", err)
			}
			s.errorLED()
			return false
		}
		if _, err := Play(s.spk, s.sink, s.ring, &s.playing, wav, src); err != nil {
			logf("turn: playback: %v", err)
			s.errorLED()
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
		logf("turn: tools: %v", err)
		s.errorLED()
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
		cancelDecision()
		gate.skipAndWait(turnCtx)
	} else {
		src, err := exchangeSay(turnCtx, cfg, d.Say)
		if err != nil {
			cancelTurn()
			s.noteAnswer("")
			if !s.endReq.Load() {
				logf("turn: say: %v", err)
				s.errorLED()
			}
			s.markSpeaking()
			return false
		}
		cancelDecision()
		gate.skipAndWait(turnCtx)
		if s.endReq.Load() || turnCtx.Err() != nil {
			src.Close()
			return true
		}
		s.noteAnswer(d.Say)
		if _, err := Play(s.spk, s.sink, s.ring, &s.playing, nil, src); err != nil && !s.endReq.Load() {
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
	_, err = Play(s.spk, s.sink, s.ring, &s.playing, nil, src)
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
	if len(mono) == 0 {
		return
	}
	s.followBuf = append(s.followBuf, mono...)
	if len(s.followBuf) > 64000 {
		s.followBuf = append([]byte(nil), s.followBuf[len(s.followBuf)-64000:]...)
	}
	if !s.gate.Push(batchRMS(mono), angle, audioDuration(mono)) {
		return
	}
	buf := append([]byte(nil), s.followBuf...)
	s.followBuf = nil
	s.gate.Reset()
	if err := s.sm.Heard(); err != nil {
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
	_ = s.sm.BargeIn()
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
	s.refreshFollow()
	if s.sm.State == v2session.Listening {
		return
	}
	line, closed, reason := s.sm.PlaybackDone(end)
	if !closed {
		paint(s.ring, 0, 80, 180)
		return
	}
	if line != "" {
		s.sayFixed(line)
	}
	s.finishClose(string(reason))
}

func (s *session) closeButton() {
	s.endReq.Store(false)
	if p := s.playCancel.Load(); p != nil {
		(*p)()
	}
	_, _ = s.sm.Button()
	s.capturing.Store(false)
	s.playing.Store(false)
	s.followBuf = nil
	s.finishClose("button")
}

func (s *session) finishClose(reason string) {
	s.inSession.Store(false)
	s.followBuf = nil
	s.idle()
	if s.hooks.OnClose != nil {
		s.hooks.OnClose(reason)
	}
}
