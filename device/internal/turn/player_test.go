package turn

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memSpeaker struct {
	mu      sync.Mutex
	periods [][]byte
	flushed int
	failAt  int
	calls   atomic.Int32
}

func (m *memSpeaker) PumpPeriod(b []byte) error {
	n := m.calls.Add(1)
	if m.failAt > 0 && int(n) == m.failAt {
		return io.ErrClosedPipe
	}
	cp := append([]byte(nil), b...)
	m.mu.Lock()
	m.periods = append(m.periods, cp)
	m.mu.Unlock()
	return nil
}

func (m *memSpeaker) EndStream() {}

func (m *memSpeaker) Flush() { m.flushed++ }

// tonePCM renders n mono samples of a sine at freq Hz, in pcm16.
func tonePCM(n int, freq, amp float64) []byte {
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		s := int16(math.Round(amp * math.Sin(2*math.Pi*freq*float64(i)/pcm16RateHz)))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	return pcm
}

func pcmSamples(pcm []byte) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return out
}

// linearUpsample is the interpolator these tests exist to keep out: every
// sample followed by the plain mean of it and the next one. Its imaging is the
// defect (#RS03QR hiss), so the tests below compare the real resampler against
// this reference rather than only asserting properties in isolation.
func linearUpsample(pcm []byte) []byte {
	in := pcmSamples(pcm)
	out := make([]byte, 0, len(in)*4)
	for i, s := range in {
		partner := s
		if i+1 < len(in) {
			partner = int16(math.Round((float64(s) + float64(in[i+1])) / 2))
		}
		var buf [2]byte
		binary.LittleEndian.PutUint16(buf[:], uint16(s))
		out = append(out, buf[:]...)
		binary.LittleEndian.PutUint16(buf[:], uint16(partner))
		out = append(out, buf[:]...)
	}
	return out
}

// tonePower is the power of x at exactly freq Hz, by a single DFT bin divided
// by n. Used for ratios between two renderings of the same input, so the
// constant factor cancels. Single-bin rather than a sweep: a band summed over
// sampled bins can miss the very peak it is looking for.
func tonePower(x []int16, freq float64) float64 {
	if len(x) == 0 {
		return 0
	}
	var re, im float64
	w := 2 * math.Pi * freq / (2 * float64(pcm16RateHz))
	for i, s := range x {
		v := float64(s)
		re += v * math.Cos(w*float64(i))
		im -= v * math.Sin(w*float64(i))
	}
	return (re*re + im*im) / float64(len(x))
}

// rms is the amplitude of x, comparable between two different sample rates.
func rms(x []int16) float64 {
	if len(x) == 0 {
		return 0
	}
	var sum float64
	for _, s := range x {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(x)))
}

// Length is the contract Play depends on: it cuts the result into fixed
// 4096-byte periods, so a stream of N samples must yield exactly 2N.
func TestResampleDoublesRate(t *testing.T) {
	const n = 24000
	pcm := tonePCM(n, 1000, 8000)
	out := ResamplePCM(pcm)
	if len(out) != n*2*2 {
		t.Fatalf("output samples %d, want %d", len(out)/2, n*2)
	}

	// The tail is a flat pair, not a half-interpolated one: the last two
	// samples must both be the filtered last input sample.
	tail := pcmSamples(out)[n*2-2:]
	if tail[0] != tail[1] {
		t.Fatalf("tail %d,%d is not a flat pair", tail[0], tail[1])
	}

	// The same input pushed in arbitrary chunks must give the same bytes:
	// the filter history has to survive a push boundary.
	var r resampler
	var chunked []byte
	for off, chunk := 0, 1; off < len(pcm); chunk++ {
		end := off + chunk*997
		if end > len(pcm) {
			end = len(pcm)
		}
		chunked = append(chunked, r.push(pcm[off:end], false)...)
		off = end
	}
	chunked = append(chunked, r.push(nil, true)...)
	if string(chunked) != string(out) {
		t.Fatal("output depends on chunk boundaries")
	}
}

// A steady input must stay steady. Both polyphase branches being normalised to
// unity is what this pins: if they were not, a DC signal would come out
// rippling at 48 kHz, which is audible as a tone rather than as a level.
func TestResampleKeepsDCSteady(t *testing.T) {
	const dc, n = 5000, 4096
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(dc))
	}
	out := pcmSamples(ResamplePCM(pcm))
	// The filter has to fill its history from a zeroed start, so the first
	// ~48 input samples ramp up. Skip past that before asserting.
	for i, s := range out[256:] {
		if s < dc-1 || s > dc+1 {
			t.Fatalf("sample %d came out %d, want %d", i+256, s, dc)
		}
	}
}

