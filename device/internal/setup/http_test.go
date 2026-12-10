package setup

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/wifi"
	"golang.org/x/crypto/bcrypt"
)

func testApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	p := Paths{
		Mode:           filepath.Join(dir, "setup-mode"),
		SetupRequested: filepath.Join(dir, "setup.requested"),
		JoinRequested:  filepath.Join(dir, "join-requested"),
		WpaConf:        filepath.Join(dir, "wpa.conf"),
		Config:         filepath.Join(dir, "config.json"),
		MAC:            filepath.Join(dir, "address"),
	}
	a := New(p, nil, nil)
	a.allowFetch = false
	a.scanFn = func() ([]wifi.Network, error) {
		return []wifi.Network{{SSID: "Cafe", SSIDHex: "43616665", Signal: -40}}, nil
	}
	a.writeStation = func(ssid []byte, psk string) error {
		return os.WriteFile(p.WpaConf, []byte(string(ssid)+"\n"+psk), 0o600)
	}
	return a, dir
}

func noFollow() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func TestSetupWifiDoesNotNeedPIN(t *testing.T) {
	a, dir := testApp(t)
	if err := os.WriteFile(a.Paths.Mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := noFollow().PostForm(s.URL+"/wifi", map[string][]string{
		"ssid_hex": {"43616665"},
		"psk":      {"password1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 303 && res.StatusCode != 302 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d %s", res.StatusCode, b)
	}
	if _, err := os.Stat(filepath.Join(dir, "join-requested")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Paths.Mode); !os.IsNotExist(err) {
		t.Fatal("setup mode file still present")
	}
}

func TestShortPassphraseStaysOnForm(t *testing.T) {
	a, _ := testApp(t)
	if err := os.WriteFile(a.Paths.Mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Use the real validator, not a writer that hides it.
	a.writeStation = wifi.WriteStationConf
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := http.PostForm(s.URL+"/wifi", map[string][]string{
		"ssid": {"home"},
		"psk":  {"short"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 400 {
		t.Fatalf("status %d %s", res.StatusCode, b)
	}
	if _, err := os.Stat(a.Paths.JoinRequested); !os.IsNotExist(err) {
		t.Fatal("join requested after a bad passphrase")
	}
}

func TestPINRoundTripAndTokenHidden(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	const token = "super-secret-token-xyz"
	res, err := http.PostForm(s.URL+"/pin", map[string][]string{
		"pin": {"1234"}, "pin2": {"9999"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("mismatch status %d", res.StatusCode)
	}
	if _, err := os.Stat(a.Paths.Config); !os.IsNotExist(err) {
		t.Fatal("mismatch stored a file")
	}
	res, err = noFollow().PostForm(s.URL+"/pin", map[string][]string{
		"pin": {"1234"}, "pin2": {"1234"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 303 && res.StatusCode != 200 {
		t.Fatalf("set pin %d", res.StatusCode)
	}
	cfg := opendotcfg.Read(a.Paths.Config)
	if !strings.HasPrefix(cfg.PinHash, "$2") {
		t.Fatalf("hash %q", cfg.PinHash)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(cfg.PinHash), []byte("1234")); err != nil {
		t.Fatal(err)
	}
	c := res.Cookies()
	if len(c) == 0 || c[0].Name != "od" {
		t.Fatal("no session")
	}

	unauth, err := http.PostForm(s.URL+"/settings", map[string][]string{"model": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != 401 {
		t.Fatalf("unauth %d", unauth.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader("endpoint="+opendotcfg.Defaults().Endpoint+"&model=openai/gpt-audio&token="+token+"&memoryOn=1&cleanupOn=1&recentTurns=16&summaryEvery=10&volume=40&wakeModel=hey_jarvis_v0.1&system=Be+brief."))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c[0])
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := opendotcfg.Read(a.Paths.Config).Token; got != token {
		t.Fatalf("token %q", got)
	}

	req, _ = http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(c[0])
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if bytes.Contains(body, []byte(token)) {
		t.Fatal("token rendered")
	}
	if !bytes.Contains(body, []byte("Saved")) {
		t.Fatalf("placeholder missing: %s", body)
	}

	// A second server on the same file has the hash and no session.
	b := New(a.Paths, nil, nil)
	b.allowFetch = false
	b.scanFn = a.scanFn
	s2 := httptest.NewServer(b.Handler())
	defer s2.Close()
	res, err = http.Get(s2.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Contains(page, []byte("Unlock")) {
		t.Fatalf("expected pin form: %s", page)
	}
	bad, err := http.PostForm(s2.URL+"/pin", map[string][]string{"pin": {"nope"}})
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != 401 {
		t.Fatalf("wrong pin %d", bad.StatusCode)
	}
}

func TestMemoryAbsentIs503(t *testing.T) {
	a, _ := testApp(t)
	if err := opendotcfg.Save(a.Paths.Config, opendotcfg.Defaults()); err != nil {
		t.Fatal(err)
	}
	// plant a hash and session by posting the pin
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	// defaults have no pin, so set one
	res, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, s.URL+"/memory/export", nil)
	req.AddCookie(res.Cookies()[0])
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 503 {
		t.Fatalf("status %d %s", res.StatusCode, body)
	}
}

func TestCaptiveRedirect(t *testing.T) {
	a, _ := testApp(t)
	os.WriteFile(a.Paths.Mode, nil, 0o644)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(s.URL + "/generate_204")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 302 || res.Header.Get("Location") != "http://192.168.4.1/" {
		t.Fatalf("status %d loc %s", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestMACSuffixesDiffer(t *testing.T) {
	a := SuffixFromMAC("aa:bb:cc:dd:ee:01")
	b := SuffixFromMAC("aa:bb:cc:dd:ee:02")
	if a == b || a != "ee01" || b != "ee02" {
		t.Fatalf("%s %s", a, b)
	}
	if SuffixFromMAC("") != "0000" {
		t.Fatal("empty")
	}
}

func TestClearWithoutConfirm(t *testing.T) {
	a, _ := testApp(t)
	mem := &memFake{turns: 3}
	a.Mem = mem
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, _ := http.NewRequest(http.MethodPost, s.URL+"/memory/clear", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(res.Cookies()[0])
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 400 || mem.cleared {
		t.Fatalf("status %d cleared %v", res.StatusCode, mem.cleared)
	}
}

func TestLogoAndSharedThemeAcrossSetupAndSettings(t *testing.T) {
	a, _ := testApp(t)
	if err := os.WriteFile(a.Paths.Mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(a.Handler())
	defer s.Close()

	// 1. Logo asset serves without a session in setup-AP mode.
	logoRes, err := http.Get(s.URL + "/static/logo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	logoBytes, _ := io.ReadAll(logoRes.Body)
	logoRes.Body.Close()
	if logoRes.StatusCode != 200 || logoRes.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("setup logo status=%d ct=%q", logoRes.StatusCode, logoRes.Header.Get("Content-Type"))
	}
	if len(logoBytes) < 1024 || logoBytes[0] != 0xff || logoBytes[1] != 0xd8 {
		t.Fatalf("unexpected jpeg header len=%d", len(logoBytes))
	}

	// 2. First-boot setup-AP page embeds the logo and shared theme tokens.
	apRes, err := http.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	apHTML, _ := io.ReadAll(apRes.Body)
	apRes.Body.Close()
	for _, want := range []string{`src="/static/logo.jpg"`, `--blue:#2a7af3`, `class="brand"`, `Join Wi-Fi`} {
		if !bytes.Contains(apHTML, []byte(want)) {
			t.Fatalf("setup page missing %q", want)
		}
	}

	// 3. Switch to LAN mode, set PIN, verify PIN screen + authenticated settings page share the same logo and theme.
	_ = os.Remove(a.Paths.Mode)
	pinScreenRes, err := http.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	pinHTML, _ := io.ReadAll(pinScreenRes.Body)
	pinScreenRes.Body.Close()
	if !bytes.Contains(pinHTML, []byte(`src="/static/logo.jpg"`)) {
		t.Fatal("set-PIN page missing logo")
	}

	pinSet, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinSet.Body.Close()

	req, _ := http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(pinSet.Cookies()[0])
	lanRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lanHTML, _ := io.ReadAll(lanRes.Body)
	lanRes.Body.Close()
	for _, want := range []string{`src="/static/logo.jpg"`, `--blue:#2a7af3`, `class="brand"`, `Provider &amp; Voice`} {
		if !bytes.Contains(lanHTML, []byte(want)) {
			t.Fatalf("settings page missing %q", want)
		}
	}

	// Logo still serves on LAN without cookies (needed on AskPIN / SetPIN screens).
	logoLAN, err := http.Get(s.URL + "/static/logo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	logoLAN.Body.Close()
	if logoLAN.StatusCode != 200 {
		t.Fatalf("lan logo status=%d", logoLAN.StatusCode)
	}
}

type memFake struct {
	turns   int
	cleared bool
}

func (m *memFake) Stats() (int, int)       { return 10, m.turns }
func (m *memFake) Export() ([]byte, error) { return []byte(`{"version":1}`), nil }
func (m *memFake) Import([]byte) error     { return nil }
func (m *memFake) Clear() error            { m.cleared = true; return nil }
