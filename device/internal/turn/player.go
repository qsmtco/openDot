package turn

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"sync/atomic"
	"time"
)

// pcm16RateHz is the inferred rate of OpenRouter pcm16 replies.
// INFERRED. Confirmed only by the duration check in the voice spec, which
// needs a speaker and a reply longer than two seconds. Nothing else embeds
// this number: playback math goes through this constant.
const pcm16RateHz = 24000

// periodBytes is one mono S16 period at 48 kHz: 2048 frames × 2 bytes.
const periodBytes = 4096

const (
	replyMaxSeconds = 60
	replyMaxBytes   = 8 << 20
)

// maxDecodedPCM is 60s of pcm16 at pcm16RateHz, or 8 MiB, whichever is smaller.
func maxDecodedPCM() int {
	n := pcm16RateHz * 2 * replyMaxSeconds
	if n > replyMaxBytes || n < 0 {
		return replyMaxBytes
	}
	return n
}

// replyDeaf is how long the microphone is ignored after a reply has been
// handed to the speaker. The listen loop is blocked while Play queues audio,
// so the mic channel is holding that reply when the loop resumes. Opening
// follow-up on those batches makes the Dot answer itself.
const replyDeaf = 700 * time.Millisecond

// Play drains decoded pcm16, resamples  pcm16RateHz to 48 kHz, and queues
// 4096-byte periods. The first successful PumpPeriod sets playing and calls
// OnReplyStarted before any later period. A nil sink is ignored. Flush and
// PumpMusic are not called. Play does not return until the queued audio has
// had time to leave the speaker buffer; the caller then ignores the mic for
// replyDeaf so the buffered echo is not a new turn.
func Play(ctx context.Context, spk Speaker, sink Sink, ring Ring, playing *atomic.Bool, wav []byte, src *decoder) (hadAudio bool, err error) {
	defer src.Close()
	var (
		rs         resampler
		pending    []byte
		transcript string
		decoded    int
		started    bool
		capped     bool
		clock      replyClock
		closed     bool
	)
	defer func() {
		clock.wait(ctx, &hadAudio)
		playing.Store(false) // after the queued audio drained — the speaker is
		// silent now; clearing earlier reopens the tail
		// window (audit r1 BUG #2)
		if !closed && ctx.Err() != nil {
			spk.EndStream() // release Flush's discard-until-EOS
		}
	}()
	limit := maxDecodedPCM()
	for {
		pcm, piece, nerr := src.Next()
		transcript += piece
		if len(pcm) > 0 && !capped {
			room := limit - decoded
			if room <= 0 {
				capped = true
			} else if len(pcm) > room {
				pcm = pcm[:room]
				capped = true
			}
			decoded += len(pcm)
			pending = append(pending, rs.push(pcm, false)...)
		}
		for len(pending) >= periodBytes {
			if err := clock.pump(spk, sink, ring, playing, wav, pending[:periodBytes], &transcript, &started, &hadAudio); err != nil {
				spk.EndStream()
				closed = true
				finishSink(sink, transcript, hadAudio)
				return hadAudio, err
			}
			pending = pending[periodBytes:]
		}
		if nerr == io.EOF || capped {
			pending = append(pending, rs.push(nil, true)...)
			break
		}
		if nerr != nil {
			if hadAudio {
				spk.EndStream()
				closed = true
				finishSink(sink, transcript, true)
			}
			return hadAudio, nerr
		}
	}
	if len(pending) > 0 {
		tail := make([]byte, periodBytes)
		copy(tail, pending)
		if err := clock.pump(spk, sink, ring, playing, wav, tail, &transcript, &started, &hadAudio); err != nil {
			spk.EndStream()
			closed = true
			finishSink(sink, transcript, hadAudio)
			return hadAudio, err
		}
	}
	if !hadAudio {
		return false, errNoAudio
	}
	spk.EndStream()
	closed = true
	finishSink(sink, transcript, true)
	return true, nil
}

// replyClock is the audio handed to the speaker, timed from the first period.
type replyClock struct {
	first  time.Time
	queued int
}

func (c *replyClock) pump(spk Speaker, sink Sink, ring Ring, playing *atomic.Bool, wav []byte, period []byte, transcript *string, started *bool, hadAudio *bool) error {
	if c.first.IsZero() {
		c.first = time.Now()
	}
	if err := pumpOne(spk, sink, ring, playing, wav, period, transcript, started, hadAudio); err != nil {
		return err
	}
	c.queued += len(period)
	return nil
}

