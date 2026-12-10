package mdns

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type recordedPacket struct {
	msg     *dns.Msg
	raw     []byte
	dst     *net.UDPAddr
	unicast bool
}

type fakePacketConn struct {
	rxCh chan rxPacket

	mu     sync.Mutex
	closed bool
	tx     []recordedPacket
}

func newFakePacketConn() *fakePacketConn {
	return &fakePacketConn{
		rxCh: make(chan rxPacket, 64),
	}
}

func (f *fakePacketConn) ReadPacket() ([]byte, *net.UDPAddr, error) {
	pkt, ok := <-f.rxCh
	if !ok {
		return nil, nil, errors.New("closed")
	}
	return pkt.payload, pkt.src, nil
}

func (f *fakePacketConn) SendMulticast(payload []byte) error {
	return f.record(payload, mdnsMulticastAddr, false)
}

func (f *fakePacketConn) SendUnicast(payload []byte, dst *net.UDPAddr) error {
	return f.record(payload, dst, true)
}

func (f *fakePacketConn) record(payload []byte, dst *net.UDPAddr, unicast bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return errors.New("closed")
	}
	cp := append([]byte(nil), payload...)
	var parsed *dns.Msg
	var m dns.Msg
	if err := m.Unpack(cp); err == nil {
		parsed = &m
	}
	f.tx = append(f.tx, recordedPacket{
		msg:     parsed,
		raw:     cp,
		dst:     dst,
		unicast: unicast,
	})
	return nil
}

func (f *fakePacketConn) Close() error {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		close(f.rxCh)
	}
	f.mu.Unlock()
	return nil
}

func (f *fakePacketConn) injectDNS(t *testing.T, m *dns.Msg, src *net.UDPAddr) {
	t.Helper()
	raw, err := m.Pack()
	if err != nil {
		t.Fatalf("pack dns: %v", err)
	}
	f.injectRaw(raw, src)
}

func (f *fakePacketConn) injectRaw(raw []byte, src *net.UDPAddr) {
	f.mu.Lock()
	closed := f.closed
	f.mu.Unlock()
	if closed {
		return
	}
	if src == nil {
		src = &net.UDPAddr{IP: net.IPv4(192, 168, 1, 200), Port: mdnsPort}
	}
	f.rxCh <- rxPacket{payload: append([]byte(nil), raw...), src: src}
}

func (f *fakePacketConn) snapshotTX() []recordedPacket {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedPacket, len(f.tx))
	copy(out, f.tx)
	return out
}

type fakeServiceReg struct {
	instance  string
	hostNoDot string
	ip        string
	port      int
	shutdowns int
	mu        sync.Mutex
}

func (r *fakeServiceReg) Shutdown() {
	r.mu.Lock()
	r.shutdowns++
	r.mu.Unlock()
}

func (r *fakeServiceReg) shutdownCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.shutdowns
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func writeTempMAC(t *testing.T, mac string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "address")
	if err := os.WriteFile(p, []byte(mac+"\n"), 0o644); err != nil {
		t.Fatalf("write mac: %v", err)
	}
	return p
}

func TestSuffixAndHostnameSelection(t *testing.T) {
	cases := []struct {
		in         string
		wantSuffix string
		wantUnique string
		wantInst   string
	}{
		{"fc:65:de:12:ce:a6", "cea6", "opendot-cea6.local", "openDot-cea6"},
		{"FC-65-DE-12-AB-09\n", "ab09", "opendot-ab09.local", "openDot-ab09"},
		{"", "0000", "opendot-0000.local", "openDot-0000"},
		{"zz:zz", "0000", "opendot-0000.local", "openDot-0000"},
		{"12:3g:45:6z", "0000", "opendot-0000.local", "openDot-0000"},
	}
	for _, tc := range cases {
		got := NormalizeSuffix(tc.in)
		if got != tc.wantSuffix {
			t.Fatalf("NormalizeSuffix(%q) = %q, want %q", tc.in, got, tc.wantSuffix)
		}
		if u := UniqueHostname(tc.in); u != tc.wantUnique {
			t.Fatalf("UniqueHostname(%q) = %q, want %q", tc.in, u, tc.wantUnique)
		}
		if inst := ServiceInstance(tc.in); inst != tc.wantInst {
			t.Fatalf("ServiceInstance(%q) = %q, want %q", tc.in, inst, tc.wantInst)
		}
	}

	missingPath := filepath.Join(t.TempDir(), "missing-mac")
	if got := ReadMACSuffix(missingPath); got != "0000" {
		t.Fatalf("ReadMACSuffix(missing) = %q, want 0000", got)
	}
}

