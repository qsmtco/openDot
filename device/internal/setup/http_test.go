package setup

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	v2mem "github.com/wilbowes/EchoMuse/internal/v2/mem"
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

	req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader("toolEndpoint="+opendotcfg.Defaults().ToolEndpoint+"&speechEndpoint="+opendotcfg.Defaults().SpeechEndpoint+"&model=openai/gpt-audio&token="+token+"&memoryOn=1&recentTurns=16&volume=40&wakeModel=hey_jarvis_v0.1&system=Be+brief."))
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
	for _, want := range []string{
		`src="/static/logo.jpg"`, `--blue:#2a7af3`, `class="brand"`, `Provider &amp; Voice`,
		`for="tab-address"`, `for="tab-voice"`, `for="tab-tools"`, `for="tab-accounts"`, `for="tab-system"`,
		`Device Address`, `Device &amp; Memory`, `Version 2`, `Email, contacts, calendar`,
		`Texting and calling`, `Wi-Fi Connection`, `Memory Backup`, `Factory Reset`,
		`name="model"`, `name="textModel"`, `name="toolEndpoint"`, `name="speechEndpoint"`, `name="webSearchEnabled"`,
		`Only use text-to-speech models in this input box.`,
	} {
		if !bytes.Contains(lanHTML, []byte(want)) {
			t.Fatalf("settings page missing %q", want)
		}
	}
	if bytes.Contains(lanHTML, []byte(`name="endpoint"`)) {
		t.Fatal("shared endpoint field is still on the page")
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

// TestSettingsAckSwitchesSave covers SPEC §4: the three Voice-tab
// checkboxes round-trip through postSettings checked and unchecked
// (an unchecked box is absent from the form, so reads false), and
// changedFields names each switch that flipped. ackIdentityChanged
// stays false for a switch-only change: no clip is rebuilt.
func TestSettingsAckSwitchesSave(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	// Set a PIN and keep the session cookie, as TestPINRoundTrip does.
	pinRes, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinRes.Body.Close()
	if len(pinRes.Cookies()) == 0 {
		t.Fatal("no session")
	}
	cookie := pinRes.Cookies()[0]

	post := func(body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		res, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusSeeOther {
			t.Fatalf("postSettings status %d, want %d (see other)", res.StatusCode, http.StatusSeeOther)
		}
	}
	base := "toolEndpoint=" + opendotcfg.Defaults().ToolEndpoint + "&speechEndpoint=" + opendotcfg.Defaults().SpeechEndpoint + "&model=m&memoryOn=1&recentTurns=16&volume=40&wakeModel=hey_jarvis_v0.1&system=Be+brief."

	// renderChecked GETs the settings page and reports, for each of the
	// three ack switches, whether its checkbox tag carries the checked
	// attribute. The page template is half of SPEC §4; without this the
	// {{if .Cfg.X}}checked{{end}} renderer could be deleted or bound to
	// the wrong field with the whole suite still green.
	renderChecked := func() map[string]bool {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, s.URL+"/", nil)
		req.AddCookie(cookie)
		res, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET / status %d, want 200", res.StatusCode)
		}
		// Every checkbox must sit inside the one settings form. The page
		// has other forms (wifi, pin, announce-ip), so bound on the
		// settings form's own <form ...> and the first </form> after it.
		form := bytes.Index(body, []byte(`action="/settings"`))
		if form < 0 {
			t.Fatal("settings form not found on the page")
		}
		rel := bytes.Index(body[form:], []byte(`</form>`))
		if rel < 0 {
			t.Fatal("settings form has no closing tag")
		}
		end := form + rel
		out := map[string]bool{}
		for _, name := range []string{"ackPrefetch", "ackSideTalk", "ackFastPath"} {
			tag := []byte(`name="` + name + `"`)
			i := bytes.Index(body, tag)
			if i < 0 {
				t.Fatalf("checkbox %q missing from the page", name)
			}
			if i < form || i > end {
				t.Fatalf("checkbox %q is outside the settings form", name)
			}
			// The tag ends at the next '>'; look for the checked
			// attribute inside it.
			stop := bytes.IndexByte(body[i:], '>')
			if stop < 0 {
				t.Fatalf("checkbox %q has no closing '>'", name)
			}
			out[name] = bytes.Contains(body[i:i+stop], []byte("checked"))
		}
		return out
	}

	// Checked: all three boxes present with value 1.
	post(base + "&ackPrefetch=1&ackSideTalk=1&ackFastPath=1")
	got := opendotcfg.Read(a.Paths.Config)
	if !got.AckPrefetch || !got.AckSideTalk || !got.AckFastPath {
		t.Fatalf("checked switches did not save: prefetch=%v sideTalk=%v fastPath=%v", got.AckPrefetch, got.AckSideTalk, got.AckFastPath)
	}
	if cfg := got.AsTurn(); !cfg.AckPrefetch || !cfg.AckSideTalk || !cfg.AckFastPath {
		t.Fatalf("AsTurn did not carry checked switches: %+v", cfg)
	}
	if ackIdentityChanged(got, got) {
		t.Fatal("ackIdentityChanged(self) must be false")
	}
	// The rendered page reflects the saved state: all three checked.
	if c := renderChecked(); !c["ackPrefetch"] || !c["ackSideTalk"] || !c["ackFastPath"] {
		t.Fatalf("checked state not rendered: %v", c)
	}

	// Unchecked: the boxes are absent from the body, so all three read
	// false — and changedFields names exactly the three that flipped.
	// prev comes from disk (the checked state), not Defaults(): the base
	// body saves model=m, so Defaults() would differ in Model and
	// ackIdentityChanged would be true for a reason unrelated to the
	// switches.
	prev := got
	post(base)
	got = opendotcfg.Read(a.Paths.Config)
	if got.AckPrefetch || got.AckSideTalk || got.AckFastPath {
		t.Fatalf("unchecked switches did not clear: prefetch=%v sideTalk=%v fastPath=%v", got.AckPrefetch, got.AckSideTalk, got.AckFastPath)
	}
	fields := changedFields(prev, got)
	for _, want := range []string{"ackPrefetch", "ackSideTalk", "ackFastPath"} {
		found := false
		for _, f := range fields {
			if f == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("changedFields %v missing %q", fields, want)
		}
	}
	if ackIdentityChanged(prev, got) {
		t.Fatal("a switch-only change must not rebuild clips: ackIdentityChanged true")
	}
	// Unchecked renders with no checked attribute on any of the three.
	if c := renderChecked(); c["ackPrefetch"] || c["ackSideTalk"] || c["ackFastPath"] {
		t.Fatalf("unchecked state rendered checked: %v", c)
	}

	// Mixed: only ackSideTalk checked. Capture prev from disk before the
	// post so changedFields reflects exactly this post's flips (the base
	// body otherwise differs from Defaults() in model/volume/system).
	prev = opendotcfg.Read(a.Paths.Config)
	post(base + "&ackSideTalk=1")
	got = opendotcfg.Read(a.Paths.Config)
	if got.AckPrefetch || !got.AckSideTalk || got.AckFastPath {
		t.Fatalf("mixed switches: prefetch=%v sideTalk=%v fastPath=%v, want false/true/false", got.AckPrefetch, got.AckSideTalk, got.AckFastPath)
	}
	if fields := changedFields(prev, got); len(fields) != 1 || fields[0] != "ackSideTalk" {
		t.Fatalf("changedFields for mixed post = %v, want [ackSideTalk]", fields)
	}
	// Mixed renders exactly the one checked switch.
	if c := renderChecked(); c["ackPrefetch"] || !c["ackSideTalk"] || c["ackFastPath"] {
		t.Fatalf("mixed state rendered wrong: %v", c)
	}
}

