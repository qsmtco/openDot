package turn

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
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

// TestOnBatchDuringPlayingDoesNotBarge (SPEC-playback-self-barge §3.1, node
// R-11): while the speaker plays, the gate must not be fed — speaker bleed
// would otherwise barge the Dot into its own voice (v0.1.15 field defect).
// Both directions in one node: playing=true suppresses (capturing stays
// false, turnGen unchanged, wake/button cleared); playing=false with the
// same parked Decide MUST barge (capturing true, turnGen bumped). The R-11
// mutant (guard deleted) fails the first half.
func TestOnBatchDuringPlayingDoesNotBarge(t *testing.T) {
	spk := &memSpeaker{}
	ring := &recRing{}
	s, dec := replyTestSession(t, spk, ring)
	defer close(dec.release)
	// Arm wake/button so the "cleared while playing" assertion has teeth:
	// with the guard, the loud batches below must clear them, not barge.
	s.wake.Store(true)
	s.button.Store(true)
	s.playing.Store(true)
	genBefore := s.turnGen.Load()
	fired := false
	for i := 0; i < 30 && !fired; i++ {
		s.onBatch(loudMono(20))
		fired = s.capturing.Load()
		time.Sleep(15 * time.Millisecond)
	}
	if fired {
		t.Fatal("barge fired while playing=true: speaker bleed reached the gate (R-11 guard missing?)")
	}
	if s.turnGen.Load() != genBefore {
		t.Fatalf("turnGen moved while playing: %d -> %d", genBefore, s.turnGen.Load())
	}
	if s.wake.Load() || s.button.Load() {
		t.Fatal("wake/button not cleared while playing")
	}
	if s.sm.State == v2session.Listening {
		t.Fatal("state moved to Listening while playing: a barge's write ran")
	}
	// Other direction: silence the speaker flag with Decide still parked.
	// The identical loud loop MUST now barge — this is also the
	// non-vacuity half: the gate/audio levels above really can fire.
	s.playing.Store(false)
	fired = false
	for i := 0; i < 30 && !fired; i++ {
		s.onBatch(loudMono(20))
		fired = s.capturing.Load() && !s.playing.Load()
		time.Sleep(15 * time.Millisecond)
	}
	if !fired {
		t.Fatal("no barge with playing=false and Decide parked: the first half proves nothing (gate/audio too quiet?)")
	}
	if s.turnGen.Load() == genBefore {
		t.Fatal("turnGen did not bump on the playing=false barge")
	}
	if s.sm.State != v2session.Listening {
		t.Fatalf("state %s after the playing=false barge, want Listening", s.sm.State)
	}
}

// gatedDecider parks Decide until released, so a test can sample the loop's
// state while a reply is in flight.
type gatedDecider struct {
	release chan struct{}
}

func (g *gatedDecider) Decide(context.Context, []byte) (Decision, error) {
	<-g.release
	return Decision{Say: "done"}, nil
}

// replyTestSession starts the turn goroutine in the exact state speak leaves
// behind: respond running with Decide parked on the gate, sm in Processing,
// turnBusy true. It does not route through begin, whose wake+follow path
// plays the greet clip instead of starting a reply. The ack POST is pointed
// at a local "none" server (loud decisions are audible only through logf),
// and holdEar is the observable the tests read back.
func replyTestSession(t *testing.T, spk Speaker, ring Ring) (*session, *gatedDecider) {
	t.Helper()
	useTempAckDir(t)
	cfg, _ := greetTestCfg(t)
	ackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, prefetchAckBody("none"))
	}))
	t.Cleanup(ackSrv.Close)
	prevURL := decisionURL
	decisionURL = ackSrv.URL
	t.Cleanup(func() { decisionURL = prevURL })
	dec := &gatedDecider{release: make(chan struct{})}
	s := &session{
		ctx:   context.Background(),
		spk:   spk,
		ring:  ring,
		cfg:   func() Config { return cfg },
		hooks: Hooks{Follow: FollowCfg{Enabled: true, Timeout: 10 * time.Second}, Decide: dec},
	}
	s.sm.State = v2session.Processing // speak's UtteranceEnded ran on the loop
	s.turnBusy.Store(true)
	// turn's signature forces the gen argument (BUG #1a): pass the current
	// generation, exactly as speak's pre-launch snapshot would.
	go s.turn(cfg, WAV([]byte("utt")), s.turnGen.Load())
	// Give the goroutine time to reach the parked Decide; a missed sleep
	// only delays the barge, the gate still needs 300ms of audio.
	time.Sleep(50 * time.Millisecond)
	return s, dec
}

