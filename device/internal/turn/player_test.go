package turn

import (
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

func TestResampleDoublesRate(t *testing.T) {
	const n = 24000
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		s := int16(math.Round(8000 * math.Sin(2*math.Pi*float64(i)/100)))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	out := ResamplePCM(pcm)
	if len(out) != n*2*2 {
		t.Fatalf("output samples %d, want %d", len(out)/2, n*2)
	}
	in0 := int16(binary.LittleEndian.Uint16(pcm[0:]))
	in1 := int16(binary.LittleEndian.Uint16(pcm[2:]))
	if got := int16(binary.LittleEndian.Uint16(out[0:])); got != in0 {
		t.Fatalf("first sample %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(out[2:])); got != mean16(in0, in1) {
		t.Fatalf("interpolated %d", got)
	}
	last := int16(binary.LittleEndian.Uint16(pcm[len(pcm)-2:]))
	if got := int16(binary.LittleEndian.Uint16(out[len(out)-2:])); got != last {
		t.Fatalf("tail %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(out[len(out)-4:])); got != last {
		t.Fatalf("tail copy %d", got)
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
	had, err := Play(spk, nil, nil, new(atomic.Bool), WAV(nil), src)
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
		_, err := Play(spk, sink, nil, new(atomic.Bool), WAV(nil), src)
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

func (b *blockSink) OnReplyStarted([]byte, string) {
	if b.once.CompareAndSwap(false, true) {
		close(b.entered)
	}
	<-b.release
}

func (b *blockSink) OnReplyFinished(string, bool) {}