// TestSettingsHearFieldsSave (§2.7): the base form PLUS the three
// bounded-reasoning fields saves with 303, and the written file carries the
// posted values — including an explicit "hearMaxTokens": 0 for a blank
// submit, because Save marshals the whole V2 struct and the field has no
// omitempty (§2.2). The blank keeps the previous value (0 on a default
// config); a user-set cap is never regressed, because posting hearMaxTokens=0
// is rejected by setIntV2Optional's lo=1.
func TestSettingsHearFieldsSave(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	pinRes, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinRes.Body.Close()
	if len(pinRes.Cookies()) == 0 {
		t.Fatal("no session")
	}
	cookie := pinRes.Cookies()[0]
	post := func(body string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		res, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	base := "toolEndpoint=" + opendotcfg.Defaults().ToolEndpoint + "&speechEndpoint=" + opendotcfg.Defaults().SpeechEndpoint + "&model=m&memoryOn=1&recentTurns=16&volume=40&wakeModel=hey_jarvis_v0.1&system=Be+brief."

	// The base form plus the three hear fields, blank max tokens: saves.
	if code := post(base + "&reasoningEffort=minimal&hearTimeoutSeconds=25&hearMaxTokens="); code != http.StatusSeeOther {
		t.Fatalf("hear fields post status %d, want %d", code, http.StatusSeeOther)
	}
	got := opendotcfg.Read(a.Paths.Config)
	if got.V2.ReasoningEffort != "minimal" {
		t.Fatalf("reasoningEffort %q, want minimal", got.V2.ReasoningEffort)
	}
	if got.V2.HearTimeoutSeconds != 25 {
		t.Fatalf("hearTimeoutSeconds %d, want 25", got.V2.HearTimeoutSeconds)
	}
	if got.V2.HearMaxTokens != 0 {
		t.Fatalf("hearMaxTokens %d, want an explicit 0 (no omitempty: Save writes the key)", got.V2.HearMaxTokens)
	}
	saved := mustReadSetting(t, a.Paths.Config)
	for _, want := range []string{`"reasoningEffort": "minimal"`, `"hearTimeoutSeconds": 25`, `"hearMaxTokens": 0`} {
		if !strings.Contains(saved, want) {
			t.Fatalf("saved file missing %s:\n%s", want, saved)
		}
	}

	// A user-set cap round-trips.
	if code := post(base + "&reasoningEffort=low&hearTimeoutSeconds=90&hearMaxTokens=256"); code != http.StatusSeeOther {
		t.Fatalf("cap post status %d, want %d", code, http.StatusSeeOther)
	}
	got = opendotcfg.Read(a.Paths.Config)
	if got.V2.ReasoningEffort != "low" || got.V2.HearTimeoutSeconds != 90 || got.V2.HearMaxTokens != 256 {
		t.Fatalf("cap values did not save: %+v", got.V2)
	}

	// A blank effort keeps the current value (no-op), not a reset and not a 400.
	if code := post(base + "&reasoningEffort=&hearTimeoutSeconds=25&hearMaxTokens=256"); code != http.StatusSeeOther {
		t.Fatalf("blank effort status %d, want %d", code, http.StatusSeeOther)
	}
	if got = opendotcfg.Read(a.Paths.Config); got.V2.ReasoningEffort != "low" {
		t.Fatalf("blank effort reset the value to %q, want the previous low", got.V2.ReasoningEffort)
	}
	// A blank max tokens keeps the previous value (setIntV2Optional leaves
	// dst untouched), so a user-set cap is never silently disabled by a
	// blank submit (§2.7).
	if code := post(base + "&reasoningEffort=low&hearTimeoutSeconds=25&hearMaxTokens="); code != http.StatusSeeOther {
		t.Fatalf("blank max tokens status %d, want %d", code, http.StatusSeeOther)
	}
	if got = opendotcfg.Read(a.Paths.Config); got.V2.HearMaxTokens != 256 {
		t.Fatalf("blank max tokens reset the cap to %d, want the previous 256", got.V2.HearMaxTokens)
	}

	// Rejections: unknown effort, out-of-range timeout, hearMaxTokens=0
	// (which is the "regress a user cap" attempt the helper must refuse).
	for _, tc := range []struct{ name, body string }{
		{"unknown effort", base + "&reasoningEffort=minimalx"},
		{"zero timeout", base + "&hearTimeoutSeconds=0"},
		{"negative timeout", base + "&hearTimeoutSeconds=-1"},
		{"zero max tokens", base + "&hearMaxTokens=0"},
	} {
		if code := post(tc.body); code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", tc.name, code)
		}
	}
	if got = opendotcfg.Read(a.Paths.Config); got.V2.ReasoningEffort != "low" || got.V2.HearTimeoutSeconds != 25 || got.V2.HearMaxTokens != 256 {
		t.Fatalf("a rejected post modified the saved file: %+v", got.V2)
	}
}