// The filter must be transparent in its passband: a 1 kHz tone keeps its
// frequency and its level (within 6 dB) instead of being shaped or lost.
func TestResampleKeepsToneFrequencyAndLevel(t *testing.T) {
	const n = 24000
	pcm := tonePCM(n, 1000, 8000)
	out := pcmSamples(ResamplePCM(pcm))

	// Skip the filter's start-up transient before measuring.
	const skip = 256
	got, want := out[skip:], pcmSamples(pcm)[skip:]

	// The 1 kHz component must dominate: at 1 kHz the output must hold far
	// more energy than at 2 kHz, which is what "kept its frequency" means.
	at1k, at2k := tonePower(got, 1000), tonePower(got, 2000)
	if at1k < 100*at2k {
		t.Fatalf("1 kHz power %.1f vs 2 kHz %.1f: the tone did not survive", at1k, at2k)
	}
	// And its amplitude is unchanged, measured as RMS so the rate cancels.
	ratio := rms(got) / rms(want)
	if ratio < 0.5 || ratio > 2 {
		t.Fatalf("1 kHz level changed by %.2fx, want unity within 6 dB", ratio)
	}
}

// The defect itself: a 9 kHz tone leaves the linear interpolator with an image
// at 15 kHz (24k - f), and that image is the static hiss. This fails against
// the old interpolator, where the image is as strong as the tone.
func TestResampleSuppressesImaging(t *testing.T) {
	const n = 24000
	pcm := tonePCM(n, 9000, 8000)
	const skip = 256

	// The image of a 9 kHz tone sits at 24k-9k = 15 kHz, inside the output's
	// range and outside what a 24 kHz input can legitimately contain, so the
	// interpolator passes it and the filter must not.
	gotOut := pcmSamples(ResamplePCM(pcm))[skip:]
	oldOut := pcmSamples(linearUpsample(pcm))[skip:]
	gotTone, gotImage := tonePower(gotOut, 9000), tonePower(gotOut, 15000)
	oldTone, oldImage := tonePower(oldOut, 9000), tonePower(oldOut, 15000)
	if oldImage <= 0 || oldTone <= 0 {
		t.Fatal("reference interpolator has no image to compare against")
	}
	oldRatio, gotRatio := oldImage/oldTone, gotImage/gotTone
	if gotRatio > oldRatio/10 {
		t.Fatalf("image at 15 kHz is %.4f of the tone (linear interpolation: "+
			"%.4f): not suppressed", gotRatio, oldRatio)
	}
}

func TestPlayWaitsForQueuedAudio(t *testing.T) {
	const samples = 4800 // 200ms at 24 kHz, 200ms after the 2x resample
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], 1000)
	}
	start := time.Now()
	had, err := Play(context.Background(), &memSpeaker{}, nil, nil, new(atomic.Bool), WAV(nil), jsonAudio(pcm, "echo"))
	elapsed := time.Since(start)
	if err != nil || !had {
		t.Fatalf("play %v had %v", err, had)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("play returned in %s while 200ms was still queued", elapsed)
	}
}

// TestPlayingCoversTheDrainTail (SPEC-playback-self-barge §3.2, node R-12):
// `playing` must stay true for the whole drain — from the first pumped
// period until Play's deferred wait has slept the queued audio out. The
// mutant that restores an inline `playing.Store(false)` before wait
// clears the flag while the speaker is still audible, reopening the
// self-barge tail window. Poll-for-true bounds the setup (the flag is
// set by the first pumpOne, well before the wait); the 200ms queued
// audio gives the probe a wide, non-flaky window.
func TestPlayingCoversTheDrainTail(t *testing.T) {
	const samples = 4800 // 200ms at 24 kHz, 200ms after the 2x resample
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], 1000)
	}
	playing := new(atomic.Bool)
	done := make(chan struct{})
	var had bool
	var perr error
	go func() {
		defer close(done)
		had, perr = Play(context.Background(), &memSpeaker{}, nil, nil, playing, WAV(nil), jsonAudio(pcm, "echo"))
	}()
	// Poll for true: pumpOne sets the flag on the first period, which is
	// fast, but the poll keeps the test off a scheduling race.
	deadline := time.Now().Add(2 * time.Second)
	for !playing.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !playing.Load() {
		t.Fatal("playing never set: the probe below would prove nothing")
	}
	// Inside the drain tail now (wait is sleeping out ~200ms of queued
	// audio): the flag must still be true. The sleep lands mid-drain —
	// well past the pump phase (µs) and well inside the wait window
	// (~200ms), so a mutant clear-before-wait has long since fired and
	// this read cannot race it (audit r1 BUG #1: the bare re-read raced
	// pump-set vs defer-clear and could false-pass on a slow machine).
	time.Sleep(50 * time.Millisecond)
	if !playing.Load() {
		t.Fatal("playing cleared before the queued audio drained (inline clear? R-12)")
	}
	<-done
	if perr != nil || !had {
		t.Fatalf("play %v had %v", perr, had)
	}
	if playing.Load() {
		t.Fatal("playing still true after Play returned")
	}
}

