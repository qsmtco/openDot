package turn

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wilbowes/EchoMuse/internal/beamformer"
	"github.com/wilbowes/EchoMuse/internal/config"
	v2session "github.com/wilbowes/EchoMuse/internal/v2/session"
	"github.com/wilbowes/EchoMuse/pkg/board"
)

// MicFeed is the microphone subscription the listen loop reads. *mic.PcmMicrophone
// implements it. The concrete type lives behind the server build tag, so the
// loop takes the interface and host tests can run without ALSA.
type MicFeed interface {
	Subscribe() chan []byte
	Unsubscribe(ch chan []byte)
}

// Speaker is the voice plane. *speaker.PcmSpeaker implements it. PumpMusic
// is intentionally not part of this interface. Flush IS: a barge-in must cut
// the voice already queued on-device, and PcmSpeaker.Flush exists for exactly
// that. Both test doubles in this package carry it.
type Speaker interface {
	PumpPeriod(data []byte) error
	EndStream()
	Flush() // cuts a playing voice stream immediately; a barge-in must call it
}

// Ring is the LED ring the server owns.
type Ring interface {
	PaintSolid(r, g, b uint8) error
	IsMuted() bool
	RestoreMuteRing()
}

// Scorer is the wake-word model. *shadow.Scorer implements it.
type Scorer interface {
	PushBytes([]byte)
	SetThreshold(float32)
	Close()
}

// openWake loads the wake model. Tests replace it. A missing model returns
// an error and the loop keeps running with wake disabled.
var openWake = defaultOpenWake

// newVAD opens one Silero stream, or returns an error when the model is
// absent. The capture then uses the RMS gate.
var newVAD = defaultNewVAD

var current atomic.Pointer[session]

// Trigger starts a capture with no wake-tail drop. It is a no-op when the
// device is muted, a reply is playing, or a capture is already open. The
// button callback calls it on a DotClick release (Down == false).
func Trigger(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	s := current.Load()
	if s == nil || s.playing.Load() || s.capturing.Load() {
		return
	}
	if s.ring != nil && s.ring.IsMuted() {
		return
	}
	s.button.Store(true)
}

// Busy reports whether a voice turn is currently capturing speech or playing a
// response so background announcements can wait or yield without overlapping.
func Busy() bool {
	s := current.Load()
	return s != nil && (s.capturing.Load() || s.playing.Load())
}

// Run listens until ctx is cancelled or the microphone subscription closes.
// A failed turn does not return. cfg is read at the start of each turn, and
// also while idle so a wake-model change is picked up. A nil cfg, assembler,
// or sink is safe: empty config takes the defaults, and memory stays off.
func Run(ctx context.Context, mic MicFeed, spk Speaker, ring Ring, cfg func() Config, asm Assembler, sink Sink) error {
	return runLoop(ctx, mic, spk, ring, cfg, asm, sink, Hooks{})
}

// RunHooks is Run with the Version 2 tool loop and follow-up session.
// A zero Hooks value matches Run.
func RunHooks(ctx context.Context, mic MicFeed, spk Speaker, ring Ring, cfg func() Config, asm Assembler, sink Sink, hooks Hooks) error {
	return runLoop(ctx, mic, spk, ring, cfg, asm, sink, hooks)
}

func runLoop(ctx context.Context, mic MicFeed, spk Speaker, ring Ring, cfg func() Config, asm Assembler, sink Sink, hooks Hooks) error {
	if mic == nil {
		return errors.New("turn: no microphone")
	}
	if cfg == nil {
		cfg = func() Config { return Config{} }
	}
	s := &session{
		ctx:   ctx,
		mic:   mic,
		spk:   spk,
		ring:  ring,
		cfg:   cfg,
		asm:   asm,
		sink:  sink,
		bf:    beamformer.New(board.CurrentLayout().Mics),
		hooks: hooks,
		sm: v2session.Machine{
			Timeout:  hooks.Follow.Timeout,
			MaxAge:   hooks.Follow.MaxAge,
			MaxTurns: hooks.Follow.MaxTurns,
		},
	}
	current.Store(s)
	defer func() {
		current.CompareAndSwap(s, nil)
		if s.scorer != nil {
			s.scorer.Close()
		}
	}()

	ch := mic.Subscribe()
	defer mic.Unsubscribe(ch)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case raw, ok := <-ch:
			if !ok {
				return nil
			}
			s.onBatch(raw)
		case <-tick.C:
			s.poll()
		}
	}
}

