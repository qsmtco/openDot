package turn

import (
	"encoding/binary"
	"testing"
	"time"
)

func pcmValue(samples int, v int16) []byte {
	b := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}

func TestWakeTailIsDropped(t *testing.T) {
	m := machine{lin: 1, dropLeft: 4}
	done, utt := m.push([]byte{1, 2, 3, 4, 5, 6}, time.Now())
	if done || utt != nil {
		t.Fatalf("done early %v %v", done, utt)
	}
	if string(m.utt) != string([]byte{5, 6}) {
		t.Fatalf("utt %v", m.utt)
	}
}

func TestNoSpeechDropsTheBuffer(t *testing.T) {
	prev := noSpeechTimeout
	noSpeechTimeout = time.Hour
	defer func() { noSpeechTimeout = prev }()
	m := machine{lin: 1, start: time.Now().Add(-2 * time.Hour)}
	quiet := pcmValue(1280, 0) // 80 ms, rms 0
	done, utt := m.push(quiet, time.Now())
	if !done || utt != nil {
		t.Fatalf("done %v utt %d", done, len(utt))
	}
}

func TestSpeechThenSilenceEnds(t *testing.T) {
	// 80 ms batches: one loud batch opens the gate, eight quiet batches end it.
	m := machine{lin: 1}
	loud := pcmValue(1280, 8000)
	done, _ := m.push(loud, time.Now())
	if done || !m.opened {
		t.Fatalf("opened %v done %v", m.opened, done)
	}
	quiet := pcmValue(1280, 0)
	var utt []byte
	for i := 0; i < 7; i++ {
		done, utt = m.push(quiet, time.Now())
		if done {
			t.Fatalf("ended on quiet batch %d", i)
		}
	}
	done, utt = m.push(quiet, time.Now())
	if !done || len(utt) == 0 {
		t.Fatalf("done %v len %d", done, len(utt))
	}
}

func TestRMSUsesGain(t *testing.T) {
	// 1000/32768 ≈ 0.0305. Above 0.004, below 0.004*15.85.
	mono := pcmValue(160, 1000)
	if !((&machine{lin: 1}).speech(mono)) {
		t.Fatal("unity gain should hear it")
	}
	if (&machine{lin: 15.85}).speech(mono) {
		t.Fatal("24 dB threshold should reject it")
	}
}

func TestSystemMessageOrder(t *testing.T) {
	got := systemText(Context{
		System:  "Be brief.",
		Summary: "We talked.",
		Facts:   []string{"shop opens at 11", "no onions"},
	})
	want := "Be brief.\n\nSummary:\nWe talked.\n\nFacts:\nshop opens at 11\nno onions"
	if got != want {
		t.Fatalf("%q", got)
	}
	off := contextFor(Config{System: "Be brief.", MemoryOn: false}, staticAsm{})
	if off.System != "Be brief." || off.Summary != "" || len(off.History) != 0 {
		t.Fatalf("memory off %+v", off)
	}
	none := contextFor(Config{System: "Be brief.", MemoryOn: true}, nil)
	if none.System != "Be brief." || len(none.History) != 0 {
		t.Fatalf("nil assembler %+v", none)
	}
}

type staticAsm struct{}

func (staticAsm) Assemble() Context {
	return Context{System: "from memory", History: []Turn{{Role: "user", Text: "yesterday"}}}
}

func TestAssemblerUsedWhenMemoryOn(t *testing.T) {
	got := contextFor(Config{System: "fallback", MemoryOn: true}, staticAsm{})
	if got.System != "from memory" || len(got.History) != 1 || got.History[0].Text != "yesterday" {
		t.Fatalf("%+v", got)
	}
}
