// Package mdns advertises openDot's station-mode LAN hostnames and HTTP
// settings service over multicast DNS (RFC 6762 / RFC 6763).
//
// While wlan0 holds a usable station IPv4 lease (and /run/setup-mode is
// absent), the service:
//   - Always owns canonical unique hostname opendot-XXXX.local (4 lowercase
//     hex digits from wlan0's MAC, matching the openDot-XXXX setup SSID).
//   - Probes before claiming short alias opendot.local, yielding immediately if
//     another device on the LAN already holds or wins opendot.local.
//   - Advertises _http._tcp on port 80 with instance openDot-XXXX and an empty
//     TXT record via grandcat/zeroconf, paired with a direct A/ANY/NSEC(AAAA)
//     hostname responder and TTL=0 goodbye sender on 224.0.0.251:5353.
package mdns

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/grandcat/zeroconf"
	"github.com/miekg/dns"
	"github.com/wilbowes/EchoMuse/internal/firewall"
	"golang.org/x/net/ipv4"
)

const (
	ShortHostname  = "opendot.local"
	ShortFQDN      = "opendot.local."
	ServiceType    = "_http._tcp"
	ServiceDomain  = "local."
	DefaultPort    = 80
	DefaultTTL     = uint32(120)
	HotspotIP      = "192.168.4.1"
	mdnsPort       = 5353
	mdnsGroupIPv4  = "224.0.0.251"
	cacheFlushMask = uint16(0x8000)
)

var mdnsMulticastAddr = &net.UDPAddr{
	IP:   net.IPv4(224, 0, 0, 251),
	Port: mdnsPort,
}

// Status snapshots the current station-mode mDNS state for UI and logging.
type Status struct {
	Active          bool
	Suffix          string
	UniqueHostname  string
	ShortHostname   string
	ShortClaimed    bool
	ServiceInstance string
	IP              string
}

// PrimaryHostname returns opendot.local when actively held, otherwise the
// hardware-unique opendot-XXXX.local name.
func (s Status) PrimaryHostname() string {
	if s.Active && s.ShortClaimed {
		return s.ShortHostname
	}
	return s.UniqueHostname
}

// AdvertisedHostnames returns the exact mDNS hostnames currently answered by
// this Dot on the LAN (nil when station mDNS is inactive).
func (s Status) AdvertisedHostnames() []string {
	if !s.Active {
		return nil
	}
	if s.ShortClaimed {
		return []string{s.ShortHostname, s.UniqueHostname}
	}
	return []string{s.UniqueHostname}
}

// PacketConn abstracts multicast/unicast UDP DNS packet I/O on port 5353 so
// probing, conflict yielding, query responses, and TTL=0 goodbyes can be tested
// deterministically without live LAN multicast traffic.
type PacketConn interface {
	ReadPacket() (payload []byte, src *net.UDPAddr, err error)
	SendMulticast(payload []byte) error
	SendUnicast(payload []byte, dst *net.UDPAddr) error
	Close() error
}

// ServiceHandle represents a running DNS-SD service registration (_http._tcp).
type ServiceHandle interface {
	Shutdown()
}

// Config configures the station-mode mDNS lifecycle manager.
type Config struct {
	InterfaceName string
	MACPath       string
	SetupModePath string
	HTTPPort      int
	PollInterval  time.Duration
	ProbeInterval time.Duration
	ProbeCount    int

	OnOnline   func(Status)
	OnConflict func(Status)

	DetectStationIP func() (net.IP, *net.Interface, bool)
	OpenTransport   func(ip net.IP, iface *net.Interface) (PacketConn, error)
	RegisterService func(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error)
	OpenFirewall    func(iface string, port int) error
	CloseFirewall   func(iface string, port int)
}

// NormalizeSuffix extracts the lowercase 4-hex-digit suffix from a MAC string
// (colons/hyphens/whitespace ignored). Invalid or short inputs return "0000".
func NormalizeSuffix(addr string) string {
	cleaned := strings.ToLower(strings.TrimSpace(addr))
	cleaned = strings.ReplaceAll(cleaned, ":", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	if len(cleaned) < 4 {
		return "0000"
	}
	suffix := cleaned[len(cleaned)-4:]
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "0000"
		}
	}
	return suffix
}

