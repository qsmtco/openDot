package opendotcfg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/turn"
)

func TestMissingFileUsesDefaults(t *testing.T) {
	cfg := Load(filepath.Join(t.TempDir(), "nope.json"))
	if cfg.Token != "" || !cfg.MemoryOn {
		t.Fatalf("%+v", cfg)
	}
	got := turn.Config(cfg)
	filled := func() turn.Config {
		// applyDefaults is in another package and unexported. The empty
		// endpoint is what Run fills. This test only checks the file seam.
		return got
	}()
	if filled.Endpoint != "" || filled.Model != "" {
		t.Fatal("missing file should not invent an endpoint string; Run fills defaults")
	}
	if VolumeAt(filepath.Join(t.TempDir(), "nope.json")) != 100 {
		t.Fatal("volume")
	}
}

func TestLoadToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	const token = "file-token-not-for-logs"
	body := []byte(`{"endpoint":"https://example.test/v1/chat/completions","model":"openai/gpt-audio","token":"` + token + `","voice":"coral","system":"Be brief.","memoryOn":false,"volume":40}`)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Load(path)
	if cfg.Token != token || cfg.Endpoint != "https://example.test/v1/chat/completions" || cfg.Voice != "coral" || cfg.MemoryOn {
		t.Fatalf("%+v", cfg)
	}
	if VolumeAt(path) != 40 {
		t.Fatalf("volume %d", VolumeAt(path))
	}
}
