package setup

import (
	"context"
	"encoding/binary"
	"net"
	"sync"
	"syscall"
	"time"
)

const (
	dhcpServerIP = "192.168.4.1"
	dhcpLease    = 600
	dhcpPoolLo   = 10
	dhcpPoolHi   = 50
)

// DHCP answers Discover and Request on the setup AP. It does not route upstream.
type DHCP struct {
	mu     sync.Mutex
	leases map[string]net.IP // mac hex -> ip
	next   int
}

func NewDHCP() *DHCP {
	return &DHCP{leases: map[string]net.IP{}}
}

// ListenDHCP answers Discover and Request on UDP port 67 until ctx is done.
func ListenDHCP(ctx context.Context) error {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	pc, err := lc.ListenPacket(ctx, "udp4", ":67")
	if err != nil {
		return err
	}
	defer pc.Close()
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()
	return ServeDHCP(ctx, pc, NewDHCP())
}

// ServeDHCP reads one socket and writes the reply from Handle.
func ServeDHCP(ctx context.Context, pc net.PacketConn, d *DHCP) error {
	buf := make([]byte, 1500)
	for {
		_ = pc.SetReadDeadline(time.Now().Add(time.Second))
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return err
		}
		pkt := append([]byte(nil), buf[:n]...)
		reply := d.Handle(pkt)
		if reply == nil {
			continue
		}
		_, _ = pc.WriteTo(reply, dhcpDest(addr, pkt))
	}
}

func dhcpDest(addr net.Addr, pkt []byte) net.Addr {
	ua, ok := addr.(*net.UDPAddr)
	broadcast := !ok || ua.IP == nil || ua.IP.IsUnspecified()
	if len(pkt) >= 12 && pkt[10]&0x80 != 0 {
		broadcast = true
	}
	if broadcast {
		// 255.255.255.255 has no route on this kernel once the address is
		// on p2p0. The subnet broadcast does, and that is where the offer
		// has to go for a client still at 0.0.0.0.
		return &net.UDPAddr{IP: net.IPv4(192, 168, 4, 255), Port: 68}
	}
	return addr
}

// Handle returns a reply packet, or nil when the message is ignored.
func (d *DHCP) Handle(pkt []byte) []byte {
	if len(pkt) < 240 || pkt[0] != 1 || pkt[1] != 1 || pkt[2] != 6 {
		return nil
	}
	if binary.BigEndian.Uint32(pkt[236:240]) != 0x63825363 {
		return nil
	}
	mac := append([]byte(nil), pkt[28:34]...)
	msgType := dhcpOption(pkt, 53)
	if len(msgType) != 1 {
		return nil
	}
	key := net.HardwareAddr(mac).String()
	switch msgType[0] {
	case 1: // discover
		ip := d.assign(key)
		return dhcpReply(pkt, ip, 2)
	case 3: // request
		ip := d.assign(key)
		if req := dhcpOption(pkt, 50); len(req) == 4 {
			want := net.IP(req).To4()
			if want != nil && inPool(want) && d.claim(key, want) {
				ip = want
			}
		}
		return dhcpReply(pkt, ip, 5)
	default:
		return nil
	}
}

func (d *DHCP) assign(mac string) net.IP {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ip, ok := d.leases[mac]; ok {
		return append(net.IP(nil), ip...)
	}
	if len(d.leases) >= dhcpPoolHi-dhcpPoolLo+1 {
		return net.IPv4(192, 168, 4, dhcpPoolLo)
	}
	host := dhcpPoolLo + d.next
	d.next++
	if d.next > dhcpPoolHi-dhcpPoolLo {
		d.next = 0
	}
	ip := net.IPv4(192, 168, 4, byte(host)).To4()
	d.leases[mac] = append(net.IP(nil), ip...)
	return ip
}

func (d *DHCP) claim(mac string, ip net.IP) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, have := range d.leases {
		if have.Equal(ip) && k != mac {
			return false
		}
	}
	d.leases[mac] = append(net.IP(nil), ip.To4()...)
	return true
}

func inPool(ip net.IP) bool {
	ip = ip.To4()
	if ip == nil || ip[0] != 192 || ip[1] != 168 || ip[2] != 4 {
		return false
	}
	return ip[3] >= dhcpPoolLo && ip[3] <= dhcpPoolHi
}

func dhcpOption(pkt []byte, code byte) []byte {
	opt := pkt[240:]
	for len(opt) >= 2 && opt[0] != 255 {
		if opt[0] == 0 {
			opt = opt[1:]
			continue
		}
		n := int(opt[1])
		if len(opt) < 2+n {
			return nil
		}
		if opt[0] == code {
			return append([]byte(nil), opt[2:2+n]...)
		}
		opt = opt[2+n:]
	}
	return nil
}

func dhcpReply(req []byte, yiaddr net.IP, msgType byte) []byte {
	out := make([]byte, 240, 320)
	copy(out, req[:240])
	out[0] = 2
	copy(out[16:20], yiaddr.To4())
	sid := net.ParseIP(dhcpServerIP).To4()
	copy(out[20:24], sid)
	opts := []byte{53, 1, msgType}
	opts = append(opts, 54, 4)
	opts = append(opts, sid...)
	opts = append(opts, 51, 4)
	var lease [4]byte
	binary.BigEndian.PutUint32(lease[:], dhcpLease)
	opts = append(opts, lease[:]...)
	opts = append(opts, 1, 4, 255, 255, 255, 0)
	opts = append(opts, 3, 4)
	opts = append(opts, sid...)
	opts = append(opts, 6, 4)
	opts = append(opts, sid...)
	opts = append(opts, 255)
	return append(out, opts...)
}
