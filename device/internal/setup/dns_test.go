package setup

import "testing"

func TestDNSAnswersAWithDevice(t *testing.T) {
	q := dnsQuery("example.com", 1)
	ans := AnswerDNS(q)
	if ans == nil {
		t.Fatal("nil")
	}
	if ans[2]&0x80 == 0 {
		t.Fatal("not a response")
	}
	if ans[len(ans)-4] != 192 || ans[len(ans)-1] != 1 {
		t.Fatalf("addr %v", ans[len(ans)-4:])
	}
}

func TestDNSOtherTypeIsEmptyNOERROR(t *testing.T) {
	q := dnsQuery("example.com", 28)
	ans := AnswerDNS(q)
	if ans[3]&0x0f != 0 {
		t.Fatalf("rcode %d", ans[3]&0x0f)
	}
	if ans[6] != 0 || ans[7] != 0 {
		t.Fatal("unexpected answers")
	}
}

func dnsQuery(host string, typ uint16) []byte {
	pkt := []byte{0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, label := range splitDots(host) {
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, label...)
	}
	pkt = append(pkt, 0, byte(typ>>8), byte(typ), 0, 1)
	return pkt
}

func splitDots(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '.' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}