type session struct {
	ctx   context.Context
	mic   MicFeed
	spk   Speaker
	ring  Ring
	cfg   func() Config
	asm   Assembler
	sink  Sink
	bf    *beamformer.Beamformer
	hooks Hooks
	sm    v2session.Machine
	gate  v2session.Gate

	// turnMu is a leaf lock. It is held only around short state mutations
	// of sm, followBuf, gate and deafUntil. It is never held across a
	// network call, a Play, a sayFixed, a playText, an OnClose hook, or
	// any other call that can block (§2.6.1).
	turnMu   sync.Mutex
	turnBusy atomic.Bool   // a reply is in flight
	turnGen  atomic.Uint64 // bumped by barge, closeButton and errorLEDAsync
	errorMu  sync.Mutex    // serialises errorLED paints (§2.6.9)

	playing    atomic.Bool
	inSession  atomic.Bool
	endReq     atomic.Bool
	playCancel atomic.Pointer[context.CancelFunc]
	followBuf  []byte
	deafUntil  time.Time
	capturing  atomic.Bool
	wake       atomic.Bool
	button     atomic.Bool

	scorer      Scorer
	scorerModel string
	failModel   string
	vadMiss     bool
	score       []byte
	mach        machine
}

func (s *session) onCross(float32, float32, time.Time) {
	if s.ring != nil && s.ring.IsMuted() {
		return
	}
	if s.playing.Load() || s.capturing.Load() {
		return
	}
	s.wake.Store(true)
}

func (s *session) deaf() bool {
	// deafUntil is written by holdEar under turnMu (three goroutines), so
	// the read takes the same lock (Debugger BUG #2). Cheap: one mutex
	// acquisition per batch/tick, no I/O inside.
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	return !s.deafUntil.IsZero() && time.Now().Before(s.deafUntil)
}

// holdEar drops the mic backlog of a reply that was just queued. Follow-up
// and barge both treat that backlog as a person talking. It takes turnMu
// itself because it runs on three goroutines: the loop (beginWakeGreet), the
// turn goroutine (turn), and the reminder goroutine (sayFixed). Callers must
// NOT already hold turnMu.
func (s *session) holdEar() {
	s.turnMu.Lock()
	s.deafUntil = time.Now().Add(replyDeaf)
	s.followBuf = nil
	s.gate.Reset()
	s.turnMu.Unlock()
	s.wake.Store(false)
}

func (s *session) onBatch(raw []byte) {
	if s.endReq.Load() {
		s.closeButton()
		return
	}
	if s.deaf() {
		s.wake.Store(false)
		s.turnMu.Lock()
		s.followBuf = nil
		s.gate.Reset()
		s.turnMu.Unlock()
		return
	}
	cfg := applyDefaults(s.cfg())
	s.ensureWake(cfg)
	lin := math.Pow(10, float64(config.Get().MicGainDb)/20)
	var mono []byte
	var angle float64
	if len(raw) > 0 {
		// nil bf: direct onBatch tests feed mono (the node is about concurrency,
		// not beamforming); production always has one (the constructor at listen.go:112).
		if s.bf != nil {
			mono, angle = s.bf.Process(raw, -1, lin)
		} else {
			mono, angle = raw, -1
		}
		s.feedScore(mono)
	}
	if s.endReq.Load() {
		s.closeButton()
		return
	}
	if s.capturing.Load() {
		s.feedCapture(mono, lin)
		return
	}
	s.turnMu.Lock()
	followUp := s.hooks.Follow.Enabled && s.sm.State == v2session.FollowUp
	s.turnMu.Unlock()
	if followUp {
		s.feedFollow(mono, angle)
		return
	}
	if s.turnBusy.Load() {
		if s.playing.Load() {
			// The speaker is emitting: reply or ack clip. Feeding the
			// gate now is how the Dot barges into its own voice
			// (v0.1.15 field defect, feed card b36f61cc): speaker
			// bleed crosses the gate floor, cancels the reply
			// mid-sentence, and the barge capture then records the
			// reply's tail and answers it. Barge during Decide
			// (playing=false) is untouched below. The tradeoff:
			// real-voice barge during playback is impossible in
			// this window, and a button press landing in the drain
			// tail is likewise suppressed (Trigger's own playing
			// read) — pre-existing behaviour, unchanged here.
			s.wake.Store(false)
			s.button.Store(false)
			return
		}
		// A reply is in flight but nothing is audible yet — this
		// replaces the old s.playing branch, which could not see a
		// turn still sitting in Decide. Speech loud enough for the
		// gate is a barge; everything else is dropped.
		s.turnMu.Lock()
		pushed := s.hooks.Follow.Enabled && len(mono) > 0 && s.gate.Push(batchRMS(mono), angle, audioDuration(mono))
		s.turnMu.Unlock()
		if pushed {
			s.barge(mono)
			return
		}
		s.wake.Store(false)
		s.button.Store(false)
		return
	}
	if s.playing.Load() {
		s.wake.Store(false)
		s.button.Store(false)
		return
	}
	if s.ring != nil && s.ring.IsMuted() {
		s.wake.Store(false)
		s.button.Store(false)
		return
	}
	if s.button.Load() || s.wake.Load() {
		if s.turnBusy.Load() {
			// A wake during a reply is a barge, not a new turn (§2.6.6).
			s.wake.Store(false)
			s.button.Store(false)
			return
		}
		s.begin(mono, lin)
	}
}