// ReadMACSuffix reads a sysfs MAC file and returns its 4-hex suffix ("0000" on error).
func ReadMACSuffix(path string) string {
	if path == "" {
		path = "/sys/class/net/wlan0/address"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "0000"
	}
	return NormalizeSuffix(string(b))
}

// UniqueHostname returns the collision-free canonical hostname opendot-XXXX.local.
func UniqueHostname(suffix string) string {
	return "opendot-" + NormalizeSuffix(suffix) + ".local"
}

// ServiceInstance returns the _http._tcp instance name openDot-XXXX.
func ServiceInstance(suffix string) string {
	return "openDot-" + NormalizeSuffix(suffix)
}

// IsUsableStationIPv4 reports whether ip is a routable/LAN unicast IPv4 lease
// suitable for station-mode mDNS (rejecting loopback, unspecified, link-local
// 169.254.x.x, multicast, broadcast, IPv6, and setup hotspot 192.168.4.1).
func IsUsableStationIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsMulticast() ||
		ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() ||
		ip4.Equal(net.IPv4bcast) {
		return false
	}
	if ip4.String() == HotspotIP {
		return false
	}
	return true
}

// Service manages station-mode mDNS probing, advertising, IP-change re-announce,
// conflict yielding, and clean goodbye teardown.
type Service struct {
	cfg    Config
	suffix string

	mu       sync.RWMutex
	status   Status
	cancelFn context.CancelFunc
	doneCh   chan struct{}
}

// New constructs a Service with production defaults filled in for any omitted
// Config fields.
func New(cfg Config) *Service {
	if cfg.InterfaceName == "" {
		cfg.InterfaceName = "wlan0"
	}
	if cfg.MACPath == "" {
		cfg.MACPath = "/sys/class/net/" + cfg.InterfaceName + "/address"
	}
	if cfg.SetupModePath == "" {
		cfg.SetupModePath = "/run/setup-mode"
	}
	if cfg.HTTPPort <= 0 {
		cfg.HTTPPort = DefaultPort
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.ProbeInterval <= 0 {
		cfg.ProbeInterval = 250 * time.Millisecond
	}
	if cfg.ProbeCount <= 0 {
		cfg.ProbeCount = 3
	}
	if cfg.DetectStationIP == nil {
		ifaceName := cfg.InterfaceName
		setupPath := cfg.SetupModePath
		cfg.DetectStationIP = func() (net.IP, *net.Interface, bool) {
			return defaultDetectStationIP(ifaceName, setupPath)
		}
	}
	if cfg.OpenTransport == nil {
		cfg.OpenTransport = openUDPMulticastTransport
	}
	if cfg.RegisterService == nil {
		cfg.RegisterService = registerZeroconfHTTP
	}
	if cfg.OpenFirewall == nil {
		cfg.OpenFirewall = firewall.OpenUDP
	}
	if cfg.CloseFirewall == nil {
		cfg.CloseFirewall = firewall.CloseUDP
	}

	suffix := ReadMACSuffix(cfg.MACPath)
	return &Service{
		cfg:    cfg,
		suffix: suffix,
		status: Status{
			Active:          false,
			Suffix:          suffix,
			UniqueHostname:  UniqueHostname(suffix),
			ShortHostname:   ShortHostname,
			ShortClaimed:    false,
			ServiceInstance: ServiceInstance(suffix),
		},
	}
}

// Status returns a snapshot of the current mDNS advertisement state.
func (s *Service) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// Start launches the non-blocking background mDNS supervisor goroutine tied to
// parent. Safe to call once; subsequent calls are no-ops while running.
func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	if s.cancelFn != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	s.cancelFn = cancel
	s.doneCh = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		s.loop(ctx)
	}()
}

