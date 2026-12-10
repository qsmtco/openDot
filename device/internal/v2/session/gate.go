package session

import "time"

// Gate decides whether sound is speech addressed to the Dot. A continuation
// needs about 300ms above the adaptive noise floor with a stable beam angle.
// Anything less does not count, which keeps a television from holding the mic open.
type Gate struct {
	Noise   float64
	run     time.Duration
	angle   float64
	haveAng bool
}

const (
	gateNeed     = 300 * time.Millisecond
	gateAngleDeg = 25.0
	gateMinRMS   = 0.02
)

// Push reports whether this chunk completes an accepted utterance.
// rms is linear amplitude. angle is the beamformer direction in degrees.
// dt is the duration of this chunk. A non-positive dt does not count as speech.
func (g *Gate) Push(rms, angle float64, dt time.Duration) bool {
	if g.Noise <= 0 {
		g.Noise = 0.004
	}
	if dt <= 0 {
		return false
	}
	floor := g.Noise * 3
	if floor < gateMinRMS {
		floor = gateMinRMS
	}
	speech := rms >= floor
	stable := true
	if g.haveAng {
		d := angle - g.angle
		if d < 0 {
			d = -d
		}
		if d > 180 {
			d = 360 - d
		}
		stable = d <= gateAngleDeg
	}
	if !speech || !stable {
		g.adapt(rms, speech)
		g.run = 0
		g.angle = angle
		g.haveAng = true
		return false
	}
	g.angle = angle
	g.haveAng = true
	g.run += dt
	return g.run >= gateNeed
}

func (g *Gate) adapt(rms float64, speech bool) {
	if speech {
		return
	}
	if rms < 0 {
		rms = 0
	}
	g.Noise = 0.95*g.Noise + 0.05*rms
}

// Reset clears the sustained-speech run. The noise estimate is kept.
func (g *Gate) Reset() { g.run = 0 }
