package setup

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

// SuffixFromMAC is the last four hex digits of a MAC address, lower case,
// colons removed. An unreadable address is 0000.
func SuffixFromMAC(addr string) string {
	hex := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(addr), ":", ""))
	if len(hex) < 4 {
		return "0000"
	}
	return hex[len(hex)-4:]
}

func (a *App) ssid() string {
	b, err := os.ReadFile(a.Paths.MAC)
	if err != nil {
		log.Printf("[setup] mac: %v; SSID openDot-0000", err)
		return "openDot-0000"
	}
	return "openDot-" + SuffixFromMAC(string(b))
}

// APConf is the open setup network on p2p0. ap_scan=2 with mode=2 is the
// wpa_supplicant AP that beacons on this radio. frequency 2437 is channel 6.
func APConf(ssid string) string {
	return "ctrl_interface=/data/misc/wifi/ap/ctrl\n" +
		"ap_scan=2\n" +
		"ap_isolate=1\n" +
		"network={\n" +
		"\tssid=\"" + ssid + "\"\n" +
		"\tmode=2\n" +
		"\tfrequency=2437\n" +
		"\tkey_mgmt=NONE\n" +
		"}\n"
}

// Handoff stops treating the device as the setup AP and asks init to join.
// It does not reboot the kernel.
func (a *App) Handoff() error {
	if err := os.Remove(a.Paths.Mode); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(a.Paths.SetupRequested); err != nil && !os.IsNotExist(err) {
		return err
	}
	return atomicfile.Write(a.Paths.JoinRequested, []byte{}, 0o644)
}

func writeEmpty(path string) error {
	return atomicfile.Write(path, []byte{}, 0o600)
}

func osStat(path string) (os.FileInfo, error) { return os.Stat(path) }

func osRemove(path string) error { return os.Remove(path) }

var volumeFn func(int)
var memoryAPI Memory
var mdnsInfoFn func() MDNSInfo
var speakIPFn func() bool

// Bind connects the page to speaker volume and the memory store.
func Bind(vol func(int), mem Memory) {
	volumeFn = vol
	memoryAPI = mem
}

// BindDiscovery connects the page to live station-mode mDNS status and the
// on-demand spoken-IP announcer.
func BindDiscovery(mdnsFn func() MDNSInfo, speakFn func() bool) {
	mdnsInfoFn = mdnsFn
	speakIPFn = speakFn
}

// Active reports whether /run/setup-mode exists.
func Active() bool {
	_, err := os.Stat(DefaultPaths().Mode)
	return err == nil
}

// Rearm is what the action button calls during setup mode.
func Rearm() { log.Printf("[setup] rearm") }

// Run serves settings on :80 until ctx is cancelled. The AP binary is not
// required for the page; a missing supplicant is logged by the watcher.
func Run(ctx context.Context) error {
	app := New(DefaultPaths(), memoryAPI, volumeFn)
	app.MDNS = mdnsInfoFn
	app.SpeakIP = speakIPFn
	app.handoffPause = 400 * time.Millisecond
	hs := &http.Server{
		Addr:              ":80",
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Shutdown(shut)
	}()
	go watchSetup(ctx, app)
	go func() {
		if err := ListenDHCP(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[setup] dhcp: %v", err)
		}
	}()
	err := hs.ListenAndServe()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func watchSetup(ctx context.Context, app *App) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var started time.Time
	radio := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !app.setup() {
				started = time.Time{}
				radio = false
				continue
			}
			if started.IsZero() {
				started = time.Now()
				log.Printf("[setup] AP SSID %s", app.ssid())
			}
			if !radio {
				radio = true
				if err := bringAP(app.ssid()); err != nil {
					log.Printf("[setup] AP: %v", err)
				}
			}
			if time.Since(started) > 10*time.Minute {
				log.Printf("[setup] AP expired")
				started = time.Time{}
			}
		}
	}
}
