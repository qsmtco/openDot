package turn

import (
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

// Play drains decoded pcm16, resamples  pcm16RateHz to 48 kHz, and queues
// 4096-byte periods. The first successful PumpPeriod sets playing and calls
// OnReplyStarted before any later period. A nil sink is ignored. Flush and
// PumpMusic are not called.
func Play(spk Speaker, sink Sink, ring Ring, playing *atomic.Bool, wav []byte, src *decoder) (hadAudio bool, err error) {
	defer src.Close()
	var (
		rs         resampler
		pending    []byte
		transcript string
		decoded    int
		started    bool
		capped     bool
	)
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
			if err := pumpOne(spk, sink, ring, playing, wav, pending[:periodBytes], &transcript, &started, &hadAudio); err != nil {
				spk.EndStream()
				finishSink(sink, transcript, hadAudio)
				playing.Store(false)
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
				finishSink(sink, transcript, true)
				playing.Store(false)
			}
			return hadAudio, nerr
		}
	}
	if len(pending) > 0 {
		tail := make([]byte, periodBytes)
		copy(tail, pending)
		if err := pumpOne(spk, sink, ring, playing, wav, tail, &transcript, &started, &hadAudio); err != nil {
			spk.EndStream()
			finishSink(sink, transcript, hadAudio)
			playing.Store(false)
			return hadAudio, err
		}
	}
	if !hadAudio {
		return false, errNoAudio
	}
	spk.EndStream()
	playing.Store(false)
	finishSink(sink, transcript, true)
	return true, nil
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

// resampler expands pcm16 to 48 kHz by writing each sample and then the
// rounded mean of that sample and the next one. The last sample is followed
// by a copy of itself, which happens on push(nil, true).
type resampler struct {
	hold    int16
	holding bool
	odd     byte
	hasOdd  bool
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
	n := len(pcm) / 2
	samples := make([]int16, 0, n+1)
	if r.holding {
		samples = append(samples, r.hold)
		r.holding = false
	}
	for i := 0; i < n; i++ {
		samples = append(samples, int16(binary.LittleEndian.Uint16(pcm[i*2:])))
	}
	var next int16
	var hasNext bool
	if !end && len(samples) > 0 {
		next = samples[len(samples)-1]
		hasNext = true
		samples = samples[:len(samples)-1]
	}
	if len(samples) == 0 {
		if hasNext {
			r.hold = next
			r.holding = true
		}
		return nil
	}
	out := make([]byte, 0, len(samples)*4)
	for i, s := range samples {
		var partner int16
		switch {
		case i+1 < len(samples):
			partner = mean16(s, samples[i+1])
		case hasNext:
			partner = mean16(s, next)
		default:
			partner = s
		}
		out = putI16(out, s)
		out = putI16(out, partner)
	}
	if hasNext {
		r.hold = next
		r.holding = true
	}
	return out
}

func mean16(a, b int16) int16 {
	m := math.Round((float64(a) + float64(b)) / 2)
	if m > math.MaxInt16 {
		return math.MaxInt16
	}
	if m < math.MinInt16 {
		return math.MinInt16
	}
	return int16(m)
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
