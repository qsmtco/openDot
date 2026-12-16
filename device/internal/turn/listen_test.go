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

// wakeGreetSession builds a session ready for the instant wake greet:
// follow-up on, wake armed, recRing recording paints. muteRing cannot be
// used here — it discards colors, so green->blue ordering is unobservable.
// The caller seeds any mic backlog, then calls begin(nil, 1) directly:
// the greet must play inside begin, before any feedCapture.
func wakeGreetSession(t *testing.T, spk *memSpeaker, ring *recRing, cfgFunc func() Config) *session {
	t.Helper()
	s := &session{
		ctx:   context.Background(),
		spk:   spk,
		ring:  ring,
		cfg:   cfgFunc,
		hooks: Hooks{Follow: FollowCfg{Enabled: true}},
	}
	s.wake.Store(true)
	return s
}

// assertGreetRing checks the greet paint order: green first, blue last.
// Play paints {0,140,40} on the first successfully pumped period
// (player.go pumpOne), so that playback color may appear between them —
// and only that.
func assertGreetRing(t *testing.T, ring *recRing) {
	t.Helper()
	if len(ring.colors) < 2 {
		t.Fatalf("ring paints %v, want green then blue", ring.colors)
	}
	if ring.colors[0] != [3]uint8{0, 180, 0} {
		t.Fatalf("first paint %v, want green {0 180 0}", ring.colors[0])
	}
	if last := ring.colors[len(ring.colors)-1]; last != [3]uint8{0, 80, 180} {
		t.Fatalf("last paint %v, want blue {0 80 180}; all %v", last, ring.colors)
	}
	for _, c := range ring.colors[1 : len(ring.colors)-1] {
		if c != [3]uint8{0, 140, 40} {
			t.Fatalf("unexpected paint %v between green and blue; all %v", c, ring.colors)
		}
	}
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
	useTempAckDir(t)
	spk := &memSpeaker{}
	ring := &recRing{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	s := wakeGreetSession(t, spk, ring, func() Config { return cfg })
	// Seed backlog that holdEar must drop.
	s.followBuf = []byte{1, 2, 3}
	s.begin(nil, 1) // direct: greet plays here, no feedCapture involved
	if got := speakerBytes(spk); len(got) == 0 {
		t.Fatal("greet clip never reached the speaker before any feedCapture")
	}
	assertGreetRing(t, ring)
	if s.capturing.Load() {
		t.Fatal("wake greet armed a capture; want instant greet with no capture")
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
	ring := &recRing{}
	s := wakeGreetSession(t, spk, ring, func() Config {
		return Config{
			SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
			Model:          "test-model", Token: "t", Voice: "coral",
		}
	})
	s.begin(nil, 1) // direct: fallback speech plays here, no feedCapture
	if speechHits.Load() != 1 {
		t.Fatalf("sayFixed fallback hits=%d, want 1", speechHits.Load())
	}
	if got := speakerBytes(spk); len(got) == 0 {
		t.Fatal("fallback speech never reached the speaker")
	}
	assertGreetRing(t, ring)
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
}

// The greet clip exists but playback fails: beginWakeGreet must fall back
// to sayFixed speech. memSpeaker.failAt=1 makes the first PumpPeriod fail;
// Play (player.go pumpOne) returns that error and playPCM propagates it,
// so the fallback speaks. The TTS retry then pumps successfully.
func TestWakeGreetClipPlayErrorFallsBackToSpeech(t *testing.T) {
	useTempAckDir(t)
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
	spk := &memSpeaker{failAt: 1}
	ring := &recRing{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	// buildAck counted speech hits on its own server; point the session at
	// speechHits' server so only the sayFixed fallback is counted here.
	cfg.SpeechEndpoint = speech.URL + "/api/v1/audio/speech"
	// Clip identity is (model, voice, phrases), not the endpoint, so
	// loadAckPCM still finds the greet clip built above.
	s := wakeGreetSession(t, spk, ring, func() Config { return cfg })
	s.begin(nil, 1) // direct
	if speechHits.Load() != 1 {
		t.Fatalf("sayFixed fallback hits=%d, want 1", speechHits.Load())
	}
	assertGreetRing(t, ring)
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
}

// EndReq already set when the greet begins (button pressed during the
// green paint / clip load, before playCancel registration could be
// invoked): beginWakeGreet must skip playback entirely — no clip, no
// sayFixed fallback, no holdEar — while still painting blue and
// opening follow-up (the next onBatch/poll closeButtons via endReq).
func TestWakeGreetEndReqBeforePlaySkipsClip(t *testing.T) {
	useTempAckDir(t)
	var speechHits atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytesOf(64))
	}))
	defer speech.Close()
	spk := &memSpeaker{}
	ring := &recRing{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	// buildAck used greetTestCfg's own server; point the session at the
	// counting server so any sayFixed fallback would be caught here.
	// Clip identity is (model, voice, phrases), not the endpoint, so
	// loadAckPCM still finds the greet clip built above.
	cfg.SpeechEndpoint = speech.URL + "/api/v1/audio/speech"
	s := wakeGreetSession(t, spk, ring, func() Config { return cfg })
	s.endReq.Store(true)
	s.begin(nil, 1) // direct
	if got := speakerBytes(spk); len(got) != 0 {
		t.Fatalf("endReq-set greet played %d speaker bytes, want 0 (clip skipped)", len(got))
	}
	if speechHits.Load() != 0 {
		t.Fatalf("endReq-set greet hit speech %d times, want 0 (no sayFixed fallback)", speechHits.Load())
	}
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
	if s.deaf() {
		t.Fatal("endReq-set greet held ear; cancelled semantics must not holdEar")
	}
	// Zero playback: no {0,140,40} periods paints — green first, blue last.
	assertGreetRing(t, ring)
	if p := s.playCancel.Load(); p != nil {
		t.Fatal("playCancel registration leaked after endReq-skip greet")
	}
}

