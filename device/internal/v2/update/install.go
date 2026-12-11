package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/v2/redact"
)

const (
	maxDaemon = 64 << 20
	maxImage  = 16 << 20
	repoPath  = "https://api.github.com/repos/qsmtco/openDot/releases/latest"
)

// Paths are the on-device locations. Tests point them at a temp directory.
type Paths struct {
	BinDir   string
	StateDir string
	Recovery string
	Staged   string
	Trial    string
	BootDev  string
}

// DevicePaths are the Dot locations. Recovery is the known-good image and is
// never overwritten by a staged update.
func DevicePaths() Paths {
	return Paths{
		BinDir:   "/data/local/bin",
		StateDir: "/data/opendot/update",
		Recovery: "/data/emos/boot-good.img",
		Staged:   "/data/emos/boot-new.img",
		Trial:    "/data/emos/update.pending",
		BootDev:  "/dev/block/mmcblk0p10",
	}
}

// Runner runs a command. Production uses exec. Tests record the arguments.
// A nil runner means a reflash commit is not armed and returns an error.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Client talks to GitHub and the local slots.
type Client struct {
	Paths   Paths
	HTTP    *http.Client
	Pub     ed25519.PublicKey
	Current func() string
	Now     func() time.Time
	Log     func(string)
	Secrets []string
	Runner  Runner
	URL     string
	Restart func(reason string)
	Reboot  func() error
}

func (c *Client) pub() ed25519.PublicKey {
	if len(c.Pub) == ed25519.PublicKeySize {
		return c.Pub
	}
	return embeddedPub()
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) current() string {
	if c.Current != nil {
		return c.Current()
	}
	return "dev"
}

func (c *Client) logf(format string, args ...any) {
	line := redact.Apply(fmt.Sprintf(format, args...), c.Secrets)
	if c.Log != nil {
		c.Log(line)
		return
	}
	log.Printf("%s", line)
}

// DefaultRunner is the production command runner. It returns stdout only.
// Reflash commit stays disarmed until a Client.Runner is set; the daemon sets
// this. It is not kill -9 and it does not signal the speaker process.
func DefaultRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.Output()
}

