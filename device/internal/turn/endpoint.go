package turn

import (
	"encoding/binary"
	"math"
	"time"
)

const (
	wakeTailBytes = 7680 // 240 ms at 16 kHz mono S16, three 80 ms chunks
	scoreBytes    = 2560
	rmsFloor      = 0.004
	speechProb    = 0.5
)

// noSpeechTimeout and utterCap are the spec's 5s and 20s. Tests shorten them.
var (
	noSpeechTimeout = 5 * time.Second
	utterCap        = 20 * time.Second
)

// vadScorer is one capture's Silero stream. Nil means the RMS gate.
type vadScorer interface {
	Prob(samples []float32) (float32, error)
}

// machine endpoints one utterance. dropLeft bytes of mono are discarded
// before speech is considered (the wake tail). A button capture sets dropLeft
// to 0.
type machine struct {
	lin       float64
	dropLeft  int
	utt       []byte
	start     time.Time
	speechRun int
	quietRun  int
	opened    bool
	vad       vadScorer
	vadFailed bool
	vadLogged bool
}

func (m *machine) push(mono []byte, now time.Time) (done bool, utter []byte) {
	if m.start.IsZero() {
		m.start = now
	}
	if m.dropLeft > 0 {
		if len(mono) <= m.dropLeft {
			m.dropLeft -= len(mono)
			return false, nil
		}
		mono = mono[m.dropLeft:]
		m.dropLeft = 0
	}
	if len(mono) == 0 {
		if !m.opened && !m.start.IsZero() && now.Sub(m.start) >= noSpeechTimeout {
			return true, nil
		}
		return false, nil
	}
	m.utt = append(m.utt, mono...)
	speech := m.speech(mono)
	batchMs := len(mono) / 32
	if batchMs < 1 {
		batchMs = 1
	}
	need := (80 + batchMs - 1) / batchMs
	if need < 1 {
		need = 1
	}
	silenceMax := (600 + batchMs - 1) / batchMs
	if silenceMax < 1 {
		silenceMax = 1
	}
	if !m.opened {
		if speech {
			m.speechRun++
			if m.speechRun >= need {
				m.opened = true
				m.quietRun = 0
			}
		} else {
			m.speechRun = 0
		}
	} else if speech {
		m.quietRun = 0
	} else {
		m.quietRun++
		if m.quietRun >= silenceMax {
			return true, m.utt
		}
	}
	if audioDuration(m.utt) >= utterCap {
		if m.opened {
			return true, m.utt
		}
		return true, nil
	}
	if !m.opened && now.Sub(m.start) >= noSpeechTimeout {
		return true, nil
	}
	return false, nil
}

func (m *machine) speech(mono []byte) bool {
	if m.vad != nil && !m.vadFailed {
		p, err := m.vad.Prob(monoFloat(mono))
		if err != nil {
			m.vadFailed = true
			if !m.vadLogged {
				m.vadLogged = true
				logf("turn: vad: %v", err)
			}
		} else {
			return p >= speechProb
		}
	}
	return batchRMS(mono) >= rmsFloor*m.lin
}

func audioDuration(pcm []byte) time.Duration {
	ms := len(pcm) / 32
	return time.Duration(ms) * time.Millisecond
}

func batchRMS(mono []byte) float64 {
	n := len(mono) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		s := int16(binary.LittleEndian.Uint16(mono[i*2:]))
		f := float64(s) / 32768.0
		sum += f * f
	}
	return math.Sqrt(sum / float64(n))
}

func monoFloat(mono []byte) []float32 {
	n := len(mono) / 2
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		s := int16(binary.LittleEndian.Uint16(mono[i*2:]))
		out[i] = float32(s) / 32767
	}
	return out
}
