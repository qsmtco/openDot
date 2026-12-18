package turn

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// InstallDefaultAck copies the shipped clips when the saved speech identity
// matches the bake and the disk clips are missing. It does not play them.
func InstallDefaultAck(cfg Config) {
	if clipIdentity(cfg) != bakeAck() {
		return
	}
	if ackFilesReady(bakeAck()) {
		return
	}
	if err := writeDefaultAck(); err != nil {
		logf("turn: ack defaults: %v", err)
	}
}

// ackBeforeLock, when non-nil, is called by EnsureAck after the lock-free
// exits and before ackBuildMu.Lock(). It is a test seam: the re-check test
// needs to know the worker has passed the lock-free exits before it lands
// the concurrent build. Like decisionURL and ackDir, it exists only for
// tests and is nil in a shipped binary.
var ackBeforeLock func()

// EnsureAck installs the embedded bake when the saved identity matches it,
// otherwise rebuilds from the speech model when the on-disk manifest is
// stale or absent. It is the startup path: idempotent, and non-blocking
// callers should run it in a goroutine. A failed rebuild leaves no clips
// (and is logged), matching RebuildAck.
func EnsureAck(cfg Config) {
	cfg = applyDefaults(cfg)
	id := clipIdentity(cfg)
	if id == bakeAck() {
		InstallDefaultAck(cfg)
		EnsureLabels(cfg) // no lock held here
		return
	}
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		EnsureLabels(cfg) // no lock held here; the common healthy boot
		return
	}
	if ackBeforeLock != nil {
		ackBeforeLock()
	}
	ackBuildMu.Lock()
	defer ackBuildMu.Unlock() // keep the defer: the re-check below returns
	// Re-check under the build lock: a concurrent rebuild may have landed.
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		ensureLabelsLocked(cfg) // lock ALREADY held: the locked variant
		return
	}
	removeAck()
	if err := buildAck(context.Background(), cfg, id); err != nil {
		logf("turn: ack ensure: %v", err)
		removeAck()
		removeLabels() // the ack identity failed: drop the labels too
		return
	}
	ensureLabelsLocked(cfg) // lock ALREADY held
}

// RebuildAck deletes the cached clips and builds them again from the speech
// model. It does not play them. A failed build leaves no clips.
func RebuildAck(cfg Config) {
	ackBuildMu.Lock()
	defer ackBuildMu.Unlock()
	cfg = applyDefaults(cfg)
	id := clipIdentity(cfg)
	removeAck()
	if err := buildAck(context.Background(), cfg, id); err != nil {
		logf("turn: ack rebuild: %v", err)
		removeAck()
		removeLabels()
		return
	}
	ensureLabelsLocked(cfg) // lock ALREADY held
}

func loadAckPCM(cfg Config, label string) ([]byte, error) {
	// Built labels (memory/confirm/thanks/bye) live under labels.json,
	// not manifest.json; a missing or stale label clip is "say nothing"
	// for that label, as a corrupt clip is for task/lookup/greet.
	switch label {
	case "memory", "confirm", "thanks", "bye":
		want := wantLabels(cfg)
		man, err := readLabelsManifest()
		if err != nil || man.Model != want.Model || man.Voice != want.Voice || man.Rate != want.Rate ||
			man.Phrases[label] != want.Phrases[label] {
			return nil, errors.New("turn: ack clip missing")
		}
		b, err := os.ReadFile(filepath.Join(ackDir, label+".pcm"))
		if err != nil || len(b) == 0 || len(b)%2 != 0 {
			return nil, errors.New("turn: ack clip corrupt")
		}
		return b, nil
	}
	InstallDefaultAck(cfg)
	id := clipIdentity(cfg)
	man, err := readAckManifest()
	if err != nil || man != id {
		return nil, errors.New("turn: ack clip missing")
	}
	phrase := id.Task
	name := "task.pcm"
	switch label {
	case "lookup":
		phrase = id.Lookup
		name = "lookup.pcm"
	case "greet":
		phrase = id.Greet
		name = "greet.pcm"
	}
	if strings.TrimSpace(phrase) == "" {
		return nil, errors.New("turn: ack clip missing")
	}
	b, err := os.ReadFile(filepath.Join(ackDir, name))
	if err != nil || len(b) == 0 || len(b)%2 != 0 {
		return nil, errors.New("turn: ack clip corrupt")
	}
	return b, nil
}

func buildAck(ctx context.Context, cfg Config, id ackManifest) error {
	if err := os.MkdirAll(ackDir, 0o700); err != nil {
		return err
	}
	if err := writeOneAck(ctx, cfg, id.Task, "task.pcm"); err != nil {
		return err
	}
	if err := writeOneAck(ctx, cfg, id.Lookup, "lookup.pcm"); err != nil {
		return err
	}
	if err := writeOneAck(ctx, cfg, id.Greet, "greet.pcm"); err != nil {
		return err
	}
	raw, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(ackDir, "manifest.json"), append(raw, '\n'), 0o600)
}

func writeOneAck(ctx context.Context, cfg Config, phrase, name string) error {
	phrase = strings.TrimSpace(phrase)
	path := filepath.Join(ackDir, name)
	if phrase == "" {
		_ = os.Remove(path)
		return nil
	}
	src, err := exchangeSay(ctx, cfg, phrase)
	if err != nil {
		return err
	}
	defer src.Close()
	c := strings.ToLower(src.ctype)
	if strings.Contains(c, "mpeg") || strings.Contains(c, "mp3") {
		return errors.New("turn: ack clip was mp3")
	}
	pcm, err := collectPCM(src)
	if err != nil {
		return err
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		return errors.New("turn: ack clip empty")
	}
	return os.WriteFile(path, pcm, 0o600)
}