// Result is what a check or a manual update did.
type Result struct {
	Action       string
	Version      string
	Kind         string
	Say          string
	Staged       bool
	NeedsRestart bool
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type ghRelease struct {
	Tag        string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
	Message    string    `json:"message"`
	HTTPStatus int       `json:"-"`
}

// Weekly checks, downloads, and verifies. A daemon release installs.
// A reflash release is staged and not committed. auto false does no network I/O.
func (c *Client) Weekly(ctx context.Context, auto bool) (Result, error) {
	if !auto {
		c.logf("update: weekly skipped, auto_update off")
		return Result{Action: "skipped"}, nil
	}
	rel, err := c.latest(ctx)
	if err != nil {
		c.logf("update: weekly check failed: %v", err)
		return Result{}, err
	}
	if rel.Draft || rel.Prerelease {
		c.logf("update: ignoring draft or prerelease %s", rel.Tag)
		return Result{Action: "none"}, nil
	}
	man, asset, err := c.fetchVerified(ctx, rel)
	if err != nil {
		c.logf("update: not installed: %v", err)
		return Result{}, err
	}
	if !Newer(man.Version, c.current()) {
		c.logf("update: already on %s", c.current())
		return Result{Action: "current", Version: man.Version, Kind: man.Kind}, nil
	}
	if man.Kind == KindReflash {
		if err := c.stageReflash(man, asset); err != nil {
			c.logf("update: reflash stage failed: %v", err)
			return Result{}, err
		}
		c.logf("update: reflash %s staged, waiting for confirmation", man.Version)
		return Result{Action: "staged", Version: man.Version, Kind: KindReflash, Staged: true, Say: ReflashConfirm}, nil
	}
	if err := c.installDaemon(man.Version, asset, true); err != nil {
		c.logf("update: daemon install failed: %v", err)
		return Result{}, err
	}
	return Result{Action: "installed", Version: man.Version, Kind: KindDaemon, Say: UpdatedLine(man.Version)}, nil
}

// Manual is the self_update tool. A daemon release installs. A reflash release
// stages and returns the fixed confirmation line. It does not flash.
func (c *Client) Manual(ctx context.Context) (Result, error) {
	rel, err := c.latest(ctx)
	if err != nil {
		return Result{}, err
	}
	man, asset, err := c.fetchVerified(ctx, rel)
	if err != nil {
		return Result{}, err
	}
	if !Newer(man.Version, c.current()) {
		return Result{Action: "current", Version: c.current(), Kind: man.Kind, Say: "Already up to date."}, nil
	}
	if man.Kind == KindReflash {
		if err := c.stageReflash(man, asset); err != nil {
			return Result{}, err
		}
		return Result{Action: "staged", Version: man.Version, Kind: KindReflash, Staged: true, Say: ReflashConfirm}, nil
	}
	if err := c.installDaemon(man.Version, asset, false); err != nil {
		return Result{}, err
	}
	return Result{Action: "installed", Version: man.Version, Kind: KindDaemon, Say: UpdatedLine(man.Version), NeedsRestart: true}, nil
}

func (c *Client) latest(ctx context.Context) (ghRelease, error) {
	url := c.URL
	if url == "" {
		url = repoPath
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ghRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "opendot")
	resp, err := c.http().Do(req)
	if err != nil {
		return ghRelease{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return ghRelease{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > 120 {
			snippet = snippet[:120]
		}
		msg := redact.Apply(fmt.Sprintf("update: github http %d: %s", resp.StatusCode, snippet), c.Secrets)
		return ghRelease{}, errors.New(msg)
	}
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return ghRelease{}, fmt.Errorf("update: github response: %w", err)
	}
	if rel.Message != "" && len(rel.Assets) == 0 {
		return ghRelease{}, errors.New("update: github returned no release")
	}
	return rel, nil
}

func (c *Client) fetchVerified(ctx context.Context, rel ghRelease) (Manifest, []byte, error) {
	manURL := assetURL(rel, "update.json")
	sigURL := assetURL(rel, "update.json.sig")
	if manURL == "" || sigURL == "" {
		return Manifest{}, nil, errors.New("update: release is missing update.json or its signature")
	}
	manJSON, err := c.download(ctx, manURL, 1<<20)
	if err != nil {
		return Manifest{}, nil, err
	}
	sig, err := c.download(ctx, sigURL, 1<<20)
	if err != nil {
		return Manifest{}, nil, err
	}
	var peek Manifest
	if err := json.Unmarshal(manJSON, &peek); err != nil {
		return Manifest{}, nil, fmt.Errorf("update: update.json: %w", err)
	}
	if err := peek.Validate(); err != nil {
		return Manifest{}, nil, err
	}
	aURL := assetURL(rel, peek.Asset)
	if aURL == "" {
		return Manifest{}, nil, fmt.Errorf("update: release is missing %s", peek.Asset)
	}
	limit := maxDaemon
	if peek.Kind == KindReflash {
		limit = maxImage
	}
	asset, err := c.download(ctx, aURL, limit)
	if err != nil {
		return Manifest{}, nil, err
	}
	man, err := Verify(c.pub(), manJSON, sig, asset)
	if err != nil {
		return Manifest{}, nil, err
	}
	return man, asset, nil
}

func assetURL(rel ghRelease, name string) string {
	for _, a := range rel.Assets {
		if a.Name == name {
			return a.URL
		}
	}
	return ""
}

func (c *Client) download(ctx context.Context, url string, limit int) ([]byte, error) {
	if url == "" || !(strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://")) {
		return nil, errors.New("update: asset url is not http(s)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "opendot")
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("update: download http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, errors.New("update: download is larger than the allowed size")
	}
	if len(body) == 0 {
		return nil, errors.New("update: download was empty")
	}
	return body, nil
}

type daemonTrial struct {
	Version  string `json:"version"`
	Slot     string `json:"slot"`
	Previous string `json:"previous"`
}

func (c *Client) installDaemon(version string, binary []byte, restartNow bool) error {
	if restartNow && c.Restart == nil {
		return errors.New("update: restart is not set")
	}
	if len(binary) == 0 {
		return errors.New("update: empty daemon")
	}
	dir := c.Paths.BinDir
	if dir == "" {
		return errors.New("update: bin dir is not set")
	}
	cur, err := readSlot(dir)
	inactive := "server_a"
	previous := ""
	if err == nil {
		previous = cur
		if cur == "server_a" {
			inactive = "server_b"
		} else {
			inactive = "server_a"
		}
	} else if !os.IsNotExist(err) && !errors.Is(err, errNoSlot) {
		return err
	}
	dest := filepath.Join(dir, inactive)
	if err := atomicfile.Write(dest, binary, 0o755); err != nil {
		return err
	}
	if err := flip(dir, inactive); err != nil {
		return err
	}
	trial := daemonTrial{Version: version, Slot: inactive, Previous: previous}
	raw, err := json.Marshal(trial)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(c.trialPath(), append(raw, '\n'), 0o600); err != nil {
		if previous != "" {
			_ = flip(dir, previous)
		}
		return err
	}
	if err := c.writeAnnounce(UpdatedLine(version)); err != nil {
		return err
	}
	c.logf("update: installed daemon %s on %s", version, inactive)
	if restartNow {
		c.Restart("daemon " + version)
	}
	return nil
}

// FinishDaemon restarts after a manual install has been spoken.
func (c *Client) FinishDaemon() error {
	if c.Restart == nil {
		return errors.New("update: restart is not set")
	}
	c.Restart("daemon spoken")
	return nil
}

var errNoSlot = errors.New("update: no server slot")

func readSlot(dir string) (string, error) {
	target, err := os.Readlink(filepath.Join(dir, "server"))
	if err != nil {
		return "", err
	}
	base := filepath.Base(target)
	if base != "server_a" && base != "server_b" {
		return "", errNoSlot
	}
	return base, nil
}

func flip(dir, name string) error {
	tmp := filepath.Join(dir, ".server-link")
	_ = os.Remove(tmp)
	if err := os.Symlink(name, tmp); err != nil {
		return err
	}
	// Move syncs the directory after the rename, which is what keeps the new
	// slot link across a power cut. A bare os.Rename is rejected by the
	// firmware check.
	return atomicfile.Move(tmp, filepath.Join(dir, "server"))
}

func (c *Client) trialPath() string {
	return filepath.Join(c.Paths.StateDir, "daemon-trial.json")
}

func (c *Client) announcePath() string {
	return filepath.Join(c.Paths.StateDir, "announce.txt")
}

func (c *Client) writeAnnounce(line string) error {
	return atomicfile.Write(c.announcePath(), []byte(line+"\n"), 0o600)
}

// TakeAnnounce returns the pending spoken line and clears it.
func (c *Client) TakeAnnounce() string {
	b, err := os.ReadFile(c.announcePath())
	if err != nil {
		return ""
	}
	_ = os.Remove(c.announcePath())
	return strings.TrimSpace(string(b))
}

// PeekAnnounce reads the line without clearing it.
func (c *Client) PeekAnnounce() string {
	b, err := os.ReadFile(c.announcePath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

type reflashState struct {
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Recovery string `json:"recovery"`
	Ready    bool   `json:"ready"`
}

func (c *Client) stageReflash(man Manifest, image []byte) error {
	if c.Paths.Recovery == "" || c.Paths.Staged == "" {
		return errors.New("update: reflash paths are not set")
	}
	rec, err := os.ReadFile(c.Paths.Recovery)
	if err != nil {
		return fmt.Errorf("update: recovery image is missing: %w", err)
	}
	if len(rec) == 0 {
		return errors.New("update: recovery image is empty")
	}
	if sameFile(c.Paths.Recovery, c.Paths.Staged) {
		return errors.New("update: staged path is the recovery image")
	}
	before := sha256.Sum256(rec)
	if err := atomicfile.Write(c.Paths.Staged, image, 0o600); err != nil {
		return err
	}
	afterRec, err := os.ReadFile(c.Paths.Recovery)
	if err != nil {
		return err
	}
	if sha256.Sum256(afterRec) != before {
		return errors.New("update: recovery image changed while staging")
	}
	sum := sha256.Sum256(image)
	st := reflashState{Version: man.Version, SHA256: hex.EncodeToString(sum[:]), Recovery: hex.EncodeToString(before[:]), Ready: true}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return atomicfile.Write(c.reflashPath(), append(raw, '\n'), 0o600)
}

func sameFile(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && aa == bb
}

func (c *Client) reflashPath() string {
	return filepath.Join(c.Paths.StateDir, "reflash.json")
}

// ReflashPending reports a staged, verified reflash that has not been committed.
func (c *Client) ReflashPending() (string, bool) {
	st, err := c.readReflash()
	if err != nil || !st.Ready {
		return "", false
	}
	return st.Version, true
}

func (c *Client) readReflash() (reflashState, error) {
	b, err := os.ReadFile(c.reflashPath())
	if err != nil {
		return reflashState{}, err
	}
	var st reflashState
	if err := json.Unmarshal(b, &st); err != nil {
		return reflashState{}, err
	}
	return st, nil
}

// CommitReflash writes the staged image via Runner and restores the recovery
// image if read-back does not match. It does not reboot; the caller does that
// after the quiet line has been spoken. A nil Runner refuses.
func (c *Client) CommitReflash(ctx context.Context) error {
	if c.Runner == nil {
		return errors.New("update: reflash runner is not set")
	}
	if c.Paths.BootDev == "" {
		return errors.New("update: boot device is not set")
	}
	st, err := c.readReflash()
	if err != nil || !st.Ready {
		return errors.New("update: no verified reflash is staged")
	}
	image, err := os.ReadFile(c.Paths.Staged)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(image)
	if hex.EncodeToString(sum[:]) != st.SHA256 {
		return errors.New("update: staged image hash changed")
	}
	rec, err := os.ReadFile(c.Paths.Recovery)
	if err != nil || len(rec) == 0 {
		return errors.New("update: recovery image is missing")
	}
	if hex.EncodeToString(sha256Sum(rec)) != st.Recovery {
		return errors.New("update: recovery image no longer matches the copy taken at stage")
	}
	if err := c.writeTrial(st.Version); err != nil {
		return err
	}
	if _, err := c.Runner(ctx, "busybox", "dd", "if="+c.Paths.Staged, "of="+c.Paths.BootDev, "bs=4096", "conv=fsync"); err != nil {
		return c.restore(ctx, err)
	}
	got, err := c.Runner(ctx, "busybox", "dd", "if="+c.Paths.BootDev, "bs=4096", "count="+fmt.Sprintf("%d", (len(image)+4095)/4096))
	if err != nil {
		return c.restore(ctx, err)
	}
	got = trim(got, len(image))
	if sha256.Sum256(got) != sum {
		return c.restore(ctx, errors.New("update: read-back did not match"))
	}
	return nil
}

func trim(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}

func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func (c *Client) restore(ctx context.Context, cause error) error {
	if _, rerr := c.Runner(ctx, "busybox", "dd", "if="+c.Paths.Recovery, "of="+c.Paths.BootDev, "bs=4096", "conv=fsync"); rerr != nil {
		return fmt.Errorf("%w; recovery restore failed: %v", cause, rerr)
	}
	_ = c.writeAnnounce(ReflashRollback)
	return fmt.Errorf("%w; restored the recovery image", cause)
}

func (c *Client) writeTrial(version string) error {
	if c.Paths.Trial == "" {
		return errors.New("update: trial path is not set")
	}
	body := "version=" + version + "\n"
	return atomicfile.Write(c.Paths.Trial, []byte(body), 0o644)
}

// Health is the boot check after a daemon swap.
type Health struct {
	DaemonUp  bool
	AudioOK   bool
	NetworkOK bool
}

// BootCheck clears a daemon trial when the new process is up, audio works, and
// the network joined. Otherwise it flips the symlink back to the previous slot.
func (c *Client) BootCheck(h Health) (announce string, rolled bool, err error) {
	b, err := os.ReadFile(c.trialPath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	var trial daemonTrial
	if err := json.Unmarshal(b, &trial); err != nil {
		return "", false, err
	}
	if h.DaemonUp && h.AudioOK && h.NetworkOK {
		_ = os.Remove(c.trialPath())
		if c.PeekAnnounce() == "" {
			_ = c.writeAnnounce(UpdatedLine(trial.Version))
		}
		return c.PeekAnnounce(), false, nil
	}
	if trial.Previous == "" {
		return "", false, errors.New("update: boot check failed and there is no previous daemon")
	}
	if err := flip(c.Paths.BinDir, trial.Previous); err != nil {
		return "", false, err
	}
	_ = os.Remove(c.trialPath())
	_ = c.writeAnnounce(ReflashRollback)
	return ReflashRollback, true, nil
}

// ClearReflash drops a staged reflash without touching the recovery image.
func (c *Client) ClearReflash() error {
	_ = os.Remove(c.reflashPath())
	return nil
}