// waitForTurnDone waits for the turn goroutine to finish. It cannot poll
// turnBusy: since BUG #1b the clear is generation-guarded, so a BARGE bumps
// turnGen and the superseded turn's clear is suppressed — turnBusy stays
// true on a correctly-returned stale turn. The observable that does move
// on return is nothing; instead the helper polls a short settle window
// and lets the caller's own assertions (capturing, deafUntil, State) judge
// the outcome. A goroutine that never returns still fails those.
func waitForTurnDone(t *testing.T, s *session) {
	t.Helper()
	// Give the goroutine time to run its teardown path after the release.
	// 200ms is far longer than the stale-return path takes; the assertions
	// after this call are the actual checks.
	time.Sleep(200 * time.Millisecond)
}

// loudMono renders n ms of loud mono at a stable angle: bytesOf's 0x01
// samples sit below the gate's noise floor, so the gate needs a real
// amplitude.
func loudMono(ms int) []byte {
	n := ms * 32 // audioDuration: 32 bytes per ms
	out := make([]byte, n)
	for i := 0; i+2 <= n; i += 2 {
		binary.LittleEndian.PutUint16(out[i:], 0x4000) // ~0.5 amplitude
	}
	return out
}

// TestBargeDuringDecideNoRace (node R-6): the concurrency half is a direct
// lock-discipline probe, not the parked-Decide shape — the channel close
// there created a happens-before edge ordering barge's sm write before
// markSpeaking's, so -race could never fire even with the mutant applied
// (the old shape was vacuous against R-6).
func TestBargeDuringDecideNoRace(t *testing.T) {
	spk := &memSpeaker{}
	ring := &recRing{}
	s, dec := replyTestSession(t, spk, ring)
	// Speak over the Dot while Decide is parked: the gate needs 300ms of
	// loud audio at a stable angle, so feed 20ms batches until it fires.
	// (Runs AFTER the hammer: the hammer's barges leave the machine in
	// Listening, and this loop's onBatch drives capture state assertions.)
	fired := false
	for i := 0; i < 30 && !fired; i++ {
		s.onBatch(loudMono(20))
		fired = s.capturing.Load() && !s.playing.Load()
		time.Sleep(15 * time.Millisecond)
	}
	// Hammer probe (R-6): unordered markSpeaking/barge iterations with
	// the state re-armed to Processing between calls. markSpeaking's guard
	// (Processing -> AnswerReady -> Speaking) and barge's write
	// (Processing -> Listening / Speaking -> BargeIn) both touch s.sm;
	// without re-arming, the first barge parks the machine in Listening
	// and every later markSpeaking no-ops its guard, so the probe would
	// prove nothing. Goroutine A re-arms Processing under turnMu (the
	// house rule for every s.sm write) and then calls markSpeaking — with
	// the R-6 mutant that call reads/writes s.sm.State with NO lock while
	// goroutine B's barge writes it under turnMu: -race catches it
	// near-certainly over 500x500 unordered iterations. Unmutated,
	// turnMu serialises both and the probe is race-free.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			s.turnMu.Lock()
			s.sm.State = v2session.Processing
			s.turnMu.Unlock()
			s.markSpeaking()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			s.barge(bytesOf(20))
		}
	}()
	wg.Wait()
	close(dec.release)
	waitForTurnDone(t, s)
	if !fired {
		t.Fatal("the gate never fired: no barge happened, the node proves nothing")
	}
	if !s.capturing.Load() {
		t.Fatal("no capture open after the barge during Decide")
	}
	s.turnMu.Lock()
	state := s.sm.State
	s.turnMu.Unlock()
	if state == v2session.Processing {
		t.Fatalf("barge during Decide left the machine in Processing, want Listening (got %s)", state)
	}
}

