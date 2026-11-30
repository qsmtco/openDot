package setup

import "encoding/binary"

// AnswerDNS replies to a setup-AP query. A and ANY names resolve to the
// device. Other types get an empty NOERROR. NXDOMAIN would send the phone
// away from the captive page.
func AnswerDNS(query []byte) []byte {
	if len(query) < 12 {
		return nil
	}
	name, typ, ok := dnsQuestion(query)
	if !ok || len(name) == 0 {
		return nil
	}
	out := append([]byte(nil), query...)
	out[2] |= 0x80 // QR
	out[3] &^= 0x0f
	if typ != 1 && typ != 255 {
		binary.BigEndian.PutUint16(out[6:8], 0)
		return out
	}
	binary.BigEndian.PutUint16(out[6:8], 1)
	// pointer to the question name at offset 12
	ans := []byte{0xc0, 0x0c, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c, 0x00, 0x04, 192, 168, 4, 1}
	return append(out, ans...)
}

func dnsQuestion(pkt []byte) (name string, typ uint16, ok bool) {
	i := 12
	var b []byte
	for i < len(pkt) {
		n := int(pkt[i])
		i++
		if n == 0 {
			break
		}
		if n&0xc0 != 0 || i+n > len(pkt) {
			return "", 0, false
		}
		if len(b) > 0 {
			b = append(b, '.')
		}
		b = append(b, pkt[i:i+n]...)
		i += n
	}
	if i+4 > len(pkt) {
		return "", 0, false
	}
	return string(b), binary.BigEndian.Uint16(pkt[i : i+2]), true
}
