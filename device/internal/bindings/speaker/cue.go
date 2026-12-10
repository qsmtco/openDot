//go:build server

package speaker

// One-shot audible cues, mixed into the ALSA write path.
//
// A cue is not a stream: it has no prime gate, no EOS, no underrun accounting
// and no flush semantics, because it is device-generated audio mixed AFTER the
// output chain and software volume, so its level is its own whatever the user's
// volume, and the sum saturates rather than wraps if it lands on loud audio.

// PlayCue arms a one-shot cue, replacing any still playing.
func (p *PcmSpeaker) PlayCue(samples []float64) {
	_ = p.cue.arm(samples)
}

// PlayCueToken arms a one-shot cue and returns its sequence token so a
// multi-part announcement can detect completion or cancel itself without
// clobbering a newer wake/volume cue that superseded it.
func (p *PcmSpeaker) PlayCueToken(samples []float64) uint64 {
	return p.cue.arm(samples)
}

// CueActive reports whether token's buffer is still draining through ALSA.
func (p *PcmSpeaker) CueActive(token uint64) bool {
	return p.cue.active(token)
}

// StopCue silences token if and only if no newer cue has replaced it.
func (p *PcmSpeaker) StopCue(token uint64) {
	p.cue.stop(token)
}

// mixCue sums any in-flight cue into a copy of one period and returns it, or
// nil when no cue is playing, so the idle path costs one lock and no copy.
func (p *PcmSpeaker) mixCue(out []byte) []byte {
	return p.cue.mix(out)
}