// Shutdown stops the mDNS supervisor and blocks up to 2 seconds so TTL=0
// goodbye packets go out cleanly before process exit.
func (s *Service) Shutdown() {
	s.mu.Lock()
	cancel := s.cancelFn
	done := s.doneCh
	s.cancelFn = nil
	s.mu.Unlock()

	if cancel == nil {
		return
	}
	cancel()
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

type activeSession struct {
	ip           net.IP
	iface        *net.Interface
	shortClaimed bool
	conn         PacketConn
	zcMu         sync.Mutex
	zc           ServiceHandle
	stopSession  context.CancelFunc
	sessionDone  chan struct{}
}

func (s *Service) loop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()

	var cur *activeSession
	firewallOpen := false

	teardown := func(reason string) {
		if cur == nil {
			return
		}
		log.Printf("[mdns] stopping advertisement for %s (%s)", cur.ip, reason)
		s.stopSession(cur)
		cur = nil
		s.setInactive()
		if firewallOpen {
			s.cfg.CloseFirewall(s.cfg.InterfaceName, mdnsPort)
			firewallOpen = false
		}
	}
	defer teardown("shutdown")

	reconcile := func() {
		// Re-read MAC suffix if boot started with "0000" before wlan0 appeared.
		if s.suffix == "0000" {
			if fresh := ReadMACSuffix(s.cfg.MACPath); fresh != "0000" {
				s.mu.Lock()
				s.suffix = fresh
				s.status.Suffix = fresh
				s.status.UniqueHostname = UniqueHostname(fresh)
				s.status.ServiceInstance = ServiceInstance(fresh)
				s.mu.Unlock()
			}
		}

		ip, iface, ok := s.cfg.DetectStationIP()
		if !ok || !IsUsableStationIPv4(ip) {
			teardown("station IPv4 unavailable")
			return
		}
		ip4 := ip.To4()
		if cur != nil && cur.ip.Equal(ip4) {
			return
		}
		if cur != nil {
			teardown(fmt.Sprintf("IP changed %s -> %s", cur.ip, ip4))
		}
		if !firewallOpen {
			if err := s.cfg.OpenFirewall(s.cfg.InterfaceName, mdnsPort); err != nil {
				log.Printf("[mdns] firewall open udp/%d warning: %v", mdnsPort, err)
			} else {
				firewallOpen = true
			}
		}
		sess, err := s.startSession(ctx, ip4, iface)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("[mdns] start on %s failed (will retry): %v", ip4, err)
			}
			return
		}
		cur = sess
	}

	reconcile()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcile()
		}
	}
}

func (s *Service) setInactive() {
	s.mu.Lock()
	s.status.Active = false
	s.status.ShortClaimed = false
	s.status.IP = ""
	s.mu.Unlock()
}

func (s *Service) startSession(parent context.Context, ip4 net.IP, iface *net.Interface) (*activeSession, error) {
	conn, err := s.cfg.OpenTransport(ip4, iface)
	if err != nil {
		return nil, err
	}

	sessCtx, cancel := context.WithCancel(parent)
	rxCh := make(chan rxPacket, 32)
	go readLoop(sessCtx, conn, rxCh)

	uniqueHost := UniqueHostname(s.suffix)
	uniqueFQDN := uniqueHost + "."

	// Probe before claiming opendot.local so two Dots never hold it simultaneously.
	shortClaimed, err := s.probeShortHostname(sessCtx, conn, rxCh, ip4, uniqueFQDN)
	if err != nil {
		cancel()
		_ = conn.Close()
		return nil, err
	}

	primaryHost := uniqueHost
	if shortClaimed {
		primaryHost = ShortHostname
	}
	hostNoLocal := strings.TrimSuffix(primaryHost, ".local")
	instance := ServiceInstance(s.suffix)

	zc, zcErr := s.cfg.RegisterService(instance, hostNoLocal, ip4.String(), s.cfg.HTTPPort, iface)
	if zcErr != nil {
		log.Printf("[mdns] _http._tcp register warning (%s -> %s): %v", instance, ip4, zcErr)
	}

	sess := &activeSession{
		ip:           append(net.IP(nil), ip4...),
		iface:        iface,
		shortClaimed: shortClaimed,
		conn:         conn,
		zc:           zc,
		stopSession:  cancel,
		sessionDone:  make(chan struct{}),
	}

	snap := s.publishActiveStatus(ip4.String(), shortClaimed)
	log.Printf("[mdns] advertising %v -> %s (service %s._http._tcp:%d)",
		snap.AdvertisedHostnames(), snap.IP, snap.ServiceInstance, s.cfg.HTTPPort)

	_ = sendAddressAnnouncement(conn, ip4, uniqueFQDN, shortClaimed, DefaultTTL)

	if !shortClaimed && s.cfg.OnConflict != nil {
		s.cfg.OnConflict(snap)
	}
	if s.cfg.OnOnline != nil {
		s.cfg.OnOnline(snap)
	}

	go s.serveSession(sessCtx, sess, rxCh, uniqueFQDN)
	return sess, nil
}

