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
	ctx, cancel := context.WithCancel(s.ctx)
	s.playCancel.Store(&cancel)
	defer func() {
		cancel()
		s.playCancel.Store(nil)
	}()
	type voice struct {
		src *decoder
		err error
	}
	ch := make(chan voice, 1)
	go func() {
		src, err := exchange(ctx, cfg, contextFor(cfg, s.asm), wav)
		ch <- voice{src, err}
	}()
	d, err := s.hooks.Decide.Decide(ctx, wav)
	if s.endReq.Load() {
		cancel()
		vr := <-ch
		if vr.src != nil {
			vr.src.Close()
		}
		return true
	}
	if err != nil {
		logf("turn: tools: %v", err)
		d = Decision{}
	}
	if d.Say != "" || d.End {
		cancel()
		vr := <-ch
		if vr.src != nil {
			vr.src.Close()
		}
		s.markSpeaking()
		spoke := d.Say == ""
		if d.Say != "" {
			if err := s.playText(cfg, d.Say); err != nil && !s.endReq.Load() {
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
	s.markSpeaking()
	vr := <-ch
	if vr.err != nil || vr.src == nil {
		if vr.err != nil && !errors.Is(vr.err, errBadToken) && !s.endReq.Load() {
			logf("turn: %v", vr.err)
		}
		if !s.endReq.Load() {
			s.errorLED()
		}
		return false
	}
	if _, err := Play(s.spk, s.sink, s.ring, &s.playing, wav, vr.src); err != nil && !s.endReq.Load() {
		logf("turn: playback: %v", err)
		s.errorLED()
	}
	return false
}

func (s *session) markSpeaking() {
	if s.hooks.Follow.Enabled && s.sm.State == v2session.Processing {
		_ = s.sm.AnswerReady()
	}
}

func (s *session) playText(cfg Config, text string) error {
	ctx, cancel := context.WithCancel(s.ctx)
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