// mustReadSetting is mustRead under the settings test's name.
func mustReadSetting(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetupWifiRendersCompletionPageAndMarksFirstJoinAnnounce(t *testing.T) {
	a, _ := testApp(t)
	if err := os.WriteFile(a.Paths.Mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Paths.MAC, []byte("fc:65:de:11:ce:a6\n"), 0o644); err != nil {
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
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 OK HTML confirmation page", res.StatusCode)
	}
	html := string(body)
	for _, want := range []string{
		"Your Dot is joining your Wi-Fi now. This page will disconnect",
		"Reconnect your phone to your home Wi-Fi, then open",
		"http://opendot.local",
		"http://opendot-cea6.local",
		"Listen to your Dot",
		"type the numbers it says into your browser instead",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("confirmation page missing %q:\n%s", want, html)
		}
	}
	for _, forbidden := range []string{"router", "DHCP", "dhcp"} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("confirmation page must not reference %q", forbidden)
		}
	}
	if _, err := os.Stat(a.Paths.AnnouncePending); err != nil {
		t.Fatalf("expected AnnouncePending marker at %s: %v", a.Paths.AnnouncePending, err)
	}
}

func TestSetupWifiFlushesCompletePageBeforeDelayedHandoff(t *testing.T) {
	a, _ := testApp(t)
	a.handoffPause = 80 * time.Millisecond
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
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !bytes.Contains(body, []byte("</html>")) {
		t.Fatalf("incomplete HTML body received: %s", body)
	}
	// Immediately upon receiving the complete HTML response, setup-mode is
	// STILL present (AP has not torn down mid-response).
	if _, err := os.Stat(a.Paths.Mode); err != nil {
		t.Fatalf("setup-mode was torn down before HTTP response finished: %v", err)
	}
	// After the grace window elapses, Handoff() removes setup-mode and writes join-requested.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(a.Paths.JoinRequested); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("delayed Handoff did not write join-requested")
}