func collectPCM(d *decoder) ([]byte, error) {
	var out []byte
	for {
		b, _, err := d.Next()
		out = append(out, b...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func ackFilesReady(id ackManifest) bool {
	man, err := readAckManifest()
	if err != nil || man != id {
		return false
	}
	for _, name := range []string{"task.pcm", "lookup.pcm", "greet.pcm"} {
		b, err := os.ReadFile(filepath.Join(ackDir, name))
		if err != nil || len(b) == 0 || len(b)%2 != 0 {
			return false
		}
	}
	return true
}

func readAckManifest() (ackManifest, error) {
	b, err := os.ReadFile(filepath.Join(ackDir, "manifest.json"))
	if err != nil {
		return ackManifest{}, err
	}
	var man ackManifest
	if json.Unmarshal(b, &man) != nil || man.Rate != pcm16RateHz {
		return ackManifest{}, errors.New("turn: ack manifest")
	}
	return man, nil
}

// removeAck deletes the three ack clips and manifest.json. It never
// touches the label clips or labels.json: those have their own manifest
// and identity.
func removeAck() {
	for _, name := range []string{"task.pcm", "lookup.pcm", "greet.pcm", "manifest.json"} {
		_ = os.Remove(filepath.Join(ackDir, name))
	}
}

// labelClips is the fixed set of built label clips. Their phrases come
// from ackPhrase (the constants), NOT from ackSpecs: with AckFastPath off
// ackSpecs has no thanks/bye row, so a manifest derived from it would
// carry no phrase for those two clips.
func labelClips() []string { return []string{"memory", "confirm", "thanks", "bye"} }

// labelIdentity is the second manifest: /data/opendot/ack/labels.json.
type labelIdentity struct {
	Model   string            `json:"model"`
	Voice   string            `json:"voice"`
	Rate    int               `json:"rate"`
	Phrases map[string]string `json:"phrases"`
}

func wantLabels(cfg Config) labelIdentity {
	cfg = applyDefaults(cfg)
	phrases := make(map[string]string, len(labelClips()))
	for _, label := range labelClips() {
		phrases[label] = ackPhrase(cfg, label)
	}
	return labelIdentity{Model: cfg.Model, Voice: cfg.Voice, Rate: pcm16RateHz, Phrases: phrases}
}

func readLabelsManifest() (labelIdentity, error) {
	b, err := os.ReadFile(filepath.Join(ackDir, "labels.json"))
	if err != nil {
		return labelIdentity{}, err
	}
	var man labelIdentity
	if json.Unmarshal(b, &man) != nil || man.Rate != pcm16RateHz {
		return labelIdentity{}, errors.New("turn: ack labels manifest")
	}
	return man, nil
}

func labelFilesReady(want labelIdentity) bool {
	man, err := readLabelsManifest()
	if err != nil || man.Model != want.Model || man.Voice != want.Voice || man.Rate != want.Rate {
		return false
	}
	for label, phrase := range want.Phrases {
		if man.Phrases[label] != phrase {
			return false
		}
		b, err := os.ReadFile(filepath.Join(ackDir, label+".pcm"))
		if err != nil || len(b) == 0 || len(b)%2 != 0 {
			return false
		}
	}
	return true
}

// removeLabels deletes memory/confirm/thanks/bye .pcm and labels.json.
func removeLabels() {
	for _, name := range []string{"memory.pcm", "confirm.pcm", "thanks.pcm", "bye.pcm", "labels.json"} {
		_ = os.Remove(filepath.Join(ackDir, name))
	}
}

// EnsureLabels takes ackBuildMu and calls ensureLabelsLocked.
func EnsureLabels(cfg Config) {
	ackBuildMu.Lock()
	defer ackBuildMu.Unlock()
	ensureLabelsLocked(cfg)
}

// ensureLabelsLocked builds any label clip that is missing or stale. The
// caller holds ackBuildMu. All four clips are built even with
// AckFastPath off, so turning the switch on later finds its clips. On a
// build failure the label files are removed, exactly as buildAck's
// caller does for the ack clips.
func ensureLabelsLocked(cfg Config) {
	cfg = applyDefaults(cfg)
	want := wantLabels(cfg)
	if labelFilesReady(want) {
		return
	}
	if err := os.MkdirAll(ackDir, 0o700); err != nil {
		logf("turn: ack ensure labels: %v", err)
		removeLabels()
		return
	}
	for _, label := range labelClips() {
		if err := writeOneAck(context.Background(), cfg, want.Phrases[label], label+".pcm"); err != nil {
			logf("turn: ack ensure labels: %v", err)
			removeLabels()
			return
		}
	}
	raw, err := json.Marshal(want)
	if err != nil {
		logf("turn: ack ensure labels: %v", err)
		removeLabels()
		return
	}
	if err := os.WriteFile(filepath.Join(ackDir, "labels.json"), append(raw, '\n'), 0o600); err != nil {
		logf("turn: ack ensure labels: %v", err)
		removeLabels()
	}
}

func writeDefaultAck() error {
	if err := os.MkdirAll(ackDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ackDir, "task.pcm"), defaultTaskPCM, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ackDir, "lookup.pcm"), defaultLookupPCM, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ackDir, "greet.pcm"), defaultGreetPCM, 0o600); err != nil {
		return err
	}
	raw, err := json.Marshal(bakeAck())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(ackDir, "manifest.json"), append(raw, '\n'), 0o600)
}
