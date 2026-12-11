package session

import (
	"testing"
	"time"
)

func TestFollowUpTimerOnlyAfterPlayback(t *testing.T) {
	m := Machine{Timeout: 10 * time.Second, MaxTurns: 30, MaxAge: 10 * time.Minute}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	m.Now = func() time.Time { return now }
	if m.TimerRunning() {
		t.Fatal("idle timer")
	}
	if g := m.Wake(true); g != "" {
		t.Fatal(g)
	}
	if err := m.UtteranceEnded(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if closed, _ := m.Tick(); closed || m.State != Processing {
		t.Fatal("processing timed out")
	}
	if err := m.AnswerReady(); err != nil {
		t.Fatal(err)
	}
	if closed, _ := m.Tick(); closed {
		t.Fatal("speaking timed out")
	}
	line, closed, reason := m.PlaybackDone(false)
	if line != "" || closed || reason != "" || m.State != FollowUp || !m.TimerRunning() {
		t.Fatalf("%q %v %s %s", line, closed, reason, m.State)
	}
	if m.Dim() {
		t.Fatal("dim too early")
	}
	now = m.Deadline.Add(-2 * time.Second)
	if !m.Dim() {
		t.Fatal("expected dim")
	}
	if err := m.Heard(); err != nil || m.State != Listening || m.TimerRunning() {
		t.Fatal(err, m.State)
	}
}

func TestSilenceCancelsPending(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	m := &Machine{Timeout: 10 * time.Second, Pending: true, Now: func() time.Time { return now }}
	m.Wake(false)
	if m.State != Listening {
		t.Fatal(m.State)
	}
	// The greeting is the caller's to speak; the machine only returns it.
	m2 := Machine{Now: m.Now, Timeout: 10 * time.Second}
	if m2.Wake(false) != ListeningLine {
		t.Fatal("greet")
	}
	_ = m.UtteranceEnded()
	_ = m.AnswerReady()
	_, _, _ = m.PlaybackDone(false)
	m.Pending = true
	now = m.Deadline.Add(time.Second)
	closed, cancelled := m.Tick()
	if !closed || !cancelled || m.State != Idle || m.Pending {
		t.Fatalf("closed=%v cancelled=%v state=%s", closed, cancelled, m.State)
	}
}

func TestButtonAndExitAndCap(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	m := Machine{Pending: true, Now: func() time.Time { return now }, MaxTurns: 2, MaxAge: time.Hour}
	m.Wake(true)
	closed, cancelled := m.Button()
	if !closed || !cancelled || m.State != Idle {
		t.Fatalf("button %v %v %s", closed, cancelled, m.State)
	}
	if closed, _ := m.Button(); closed {
		t.Fatal("idle button")
	}
	m.Wake(true)
	_ = m.UtteranceEnded()
	_ = m.AnswerReady()
	_, closed, reason := m.PlaybackDone(true)
	if !closed || reason != ReasonExit || m.State != Idle {
		t.Fatalf("exit %v %s", closed, reason)
	}
	m.Wake(true)
	for i := 0; i < 2; i++ {
		_ = m.UtteranceEnded()
		_ = m.AnswerReady()
		line, closed, reason := m.PlaybackDone(false)
		if i == 0 {
			if closed || m.State != FollowUp {
				t.Fatal("first turn")
			}
			_ = m.Heard()
			continue
		}
		if !closed || reason != ReasonCap || line != CapLine {
			t.Fatalf("cap %q %v %s", line, closed, reason)
		}
	}
}

func TestIllegalTransitions(t *testing.T) {
	m := Machine{}
	if err := m.UtteranceEnded(); err == nil {
		t.Fatal("utterance from idle")
	}
	if err := m.Heard(); err == nil {
		t.Fatal("heard from idle")
	}
	if err := m.BargeIn(); err == nil {
		t.Fatal("barge from idle")
	}
	m.Wake(true)
	_ = m.UtteranceEnded()
	if err := m.BargeIn(); err == nil {
		t.Fatal("barge while processing")
	}
	_ = m.AnswerReady()
	if err := m.BargeIn(); err != nil || m.State != Listening {
		t.Fatal(err, m.State)
	}
}

func TestGateRejectsNoiseAndTV(t *testing.T) {
	var g Gate
	if g.Push(0.001, 0, 100*time.Millisecond) {
		t.Fatal("noise")
	}
	if g.Push(0, 0, 0) {
		t.Fatal("empty")
	}
	// Loud but the angle jumps, so it is not someone addressing the Dot.
	accepted := false
	angle := 0.0
	for i := 0; i < 10; i++ {
		angle += 40
		if g.Push(0.2, angle, 100*time.Millisecond) {
			accepted = true
		}
	}
	if accepted {
		t.Fatal("unstable angle counted as speech")
	}
	g.Reset()
	accepted = false
	for i := 0; i < 2; i++ {
		if g.Push(0.2, 10, 100*time.Millisecond) {
			accepted = true
		}
	}
	if accepted {
		t.Fatal("200ms is not enough")
	}
	if !g.Push(0.2, 12, 100*time.Millisecond) {
		t.Fatal("300ms stable speech should count")
	}
	// A quiet room adapts the floor down; a tiny bump still does not count.
	g = Gate{}
	for i := 0; i < 30; i++ {
		g.Push(0.001, 0, 100*time.Millisecond)
	}
	if g.Push(0.01, 0, 400*time.Millisecond) {
		t.Fatal("below the minimum floor")
	}
}
