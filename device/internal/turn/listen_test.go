package turn

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	v2session "github.com/wilbowes/EchoMuse/internal/v2/session"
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

// wakeGreetSession builds a session in the wake-only state: follow-up on,
// opened by wake, capturing with an empty utterance already ended. cfgFunc
// supplies the turn Config; spk records pumped periods.
func wakeGreetSession(t *testing.T, spk *memSpeaker, cfgFunc func() Config) *session {
	t.Helper()
	prev := noSpeechTimeout
	noSpeechTimeout = time.Millisecond
	t.Cleanup(func() { noSpeechTimeout = prev })
	s := &session{
		ctx:   context.Background(),
		spk:   spk,
		cfg:   cfgFunc,
		hooks: Hooks{Follow: FollowCfg{Enabled: true}},
	}
	s.wake.Store(true)
	s.begin(nil, 1) // openedByWake=true, capturing, empty machine
	if !s.openedByWake || !s.capturing.Load() {
		t.Fatalf("begin: openedByWake=%v capturing=%v", s.openedByWake, s.capturing.Load())
	}
	return s
}

// driveWakeOnlyEmpty ends the wake capture with an empty utterance:
// begin() arms dropLeft=wakeTailBytes, and push() burns the tail before
// any endpointing check, so feed the tail's worth of silence first, then
// age the capture past noSpeechTimeout and push empty (the
// TestNoSpeechDropsTheBuffer seam). done=true, utt=nil reaches the
// wake-only greet branch exactly as a silent wake capture does live.
func driveWakeOnlyEmpty(t *testing.T, s *session) {
	t.Helper()
	if s.mach.dropLeft <= 0 {
		t.Fatalf("expected wake tail armed, dropLeft=%d", s.mach.dropLeft)
	}
	s.feedCapture(make([]byte, s.mach.dropLeft+2560), 1) // silence: tail + one quiet batch
	if s.mach.dropLeft != 0 {
		t.Fatalf("tail not exhausted: dropLeft=%d", s.mach.dropLeft)
	}
	s.mach.start = time.Now().Add(-2 * noSpeechTimeout)
	s.feedCapture(nil, 1)
}

func speakerBytes(spk *memSpeaker) []byte {
	spk.mu.Lock()
	defer spk.mu.Unlock()
	var out []byte
	for _, p := range spk.periods {
		out = append(out, p...)
	}
	return out
}

func TestWakeOnlyPlaysGreetClipAndHoldsEar(t *testing.T) {
	dir := useTempAckDir(t)
	spk := &memSpeaker{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	s := wakeGreetSession(t, spk, func() Config { return cfg })
	// Seed backlog that holdEar must drop.
	s.followBuf = []byte{1, 2, 3}
	driveWakeOnlyEmpty(t, s) // empty utt (no-speech timeout) -> greet branch
	if got := speakerBytes(spk); len(got) == 0 {
		t.Fatal("greet clip never reached the speaker")
	}
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
	if !s.deaf() {
		t.Fatal("holdEar not applied after greet clip playback")
	}
	if len(s.followBuf) != 0 {
		t.Fatalf("followBuf not dropped: %d bytes", len(s.followBuf))
	}
	_ = dir
}

func TestWakeOnlyGreetMissingFallsBackToSpeech(t *testing.T) {
	useTempAckDir(t) // no clips built: loadAckPCM('greet') errors
	var speechHits atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		if json.Unmarshal(body, &sent) == nil && sent["input"] != "I'm listening" {
			t.Errorf("fallback spoke %v, want ListeningLine", sent["input"])
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytesOf(64))
	}))
	defer speech.Close()
	spk := &memSpeaker{}
	s := wakeGreetSession(t, spk, func() Config {
		return Config{
			SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
			Model:          "test-model", Token: "t", Voice: "coral",
		}
	})
	driveWakeOnlyEmpty(t, s)
	if speechHits.Load() != 1 {
		t.Fatalf("sayFixed fallback hits=%d, want 1", speechHits.Load())
	}
	if got := speakerBytes(spk); len(got) == 0 {
		t.Fatal("fallback speech never reached the speaker")
	}
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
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
