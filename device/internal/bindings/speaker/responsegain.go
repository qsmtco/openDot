package speaker

import (
	"encoding/binary"
	"math"
	"sync/atomic"
)

// responseGain is the one relative gain for the voice plane. The requested
// value is written by the config callback and read by the ALSA goroutine; cur
// belongs to that goroutine and makes a live setting change a one-period ramp
// instead of a click.
//
// A boosted voice can exceed S16 before the later device volume brings it back
// into range. Response periods therefore use a float64 mix buffer and do not
// quantise until after mixing, output processing and device volume. Low stays
// on the historical S16 path and is bit-identical to today's behaviour.
type responseGain struct {
	target atomic.Uint64 // math.Float64bits of the requested linear gain
	cur    float64
}

type responsePeriod struct {
	owner        *responseGain
	volume       *softVolume
	volumeTarget float64
	start        float64
	requested    float64
	frames       int
}

func gainFromDB(db float64) float64 {
	if db <= 0 {
		return 1
	}
	return math.Pow(10, db/20)
}

// voiceHeadroomDB is a fixed pad on the voice plane, applied to the voice
// buffer on its way into the mix and independent of every setting a user can
// change: not the device volume (SetVolume and its law are untouched), not
// the music plane, and not the controller's own response gain, which stays
// exactly what it was asked for.
//
// Replies arrive at about -0.7 dBFS and a small driver turns that into grit
// long before the DAC clips, so the voice needs somewhere to sit. -3 dB is
// deliberately conservative: it is audible as headroom rather than as a
// quieter assistant.
const voiceHeadroomDB = -3.0

// voiceHeadroom is voiceHeadroomDB as a linear gain.
var voiceHeadroom = math.Pow(10, voiceHeadroomDB/20)

// applyVoiceHeadroom scales one stereo S16LE voice period in place by the
// fixed pad above.
//
// It is applied to the SAMPLE rather than folded into responseGain on purpose.
// responseGain caps its product with the device volume at unity (#636) and its
// "boosted" test is what sends a period down the float path; a sub-unity gain
// there would be capped away or would fall to the historical S16 mix, which
// never applies gains at all (Mix returns the voice buffer untouched when
// there is no music under it). Padding the voice plane itself holds on every
// path, including this fork's, which has no controller to set a gain.
func applyVoiceHeadroom(voice []byte) {
	for i := 0; i+2 <= len(voice); i += 2 {
		s := float64(int16(binary.LittleEndian.Uint16(voice[i:])))
		binary.LittleEndian.PutUint16(voice[i:], uint16(int16(math.Round(s*voiceHeadroom))))
	}
}

func (g *responseGain) setDB(db float64) {
	g.target.Store(math.Float64bits(gainFromDB(db)))
}

func (g *responseGain) requested() float64 {
	bits := g.target.Load()
	if bits == 0 {
		return 1 // safe zero-value: today's behaviour
	}
	return math.Float64frombits(bits)
}

func cappedResponseGain(requested, volume float64) float64 {
	if volume <= 0 {
		return requested
	}
	// Never below 1: under the stock-sound law the volume exceeds unity from
	// level 107, and the boost must then stop adding, not start cutting the voice.
	ceiling := max(1/volume, 1)
	if requested > ceiling {
		return ceiling
	}
	return requested
}

func (g *responseGain) begin(volume *softVolume, frames int, volumeTarget float64) responsePeriod {
	start := g.cur
	if start == 0 {
		start = 1
	}
	return responsePeriod{
		owner:        g,
		volume:       volume,
		volumeTarget: volumeTarget,
		start:        start,
		requested:    g.requested(),
		frames:       frames,
	}
}

func (p responsePeriod) gainAtFrame(frame int) float64 {
	if p.frames <= 0 {
		return cappedResponseGain(p.requested, p.volumeTarget)
	}
	candidate := p.start + (p.requested-p.start)*float64(frame+1)/float64(p.frames)
	volume := p.volume.gainAtFrame(frame, p.frames, p.volumeTarget)
	return cappedResponseGain(candidate, volume)
}

func (p responsePeriod) fillGains(dst []float64) {
	for i := 0; i < min(len(dst), p.frames); i++ {
		dst[i] = p.gainAtFrame(i)
	}
}

func (p responsePeriod) boosted(gains []float64) bool {
	for i := 0; i < min(len(gains), p.frames); i++ {
		if gains[i] > 1+1e-12 {
			return true
		}
	}
	return false
}

func (p responsePeriod) finish(gains []float64) {
	if n := min(len(gains), p.frames); n > 0 {
		p.owner.cur = gains[n-1]
	}
}

// settle takes the gain immediately while there is no voice to click. It is
// called on music-only and silent periods so a later response starts at the
// correct gain rather than fading from a stale one.
func (g *responseGain) settle(volume *softVolume) {
	g.cur = cappedResponseGain(g.requested(), volume.targetGain())
}
