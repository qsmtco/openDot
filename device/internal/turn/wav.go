package turn

import "encoding/binary"

// WAV prepends a 44-byte header to 16 kHz mono S16LE pcm. The pcm bytes are
// copied unchanged. There is no sample-rate conversion on the way out.
func WAV(pcmS16LE []byte) []byte {
	n := len(pcmS16LE)
	out := make([]byte, 44+n)
	copy(out[0:], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+n))
	copy(out[8:], "WAVE")
	copy(out[12:], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1)
	binary.LittleEndian.PutUint16(out[22:], 1)
	binary.LittleEndian.PutUint32(out[24:], 16000)
	binary.LittleEndian.PutUint32(out[28:], 32000)
	binary.LittleEndian.PutUint16(out[32:], 2)
	binary.LittleEndian.PutUint16(out[34:], 16)
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(n))
	copy(out[44:], pcmS16LE)
	return out
}
