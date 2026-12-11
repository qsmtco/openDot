package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVersionOrderAndManifest(t *testing.T) {
	if Newer("1.2.3", "1.2.3") || !Newer("1.3.0", "1.2.9") || !Newer("v2.0.0", "dev") {
		t.Fatal("version compare")
	}
	if Newer("dev", "1.0.0") || Newer("1.0", "0.9.0") {
		t.Fatal("bad versions must not install")
	}
	if err := (Manifest{Version: "1.0.0", Kind: "firmware", Asset: "a", SHA256: strings.Repeat("ab", 32)}).Validate(); err == nil {
		t.Fatal("kind")
	}
	if err := (Manifest{Version: "1.0.0", Kind: KindDaemon, Asset: "../x", SHA256: strings.Repeat("ab", 32)}).Validate(); err == nil {
		t.Fatal("asset")
	}
	if _, err := parseSHA("abc"); err == nil {
		t.Fatal("short hash")
	}
}

func TestSignatureRequired(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	asset := []byte("daemon-bytes")
	sum := sha256.Sum256(asset)
	man := Manifest{Version: "1.4.0", Kind: KindDaemon, Asset: "server", SHA256: hex.EncodeToString(sum[:]), Notes: "fix"}
	raw, _ := json.Marshal(man)
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)))
	if _, err := Verify(pub, raw, sig, asset); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, raw, []byte{}, asset); err == nil {
		t.Fatal("checksum alone was accepted")
	}
	bad := append([]byte{}, raw...)
	bad[0] = '{'
	if _, err := Verify(pub, append([]byte{' '}, raw...), sig, asset); err == nil {
		t.Fatal("tampered manifest")
	}
	if _, err := Verify(pub, raw, sig, []byte("other")); err == nil {
		t.Fatal("hash mismatch")
	}
	wrong := []byte(base64.StdEncoding.EncodeToString(make([]byte, 64)))
	if _, err := Verify(pub, raw, wrong, asset); err == nil {
		t.Fatal("zero signature")
	}
	if _, err := Verify(nil, raw, sig, asset); err == nil {
		t.Fatal("nil key")
	}
	_ = bad
}

func TestScheduleSundayThree(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, loc)
	next := NextCheck(now, loc, time.Sunday, 3, 0)
	if next.Weekday() != time.Sunday || next.Hour() != 3 || next.Day() != 13 {
		t.Fatalf("next %s", next)
	}
	later := time.Date(2026, 12, 13, 4, 0, 0, 0, loc)
	due := LastDue(later, loc, time.Sunday, 3, 0)
	if due.Day() != 13 || due.Hour() != 3 {
		t.Fatalf("due %s", due)
	}
	if !LastDue(next, loc, time.Sunday, 3, 0).Equal(next) {
		t.Fatal("exact instant is due")
	}
}

func TestWeeklyDaemonInstallsAndKeepsPrevious(t *testing.T) {
	asset := []byte("new-daemon-binary")
	old := []byte("old-daemon-binary")
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "server_a"), old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("server_a", filepath.Join(bin, "server")); err != nil {
		t.Fatal(err)
	}
	recPath := filepath.Join(dir, "boot-good.img")
	recovery := []byte("recovery-image-bytes")
	if err := os.WriteFile(recPath, recovery, 0o600); err != nil {
		t.Fatal(err)
	}
	var restarted string
	var logs []string
	c, srv := testClient(t, dir, bin, state, recPath, KindDaemon, "1.2.0", asset)
	defer srv.Close()
	c.Current = func() string { return "1.0.0" }
	c.Restart = func(reason string) { restarted = reason }
	c.Log = func(s string) { logs = append(logs, s) }
	c.Runner = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("runner on daemon install")
		return nil, nil
	}
	res, err := c.Weekly(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != "installed" || res.Say != "Updated to version 1.2.0." {
		t.Fatalf("%+v", res)
	}
	if restarted == "" {
		t.Fatal("weekly daemon install did not restart")
	}
	got, _ := os.ReadFile(filepath.Join(bin, "server_a"))
	if string(got) != string(old) {
		t.Fatal("previous slot was overwritten")
	}
	link, _ := os.Readlink(filepath.Join(bin, "server"))
	if link != "server_b" {
		t.Fatalf("link %s", link)
	}
	still, _ := os.ReadFile(recPath)
	if string(still) != string(recovery) {
		t.Fatal("recovery image changed")
	}
	if c.PeekAnnounce() != UpdatedLine("1.2.0") {
		t.Fatal(c.PeekAnnounce())
	}
}