func (s *Service) publishActiveStatus(ip string, shortClaimed bool) Status {
	s.mu.Lock()
	s.status.Active = true
	s.status.ShortClaimed = shortClaimed
	s.status.IP = ip
	s.status.UniqueHostname = UniqueHostname(s.suffix)
	s.status.ServiceInstance = ServiceInstance(s.suffix)
	snap := s.status
	s.mu.Unlock()
	return snap
}

func (s *Service) stopSession(sess *activeSession) {
	uniqueFQDN := UniqueHostname(s.suffix) + "."
	s.mu.RLock()
	claimed := s.status.ShortClaimed
	s.mu.RUnlock()

	sess.stopSession()
	select {
	case <-sess.sessionDone:
	case <-time.After(500 * time.Millisecond):
	}
	_ = sendAddressAnnouncement(sess.conn, sess.ip, uniqueFQDN, claimed, 0)
	sess.zcMu.Lock()
	zc := sess.zc
	sess.zc = nil
	sess.zcMu.Unlock()
	if zc != nil {
		zc.Shutdown()
	}
	_ = sess.conn.Close()
}

type rxPacket struct {
	payload []byte
	src     *net.UDPAddr
}

func readLoop(ctx context.Context, conn PacketConn, out chan<- rxPacket) {
	defer close(out)
	for {
		payload, src, err := conn.ReadPacket()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Transient read error: brief pause to avoid tight spin.
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		if len(payload) == 0 {
			continue
		}
		cp := append([]byte(nil), payload...)
		select {
		case out <- rxPacket{payload: cp, src: src}:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Service) probeShortHostname(
	ctx context.Context,
	conn PacketConn,
	rxCh <-chan rxPacket,
	ourIP net.IP,
	uniqueFQDN string,
) (bool, error) {
	for i := 0; i < s.cfg.ProbeCount; i++ {
		probeBytes, err := buildProbePacket(ourIP, i == 0)
		if err == nil {
			if sendErr := conn.SendMulticast(probeBytes); sendErr != nil {
				log.Printf("[mdns] probe send warning: %v", sendErr)
			}
		}

		timer := time.NewTimer(s.cfg.ProbeInterval)
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, ctx.Err()
			case pkt, ok := <-rxCh:
				if !ok {
					timer.Stop()
					return false, errors.New("mdns transport closed during probe")
				}
				var msg dns.Msg
				if err := msg.Unpack(pkt.payload); err != nil {
					continue
				}
				if peerIP := detectShortNameConflict(&msg, ourIP); peerIP != nil {
					timer.Stop()
					log.Printf("[mdns] %s already owned/won by %s; yielding to %s",
						ShortHostname, peerIP, strings.TrimSuffix(uniqueFQDN, "."))
					return false, nil
				}
				// Even during probing of opendot.local, answer queries for our
				// hardware-unique hostname opendot-XXXX.local.
				if !msg.Response {
					reply, unicast := buildQueryReply(&msg, pkt.src, ourIP, uniqueFQDN, false)
					if len(reply) > 0 {
						sendReply(conn, reply, pkt.src, unicast)
					}
				}
			case <-timer.C:
				goto nextProbe
			}
		}
	nextProbe:
	}
	return true, nil
}

func (s *Service) serveSession(
	ctx context.Context,
	sess *activeSession,
	rxCh <-chan rxPacket,
	uniqueFQDN string,
) {
	defer close(sess.sessionDone)

	// RFC 6762 §8.3: second unsolicited announcement 1s after the first.
	secondAnnounce := time.NewTimer(time.Second)
	defer secondAnnounce.Stop()

	claimed := sess.shortClaimed

	for {
		select {
		case <-ctx.Done():
			return
		case <-secondAnnounce.C:
			_ = sendAddressAnnouncement(sess.conn, sess.ip, uniqueFQDN, claimed, DefaultTTL)
		case pkt, ok := <-rxCh:
			if !ok {
				return
			}
			var msg dns.Msg
			if err := msg.Unpack(pkt.payload); err != nil {
				continue
			}
			if msg.Response {
				if claimed {
					if peerIP := detectResponseConflict(&msg, sess.ip); peerIP != nil {
						claimed = false
						snap := s.publishActiveStatus(sess.ip.String(), false)
						log.Printf("[mdns] live conflict on %s from %s; yielding to %s",
							ShortHostname, peerIP, snap.UniqueHostname)
						sess.zcMu.Lock()
						oldZC := sess.zc
						sess.zc = nil
						sess.zcMu.Unlock()
						if oldZC != nil {
							oldZC.Shutdown()
						}
						uniqueNoLocal := strings.TrimSuffix(snap.UniqueHostname, ".local")
						newZC, err := s.cfg.RegisterService(snap.ServiceInstance, uniqueNoLocal, sess.ip.String(), s.cfg.HTTPPort, sess.iface)
						if err != nil {
							log.Printf("[mdns] _http._tcp re-register warning: %v", err)
						} else {
							sess.zcMu.Lock()
							sess.zc = newZC
							sess.zcMu.Unlock()
						}
						_ = sendAddressAnnouncement(sess.conn, sess.ip, uniqueFQDN, false, DefaultTTL)
						if s.cfg.OnConflict != nil {
							s.cfg.OnConflict(snap)
						}
					}
				}
				continue
			}

			reply, unicast := buildQueryReply(&msg, pkt.src, sess.ip, uniqueFQDN, claimed)
			if len(reply) > 0 {
				sendReply(sess.conn, reply, pkt.src, unicast)
			}
		}
	}
}

