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
		return
	}
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		return
	}
	ackBuildMu.Lock()
	defer ackBuildMu.Unlock()
	// Re-check under the build lock: a concurrent rebuild may have landed.
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		return
	}
	removeAck()
	if err := buildAck(context.Background(), cfg, id); err != nil {
		logf("turn: ack ensure: %v", err)
		removeAck()
	}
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
	}
}

func loadAckPCM(cfg Config, label string) ([]byte, error) {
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

func removeAck() {
	for _, name := range []string{"task.pcm", "lookup.pcm", "greet.pcm", "manifest.json"} {
		_ = os.Remove(filepath.Join(ackDir, name))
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