func TestAutoOffDoesNotDial(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	c := &Client{URL: srv.URL, HTTP: srv.Client()}
	res, err := c.Weekly(context.Background(), false)
	if err != nil || res.Action != "skipped" || hits != 0 {
		t.Fatalf("res=%+v err=%v hits=%d", res, err, hits)
	}
}

func TestBadSignatureDoesNotInstall(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "server_a"), []byte("old"), 0o755)
	os.Symlink("server_a", filepath.Join(bin, "server"))
	c, srv := testClient(t, dir, bin, filepath.Join(dir, "state"), filepath.Join(dir, "rec"), KindDaemon, "9.0.0", []byte("new"))
	defer srv.Close()
	c.Pub = make(ed25519.PublicKey, 32)
	copy(c.Pub, bytesRepeat(7))
	c.Restart = func(string) { t.Fatal("restart") }
	if _, err := c.Manual(context.Background()); err == nil {
		t.Fatal("expected signature failure")
	}
	link, _ := os.Readlink(filepath.Join(bin, "server"))
	if link != "server_a" {
		t.Fatal("slot changed")
	}
}

func TestWeeklyReflashStagesOnly(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "server_a"), []byte("old"), 0o755)
	os.Symlink("server_a", filepath.Join(bin, "server"))
	rec := filepath.Join(dir, "boot-good.img")
	recovery := []byte("known-good-image")
	os.WriteFile(rec, recovery, 0o600)
	ran := false
	c, srv := testClient(t, dir, bin, filepath.Join(dir, "state"), rec, KindReflash, "3.0.0", []byte("new-image-bytes"))
	defer srv.Close()
	c.Current = func() string { return "1.0.0" }
	c.Restart = func(string) { t.Fatal("restart") }
	c.Runner = func(context.Context, string, ...string) ([]byte, error) {
		ran = true
		return nil, nil
	}
	res, err := c.Weekly(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Say != ReflashConfirm || !res.Staged || ran {
		t.Fatalf("%+v ran=%v", res, ran)
	}
	still, _ := os.ReadFile(rec)
	if string(still) != string(recovery) {
		t.Fatal("recovery overwritten")
	}
	if _, ok := c.ReflashPending(); !ok {
		t.Fatal("pending")
	}
}

func TestManualDoesNotRestartUntilFinish(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "server_a"), []byte("old"), 0o755)
	os.Symlink("server_a", filepath.Join(bin, "server"))
	c, srv := testClient(t, dir, bin, filepath.Join(dir, "state"), filepath.Join(dir, "rec"), KindDaemon, "2.0.0", []byte("new"))
	defer srv.Close()
	c.Current = func() string { return "1.0.0" }
	called := false
	c.Restart = func(string) { called = true }
	res, err := c.Manual(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.NeedsRestart || called {
		t.Fatalf("called early %+v %v", res, called)
	}
	if err := c.FinishDaemon(); err != nil || !called {
		t.Fatal(err, called)
	}
}

func TestCommitReflashRestoresOnMismatch(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "boot-good.img")
	staged := filepath.Join(dir, "boot-new.img")
	recovery := []byte("good-image")
	image := []byte("staged-image-ok")
	os.WriteFile(rec, recovery, 0o600)
	c, srv := testClient(t, dir, filepath.Join(dir, "bin"), filepath.Join(dir, "state"), rec, KindReflash, "3.1.0", image)
	defer srv.Close()
	c.Paths.Staged = staged
	c.Paths.BootDev = filepath.Join(dir, "mmc")
	c.Current = func() string { return "1.0.0" }
	if _, err := c.Manual(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.CommitReflash(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("unarmed: %v", err)
	}
	still, _ := os.ReadFile(rec)
	if string(still) != string(recovery) {
		t.Fatal("recovery changed while unarmed")
	}
	var cmds []string
	c.Runner = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		cmds = append(cmds, strings.Join(args, " "))
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "if="+c.Paths.BootDev) {
			return []byte("not-the-image"), nil
		}
		return nil, nil
	}
	err := c.CommitReflash(context.Background())
	if err == nil || !strings.Contains(err.Error(), "restored") {
		t.Fatal(err)
	}
	if len(cmds) < 2 || !strings.Contains(cmds[len(cmds)-1], c.Paths.Recovery) {
		t.Fatalf("cmds %v", cmds)
	}
}

