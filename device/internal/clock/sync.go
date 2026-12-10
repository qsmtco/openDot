package clock

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

// MinValidTime is the floor below which the device's wall clock is known to be
// unsynchronised. An Echo Dot 2 has no battery-backed RTC and boots at
// 2010-01-01 00:00:00 UTC; until CLOCK_REALTIME is stepped past this floor,
// standard X.509 certificate validation against public HTTPS endpoints (such
// as OpenRouter) fails with "certificate has expired or is not yet valid".
var (
	MinValidTime = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	MaxValidTime = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

const (
	ntpEpochOffset = 2208988800 // seconds between 1900-01-01 and 1970-01-01
	defaultNTPAddr = "pool.ntp.org:123"
	syncTimeout    = 4 * time.Second
	setupModePath  = "/run/setup-mode"
)

var (
	syncMu sync.Mutex

	// DefaultSyncer is the process-wide boot clock synchroniser used by the
	// daemon and HTTPS callers when CLOCK_REALTIME is still in 2010.
	DefaultSyncer = &Syncer{
		NTPServers: []string{defaultNTPAddr},
		Now:        time.Now,
		Step:       Step,
	}
)

// IsSynced reports whether t is within [MinValidTime, MaxValidTime).
func IsSynced(t time.Time) bool {
	return !t.Before(MinValidTime) && t.Before(MaxValidTime)
}

// Syncer queries standard SNTPv4 (UDP/123) first and falls back to the HTTP
// Date response header from the configured provider host over plain HTTP
// (without following redirects into HTTPS before the clock is set).
type Syncer struct {
	NTPServers []string
	HTTPClient *http.Client
	Now        func() time.Time
	Step       func(unixMs int64) error
}

func (s *Syncer) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Syncer) step(unixMs int64) error {
	if s != nil && s.Step != nil {
		return s.Step(unixMs)
	}
	return Step(unixMs)
}

