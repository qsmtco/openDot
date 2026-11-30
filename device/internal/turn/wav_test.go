package turn

import (
	"encoding/binary"
	"testing"
)

func TestWAVHeaderAndPCM(t *testing.T) {
	pcm := []byte{0x01, 0x02, 0x03, 0x04, 0xff, 0x7f}
	got := WAV(pcm)
	if len(got) != 44+len(pcm) {
		t.Fatalf("len %d", len(got))
	}
	if string(got[0:4]) != "RIFF" || string(got[8:12]) != "WAVE" || string(got[12:16]) != "fmt " || string(got[36:40]) != "data" {
		t.Fatalf("markers %q", got[:44])
	}
	if binary.LittleEndian.Uint32(got[4:]) != uint32(36+len(pcm)) {
		t.Fatalf("riff size")
	}
	if binary.LittleEndian.Uint32(got[16:]) != 16 || binary.LittleEndian.Uint16(got[20:]) != 1 {
		t.Fatalf("fmt")
	}
	if binary.LittleEndian.Uint16(got[22:]) != 1 || binary.LittleEndian.Uint32(got[24:]) != 16000 {
		t.Fatalf("channels or rate")
	}
	if binary.LittleEndian.Uint32(got[28:]) != 32000 || binary.LittleEndian.Uint16(got[32:]) != 2 || binary.LittleEndian.Uint16(got[34:]) != 16 {
		t.Fatalf("byte rate or align")
	}
	if binary.LittleEndian.Uint32(got[40:]) != uint32(len(pcm)) {
		t.Fatalf("data len")
	}
	if string(got[44:]) != string(pcm) {
		t.Fatalf("pcm changed")
	}
}