func sendReply(conn PacketConn, payload []byte, dst *net.UDPAddr, unicast bool) {
	if unicast && dst != nil {
		if err := conn.SendUnicast(payload, dst); err != nil {
			log.Printf("[mdns] unicast send warning: %v", err)
		}
		return
	}
	if err := conn.SendMulticast(payload); err != nil {
		log.Printf("[mdns] multicast send warning: %v", err)
	}
}

func buildProbePacket(ourIP net.IP, requestUnicast bool) ([]byte, error) {
	qclass := uint16(dns.ClassINET)
	if requestUnicast {
		qclass |= cacheFlushMask
	}
	m := new(dns.Msg)
	m.Id = 0
	m.RecursionDesired = false
	m.Question = []dns.Question{{
		Name:   ShortFQDN,
		Qtype:  dns.TypeANY,
		Qclass: qclass,
	}}
	m.Ns = []dns.RR{
		&dns.A{
			Hdr: dns.RR_Header{
				Name:   ShortFQDN,
				Rrtype: dns.TypeA,
				Class:  dns.ClassINET,
				Ttl:    DefaultTTL,
			},
			A: ourIP.To4(),
		},
	}
	return m.Pack()
}

func detectShortNameConflict(msg *dns.Msg, ourIP net.IP) net.IP {
	if msg.Response {
		return detectResponseConflict(msg, ourIP)
	}
	// Simultaneous probe tie-breaker (RFC 6762 §8.2): if another host is
	// probing opendot.local at the same time with a lexicographically greater
	// IPv4 address, yield so exactly one host wins deterministically.
	asksShort := false
	for _, q := range msg.Question {
		if strings.EqualFold(q.Name, ShortFQDN) {
			asksShort = true
			break
		}
	}
	if !asksShort {
		return nil
	}
	our4 := ourIP.To4()
	for _, rr := range msg.Ns {
		a, ok := rr.(*dns.A)
		if !ok || !strings.EqualFold(a.Hdr.Name, ShortFQDN) {
			continue
		}
		peer4 := a.A.To4()
		if peer4 != nil && !peer4.Equal(our4) && bytes.Compare(peer4, our4) > 0 {
			return peer4
		}
	}
	return nil
}

func detectResponseConflict(msg *dns.Msg, ourIP net.IP) net.IP {
	our4 := ourIP.To4()
	check := func(rrs []dns.RR) net.IP {
		for _, rr := range rrs {
			a, ok := rr.(*dns.A)
			if !ok {
				continue
			}
			if !strings.EqualFold(a.Hdr.Name, ShortFQDN) || a.Hdr.Ttl == 0 {
				continue
			}
			peer4 := a.A.To4()
			if peer4 != nil && !peer4.Equal(our4) {
				return peer4
			}
		}
		return nil
	}
	if ip := check(msg.Answer); ip != nil {
		return ip
	}
	return check(msg.Extra)
}