// wait blocks until the queued 48 kHz mono audio can have finished playing.
// A speaker that accepts periods without blocking would otherwise return while
// the reply is still coming out of the box.
func (c replyClock) wait(ctx context.Context, hadAudio *bool) {
	if hadAudio == nil || !*hadAudio || c.first.IsZero() || c.queued <= 0 {
		return
	}
	d := time.Duration(c.queued/2) * time.Second / 48000
	remain := d - time.Since(c.first)
	if remain <= 0 {
		return
	}
	t := time.NewTimer(remain)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func pumpOne(spk Speaker, sink Sink, ring Ring, playing *atomic.Bool, wav []byte, period []byte, transcript *string, started *bool, hadAudio *bool) error {
	if err := spk.PumpPeriod(period); err != nil {
		return err
	}
	*hadAudio = true
	if !*started {
		*started = true
		playing.Store(true)
		paint(ring, 0, 140, 40)
		if sink != nil {
			sink.OnReplyStarted(wav, *transcript)
		}
	}
	return nil
}

func finishSink(sink Sink, transcript string, hadAudio bool) {
	if sink != nil {
		sink.OnReplyFinished(transcript, hadAudio)
	}
}

// Upsampling pcm16 to 48 kHz, 2:1, through an anti-imaging filter.
//
// It used to write each sample and then the rounded mean of it and the next
// one: linear interpolation, which is a low-pass in name only. Measured on a
// real OpenRouter reply, the 12-24 kHz band of that output held 0.00186 of
// total energy against 0.00004 for a clean upsample — 45x the imaging — and
// it is heard as a static hiss over the voice.
//
// This is a 96-tap windowed-sinc low-pass (Blackman), split into its two
// polyphase branches, one per output phase. Each branch is normalised to sum
// to 1 on its own, so both phases pass DC at exactly unity: that is what keeps
// a steady signal steady instead of rippling at the output rate. The corner is
// 11 kHz, below the 12 kHz a 24 kHz input can occupy, so the images that fold
// back from zero-stuffing are suppressed rather than passed.
//
// Both phases are causal — they read x[n] and older — because the prototype
// has an even number of taps, which puts its peak between taps and gives the
// two branches matching group delay. So nothing has to look ahead, and the
// output is exactly 2N samples for N in, however the stream is chunked.
const (
	// upsampleTaps is per phase: 48 taps each, 96 in the prototype.
	upsampleTaps = 48
	// upsampleCutoff is the corner as a fraction of the INPUT rate, so
	// 11/24 * 24 kHz = 11 kHz.
	upsampleCutoff = 11.0 / 24.0
)

// upsampleCoef holds the two polyphase banks. Built once at startup, not per
// period: 96 multiply-adds per input sample is nothing, but evaluating sinc
// and two cosines in the playback loop would not be.
var upsampleCoef = upsampleCoefficients()

// upsampleCoefficients designs ONE linear-phase low-pass at the OUTPUT rate and
// splits it by parity, which is what an upsample-by-2 needs:
//
//	stuff zeros between input samples, then convolve. Output 2n sees the even
//	taps of the kernel, output 2n+1 the odd ones, and both are samples of the
//	same continuous response — so the two branches share a group delay and
//	neither leads the other.
//
// The kernel is centred at tap 47.5, so its peak lands on the input sample 24
// positions back: the filter is causal, and that half-tap centre is what puts
// the peak BETWEEN taps, which is what gives the two branches equal delay.
//
// Each branch is then normalised to sum to 1 on its own. That is not tidying:
// a low-pass of this cutoff sums to about 0.5 over the even taps and 0.5 over
// the odd ones, so without it every output would come out at half level — and
// normalising the kernel ONCE instead of per branch would leave phase 1 at the
// wrong gain, which is exactly the ripple this is meant to avoid.
func upsampleCoefficients() [2][upsampleTaps]float64 {
	const length = 2 * upsampleTaps
	const center = float64(length-1) / 2 // 47.5: between taps, on purpose
	// Corner as a fraction of the OUTPUT rate: 11 kHz of 48 kHz.
	const cutoff = upsampleCutoff / 2
	h := make([]float64, length)
	for m := 0; m < length; m++ {
		// t is never 0: the centre sits at 47.5, between two taps.
		t := float64(m) - center // output samples from the centre
		u := 2 * math.Pi * cutoff * t
		sinc := math.Sin(u) / u
		// Blackman: 1 at the centre, 0 at the rim, which is what makes the
		// truncation stop ringing.
		w := 0.42 + 0.5*math.Cos(math.Pi*t/center) +
			0.08*math.Cos(2*math.Pi*t/center)
		h[m] = 2 * cutoff * sinc * w
	}
	var banks [2][upsampleTaps]float64
	for p := range banks {
		var sum float64
		for k := range banks[p] {
			banks[p][k] = h[2*k+p]
			sum += banks[p][k]
		}
		for k := range banks[p] {
			banks[p][k] /= sum
		}
	}
	return banks
}

// resampler expands pcm16 to 48 kHz through the filter above. It is stateful
// across push calls: the filter history, one held sample and a stray odd byte
// all survive a chunk boundary, so Play may cut the stream anywhere. The last
// sample is followed by a copy of itself, which happens on push(nil, true), so
// the stream ends on a flat pair rather than mid-interpolation.
type resampler struct {
	hold    int16
	holding bool
	odd     byte
	hasOdd  bool
	hist    [upsampleTaps]int16 // x[n-1] back to x[n-upsampleTaps]
	pos     int                 // next slot to write in hist
	valid   int                 // entries in hist, saturating
}

func (r *resampler) push(pcm []byte, end bool) []byte {
	if r.hasOdd && len(pcm) > 0 {
		pcm = append([]byte{r.odd}, pcm...)
		r.hasOdd = false
	}
	if len(pcm)%2 == 1 {
		r.odd = pcm[len(pcm)-1]
		r.hasOdd = true
		pcm = pcm[:len(pcm)-1]
	}
	samples := make([]int16, 0, len(pcm)/2+1)
	if r.holding {
		samples = append(samples, r.hold)
		r.holding = false
	}
	for i := 0; i+2 <= len(pcm); i += 2 {
		samples = append(samples, int16(binary.LittleEndian.Uint16(pcm[i:])))
	}
	// Hold the newest sample back while more may follow: its pair is emitted
	// when the next chunk arrives, or flat if this turns out to be the end.
	if !end && len(samples) > 0 {
		r.hold = samples[len(samples)-1]
		r.holding = true
		samples = samples[:len(samples)-1]
	}
	out := make([]byte, 0, 4*len(samples))
	for i, s := range samples {
		// Both phases before remember, which would otherwise make x[n] read
		// as its own predecessor.
		even := toI16(r.phase(0, s))
		odd := toI16(r.phase(1, s))
		r.remember(s)
		out = putI16(out, even)
		if end && i == len(samples)-1 {
			// Close the stream on a copy of its last sample, as the linear
			// interpolator did: the pair is flat instead of half-interpolated.
			out = putI16(out, even)
			break
		}
		out = putI16(out, odd)
	}
	return out
}

// phase evaluates the filter at output phase p for input sample s: p=0 lands
// on the sample, p=1 halfway before it. Only x[n] and older contribute.
func (r *resampler) phase(p int, s int16) float64 {
	sum := upsampleCoef[p][0] * float64(s)
	for k := 1; k <= r.valid && k < upsampleTaps; k++ {
		sum += upsampleCoef[p][k] * float64(r.hist[(r.pos-k+upsampleTaps)%upsampleTaps])
	}
	return sum
}

// remember takes s as the newest input sample in the filter history.
func (r *resampler) remember(s int16) {
	r.hist[r.pos] = s
	r.pos = (r.pos + 1) % upsampleTaps
	if r.valid < upsampleTaps {
		r.valid++
	}
}

// toI16 rounds a filtered value back to a sample, clamping rather than
// wrapping: filter overshoot must not come out as a click of the opposite
// sign.
func toI16(v float64) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(math.Round(v))
}

func putI16(dst []byte, s int16) []byte {
	var buf [2]byte
	binary.LittleEndian.PutUint16(buf[:], uint16(s))
	return append(dst, buf[:]...)
}

// ResamplePCM converts a complete pcm16 buffer to 48 kHz mono S16.
// Used by tests and by anything that already holds the whole reply.
func ResamplePCM(pcm []byte) []byte {
	var r resampler
	return append(r.push(pcm, false), r.push(nil, true)...)
}

// Hold is how long the error colour stays on the ring.
var errorLEDHold = 2 * time.Second
