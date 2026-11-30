package setup

import (
	"bytes"
	"net"
	"testing"
)

func TestDiscoverGetsOfferInPool(t *testing.T) {
	mac := []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	pkt := make([]byte, 240)
	pkt[0], pkt[1], pkt[2] = 1, 1, 6
	pkt[4], pkt[5], pkt[6], pkt[7] = 1, 2, 3, 4
	copy(pkt[28:34], mac)
	pkt[236], pkt[237], pkt[238], pkt[239] = 99, 130, 83, 99
	pkt = append(pkt, 53, 1, 1, 255)

	d := NewDHCP()
	reply := d.Handle(pkt)
	if reply == nil {
		t.Fatal("no offer")
	}
	if reply[0] != 2 {
		t.Fatalf("op %d", reply[0])
	}
	ip := net.IP(reply[16:20])
	if !inPool(ip) {
		t.Fatalf("yiaddr %s", ip)
	}
	if got := dhcpOption(reply, 53); len(got) != 1 || got[0] != 2 {
		t.Fatalf("type %v", got)
	}
	if got := dhcpOption(reply, 54); !bytes.Equal(got, []byte{192, 168, 4, 1}) {
		t.Fatalf("server id %v", got)
	}
	if got := dhcpOption(reply, 3); !bytes.Equal(got, []byte{192, 168, 4, 1}) {
		t.Fatalf("router %v", got)
	}
	if got := dhcpOption(reply, 6); !bytes.Equal(got, []byte{192, 168, 4, 1}) {
		t.Fatalf("dns %v", got)
	}
	lease := dhcpOption(reply, 51)
	if len(lease) != 4 || lease[2] != 0x02 || lease[3] != 0x58 {
		t.Fatalf("lease %v", lease)
	}
}

func TestRequestAcksTheSameLease(t *testing.T) {
	mac := []byte{0x02, 0, 0, 0, 0, 9}
	disc := make([]byte, 240)
	disc[0], disc[1], disc[2] = 1, 1, 6
	copy(disc[28:34], mac)
	disc[236], disc[237], disc[238], disc[239] = 99, 130, 83, 99
	disc = append(disc, 53, 1, 1, 255)
	d := NewDHCP()
	offer := d.Handle(disc)
	req := make([]byte, 240)
	copy(req, disc[:240])
	req = append(req[:240], 53, 1, 3, 50, 4)
	req = append(req, offer[16:20]...)
	req = append(req, 255)
	ack := d.Handle(req)
	if ack == nil || dhcpOption(ack, 53)[0] != 5 {
		t.Fatalf("ack %v", ack)
	}
	if !net.IP(ack[16:20]).Equal(net.IP(offer[16:20])) {
		t.Fatal("ack changed the address")
	}
}

func TestShortPacketIsIgnored(t *testing.T) {
	if NewDHCP().Handle([]byte{1, 1, 6}) != nil {
		t.Fatal("short packet answered")
	}
}