func (s *session) poll() {
	if s.endReq.Load() {
		s.closeButton()
		return
	}
	if s.deaf() {
		s.wake.Store(false)
		return
	}
	if s.capturing.Load() {
		s.feedCapture(nil, s.mach.lin)
		return
	}
	// One lock section for the whole FollowUp decision: reading State,
	// Dim and Tick under three separate acquisitions admits a TOCTOU
	// window against barge/closeButton (Debugger BUG #3b). paint and
	// finishClose stay outside — Dim/Tick are leaf-safe.
	s.turnMu.Lock()
	followUp := s.hooks.Follow.Enabled && s.sm.State == v2session.FollowUp
	dim := followUp && s.sm.Dim()
	var closed bool
	if followUp {
		closed, _ = s.sm.Tick()
	}
	s.turnMu.Unlock()
	if followUp {
		if dim {
			paint(s.ring, 0, 30, 70)
		}
		if closed {
			s.finishClose(string(v2session.ReasonSilence))
		}
		return
	}
	if s.turnBusy.Load() || s.playing.Load() || (s.ring != nil && s.ring.IsMuted()) {
		return
	}
	if s.button.Load() || s.wake.Load() {
		if s.turnBusy.Load() {
			// A wake during a reply is a barge, not a new turn (§2.6.6).
			s.wake.Store(false)
			s.button.Store(false)
			return
		}
		cfg := applyDefaults(s.cfg())
		s.ensureWake(cfg)
		lin := math.Pow(10, float64(config.Get().MicGainDb)/20)
		s.begin(nil, lin)
	}
}

// beginWakeGreet plays the greet clip the moment the wake word lands, then
// opens follow-up listening. No capture or VAD runs first: speech spoken
// together with the wake word is lost under the clip by design — the
// natural flow is wake word, greeting, then the request. holdEar after a
// played clip drops the mic backlog the clip queued (echo), so follow-up
// does not hear the Dot answer itself. Every sayFixed fallback is also
// followed by holdEar: sayFixed holds ear itself when a token is present,
// and the unconditional re-arm is harmless — it covers sayFixed's
// empty-token early return, which otherwise opens follow-up with no deaf
// window. If the button cancels the clip (endReq via Action), neither
// fallback nor holdEar runs: we paint blue and OpenFollow, and the next
// onBatch/poll sees endReq and closeButton()s the session. On the
// fallback paths a pending endReq suppresses the sayFixed speech but
// holdEar still runs, so no echo window opens on the way to that close.
// The cancel registers before the clip load (IO), and endReq is re-checked after
// it: a press landing before the registration existed left Action with
// nothing to invoke, so the re-check is what closes that window.
func (s *session) beginWakeGreet() {
	paint(s.ring, 0, 180, 0)
	cfg := s.cfg()
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Register a cancellable ctx before loadAckPCM's IO, like playText
	// does for TTS, so a button press (inSession was set before this
	// runs; Action invokes playCancel) can interrupt the clip even if it
	// lands mid-load. The deferred clear runs on every exit below; CAS
	// clears only our own registration (a sayFixed fallback's playText
	// stores and clears its own in the meantime — playText clears
	// unconditionally, CAS is the stricter form of the same clear).
	gctx, cancel := context.WithCancel(ctx)
	s.playCancel.Store(&cancel)
	defer func() {
		s.playCancel.CompareAndSwap(&cancel, nil)
		cancel()
	}()
	if pcm, err := loadAckPCM(cfg, "greet"); err == nil && len(pcm) > 0 {
		// EndReq re-check: a press landing before the registration above
		// existed (green paint / cfg read) left Action with nothing to
		// invoke, and gctx derives from s.ctx, so the clip would play in
		// full. If endReq is set by now, skip playback entirely — no
		// sayFixed, no holdEar — and fall through to blue + OpenFollow;
		// the next onBatch/poll closeButtons via endReq. The deferred
		// CAS+cancel clears the registration on the way out.
		if !s.endReq.Load() {
			perr := s.playPCM(gctx, pcm)
			// Snapshot before the deferred cancel() masks it.
			cancelled := gctx.Err() != nil
			if perr == nil {
				s.holdEar()
			} else if cancelled {
				// Button-cancelled mid-play: no sayFixed fallback, no
				// holdEar. Blue + OpenFollow still run; endReq closes
				// the session on the next onBatch/poll (closeButton).
			} else {
				logf("turn: greet clip: %v", perr)
				// Pending button-close suppresses fallback speech; holdEar
				// stays so no echo window opens.
				if !s.endReq.Load() {
					s.sayFixed(v2session.ListeningLine)
				}
				s.holdEar()
			}
		}
	} else {
		// Pending button-close suppresses fallback speech; holdEar
		// stays so no echo window opens.
		if !s.endReq.Load() {
			s.sayFixed(v2session.ListeningLine)
		}
		s.holdEar()
	}
	paint(s.ring, 0, 80, 180)
	s.turnMu.Lock()
	s.sm.OpenFollow()
	s.turnMu.Unlock()
}