func TestSettingsPageReflectsMDNSClaimAndYieldAndSpeakIPAuth(t *testing.T) {
	a, _ := testApp(t)
	if err := os.WriteFile(a.Paths.MAC, []byte("fc:65:de:00:be:ef\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	claimed := true
	ip := "192.168.1.42"
	spokenCount := 0
	a.MDNS = func() MDNSInfo {
		return MDNSInfo{
			Active:         true,
			UniqueHostname: "opendot-beef.local",
			ShortHostname:  "opendot.local",
			ShortClaimed:   claimed,
			IP:             ip,
		}
	}

	// Setup-mode sad path: /announce-ip must return 404 while in setup mode.
	if err := os.WriteFile(a.Paths.Mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(a.Handler())
	defer s.Close()

	setupAnnRes, err := noFollow().PostForm(s.URL+"/announce-ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	setupAnnRes.Body.Close()
	if setupAnnRes.StatusCode != http.StatusNotFound {
		t.Fatalf("setup-mode /announce-ip = %d, want 404", setupAnnRes.StatusCode)
	}
	_ = os.Remove(a.Paths.Mode)

	// Set PIN to get an authenticated LAN session.
	pinRes, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinRes.Body.Close()
	cookie := pinRes.Cookies()[0]

	// Unauthenticated sad path: /announce-ip without PIN cookie -> 401.
	unauthRes, err := noFollow().PostForm(s.URL+"/announce-ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	unauthRes.Body.Close()
	if unauthRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /announce-ip = %d, want 401", unauthRes.StatusCode)
	}

	// Unavailable sad path: SpeakIP nil -> 503.
	req503, _ := http.NewRequest(http.MethodPost, s.URL+"/announce-ip", nil)
	req503.AddCookie(cookie)
	res503, err := noFollow().Do(req503)
	if err != nil {
		t.Fatal(err)
	}
	res503.Body.Close()
	if res503.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("nil SpeakIP /announce-ip = %d, want 503", res503.StatusCode)
	}

	// Wire SpeakIP and verify POST /announce-ip triggers announcement.
	a.SpeakIP = func() bool {
		spokenCount++
		return true
	}
	reqSpeak, _ := http.NewRequest(http.MethodPost, s.URL+"/announce-ip", nil)
	reqSpeak.AddCookie(cookie)
	resSpeak, err := noFollow().Do(reqSpeak)
	if err != nil {
		t.Fatal(err)
	}
	resSpeak.Body.Close()
	if resSpeak.StatusCode != http.StatusSeeOther || spokenCount != 1 {
		t.Fatalf("POST /announce-ip status=%d spokenCount=%d, want 303 and 1", resSpeak.StatusCode, spokenCount)
	}

	// Case 1: ShortClaimed == true -> shows opendot.local, opendot-beef.local, IP, and Speak IP address button.
	reqClaimed, _ := http.NewRequest(http.MethodGet, s.URL+"/", nil)
	reqClaimed.AddCookie(cookie)
	resClaimed, err := http.DefaultClient.Do(reqClaimed)
	if err != nil {
		t.Fatal(err)
	}
	claimedBytes, _ := io.ReadAll(resClaimed.Body)
	resClaimed.Body.Close()
	claimedHTML := string(claimedBytes)
	for _, want := range []string{"http://opendot.local", "http://opendot-beef.local", "192.168.1.42", "Speak IP address"} {
		if !strings.Contains(claimedHTML, want) {
			t.Fatalf("claimed settings page missing %q", want)
		}
	}

	// Case 2 (R2.5): ShortClaimed == false (yielded to another Dot) -> shows
	// opendot-beef.local and IP, and MUST NOT show opendot.local anywhere.
	claimed = false
	ip = "192.168.1.43"
	reqYielded, _ := http.NewRequest(http.MethodGet, s.URL+"/", nil)
	reqYielded.AddCookie(cookie)
	resYielded, err := http.DefaultClient.Do(reqYielded)
	if err != nil {
		t.Fatal(err)
	}
	yieldedBytes, _ := io.ReadAll(resYielded.Body)
	resYielded.Body.Close()
	yieldedHTML := string(yieldedBytes)
	for _, want := range []string{"http://opendot-beef.local", "192.168.1.43", "Speak IP address"} {
		if !strings.Contains(yieldedHTML, want) {
			t.Fatalf("yielded settings page missing %q", want)
		}
	}
	if strings.Contains(yieldedHTML, "opendot.local") {
		t.Fatalf("yielded settings page must NEVER show opendot.local:\n%s", yieldedHTML)
	}
}

func TestSpeechModelAcceptsAnyID(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{
		"pin": {"1234"}, "pin2": {"1234"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	c := res.Cookies()
	if len(c) == 0 {
		t.Fatal("no session")
	}
	const model = "fish-audio/s3-pro:free"
	body := "toolEndpoint=" + opendotcfg.Defaults().ToolEndpoint + "&speechEndpoint=" + opendotcfg.Defaults().SpeechEndpoint + "&model=" + model + "&memoryOn=1&recentTurns=16&volume=40&wakeModel=hey_coco&v2=1&textModel=google/gemini-3.7-flash"
	req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(c[0])
	res, err = noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := opendotcfg.Read(a.Paths.Config).Model; got != model {
		t.Fatalf("model %q", got)
	}
	req, _ = http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(c[0])
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Contains(page, []byte("Only use text-to-speech models in this input box.")) {
		t.Fatal("warning missing")
	}
	if bytes.Contains(page, []byte("not in the audio list")) {
		t.Fatal("audio list check still shown")
	}
	if !bytes.Contains(page, []byte(`value="`+model+`"`)) {
		t.Fatal("typed model was not kept")
	}
}

func TestAnswerInstructionsBox(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	pinSet, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinSet.Body.Close()
	cookie := pinSet.Cookies()[0]

	req, _ := http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	voiceStart := bytes.Index(page, []byte(`id="panel-voice"`))
	voiceEnd := bytes.Index(page, []byte(`id="panel-tools"`))
	if voiceStart < 0 || voiceEnd < voiceStart {
		t.Fatal("voice tab missing")
	}
	voice := page[voiceStart:voiceEnd]
	for _, want := range []string{
		`name="instructions"`,
		opendotcfg.DefaultInstructions,
		`name="model"`,
		`name="voice"`,
		`name="textModel"`,
		`name="toolEndpoint"`,
		`name="speechEndpoint"`,
		`name="ackTask"`,
		`name="ackLookup"`,
		`name="assistantName"`,
	} {
		if !bytes.Contains(voice, []byte(want)) {
			t.Fatalf("voice tab missing %q", want)
		}
	}
	if !bytes.Contains(page, []byte(`for="tab-address"`)) || !bytes.Contains(page, []byte(`for="tab-system"`)) {
		t.Fatal("tabs removed")
	}
	if bytes.Count(page, []byte(`name="instructions"`)) != 1 {
		t.Fatal("instruction box was not a single voice-tab field")
	}

	post := func(instructions string, include bool) {
		t.Helper()
		form := url.Values{
			"toolEndpoint":   {opendotcfg.Defaults().ToolEndpoint},
			"speechEndpoint": {opendotcfg.Defaults().SpeechEndpoint},
			"model":          {"heygen/heygen-voice-1-turbo:free"},
			"voice":          {"nadine"},
			"textModel":      {"google/gemini-3.7-flash"},
		}
		if include {
			form.Set("instructions", instructions)
		}
		req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		res, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 303 {
			t.Fatalf("save status %d", res.StatusCode)
		}
	}
	post("Say the word biscuit.", true)
	if got := opendotcfg.Read(a.Paths.Config).Instructions; got != "Say the word biscuit." {
		t.Fatalf("saved %q", got)
	}
	if opendotcfg.Read(a.Paths.Config).Model != "heygen/heygen-voice-1-turbo:free" {
		t.Fatal("speech model changed")
	}
	post("", false)
	if got := opendotcfg.Read(a.Paths.Config).Instructions; got != "Say the word biscuit." {
		t.Fatalf("omitted field changed %q", got)
	}
	post("Keep it short.\r\nNo links.\r\n", true)
	if got := opendotcfg.Read(a.Paths.Config).Instructions; got != "Keep it short.\nNo links." {
		t.Fatalf("crlf saved %q", got)
	}
	post(" \r\n ", true)
	if got := opendotcfg.Read(a.Paths.Config).Instructions; got != "" {
		t.Fatalf("blank saved %q", got)
	}
	post("", false)
	if got := opendotcfg.Read(a.Paths.Config).Instructions; got != "" {
		t.Fatalf("omitted field restored %q", got)
	}

	marked := opendotcfg.Read(a.Paths.Config)
	marked.Instructions = `</textarea><script>alert(1)</script>`
	if err := opendotcfg.Save(a.Paths.Config, marked); err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(cookie)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if bytes.Contains(page, []byte(`<script>alert(1)</script>`)) {
		t.Fatal("instruction markup was not escaped")
	}
	if !bytes.Contains(page, []byte(`&lt;/textarea&gt;&lt;script&gt;alert(1)&lt;/script&gt;`)) {
		t.Fatal("escaped instruction text missing")
	}
}

func TestAssistantNameSave(t *testing.T) {
	a, _ := testApp(t)
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	pinSet, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	pinSet.Body.Close()
	cookie := pinSet.Cookies()[0]
	post := func(name string, include bool) {
		t.Helper()
		form := url.Values{
			"toolEndpoint":   {opendotcfg.Defaults().ToolEndpoint},
			"speechEndpoint": {opendotcfg.Defaults().SpeechEndpoint},
			"model":          {"heygen/heygen-voice-1-turbo:free"},
			"voice":          {"nadine"},
		}
		if include {
			form.Set("assistantName", name)
		}
		req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		res, err := noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 303 {
			t.Fatalf("save status %d", res.StatusCode)
		}
	}
	post("Ada", true)
	if got := opendotcfg.Read(a.Paths.Config).AssistantName; got != "Ada" {
		t.Fatalf("saved %q", got)
	}
	long := url.Values{
		"toolEndpoint":   {opendotcfg.Defaults().ToolEndpoint},
		"speechEndpoint": {opendotcfg.Defaults().SpeechEndpoint},
		"model":          {"heygen/heygen-voice-1-turbo:free"},
		"assistantName":  {strings.Repeat("a", 81)},
	}
	req, _ := http.NewRequest(http.MethodPost, s.URL+"/settings", strings.NewReader(long.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	res, err := noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("long name status %d", res.StatusCode)
	}
	if got := opendotcfg.Read(a.Paths.Config).AssistantName; got != "Ada" {
		t.Fatalf("long name overwrote %q", got)
	}
	post("", false)
	if got := opendotcfg.Read(a.Paths.Config).AssistantName; got != "Ada" {
		t.Fatalf("omitted field cleared %q", got)
	}
	post("  ", true)
	if got := opendotcfg.Read(a.Paths.Config).AssistantName; got != "" {
		t.Fatalf("blank name %q", got)
	}
	marked := opendotcfg.Read(a.Paths.Config)
	marked.AssistantName = `"><script>alert(1)</script>`
	if err := opendotcfg.Save(a.Paths.Config, marked); err != nil {
		t.Fatal(err)
	}
	req, err = http.NewRequest(http.MethodGet, s.URL+"/", nil)
	req.AddCookie(cookie)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if bytes.Contains(page, []byte(`<script>alert(1)</script>`)) {
		t.Fatal("name markup was not escaped")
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
func (m *memFake) CoreTokens() int         { return 0 }

// R-9: /reset leaves no CORE.md, week files, index, or memory.json. Uses the
// real v2 store bound as Mem, driven through the HTTP routes.
func TestResetClearsV2Memory(t *testing.T) {
	a, _ := testApp(t)
	dir := t.TempDir()
	st := &v2mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }, Loc: time.UTC}
	if _, err := st.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Promote([]v2mem.Entry{{Date: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Text: "core fact", Core: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(filepath.Dir(a.Paths.Config), "memory.json")
	if err := os.WriteFile(legacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Mem = st
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	cookie := res.Cookies()[0]
	res.Body.Close()
	req, _ := http.NewRequest(http.MethodPost, s.URL+"/reset", strings.NewReader("confirm=factory"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	res, err = noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset status %d", res.StatusCode)
	}
	if _, err := os.Stat(st.CorePath); !os.IsNotExist(err) {
		t.Fatal("CORE.md survived reset")
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("memory.json survived reset")
	}
	for _, p := range []string{filepath.Join(dir, "memory", "index.bm25.json")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived reset", p)
		}
	}
	weeks, _ := filepath.Glob(filepath.Join(dir, "memory", "*.md"))
	if len(weeks) != 0 {
		t.Fatalf("week files survived reset: %v", weeks)
	}
}

// /memory/clear also deletes the legacy memory.json beside Paths.Config,
// not just the v2 store (see postReset). Regression test for postClear
// leaving memory.json behind while reporting success.
func TestClearDeletesLegacyMemoryJSON(t *testing.T) {
	a, _ := testApp(t)
	legacy := filepath.Join(filepath.Dir(a.Paths.Config), "memory.json")
	if err := os.WriteFile(legacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	mem := &memFake{}
	a.Mem = mem
	s := httptest.NewServer(a.Handler())
	defer s.Close()
	res, err := noFollow().PostForm(s.URL+"/pin", map[string][]string{"pin": {"1234"}, "pin2": {"1234"}})
	if err != nil {
		t.Fatal(err)
	}
	cookie := res.Cookies()[0]
	res.Body.Close()
	req, _ := http.NewRequest(http.MethodPost, s.URL+"/memory/clear", strings.NewReader("confirm=clear"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	res, err = noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("clear status %d", res.StatusCode)
	}
	if !mem.cleared {
		t.Fatal("Mem.Clear was not called")
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("memory.json survived /memory/clear")
	}
}
