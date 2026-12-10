package speaker

import (
	"encoding/binary"
	"math"
	"sync"
)

type cueState struct {
	mu  sync.Mutex
	buf []float64 // remaining samples, S16 units
	pos int
	seq uint64

	// scratch holds the summed period. The mixer may hand back the SHARED
	// silencePeriod, which must never be written to.
	scratch []byte
}

func (c *cueState) arm(samples []float64) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	c.buf = samples
	c.pos = 0
	return c.seq
}

func (c *cueState) active(token uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token == 0 || c.seq != token {
		return false
	}
	return c.pos < len(c.buf)
}

func (c *cueState) stop(token uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != 0 && c.seq == token {
		c.buf = nil
		c.pos = 0
	}
}

func (c *cueState) mix(out []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()

	remaining := len(c.buf) - c.pos
	if remaining <= 0 {
		return nil
	}

	frames := len(out) / 4
	if cap(c.scratch) < len(out) {
		c.scratch = make([]byte, len(out))
	}
	buf := c.scratch[:len(out)]
	copy(buf, out)

	n := frames
	if remaining < n {
		n = remaining
	}
	for i := 0; i < n; i++ {
		v := c.buf[c.pos+i]
		// Both channels carry the same sample: the wire is mono and
		// PumpPeriod duplicates L=R, so a cue that landed on one channel
		// would be the only asymmetric thing on the path.
		for ch := 0; ch < 2; ch++ {
			off := i*4 + ch*2
			sum := float64(int16(binary.LittleEndian.Uint16(buf[off:]))) + v
			sum = math.Max(math.MinInt16, math.Min(math.MaxInt16, sum))
			binary.LittleEndian.PutUint16(buf[off:], uint16(int16(sum)))
		}
	}
	c.pos += n

	if c.pos >= len(c.buf) {
		c.buf, c.pos = nil, 0
	}
	return buf
}