// Sibling of the clip case: no clips built (load fails) with endReq
// already set and a token present. The pending button-close must
// suppress the sayFixed fallback speech — speechHits==0 with a token
// proves the endReq gate, not sayFixed's empty-token guard, did it —
// while holdEar still runs so no echo window opens before the close.
func TestWakeGreetEndReqLoadFailSuppressesSpeechKeepsHoldEar(t *testing.T) {
	useTempAckDir(t) // no clips built: loadAckPCM('greet') errors
	var speechHits atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytesOf(64))
	}))
	defer speech.Close()
	spk := &memSpeaker{}
	ring := &recRing{}
	s := wakeGreetSession(t, spk, ring, func() Config {
		return Config{
			SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
			Model:          "test-model", Token: "t", Voice: "coral",
		}
	})
	s.endReq.Store(true)
	s.begin(nil, 1) // direct
	if speechHits.Load() != 0 {
		t.Fatalf("endReq-set load-fail greet hit speech %d times, want 0 (fallback suppressed)", speechHits.Load())
	}
	if got := speakerBytes(spk); len(got) != 0 {
		t.Fatalf("endReq-set load-fail greet pumped %d speaker bytes, want 0", len(got))
	}
	if !s.deaf() {
		t.Fatal("endReq-set load-fail greet skipped holdEar; echo window would open")
	}
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
	assertGreetRing(t, ring)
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

// A button begin must not greet even with follow-up on and clips built:
// beginWakeGreet is wake-only, so begin falls through to capture setup
// (capturing=true, no speaker traffic).
func TestButtonBeginDoesNotGreet(t *testing.T) {
	useTempAckDir(t)
	spk := &memSpeaker{}
	ring := &recRing{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	s := &session{
		ctx:   context.Background(),
		spk:   spk,
		ring:  ring,
		cfg:   func() Config { return cfg },
		hooks: Hooks{Follow: FollowCfg{Enabled: true}},
	}
	s.button.Store(true)
	s.begin(nil, 1)
	if got := speakerBytes(spk); len(got) != 0 {
		t.Fatalf("button begin played %d speaker bytes, want none (no greet)", len(got))
	}
	if !s.capturing.Load() {
		t.Fatal("button begin did not arm capture")
	}
	for _, c := range ring.colors {
		if c == [3]uint8{0, 180, 0} {
			t.Fatalf("button begin painted greet green; all %v", ring.colors)
		}
	}
}

// Wake and button racing in the same begin: button wins, so the instant
// greet is skipped and the capture path runs with no wake tail — the
// person pressing the button gets a normal capture, not a greeting.
func TestWakeAndButtonBeginCapturesWithoutGreet(t *testing.T) {
	useTempAckDir(t)
	spk := &memSpeaker{}
	ring := &recRing{}
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	s := &session{
		ctx:   context.Background(),
		spk:   spk,
		ring:  ring,
		cfg:   func() Config { return cfg },
		hooks: Hooks{Follow: FollowCfg{Enabled: true}},
	}
	s.wake.Store(true)
	s.button.Store(true)
	s.begin(nil, 1)
	if !s.capturing.Load() {
		t.Fatal("wake+button begin did not arm capture")
	}
	if s.mach.dropLeft != 0 {
		t.Fatalf("wake+button drop %d, want 0 (button wins, no wake tail)", s.mach.dropLeft)
	}
	if got := speakerBytes(spk); len(got) != 0 {
		t.Fatalf("wake+button begin played %d speaker bytes, want none (no greet)", len(got))
	}
	for _, c := range ring.colors {
		if c == [3]uint8{0, 180, 0} {
			t.Fatalf("wake+button begin painted greet green; all %v", ring.colors)
		}
	}
}

// No clips and no token: loadAckPCM fails and sayFixed returns before
// playText (empty token), so nothing is spoken — but beginWakeGreet's own
// holdEar after sayFixed must still open the deaf window before follow-up.
func TestWakeGreetEmptyTokenFallbackStillHoldsEar(t *testing.T) {
	useTempAckDir(t) // no clips built: loadAckPCM('greet') errors
	var speechHits atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytesOf(64))
	}))
	defer speech.Close()
	spk := &memSpeaker{}
	ring := &recRing{}
	s := wakeGreetSession(t, spk, ring, func() Config {
		return Config{
			SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
			Model:          "test-model", Voice: "coral",
			// Token intentionally empty: sayFixed returns before playText.
		}
	})
	s.begin(nil, 1) // direct
	if speechHits.Load() != 0 {
		t.Fatalf("empty-token fallback hit speech %d times, want 0", speechHits.Load())
	}
	if got := speakerBytes(spk); len(got) != 0 {
		t.Fatalf("empty-token fallback pumped %d speaker bytes, want 0", len(got))
	}
	if s.sm.State != v2session.FollowUp {
		t.Fatalf("state %v, want follow-up", s.sm.State)
	}
	if !s.deaf() {
		t.Fatal("empty-token fallback opened follow-up with no deaf window (holdEar missing)")
	}
}