// TestPlayReturnsOnCancelledCtx (node R-8): a barged turn must not sit parked
// for the queued audio's full duration. The same audio that holds the
// live-ctx Play for 200ms returns promptly when the ctx is already cancelled
// — wait's select takes the Done branch instead of sleeping it out.
func TestPlayReturnsOnCancelledCtx(t *testing.T) {
	const samples = 4800 // 200ms queued after the resample
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], 1000)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the barge landed before Play's teardown: wait must not sleep
	start := time.Now()
	had, err := Play(ctx, &memSpeaker{}, nil, nil, new(atomic.Bool), WAV(nil), jsonAudio(pcm, "echo"))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("cancelled play errored: %v", err)
	}
	if !had {
		t.Fatal("cancelled play lost its audio")
	}
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("cancelled play still slept %s for the queued audio", elapsed)
	}
}

// countingEndStreamSpeaker counts EndStream, so the cancelled-path contract
// (R-9) is observable: a cancelled Play MUST still call EndStream — Flush
// arms discard-until-EOS on the device, and without this EndStream the NEXT
// reply is swallowed.
type countingEndStreamSpeaker struct {
	memSpeaker
	ends atomic.Int32
}

func (c *countingEndStreamSpeaker) EndStream() { c.ends.Add(1) }

// TestCancelledPlayStillEndsStream (node R-9): a barged reply WITH audio
// queued leaves discard armed; the cancelled path must release it. The
// mutant that deletes the cancelled-path EndStream fails the zero here.
func TestCancelledPlayStillEndsStream(t *testing.T) {
	const samples = 4800
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], 1000)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: wait returns at once, teardown runs
	spk := &countingEndStreamSpeaker{}
	had, err := Play(ctx, spk, nil, nil, new(atomic.Bool), WAV(nil), jsonAudio(pcm, "echo"))
	if err != nil || !had {
		t.Fatalf("play %v had %v", err, had)
	}
	if spk.ends.Load() == 0 {
		t.Fatal("cancelled play never called EndStream: Flush's discard-until-EOS would swallow the next reply")
	}
	// The normal path still ends exactly once — no double-end.
	spk2 := &countingEndStreamSpeaker{}
	had, err = Play(context.Background(), spk2, nil, nil, new(atomic.Bool), WAV(nil), jsonAudio(pcm, "echo"))
	if err != nil || !had {
		t.Fatalf("normal play %v had %v", err, had)
	}
	if spk2.ends.Load() != 1 {
		t.Fatalf("normal play called EndStream %d times, want 1", spk2.ends.Load())
	}
}

func TestFollowUpIgnoresTheReplyBacklog(t *testing.T) {
	s := &session{hooks: Hooks{Follow: FollowCfg{Enabled: true}}}
	s.sm.OpenFollow()
	s.inSession.Store(true)
	s.holdEar()
	s.onBatch([]byte{0xff, 0x7f, 0xff, 0x7f})
	if s.capturing.Load() || s.sm.State.String() != "follow-up" {
		t.Fatalf("reply backlog started a turn: state %s capturing %v", s.sm.State, s.capturing.Load())
	}
}

func TestPlayPeriodsAre4096(t *testing.T) {
	const n = 24000
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		s := int16(1000 + i%50)
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	src := jsonAudio(pcm, "hello")
	spk := &memSpeaker{}
	had, err := Play(context.Background(), spk, nil, nil, new(atomic.Bool), WAV(nil), src)
	if err != nil || !had {
		t.Fatalf("play %v had %v", err, had)
	}
	want := ResamplePCM(pcm)
	var got []byte
	spk.mu.Lock()
	defer spk.mu.Unlock()
	if len(spk.periods) == 0 {
		t.Fatal("no periods")
	}
	for i, p := range spk.periods {
		if len(p) != periodBytes {
			t.Fatalf("period %d len %d", i, len(p))
		}
		got = append(got, p...)
	}
	if string(got[:len(want)]) != string(want) {
		t.Fatal("resampled audio mismatch")
	}
	for _, b := range got[len(want):] {
		if b != 0 {
			t.Fatal("tail was not zero padded")
		}
	}
	if spk.flushed != 0 {
		t.Fatal("Flush was called")
	}
}

func TestSinkDoesNotGateFirstPeriod(t *testing.T) {
	pcm := make([]byte, 4000*2)
	for i := 0; i < 4000; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(2000))
	}
	src := jsonAudio(pcm, "hi")
	spk := &memSpeaker{}
	entered := make(chan struct{})
	release := make(chan struct{})
	sink := &blockSink{entered: entered, release: release}
	done := make(chan error, 1)
	go func() {
		_, err := Play(context.Background(), spk, sink, nil, new(atomic.Bool), WAV(nil), src)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("sink was not called")
	}
	if spk.calls.Load() < 1 {
		t.Fatal("first PumpPeriod had not returned before the sink ran")
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("play did not finish")
	}
}

type blockSink struct {
	entered chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func (b *blockSink) NoteHeard(string)  {}
func (b *blockSink) NoteAnswer(string) {}

func (b *blockSink) OnReplyStarted([]byte, string) {
	if b.once.CompareAndSwap(false, true) {
		close(b.entered)
	}
	<-b.release
}

func (b *blockSink) OnReplyFinished(string, bool) {}