func (s *Syncer) httpClient() *http.Client {
	if s != nil && s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{
		Timeout: syncTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// EnsureSynced steps CLOCK_REALTIME if the current wall clock is still below
// MinValidTime. Once synced, it is an immediate no-op.
func EnsureSynced(ctx context.Context, endpointURL string) error {
	if IsSynced(DefaultSyncer.now()) {
		return nil
	}
	_, _, err := DefaultSyncer.SyncOnce(ctx, endpointURL)
	return err
}

// SyncOnce fetches UTC time and steps the system clock if needed. It returns
// the applied timestamp and a short label naming the time source.
func (s *Syncer) SyncOnce(ctx context.Context, endpointURL string) (time.Time, string, error) {
	syncMu.Lock()
	defer syncMu.Unlock()

	if cur := s.now(); IsSynced(cur) {
		return cur, "already-synced", nil
	}

	var errs []error
	for _, srv := range s.NTPServers {
		if srv == "" {
			continue
		}
		t, err := querySNTP(ctx, srv)
		if err != nil {
			errs = append(errs, fmt.Errorf("ntp %s: %w", srv, err))
			continue
		}
		if err := s.apply(t); err != nil {
			return time.Time{}, "", err
		}
		return t, "ntp:" + srv, nil
	}

	if dateURL, ok := plainHTTPDateURL(endpointURL); ok {
		t, err := queryHTTPDate(ctx, s.httpClient(), dateURL)
		if err != nil {
			errs = append(errs, fmt.Errorf("http date %s: %w", dateURL, err))
		} else {
			if err := s.apply(t); err != nil {
				return time.Time{}, "", err
			}
			return t, "http:" + dateURL, nil
		}
	}

	if len(errs) == 0 {
		return time.Time{}, "", errors.New("clock: no time source configured")
	}
	return time.Time{}, "", errors.Join(errs...)
}

func (s *Syncer) apply(fetched time.Time) error {
	ms := fetched.UnixMilli()
	if ShouldStep(s.now(), ms) {
		return s.step(ms)
	}
	return nil
}

// RunBootSync waits in the background until the device is out of setup-AP mode
// and wlan0 has an IPv4 address, then steps the wall clock from 2010 to UTC
// present time and exits. This covers both cold boots with saved Wi-Fi and
// first-boot transitions from the setup AP onto the home LAN (which do not
// restart the daemon).
func RunBootSync(ctx context.Context, endpointFn func() string) {
	if IsSynced(DefaultSyncer.now()) {
		return
	}
	var lastErr string
	wait := 2 * time.Second
	for {
		if IsSynced(DefaultSyncer.now()) {
			return
		}
		if !inSetupMode() && wlan0HasIPv4() {
			ep := ""
			if endpointFn != nil {
				ep = endpointFn()
			}
			t, src, err := DefaultSyncer.SyncOnce(ctx, ep)
			if err == nil {
				log.Printf("[clock] wall clock synced to %s (%s)", t.UTC().Format(time.RFC3339), src)
				return
			}
			if msg := err.Error(); msg != lastErr {
				lastErr = msg
				log.Printf("[clock] sync pending: %v", err)
			}
			if wait < 30*time.Second {
				wait *= 2
				if wait > 30*time.Second {
					wait = 30 * time.Second
				}
			}
		} else {
			wait = 2 * time.Second
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func inSetupMode() bool {
	_, err := os.Stat(setupModePath)
	return err == nil
}

func wlan0HasIPv4() bool {
	ifc, err := net.InterfaceByName("wlan0")
	if err != nil {
		return false
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return false
	}
	for _, ad := range addrs {
		ipnet, ok := ad.(*net.IPNet)
		if !ok || ipnet.IP == nil {
			continue
		}
		ip4 := ipnet.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.String() == "192.168.4.1" {
			continue
		}
		return true
	}
	return false
}

// querySNTP performs a single RFC 4330 SNTPv4 client query over UDP.
func querySNTP(ctx context.Context, addr string) (time.Time, error) {
	d := net.Dialer{Timeout: syncTimeout}
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()

	deadline := time.Now().Add(syncTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return time.Time{}, err
	}

	var req [48]byte
	req[0] = 0x23 // LI=0, VN=4, Mode=3 (client)
	if _, err := conn.Write(req[:]); err != nil {
		return time.Time{}, err
	}

	var resp [48]byte
	n, err := conn.Read(resp[:])
	if err != nil {
		return time.Time{}, err
	}
	if n < 48 {
		return time.Time{}, fmt.Errorf("short sntp packet (%d bytes)", n)
	}
	li := (resp[0] >> 6) & 0x03
	mode := resp[0] & 0x07
	stratum := resp[1]
	if li == 3 {
		return time.Time{}, errors.New("server clock unsynchronised (LI=3)")
	}
	if mode != 4 && mode != 5 {
		return time.Time{}, fmt.Errorf("unexpected sntp mode %d", mode)
	}
	if stratum == 0 || stratum > 15 {
		return time.Time{}, fmt.Errorf("invalid sntp stratum %d", stratum)
	}

	sec := binary.BigEndian.Uint32(resp[40:44])
	frac := binary.BigEndian.Uint32(resp[44:48])
	if uint64(sec) <= ntpEpochOffset {
		return time.Time{}, fmt.Errorf("sntp timestamp before unix epoch (%d)", sec)
	}
	unixSec := int64(sec) - ntpEpochOffset
	nsec := (int64(frac) * 1_000_000_000) >> 32
	t := time.Unix(unixSec, nsec).UTC()
	if !IsSynced(t) {
		return time.Time{}, fmt.Errorf("sntp time %s outside plausible window", t.Format(time.RFC3339))
	}
	return t, nil
}

// plainHTTPDateURL derives an unencrypted HTTP URL on the configured provider
// host so its Date response header can be read before TLS can succeed.
func plainHTTPDateURL(endpointURL string) (string, bool) {
	if endpointURL == "" {
		return "", false
	}
	u, err := url.Parse(endpointURL)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	host := u.Hostname()
	if u.Scheme == "http" && u.Host != "" {
		host = u.Host
	} else if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "", false
	}
	return (&url.URL{Scheme: "http", Host: host, Path: "/"}).String(), true
}

func queryHTTPDate(ctx context.Context, client *http.Client, targetURL string) (time.Time, error) {
	reqCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, targetURL, nil)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	resp.Body.Close()

	raw := resp.Header.Get("Date")
	if raw == "" {
		return time.Time{}, errors.New("missing Date header")
	}
	t, err := http.ParseTime(raw)
	if err != nil {
		return time.Time{}, err
	}
	t = t.UTC()
	if !IsSynced(t) {
		return time.Time{}, fmt.Errorf("http Date %s outside plausible window", t.Format(time.RFC3339))
	}
	return t, nil
}