func (s *session) begin(mono []byte, lin float64) {
	button := s.button.Swap(false)
	woke := s.wake.Swap(false)
	if (!button && !woke) || s.playing.Load() || s.capturing.Load() {
		return
	}
	if woke && !button && s.hooks.Follow.Enabled {
		// Instant greet: play before any capture, VAD, or machine setup.
		// Do not call sm.Wake here — OpenFollow (in beginWakeGreet) sets
		// FollowUp+deadline from Idle; sm.Wake(true) would set Listening
		// first and then be overridden.
		s.inSession.Store(true)
		s.beginWakeGreet()
		return
	}
	drop := 0
	if woke && !button {
		drop = wakeTailBytes
	}
	vad, err := newVAD()
	if err != nil {
		vad = nil
		if !s.vadMiss {
			s.vadMiss = true
			logf("turn: speech gate: rms (%v)", err)
		}
	}
	if s.hooks.Follow.Enabled {
		s.inSession.Store(true)
		s.turnMu.Lock()
		s.sm.Wake(true)
		s.turnMu.Unlock()
	}
	s.mach = machine{lin: lin, dropLeft: drop, vad: vad, start: time.Now()}
	s.capturing.Store(true)
	paint(s.ring, 0, 80, 180)
	s.feedCapture(mono, lin)
}

func (s *session) feedCapture(mono []byte, lin float64) {
	if s.ring != nil && s.ring.IsMuted() {
		s.capturing.Store(false)
		s.mach = machine{}
		s.idle()
		return
	}
	s.mach.lin = lin
	done, utt := s.mach.push(mono, time.Now())
	if !done {
		return
	}
	s.mach = machine{}
	if s.ring != nil && s.ring.IsMuted() {
		s.capturing.Store(false)
		s.idle()
		return
	}
	if len(utt) == 0 {
		s.capturing.Store(false)
		s.inSession.Store(false)
		s.idle()
		return
	}
	s.speak(utt)
	s.capturing.Store(false)
}

func (s *session) speak(utt []byte) {
	s.capturing.Store(false)
	cfg := applyDefaults(s.cfg())
	logf("turn: model %s", cfg.Model)
	if cfg.Token == "" {
		logf("turn: no token")
		// Loop goroutine: the 2 s error hold must not park the mic (§2.6.9).
		s.errorLEDAsync()
		return
	}
	// UtteranceEnded stays here, on the loop goroutine, before the
	// goroutine starts: respond's markSpeaking expects Processing.
	// turnBusy is false here, so no turn goroutine can be inside
	// markSpeaking; the lock keeps the "every s.sm access holds turnMu"
	// rule free of exceptions to remember (§2.6.10).
	//
	// The turnGen snapshot is taken HERE, under the same lock, before the
	// go-launch: a barge landing between launch and the goroutine's own
	// Load would bump the generation and the new Load would read the NEW
	// gen, passing the stale check and running holdEar/afterSpeak on the
	// barge's capture (Debugger BUG #1a). Snapshotting before launch means
	// any barge after this point makes gen stale, as intended.
	s.turnMu.Lock()
	follow := s.hooks.Follow.Enabled && s.sm.State == v2session.Listening
	if follow {
		_ = s.sm.UtteranceEnded()
	}
	gen := s.turnGen.Load()
	s.turnMu.Unlock()
	paint(s.ring, 180, 120, 0)
	s.turnBusy.Store(true)
	go s.turn(cfg, WAV(utt), gen)
}