func TestBootCheckRollback(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	state := filepath.Join(dir, "state")
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(state, 0o755)
	os.WriteFile(filepath.Join(bin, "server_a"), []byte("a"), 0o755)
	os.WriteFile(filepath.Join(bin, "server_b"), []byte("b"), 0o755)
	os.Symlink("server_b", filepath.Join(bin, "server"))
	trial := []byte(`{"version":"1.2.0","slot":"server_b","previous":"server_a"}` + "\n")
	os.WriteFile(filepath.Join(state, "daemon-trial.json"), trial, 0o600)
	c := &Client{Paths: Paths{BinDir: bin, StateDir: state}}
	line, rolled, err := c.BootCheck(Health{DaemonUp: true, AudioOK: false, NetworkOK: true})
	if err != nil || !rolled || line != ReflashRollback {
		t.Fatalf("%q %v %v", line, rolled, err)
	}
	link, _ := os.Readlink(filepath.Join(bin, "server"))
	if link != "server_a" {
		t.Fatal(link)
	}
	os.WriteFile(filepath.Join(state, "daemon-trial.json"), trial, 0o600)
	os.Remove(filepath.Join(state, "announce.txt"))
	os.Remove(filepath.Join(bin, "server"))
	os.Symlink("server_b", filepath.Join(bin, "server"))
	line, rolled, err = c.BootCheck(Health{DaemonUp: true, AudioOK: true, NetworkOK: true})
	if err != nil || rolled || !strings.Contains(line, "1.2.0") {
		t.Fatalf("ok path %q %v %v", line, rolled, err)
	}
	if _, err := os.Stat(filepath.Join(state, "daemon-trial.json")); !os.IsNotExist(err) {
		t.Fatal("trial remained")
	}
}

func TestGithubErrorRedactsToken(t *testing.T) {
	const token = "sk-or-v1-secret-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Fatal("github request carried an authorization header")
		}
		http.Error(w, "nope "+token, 500)
	}))
	defer srv.Close()
	var logs []string
	c := &Client{URL: srv.URL, HTTP: srv.Client(), Secrets: []string{token}, Log: func(s string) { logs = append(logs, s) }}
	_, err := c.Weekly(context.Background(), true)
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatal(err)
	}
	for _, line := range logs {
		if strings.Contains(line, token) {
			t.Fatal(line)
		}
	}
}

func TestEmptyAndOversized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "big") {
			w.Write(make([]byte, 8))
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client()}
	if _, err := c.download(context.Background(), srv.URL+"/empty", 100); err == nil {
		t.Fatal("empty")
	}
	if _, err := c.download(context.Background(), srv.URL+"/big", 4); err == nil {
		t.Fatal("oversize")
	}
	if _, err := c.download(context.Background(), "ftp://nope", 4); err == nil {
		t.Fatal("scheme")
	}
}

func TestTrialWriteFailureRestoresTheSlot(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "server_a"), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("server_a", filepath.Join(bin, "server")); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, srv := testClient(t, dir, bin, filepath.Join(dir, "state"), filepath.Join(dir, "rec"), KindDaemon, "2.0.0", []byte("new-daemon"))
	defer srv.Close()
	c.Paths.BinDir = bin
	c.Paths.StateDir = blocked
	c.Current = func() string { return "1.0.0" }
	if _, err := c.Manual(context.Background()); err == nil {
		t.Fatal("trial write should fail")
	}
	link, err := os.Readlink(filepath.Join(bin, "server"))
	if err != nil || link != "server_a" {
		t.Fatalf("slot left on %q (%v)", link, err)
	}
}

func testClient(t *testing.T, dir, bin, state, rec, kind, version string, asset []byte) (*Client, *httptest.Server) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(asset)
	man := Manifest{Version: version, Kind: kind, Asset: "payload.bin", SHA256: hex.EncodeToString(sum[:])}
	raw, _ := json.Marshal(man)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release":
			body, _ := json.Marshal(ghRelease{Tag: "v" + version, Assets: []ghAsset{
				{Name: "update.json", URL: srv.URL + "/update.json"},
				{Name: "update.json.sig", URL: srv.URL + "/update.json.sig"},
				{Name: "payload.bin", URL: srv.URL + "/payload.bin"},
			}})
			w.Write(body)
		case "/update.json":
			w.Write(raw)
		case "/update.json.sig":
			w.Write([]byte(sig))
		case "/payload.bin":
			w.Write(asset)
		default:
			http.NotFound(w, r)
		}
	}))
	c := &Client{
		Paths:   Paths{BinDir: bin, StateDir: state, Recovery: rec, Staged: filepath.Join(dir, "staged.img"), Trial: filepath.Join(state, "trial")},
		HTTP:    srv.Client(),
		Pub:     pub,
		URL:     srv.URL + "/release",
		Current: func() string { return "0.0.1" },
	}
	return c, srv
}

func bytesRepeat(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}
