package main

import (
	"net"

	"github.com/wilbowes/EchoMuse/internal/turn"
)

// v2asm injects CORE.md and drops the old rolling summary and facts list.
type v2asm struct {
	inner turn.Assembler
	core  func() string
}

func (a v2asm) Assemble() turn.Context {
	var c turn.Context
	if a.inner != nil {
		c = a.inner.Assemble()
	}
	c.Summary = ""
	c.Facts = nil
	if a.core != nil {
		if core := a.core(); core != "" {
			if c.System != "" {
				c.System += "\n\n"
			}
			c.System += "CORE:\n" + core
		}
	}
	return c
}

// stationIPv4 reports a home-network address on wlan0. The setup hotspot
// address does not count.
func stationIPv4() bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, ifc := range ifaces {
		if ifc.Name != "wlan0" {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, ad := range addrs {
			ipnet, ok := ad.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLoopback() {
				continue
			}
			if ipnet.IP.String() == "192.168.4.1" {
				continue
			}
			return true
		}
	}
	return false
}