// turn runs one reply off the loop goroutine, so onBatch keeps draining the
// mic while Decide, exchangeSay and Play run. It holds turnMu only for the
// teardown, never across respond. gen is the turnGen snapshot speak took
// before launching this goroutine; the generation-guarded clear below
// prevents a superseded turn's exit from wiping a successor's turnBusy
// (Debugger BUG #1b).
func (s *session) turn(cfg Config, wav []byte, gen uint64) {
	defer func() {
		if s.turnGen.Load() == gen {
			s.turnBusy.Store(false)
		}
	}()
	end := s.respond(cfg, wav)
	s.turnMu.Lock()
	stale := s.turnGen.Load() != gen
	s.turnMu.Unlock()
	if stale {
		// A barge-in or a button close already took the session over.
		return
	}
	s.holdEar() // takes turnMu itself
	if !s.hooks.Follow.Enabled {
		s.turnMu.Lock()
		s.idle()
		s.turnMu.Unlock()
		return
	}
	s.afterSpeak(end)
}

// Action starts a turn, or ends an open follow-up session. The button calls it.
func Action(ctx context.Context) {
	s := current.Load()
	if s != nil && s.inSession.Load() {
		s.endReq.Store(true)
		if p := s.playCancel.Load(); p != nil {
			(*p)()
		}
		return
	}
	Trigger(ctx)
}

func (s *session) ensureWake(cfg Config) {
	if s.scorer != nil && s.scorerModel == cfg.WakeModel {
		s.scorer.SetThreshold(cfg.WakeThr)
		return
	}
	if s.scorer == nil && s.failModel == cfg.WakeModel {
		return
	}
	if s.scorer != nil {
		s.scorer.Close()
		s.scorer = nil
	}
	sc, err := openWake(cfg.WakeModel, cfg.WakeThr, s.onCross)
	if err != nil {
		logf("turn: wake model: %v", err)
		s.failModel = cfg.WakeModel
		s.scorerModel = ""
		// Loop goroutine, possibly on an idle batch: the 2 s hold must
		// not park the mic (§2.6.9).
		s.errorLEDAsync()
		return
	}
	s.failModel = ""
	s.scorer = sc
	s.scorerModel = cfg.WakeModel
}

func (s *session) feedScore(mono []byte) {
	if s.scorer == nil || len(mono) == 0 {
		return
	}
	s.score = append(s.score, mono...)
	for len(s.score) >= scoreBytes {
		chunk := make([]byte, scoreBytes)
		copy(chunk, s.score[:scoreBytes])
		s.score = append([]byte(nil), s.score[scoreBytes:]...)
		s.scorer.PushBytes(chunk)
	}
}

func (s *session) idle() {
	if s.ring == nil {
		return
	}
	if s.ring.IsMuted() {
		s.ring.RestoreMuteRing()
		return
	}
	_ = s.ring.PaintSolid(0, 0, 0)
}

func (s *session) errorLED() {
	// The synchronous paint runs on the turn goroutine today, but errorMu
	// exists so two paints can never interleave — a synchronous one and an
	// async one must queue, not race (§2.6.9, BUG #6). Nothing here blocks
	// on anything but the hold timer.
	s.errorMu.Lock()
	defer s.errorMu.Unlock()
	if s.ring == nil {
		return
	}
	_ = s.ring.PaintSolid(180, 0, 0)
	timer := time.NewTimer(errorLEDHold)
	select {
	case <-s.ctx.Done():
		timer.Stop()
	case <-timer.C:
	}
	if s.ring.IsMuted() {
		s.ring.RestoreMuteRing()
		return
	}
	_ = s.ring.PaintSolid(0, 0, 0)
}

// errorLEDAsync paints the failure ring without blocking the caller. Two
// calls must not interleave their paints, and a stale call must not black
// out a ring that a newer turn has already repainted — so it serialises on
// errorMu and skips the restore when turnGen moved while it slept.
func (s *session) errorLEDAsync() {
	go func() {
		s.errorMu.Lock()
		defer s.errorMu.Unlock()
		if s.ring == nil {
			return
		}
		gen := s.turnGen.Load()
		_ = s.ring.PaintSolid(180, 0, 0)
		timer := time.NewTimer(errorLEDHold)
		select {
		case <-s.ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if s.turnGen.Load() != gen {
			return // a newer turn repainted during the hold; do not blank it
		}
		if s.ring.IsMuted() {
			s.ring.RestoreMuteRing()
			return
		}
		_ = s.ring.PaintSolid(0, 0, 0)
	}()
}

func paint(ring Ring, r, g, b uint8) {
	if ring == nil || ring.IsMuted() {
		return
	}
	_ = ring.PaintSolid(r, g, b)
}