func sendAddressAnnouncement(conn PacketConn, ip4 net.IP, uniqueFQDN string, includeShort bool, ttl uint32) error {
	m := new(dns.Msg)
	m.Id = 0
	m.Response = true
	m.Authoritative = true
	rrClass := uint16(dns.ClassINET) | cacheFlushMask
	m.Answer = append(m.Answer, &dns.A{
		Hdr: dns.RR_Header{
			Name:   uniqueFQDN,
			Rrtype: dns.TypeA,
			Class:  rrClass,
			Ttl:    ttl,
		},
		A: ip4.To4(),
	})
	if includeShort {
		m.Answer = append(m.Answer, &dns.A{
			Hdr: dns.RR_Header{
				Name:   ShortFQDN,
				Rrtype: dns.TypeA,
				Class:  rrClass,
				Ttl:    ttl,
			},
			A: ip4.To4(),
		})
	}
	raw, err := m.Pack()
	if err != nil {
		return err
	}
	return conn.SendMulticast(raw)
}

func buildQueryReply(
	query *dns.Msg,
	src *net.UDPAddr,
	ourIP net.IP,
	uniqueFQDN string,
	shortClaimed bool,
) ([]byte, bool) {
	if query == nil || len(query.Question) == 0 {
		return nil, false
	}
	our4 := ourIP.To4()
	if our4 == nil {
		return nil, false
	}

	legacyUnicast := src != nil && src.Port != mdnsPort
	unicast := legacyUnicast
	rrClass := uint16(dns.ClassINET) | cacheFlushMask
	if legacyUnicast {
		rrClass = dns.ClassINET
	}

	var answers []dns.RR
	addedA := map[string]bool{}
	addedNSEC := map[string]bool{}

	for _, q := range query.Question {
		qclass := q.Qclass &^ cacheFlushMask
		if qclass != dns.ClassINET && qclass != dns.ClassANY {
			continue
		}
		var canonical string
		switch {
		case strings.EqualFold(q.Name, uniqueFQDN):
			canonical = uniqueFQDN
		case shortClaimed && strings.EqualFold(q.Name, ShortFQDN):
			canonical = ShortFQDN
		default:
			continue
		}

		if (q.Qclass & cacheFlushMask) != 0 {
			unicast = true
		}

		switch q.Qtype {
		case dns.TypeA, dns.TypeANY:
			if !addedA[canonical] && !knownAnswerSatisfied(query.Answer, canonical, our4) {
				answers = append(answers, &dns.A{
					Hdr: dns.RR_Header{
						Name:   canonical,
						Rrtype: dns.TypeA,
						Class:  rrClass,
						Ttl:    DefaultTTL,
					},
					A: our4,
				})
				addedA[canonical] = true
			}
		case dns.TypeAAAA:
			// Negative NSEC response (RFC 6762 §6.2) tells dual-stack iOS/macOS
			// resolvers immediately that this hostname is IPv4-only.
			if !addedNSEC[canonical] {
				answers = append(answers, &dns.NSEC{
					Hdr: dns.RR_Header{
						Name:   canonical,
						Rrtype: dns.TypeNSEC,
						Class:  rrClass,
						Ttl:    DefaultTTL,
					},
					NextDomain: canonical,
					TypeBitMap: []uint16{dns.TypeA},
				})
				addedNSEC[canonical] = true
			}
		}
	}

	if len(answers) == 0 {
		return nil, false
	}

	reply := new(dns.Msg)
	reply.Response = true
	reply.Authoritative = true
	if legacyUnicast {
		reply.Id = query.Id
		reply.Question = query.Question
	}
	reply.Answer = answers

	raw, err := reply.Pack()
	if err != nil {
		return nil, false
	}
	return raw, unicast
}

func knownAnswerSatisfied(known []dns.RR, fqdn string, our4 net.IP) bool {
	for _, rr := range known {
		a, ok := rr.(*dns.A)
		if !ok {
			continue
		}
		if strings.EqualFold(a.Hdr.Name, fqdn) &&
			a.Hdr.Ttl >= DefaultTTL/2 &&
			a.A.To4() != nil &&
			a.A.To4().Equal(our4) {
			return true
		}
	}
	return false
}

// LiveStationIPv4 returns wlan0's current usable station IPv4 string when not
// in setup mode, or ("", false) otherwise. Used by spoken-IP announcements so
// the address spoken is always freshly read from the interface at speak time.
func LiveStationIPv4(ifaceName, setupModePath string) (string, bool) {
	if ifaceName == "" {
		ifaceName = "wlan0"
	}
	ip, _, ok := defaultDetectStationIP(ifaceName, setupModePath)
	if !ok || ip == nil {
		return "", false
	}
	return ip.To4().String(), true
}

