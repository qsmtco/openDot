package speaker

import "testing"

func TestCueStateTokenLifecycleAndNonClobberStop(t *testing.T) {
	var cs cueState
	if cs.active(0) || cs.active(1) {
		t.Fatal("fresh cueState reported active")
	}

	tok1 := cs.arm([]float64{1000, -1000, 500})
	if !cs.active(tok1) {
		t.Fatal("tok1 should be active right after arm")
	}

	// Mix 2 stereo frames (8 bytes) -> 1 sample remains.
	period := make([]byte, 8)
	if mixed := cs.mix(period); mixed == nil {
		t.Fatal("expected mixed output")
	}
	if !cs.active(tok1) {
		t.Fatal("tok1 should still have 1 frame remaining")
	}

	// A newer cue (e.g. wake CueStart) supersedes tok1; stopping tok1 must NOT
	// silence tok2.
	tok2 := cs.arm([]float64{2000, 2000})
	if cs.active(tok1) {
		t.Fatal("tok1 must be inactive once superseded by tok2")
	}
	cs.stop(tok1)
	if !cs.active(tok2) {
		t.Fatal("stop(tok1) clobbered newer tok2")
	}

	// Stopping tok2 directly clears it cleanly.
	cs.stop(tok2)
	if cs.active(tok2) {
		t.Fatal("tok2 still active after stop(tok2)")
	}
}
