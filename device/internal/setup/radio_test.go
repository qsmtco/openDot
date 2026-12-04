package setup

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAPConfIsOpenOnChannelSix(t *testing.T) {
	got := APConf("openDot-cea6")
	for _, want := range []string{
		"ap_scan=2",
		"ssid=\"openDot-cea6\"",
		"mode=2",
		"frequency=2437",
		"key_mgmt=NONE",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

func TestBringAPWritesSModeThenSupplicant(t *testing.T) {
	dir := t.TempDir()
	conf := dir + "/setup-ap.conf"
	oldWrite, oldPause, oldCmd := writeRadio, pause, command
	oldMk, oldConf, oldSupp := mkdirAll, writeConf, supplicant
	t.Cleanup(func() {
		writeRadio, pause, command = oldWrite, oldPause, oldCmd
		mkdirAll, writeConf, supplicant = oldMk, oldConf, oldSupp
	})
	var wrote []string
	var cmds []string
	writeRadio = func(name string, data []byte, _ os.FileMode) error {
		wrote = append(wrote, name+"="+strings.TrimSpace(string(data)))
		return nil
	}
	pause = func(time.Duration) {}
	command = func(name string, args ...string) error {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return nil
	}
	mkdirAll = func(string, os.FileMode) error { return nil }
	writeConf = func(_ string, data []byte, _ os.FileMode) error {
		return os.WriteFile(conf, data, 0o600)
	}
	supplicant = func() string { return "/data/local/bin/wpa_supplicant" }
	if err := bringAP("openDot-cea6"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(wrote, ",") != "/dev/wmtWifi=0,/dev/wmtWifi=1,/dev/wmtWifi=S" {
		t.Fatalf("wmtWifi writes %v", wrote)
	}
	body, err := os.ReadFile(conf)
	if err != nil || !strings.Contains(string(body), "ap_scan=2") {
		t.Fatalf("conf %q %v", body, err)
	}
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, "link set lo up") || !strings.Contains(joined, "link set p2p0 up") {
		t.Fatalf("ip cmds:\n%s", joined)
	}
	if !strings.Contains(joined, "wpa_supplicant -i p2p0 -D nl80211") {
		t.Fatalf("supplicant:\n%s", joined)
	}
}

type memConn struct {
	in   chan memPkt
	out  []memPkt
	done chan struct{}
}

type memPkt struct {
	b    []byte
	addr net.Addr
}

func (m *memConn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case p := <-m.in:
		n := copy(b, p.b)
		return n, p.addr, nil
	case <-m.done:
		return 0, nil, net.ErrClosed
	}
}

func (m *memConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	m.out = append(m.out, memPkt{append([]byte(nil), b...), addr})
	return len(b), nil
}

func (m *memConn) Close() error {
	select {
	case <-m.done:
	default:
		close(m.done)
	}
	return nil
}
func (m *memConn) LocalAddr() net.Addr         { return &net.UDPAddr{} }
func (m *memConn) SetDeadline(time.Time) error { return nil }
func (m *memConn) SetReadDeadline(time.Time) error {
	return nil
}
func (m *memConn) SetWriteDeadline(time.Time) error { return nil }

func TestServeDHCPOffersOnBroadcast(t *testing.T) {
	mac := []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	pkt := make([]byte, 240)
	pkt[0], pkt[1], pkt[2] = 1, 1, 6
	copy(pkt[28:34], mac)
	pkt[10] = 0x80
	pkt[236], pkt[237], pkt[238], pkt[239] = 99, 130, 83, 99
	pkt = append(pkt, 53, 1, 1, 255)

	mc := &memConn{in: make(chan memPkt, 1), done: make(chan struct{})}
	mc.in <- memPkt{pkt, &net.UDPAddr{IP: net.IPv4zero, Port: 68}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ServeDHCP(ctx, mc, NewDHCP())
	}()
	deadline := time.Now().Add(time.Second)
	for len(mc.out) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	mc.Close()
	cancel()
	if len(mc.out) != 1 {
		t.Fatalf("replies %d", len(mc.out))
	}
	dest, ok := mc.out[0].addr.(*net.UDPAddr)
	if !ok || !dest.IP.Equal(net.IPv4(192, 168, 4, 255)) || dest.Port != 68 {
		t.Fatalf("dest %v", mc.out[0].addr)
	}
}
