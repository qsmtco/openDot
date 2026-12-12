package turn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type chanMic struct{ ch chan []byte }

func (c chanMic) Subscribe() chan []byte  { return c.ch }
func (c chanMic) Unsubscribe(chan []byte) {}

type muteRing struct{ muted atomic.Bool }

func (m *muteRing) PaintSolid(uint8, uint8, uint8) error { return nil }
func (m *muteRing) IsMuted() bool                        { return m.muted.Load() }
func (m *muteRing) RestoreMuteRing()                     {}

func TestNoRequestBeforeWake(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	prev := openWake
	openWake = func(string, float32, func(float32, float32, time.Time)) (Scorer, error) {
		t.Fatal("wake open should not run before a batch")
		return nil, nil
	}
	defer func() { openWake = prev }()

	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan []byte)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, chanMic{ch: ch}, &memSpeaker{}, nil, func() Config {
			return Config{Token: "t", SpeechEndpoint: srv.URL, Model: "m"}
		}, nil, nil)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return")
	}
	if hits.Load() != 0 {
		t.Fatalf("requests %d", hits.Load())
	}
}

func TestTriggerWhileMutedDoesNotPost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	prevTimeout := noSpeechTimeout
	noSpeechTimeout = 15 * time.Millisecond
	defer func() { noSpeechTimeout = prevTimeout }()

	ring := &muteRing{}
	ring.muted.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan []byte)
	go Run(ctx, chanMic{ch: ch}, &memSpeaker{}, ring, func() Config {
		return Config{Token: "t", SpeechEndpoint: srv.URL, Model: "m"}
	}, nil, nil)
	time.Sleep(20 * time.Millisecond)
	Trigger(ctx)
	time.Sleep(40 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("muted trigger posted %d", hits.Load())
	}
}

func TestWakeWhilePlayingIsIgnored(t *testing.T) {
	s := &session{}
	s.playing.Store(true)
	s.onCross(1, 0.5, time.Now())
	if s.wake.Load() {
		t.Fatal("wake armed during playback")
	}
	if Trigger(context.Background()); s.button.Load() {
		t.Fatal("button armed with no active session")
	}
	current.Store(s)
	defer current.Store(nil)
	Trigger(context.Background())
	if s.button.Load() {
		t.Fatal("button armed during playback")
	}
}

func TestActionButtonSkipsWakeTail(t *testing.T) {
	s := &session{cfg: func() Config { return Config{WakeModel: "hey_jarvis_v0.1"} }}
	s.button.Store(true)
	s.begin(nil, 1)
	if s.mach.dropLeft != 0 {
		t.Fatalf("button drop %d", s.mach.dropLeft)
	}
	s.capturing.Store(false)
	s.wake.Store(true)
	s.begin(nil, 1)
	if s.mach.dropLeft != wakeTailBytes {
		t.Fatalf("wake drop %d", s.mach.dropLeft)
	}
}