// TestBargeDuringReplyOpensCapture (node R-5): respond runs off the loop, so
// barge is reachable while a reply is in flight. Re-shaped by
// SPEC-playback-self-barge §3.3 to the Decide phase: a Play-phase barge is
// now impossible by design (the §2.1 guard suppresses the gate while
// playing), so the node barges during parked Decide (playing=false) — the
// one window where barge must still work. The old-old shape hand-built the
// state and called s.barge directly, never invoking speak, so R-5's mutant
// (inline respond+holdEar+afterSpeak in speak) was unobservable — vacuous;
// this shape routes through the real speak.
func TestBargeDuringReplyOpensCapture(t *testing.T) {
	// Real speak: the session starts in Listening so speak's
	// UtteranceEnded really runs; speak runs on its own goroutine so the
	// mutant (inline body) cannot deadlock this test in respond — it
	// parks in the gated Decide instead, the barge fires, and after the
	// release the mutant's inline holdEar arms deafUntil inside the read
	// window below. Unmutated, speak returns at once and the turn's
	// teardown is stale-skipped before holdEar, so deafUntil stays zero
	// and capturing stays true. (turnBusy cannot discriminate any more:
	// its clear is generation-guarded. capturing alone cannot either:
	// holdEar never writes it. deafUntil is the observable.)
	useTempAckDir(t)
	cfg, _ := greetTestCfg(t)
	ackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, prefetchAckBody("none"))
	}))
	t.Cleanup(ackSrv.Close)
	prevURL := decisionURL
	decisionURL = ackSrv.URL
	t.Cleanup(func() { decisionURL = prevURL })
	dec := &gatedDecider{release: make(chan struct{})}
	s := &session{
		ctx:   context.Background(),
		spk:   &memSpeaker{},
		ring:  &recRing{},
		cfg:   func() Config { return cfg },
		hooks: Hooks{Follow: FollowCfg{Enabled: true, Timeout: 10 * time.Second}, Decide: dec},
	}
	s.sm.State = v2session.Listening
	go s.speak(WAV([]byte("utt")))
	// Barge during parked Decide (playing=false): the gate needs 300ms of
	// loud audio.
	fired := false
	for i := 0; i < 30 && !fired; i++ {
		s.onBatch(loudMono(20))
		fired = s.capturing.Load() && !s.playing.Load()
		time.Sleep(15 * time.Millisecond)
	}
	if !fired {
		t.Fatal("barge never fired during parked Decide")
	}
	// Release Decide: the superseded turn finishes (its exchangeSay runs
	// on the cancelled turnCtx and fails fast; the stale teardown then
	// returns before holdEar).
	close(dec.release)
	waitForTurnDone(t, s)
	// Discriminator: deafUntil is still zero — the stale teardown returned
	// before holdEar. With R-5's mutant speak runs inline instead: after
	// respond returns its holdEar runs inline, arming deafUntil for
	// replyDeaf, and this read (within that window) fails the node.
	s.turnMu.Lock()
	deaf := s.deafUntil
	s.turnMu.Unlock()
	if deaf.After(time.Now().Add(50 * time.Millisecond)) {
		t.Fatal("the superseded turn ran holdEar (deafUntil armed) after being superseded (speak inlined? R-5)")
	}
	// Discriminator (continued): capturing is still true — the barge's
	// capture survived because the stale teardown returned before
	// holdEar/afterSpeak.
	if !s.capturing.Load() {
		t.Fatal("the superseded turn ran holdEar and killed the barge's capture (speak inlined? R-5)")
	}
	if s.playing.Load() {
		t.Fatal("playing still true after the barge")
	}
	s.turnMu.Lock()
	state := s.sm.State
	s.turnMu.Unlock()
	if state != v2session.Listening {
		t.Fatalf("state %s after barge during Decide, want Listening", state)
	}
}

// TestBargedTurnSkipsTeardown (node R-7): a barged turn must not run
// holdEar/afterSpeak on the capture that replaced it. turnGen makes its
// teardown stale; the turn goroutine returns without touching the session.
func TestBargedTurnSkipsTeardown(t *testing.T) {
	spk := &memSpeaker{}
	ring := &recRing{}
	s, dec := replyTestSession(t, spk, ring)
	// Barge while Decide is parked, then let the old turn finish.
	s.barge(bytesOf(100))
	capturingAfterBarge := s.capturing.Load()
	dec.release <- struct{}{}
	waitForTurnDone(t, s)
	if !capturingAfterBarge {
		t.Fatal("precondition broken: barge did not open a capture")
	}
	// holdEar would have cleared the capture and armed deafUntil; a stale
	// teardown must have left the barge's capture open.
	if !s.capturing.Load() {
		t.Fatal("the barged turn ran holdEar and killed the new capture")
	}
	if s.deafUntil.After(time.Now().Add(50 * time.Millisecond)) {
		t.Fatal("the barged turn ran holdEar (deafUntil armed) after being superseded")
	}
}

// TestBargeDuringProcessingMovesToListening pins the state fix §2.6.5
// requires: BargeIn is illegal in Processing, so a barge during Decide must
// leave the machine in Listening by the direct write, not stuck in
// Processing with no utterance in flight.
func TestBargeDuringProcessingMovesToListening(t *testing.T) {
	s := &session{ctx: context.Background(), spk: &memSpeaker{}}
	s.sm.State = v2session.Processing // set by speak's UtteranceEnded before the goroutine starts
	s.turnBusy.Store(true)
	s.barge(bytesOf(10))
	if s.sm.State != v2session.Listening {
		t.Fatalf("state %s after a Processing barge, want Listening", s.sm.State)
	}
	if !s.sm.Deadline.IsZero() {
		t.Fatalf("deadline %v not cleared", s.sm.Deadline)
	}
	// A stale markSpeaking after the write must be a no-op (its guard
	// sees Listening), which is the suppression the write relies on.
	s.markSpeaking()
	if s.sm.State != v2session.Listening {
		t.Fatalf("stale markSpeaking moved the state to %s", s.sm.State)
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