func defaultDetectStationIP(ifaceName, setupModePath string) (net.IP, *net.Interface, bool) {
	if setupModePath != "" {
		if _, err := os.Stat(setupModePath); err == nil {
			return nil, nil, false
		}
	}
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil || (iface.Flags&net.FlagUp) == 0 {
		return nil, nil, false
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, nil, false
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if IsUsableStationIPv4(ipNet.IP) {
			return ipNet.IP.To4(), iface, true
		}
	}
	return nil, nil, false
}

// ServiceTXTRecords returns the TXT records advertised for _http._tcp.
// Per R6, openDot emits an empty TXT record so no SSID, token, PIN, prompt,
// or other sensitive device state is ever broadcast on the LAN.
func ServiceTXTRecords() []string {
	return nil
}

func registerZeroconfHTTP(instance, hostNoDot, ip string, port int, iface *net.Interface) (ServiceHandle, error) {
	var ifaces []net.Interface
	if iface != nil {
		ifaces = []net.Interface{*iface}
	}
	return zeroconf.RegisterProxy(
		instance,
		ServiceType,
		ServiceDomain,
		port,
		hostNoDot,
		[]string{ip},
		ServiceTXTRecords(),
		ifaces,
	)
}

type udpMulticastConn struct {
	rxUDP *net.UDPConn
	txUDP *net.UDPConn
	rxPkt *ipv4.PacketConn
	txPkt *ipv4.PacketConn
}

func openUDPMulticastTransport(ip net.IP, iface *net.Interface) (PacketConn, error) {
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			var sockErr error
			err := c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
			})
			if err != nil {
				return err
			}
			return sockErr
		},
	}

	// Bind RX to 224.0.0.251:5353 with SO_REUSEADDR so it coexists cleanly with
	// grandcat/zeroconf's 224.0.0.0:5353 socket in the same process.
	rxPacketConn, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("%s:%d", mdnsGroupIPv4, mdnsPort))
	if err != nil {
		return nil, fmt.Errorf("bind mDNS multicast rx: %w", err)
	}
	rxUDP := rxPacketConn.(*net.UDPConn)
	rxPkt := ipv4.NewPacketConn(rxUDP)
	if iface != nil {
		if err := rxPkt.JoinGroup(iface, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251)}); err != nil {
			_ = rxUDP.Close()
			return nil, fmt.Errorf("join mDNS group on %s: %w", iface.Name, err)
		}
	}

	// Bind TX to <wlan0-ip>:5353 with TTL=255 per RFC 6762 §11 so iOS/macOS
	// mDNSResponder accepts multicast announcements and unicast replies.
	txPacketConn, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("%s:%d", ip.To4().String(), mdnsPort))
	if err != nil {
		_ = rxUDP.Close()
		return nil, fmt.Errorf("bind mDNS tx %s:%d: %w", ip.To4(), mdnsPort, err)
	}
	txUDP := txPacketConn.(*net.UDPConn)
	txPkt := ipv4.NewPacketConn(txUDP)
	if iface != nil {
		_ = txPkt.SetMulticastInterface(iface)
	}
	_ = txPkt.SetMulticastTTL(255)
	_ = txPkt.SetTTL(255)
	_ = txPkt.SetMulticastLoopback(true)

	return &udpMulticastConn{
		rxUDP: rxUDP,
		txUDP: txUDP,
		rxPkt: rxPkt,
		txPkt: txPkt,
	}, nil
}

func (u *udpMulticastConn) ReadPacket() ([]byte, *net.UDPAddr, error) {
	buf := make([]byte, 9000)
	n, src, err := u.rxUDP.ReadFromUDP(buf)
	if err != nil {
		return nil, nil, err
	}
	return buf[:n], src, nil
}

func (u *udpMulticastConn) SendMulticast(payload []byte) error {
	_, err := u.txUDP.WriteToUDP(payload, mdnsMulticastAddr)
	return err
}

func (u *udpMulticastConn) SendUnicast(payload []byte, dst *net.UDPAddr) error {
	_, err := u.txUDP.WriteToUDP(payload, dst)
	return err
}

func (u *udpMulticastConn) Close() error {
	err1 := u.rxUDP.Close()
	err2 := u.txUDP.Close()
	return errors.Join(err1, err2)
}