func TestUsableStationIPv4RejectsInvalidAndHotspot(t *testing.T) {
	bad := []net.IP{
		nil,
		net.ParseIP("0.0.0.0"),
		net.ParseIP("127.0.0.1"),
		net.ParseIP("169.254.12.34"),
		net.ParseIP("224.0.0.251"),
		net.ParseIP("255.255.255.255"),
		net.ParseIP("192.168.4.1"), // setup hotspot address must never be advertised
		net.ParseIP("fe80::1"),
		net.ParseIP("2001:db8::5"),
	}
	for _, ip := range bad {
		if IsUsableStationIPv4(ip) {
			t.Fatalf("IsUsableStationIPv4(%v) = true, want false", ip)
		}
	}

	good := []net.IP{
		net.ParseIP("192.168.1.42"),
		net.ParseIP("192.168.4.25"), // client lease on a 192.168.4.0/24 home router is valid; only .1 hotspot self-IP is rejected
		net.ParseIP("10.0.0.5"),
		net.ParseIP("172.16.10.200"),
	}
	for _, ip := range good {
		if !IsUsableStationIPv4(ip) {
			t.Fatalf("IsUsableStationIPv4(%v) = false, want true", ip)
		}
	}
}

func TestSingleDotClaimsBothNamesAndAnswersQueries(t *testing.T) {
	macFile := writeTempMAC(t, "fc:65:de:aa:ce:a6")
	conn := newFakePacketConn()
	var regs []*fakeServiceReg
	var regMu sync.Mutex

	onlineCh := make(chan Status, 2)
	svc := New(Config{
		MACPath:       macFile,
		PollInterval:  20 * time.Millisecond,
		ProbeInterval: 10 * time.Millisecond,
		ProbeCount:    3,
		DetectStationIP: func() (net.IP, *net.Interface, bool) {
			return net.IPv4(192, 168, 1, 42), &net.Interface{Name: "wlan0"}, true
		},
		OpenTransport: func(ip net.IP, iface *net.Interface) (PacketConn, error) {
			return conn, nil
		},
		RegisterService: func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
			r := &fakeServiceReg{instance: instance, hostNoDot: hostNoDot, ip: ip, port: port}
			regMu.Lock()
			regs = append(regs, r)
			regMu.Unlock()
			return r, nil
		},
		OpenFirewall:  func(string, int) error { return nil },
		CloseFirewall: func(string, int) {},
		OnOnline:      func(st Status) { onlineCh <- st },
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	defer svc.Shutdown()

	var st Status
	select {
	case st = <-onlineCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for mDNS OnOnline")
	}

	if !st.Active || !st.ShortClaimed {
		t.Fatalf("status = %+v, want Active=true ShortClaimed=true", st)
	}
	if st.PrimaryHostname() != "opendot.local" {
		t.Fatalf("PrimaryHostname = %q, want opendot.local", st.PrimaryHostname())
	}
	if got := strings.Join(st.AdvertisedHostnames(), ","); got != "opendot.local,opendot-cea6.local" {
		t.Fatalf("AdvertisedHostnames = %q", got)
	}

	regMu.Lock()
	if len(regs) != 1 || regs[0].instance != "openDot-cea6" || regs[0].hostNoDot != "opendot" || regs[0].port != 80 {
		t.Fatalf("service registrations = %+v", regs)
	}
	regMu.Unlock()

	// Verify 3 probes preceded the announcement.
	txBeforeQueries := conn.snapshotTX()
	probes := 0
	for _, p := range txBeforeQueries {
		if p.msg != nil && !p.msg.Response && len(p.msg.Question) == 1 && p.msg.Question[0].Name == "opendot.local." {
			probes++
		}
	}
	if probes != 3 {
		t.Fatalf("probe count = %d, want 3", probes)
	}

	// Standard multicast query for opendot.local A + AAAA (iPhone Safari pattern).
	q := new(dns.Msg)
	q.Question = []dns.Question{
		{Name: "opendot.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET},
		{Name: "opendot.local.", Qtype: dns.TypeAAAA, Qclass: dns.ClassINET},
	}
	baseLen := len(conn.snapshotTX())
	conn.injectDNS(t, q, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 90), Port: 5353})

	waitForCondition(t, 500*time.Millisecond, "A + NSEC reply", func() bool {
		return len(conn.snapshotTX()) > baseLen
	})
	last := conn.snapshotTX()[len(conn.snapshotTX())-1]
	if last.unicast {
		t.Fatalf("multicast query without QU bit answered via unicast")
	}
	var sawA, sawNSEC bool
	for _, rr := range last.msg.Answer {
		switch v := rr.(type) {
		case *dns.A:
			if v.Hdr.Name == "opendot.local." && v.A.String() == "192.168.1.42" && v.Hdr.Ttl == DefaultTTL {
				sawA = true
			}
		case *dns.NSEC:
			if v.Hdr.Name == "opendot.local." && len(v.TypeBitMap) == 1 && v.TypeBitMap[0] == dns.TypeA {
				sawNSEC = true
			}
		}
	}
	if !sawA || !sawNSEC {
		t.Fatalf("expected both A and negative NSEC in answer, got %v", last.msg.Answer)
	}

	// Legacy unicast query (ephemeral port != 5353) for opendot-cea6.local.
	uq := new(dns.Msg)
	uq.Id = 0x4242
	uq.Question = []dns.Question{{Name: "opendot-cea6.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET}}
	baseLen = len(conn.snapshotTX())
	clientAddr := &net.UDPAddr{IP: net.IPv4(192, 168, 1, 91), Port: 54123}
	conn.injectDNS(t, uq, clientAddr)

	waitForCondition(t, 500*time.Millisecond, "legacy unicast reply", func() bool {
		return len(conn.snapshotTX()) > baseLen
	})
	ulast := conn.snapshotTX()[len(conn.snapshotTX())-1]
	if !ulast.unicast || ulast.dst.Port != 54123 || ulast.msg.Id != 0x4242 {
		t.Fatalf("legacy unicast reply mismatch: unicast=%v dst=%v id=%x", ulast.unicast, ulast.dst, ulast.msg.Id)
	}
}

func TestSecondDotYieldsShortNameDuringProbe(t *testing.T) {
	macFile := writeTempMAC(t, "fc:65:de:00:bb:bb")
	conn := newFakePacketConn()
	var gotHost string

	// Pre-queue an authoritative response from Dot A (192.168.1.10) owning opendot.local.
	conflictResp := new(dns.Msg)
	conflictResp.Response = true
	conflictResp.Authoritative = true
	conflictResp.Answer = []dns.RR{
		&dns.A{
			Hdr: dns.RR_Header{Name: "opendot.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
			A:   net.IPv4(192, 168, 1, 10),
		},
	}
	conn.injectDNS(t, conflictResp, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 10), Port: 5353})

	onlineCh := make(chan Status, 1)
	conflictCh := make(chan Status, 1)
	svc := New(Config{
		MACPath:       macFile,
		PollInterval:  20 * time.Millisecond,
		ProbeInterval: 15 * time.Millisecond,
		ProbeCount:    3,
		DetectStationIP: func() (net.IP, *net.Interface, bool) {
			return net.IPv4(192, 168, 1, 11), &net.Interface{Name: "wlan0"}, true
		},
		OpenTransport: func(ip net.IP, iface *net.Interface) (PacketConn, error) {
			return conn, nil
		},
		RegisterService: func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
			gotHost = hostNoDot
			return &fakeServiceReg{instance: instance, hostNoDot: hostNoDot, ip: ip, port: port}, nil
		},
		OpenFirewall:  func(string, int) error { return nil },
		CloseFirewall: func(string, int) {},
		OnOnline:      func(st Status) { onlineCh <- st },
		OnConflict:    func(st Status) { conflictCh <- st },
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	defer svc.Shutdown()

	select {
	case <-conflictCh:
	case <-time.After(time.Second):
		t.Fatal("expected OnConflict during probe")
	}
	st := <-onlineCh
	if st.ShortClaimed {
		t.Fatalf("Dot B must yield opendot.local when Dot A already holds it: %+v", st)
	}
	if st.PrimaryHostname() != "opendot-bbbb.local" {
		t.Fatalf("PrimaryHostname = %q, want opendot-bbbb.local", st.PrimaryHostname())
	}
	if gotHost != "opendot-bbbb" {
		t.Fatalf("zeroconf registered host %q, want opendot-bbbb", gotHost)
	}

	// Verify Dot B does NOT answer queries for opendot.local, ONLY opendot-bbbb.local.
	baseLen := len(conn.snapshotTX())
	qShort := new(dns.Msg)
	qShort.Question = []dns.Question{{Name: "opendot.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET}}
	conn.injectDNS(t, qShort, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 50), Port: 5353})

	qUnique := new(dns.Msg)
	qUnique.Question = []dns.Question{{Name: "opendot-bbbb.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET}}
	conn.injectDNS(t, qUnique, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 50), Port: 5353})

	waitForCondition(t, 500*time.Millisecond, "unique hostname reply", func() bool {
		return len(conn.snapshotTX()) > baseLen
	})
	for _, pkt := range conn.snapshotTX()[baseLen:] {
		if pkt.msg == nil || !pkt.msg.Response {
			continue
		}
		for _, rr := range pkt.msg.Answer {
			if strings.EqualFold(rr.Header().Name, "opendot.local.") {
				t.Fatalf("Dot B answered for opendot.local after yielding: %v", rr)
			}
		}
	}
}

func TestSimultaneousProbeTieBreakDeterministic(t *testing.T) {
	lowerIP := net.IPv4(192, 168, 1, 10)
	higherIP := net.IPv4(192, 168, 1, 20)

	probeFromHigherBytes, err := buildProbePacket(higherIP, false)
	if err != nil {
		t.Fatalf("buildProbePacket: %v", err)
	}
	var probeFromHigher dns.Msg
	if err := probeFromHigher.Unpack(probeFromHigherBytes); err != nil {
		t.Fatalf("unpack: %v", err)
	}

	// Lower IP sees higher IP's probe -> yields (returns peer IP).
	if winner := detectShortNameConflict(&probeFromHigher, lowerIP); winner == nil || !winner.Equal(higherIP) {
		t.Fatalf("lower IP should yield to higher IP, got %v", winner)
	}

	probeFromLowerBytes, _ := buildProbePacket(lowerIP, false)
	var probeFromLower dns.Msg
	_ = probeFromLower.Unpack(probeFromLowerBytes)

	// Higher IP sees lower IP's probe -> wins (no conflict).
	if winner := detectShortNameConflict(&probeFromLower, higherIP); winner != nil {
		t.Fatalf("higher IP should win simultaneous probe tie-break, got conflict %v", winner)
	}
}

func TestLiveConflictYieldsShortNameAndReRegistersService(t *testing.T) {
	macFile := writeTempMAC(t, "fc:65:de:11:22:33")
	conn := newFakePacketConn()

	var regMu sync.Mutex
	var regs []*fakeServiceReg

	onlineCh := make(chan Status, 1)
	conflictCh := make(chan Status, 1)
	svc := New(Config{
		MACPath:       macFile,
		PollInterval:  20 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
		ProbeCount:    2,
		DetectStationIP: func() (net.IP, *net.Interface, bool) {
			return net.IPv4(192, 168, 1, 30), &net.Interface{Name: "wlan0"}, true
		},
		OpenTransport: func(ip net.IP, iface *net.Interface) (PacketConn, error) {
			return conn, nil
		},
		RegisterService: func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
			r := &fakeServiceReg{instance: instance, hostNoDot: hostNoDot, ip: ip, port: port}
			regMu.Lock()
			regs = append(regs, r)
			regMu.Unlock()
			return r, nil
		},
		OpenFirewall:  func(string, int) error { return nil },
		CloseFirewall: func(string, int) {},
		OnOnline:      func(st Status) { onlineCh <- st },
		OnConflict:    func(st Status) { conflictCh <- st },
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	defer svc.Shutdown()

	st := <-onlineCh
	if !st.ShortClaimed {
		t.Fatalf("initial ShortClaimed = false, want true")
	}

	// Inject a live conflicting A announcement from another device (192.168.1.99).
	conflict := new(dns.Msg)
	conflict.Response = true
	conflict.Authoritative = true
	conflict.Answer = []dns.RR{
		&dns.A{
			Hdr: dns.RR_Header{Name: "opendot.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
			A:   net.IPv4(192, 168, 1, 99),
		},
	}
	conn.injectDNS(t, conflict, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 99), Port: 5353})

	select {
	case after := <-conflictCh:
		if after.ShortClaimed || after.PrimaryHostname() != "opendot-2233.local" {
			t.Fatalf("after live conflict: %+v", after)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live conflict yield")
	}

	regMu.Lock()
	if len(regs) != 2 || regs[0].shutdownCount() != 1 || regs[1].hostNoDot != "opendot-2233" {
		t.Fatalf("expected old zeroconf shutdown + re-register on opendot-2233, got %+v", regs)
	}
	regMu.Unlock()
}

func TestIPChangeWithdrawsOldWithGoodbyeAndReAnnouncesNewIP(t *testing.T) {
	macFile := writeTempMAC(t, "fc:65:de:00:ab:cd")

	var ipMu sync.Mutex
	curIP := net.IPv4(192, 168, 1, 42)
	online := true

	var connMu sync.Mutex
	var conns []*fakePacketConn
	var regs []*fakeServiceReg

	svc := New(Config{
		MACPath:       macFile,
		PollInterval:  15 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
		ProbeCount:    2,
		DetectStationIP: func() (net.IP, *net.Interface, bool) {
			ipMu.Lock()
			defer ipMu.Unlock()
			if !online {
				return nil, nil, false
			}
			return append(net.IP(nil), curIP...), &net.Interface{Name: "wlan0"}, true
		},
		OpenTransport: func(ip net.IP, iface *net.Interface) (PacketConn, error) {
			c := newFakePacketConn()
			connMu.Lock()
			conns = append(conns, c)
			connMu.Unlock()
			return c, nil
		},
		RegisterService: func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
			r := &fakeServiceReg{instance: instance, hostNoDot: hostNoDot, ip: ip, port: port}
			connMu.Lock()
			regs = append(regs, r)
			connMu.Unlock()
			return r, nil
		},
		OpenFirewall:  func(string, int) error { return nil },
		CloseFirewall: func(string, int) {},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)

	waitForCondition(t, time.Second, "initial 192.168.1.42 active", func() bool {
		return svc.Status().Active && svc.Status().IP == "192.168.1.42"
	})

	// Simulate DHCP renewal changing station IP to 192.168.1.77.
	ipMu.Lock()
	curIP = net.IPv4(192, 168, 1, 77)
	ipMu.Unlock()

	waitForCondition(t, time.Second, "re-announced 192.168.1.77", func() bool {
		return svc.Status().Active && svc.Status().IP == "192.168.1.77"
	})

	connMu.Lock()
	firstConn := conns[0]
	firstReg := regs[0]
	secondConn := conns[1]
	connMu.Unlock()

	if firstReg.shutdownCount() != 1 {
		t.Fatalf("old zeroconf service was not shut down on IP change")
	}

	// Old connection must have emitted TTL=0 goodbye for 192.168.1.42.
	var sawOldGoodbye bool
	for _, pkt := range firstConn.snapshotTX() {
		if pkt.msg == nil || !pkt.msg.Response {
			continue
		}
		for _, rr := range pkt.msg.Answer {
			if a, ok := rr.(*dns.A); ok && a.Hdr.Ttl == 0 && a.A.String() == "192.168.1.42" {
				sawOldGoodbye = true
			}
		}
	}
	if !sawOldGoodbye {
		t.Fatal("expected TTL=0 goodbye for old IP 192.168.1.42 on lease change")
	}

	// Clean shutdown must emit TTL=0 goodbye for 192.168.1.77 and mark service inactive.
	svc.Shutdown()
	if svc.Status().Active {
		t.Fatalf("expected inactive status after Shutdown, got %+v", svc.Status())
	}
	var sawFinalGoodbye bool
	for _, pkt := range secondConn.snapshotTX() {
		if pkt.msg == nil || !pkt.msg.Response {
			continue
		}
		for _, rr := range pkt.msg.Answer {
			if a, ok := rr.(*dns.A); ok && a.Hdr.Ttl == 0 && a.A.String() == "192.168.1.77" {
				sawFinalGoodbye = true
			}
		}
	}
	if !sawFinalGoodbye {
		t.Fatal("expected TTL=0 goodbye for 192.168.1.77 on clean shutdown")
	}
}

func TestSetupModeMalformedPacketsAndSecretFreeTXTRecords(t *testing.T) {
	// R6: TXT records must be empty — zero secrets or metadata leaked on LAN.
	if txt := ServiceTXTRecords(); len(txt) != 0 {
		t.Fatalf("ServiceTXTRecords() = %v, want empty nil slice", txt)
	}

	// R1.2: While /run/setup-mode exists, defaultDetectStationIP must refuse.
	dir := t.TempDir()
	setupMarker := filepath.Join(dir, "setup-mode")
	if err := os.WriteFile(setupMarker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if ip, _, ok := defaultDetectStationIP("lo", setupMarker); ok || ip != nil {
		t.Fatalf("defaultDetectStationIP while setup-mode exists returned (%v, %v), want nil/false", ip, ok)
	}

	// R1.7: Malformed DNS packets and transient transport open errors must never panic.
	macFile := writeTempMAC(t, "fc:65:de:99:88:77")
	conn := newFakePacketConn()
	attempts := 0
	var mu sync.Mutex

	svc := New(Config{
		MACPath:       macFile,
		PollInterval:  15 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
		ProbeCount:    1,
		DetectStationIP: func() (net.IP, *net.Interface, bool) {
			return net.IPv4(10, 0, 0, 5), &net.Interface{Name: "wlan0"}, true
		},
		OpenTransport: func(ip net.IP, iface *net.Interface) (PacketConn, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			if attempts == 1 {
				return nil, errors.New("simulated transient bind failure")
			}
			return conn, nil
		},
		RegisterService: func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
			return nil, errors.New("simulated zeroconf warning")
		},
		OpenFirewall:  func(string, int) error { return errors.New("simulated iptables warning") },
		CloseFirewall: func(string, int) {},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	defer svc.Shutdown()

	waitForCondition(t, time.Second, "recovery after transient transport error", func() bool {
		return svc.Status().Active && svc.Status().IP == "10.0.0.5"
	})

	// Feed truncated / garbage packets into the live session; service must remain healthy.
	conn.injectRaw([]byte{0xff, 0x00, 0x13}, nil)
	conn.injectRaw([]byte("not-a-dns-packet"), nil)

	q := new(dns.Msg)
	q.Question = []dns.Question{{Name: "opendot-8877.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET}}
	base := len(conn.snapshotTX())
	conn.injectDNS(t, q, &net.UDPAddr{IP: net.IPv4(10, 0, 0, 9), Port: 5353})

	waitForCondition(t, 500*time.Millisecond, "query answered after malformed packets", func() bool {
		return len(conn.snapshotTX()) > base
	})
}
