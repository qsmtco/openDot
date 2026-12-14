package opendotcfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/turn"
)

// R-14: a legacy config.json carrying the removed keys (transcribeUrl,
// transcribeModel, cleanupUrl, cleanupModel, cleanupOn, summaryEvery)
// still loads, every surviving key round-trips (a silent Defaults()
// fallback on unmarshal error must be detected, not masked), and a save
// does not reintroduce the removed keys.
func TestLegacyConfigKeysIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"version":1,"toolEndpoint":"https://tool.example/v1","speechEndpoint":"https://speech.example/v1","model":"m1","token":"tok","voice":"coral","system":"Be brief.","memoryOn":false,"recentTurns":12,"volume":40,"transcribeUrl":"https://old.example/stt","transcribeModel":"whisper-x","cleanupUrl":"https://old.example/clean","cleanupModel":"clean-x","cleanupOn":true,"summaryEvery":7}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	f, ok := ReadOK(path)
	if !ok {
		t.Fatal("legacy config must load (ok=false means silent Defaults fallback)")
	}
	if f.ToolEndpoint != "https://tool.example/v1" || f.Model != "m1" || f.Token != "tok" || f.Voice != "coral" || f.MemoryOn || f.RecentTurns != 12 || f.Volume != 40 {
		t.Fatalf("surviving keys did not round-trip: %+v", f)
	}
	if err := Save(path, f); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	for _, dead := range []string{"transcribeUrl", "transcribeModel", "cleanupUrl", "cleanupModel", "cleanupOn", "summaryEvery"} {
		if _, present := m[dead]; present {
			t.Fatalf("save reintroduced removed key %q", dead)
		}
	}
	if m["model"] != "m1" || m["recentTurns"] != float64(12) {
		t.Fatalf("saved file lost surviving keys: %s", out)
	}
}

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
	if filled.ToolEndpoint != turn.DefaultEndpoint || filled.SpeechEndpoint != turn.DefaultSpeechEndpoint || filled.Model != turn.DefaultModel {
		t.Fatalf("missing file defaults: %+v", filled)
	}
	if filled.System != DefaultSystem {
		t.Fatalf("system %q", filled.System)
	}
	if VolumeAt(filepath.Join(t.TempDir(), "nope.json")) != 100 {
		t.Fatal("volume")
	}
}

func TestLoadToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	const token = "file-token-not-for-logs"
	body := []byte(`{"endpoint":"https://openrouter.ai/api/v1/audio/speech","toolEndpoint":"https://tool.example/v1/chat/completions","speechEndpoint":"https://speech.example/v1/audio/speech","model":"openai/gpt-audio","token":"` + token + `","voice":"coral","system":"Be brief.","memoryOn":false,"volume":40}`)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Load(path)
	if cfg.Token != token || cfg.ToolEndpoint != "https://tool.example/v1/chat/completions" || cfg.SpeechEndpoint != "https://speech.example/v1/audio/speech" || cfg.Voice != "coral" || cfg.MemoryOn {
		t.Fatalf("%+v", cfg)
	}
	if VolumeAt(path) != 40 {
		t.Fatalf("volume %d", VolumeAt(path))
	}
}

func TestOldSharedEndpointStaysOffTheToolRequest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"endpoint":"https://openrouter.ai/api/v1/audio/speech","model":"heygen/heygen-voice-1-turbo:free"}`)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Read(path)
	if cfg.ToolEndpoint != turn.DefaultEndpoint {
		t.Fatalf("tool address %q", cfg.ToolEndpoint)
	}
	if cfg.ToolEndpoint == "https://openrouter.ai/api/v1/audio/speech" {
		t.Fatal("tool request took the speech URL")
	}
	if cfg.SpeechEndpoint != turn.DefaultSpeechEndpoint {
		t.Fatalf("speech address %q", cfg.SpeechEndpoint)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), `"endpoint"`) {
		t.Fatalf("old endpoint key was written back: %s", saved)
	}
}

func TestMissingInstructionsKeyUsesTheDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"system":"Be brief.","model":"heygen/heygen-voice-1-turbo:free"}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Read(path)
	if cfg.Instructions != DefaultInstructions {
		t.Fatalf("instructions %q", cfg.Instructions)
	}
	if cfg.System != "Be brief." {
		t.Fatalf("system %q", cfg.System)
	}
}

func TestEmptyInstructionsStayEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"instructions":"   \n\t"}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Read(path)
	if cfg.Instructions != "" {
		t.Fatalf("blank instructions %q", cfg.Instructions)
	}
	cfg.Instructions = "  \n Say \"hi\". \n "
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got := Read(path)
	if got.Instructions != `Say "hi".` {
		t.Fatalf("trimmed %q", got.Instructions)
	}
	got.Instructions = ""
	if err := Save(path, got); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"instructions": ""`) {
		t.Fatalf("empty key was dropped: %s", saved)
	}
	if Read(path).Instructions != "" {
		t.Fatal("empty instructions came back as the default")
	}
	crlf := []byte("{\"instructions\":\"Keep it short.\\r\\nNo links.\\r\\n\"}")
	if err := os.WriteFile(path, crlf, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Read(path).Instructions; got != "Keep it short.\nNo links." {
		t.Fatalf("crlf %q", got)
	}
}

func TestMissingAssistantNameStaysEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"model":"heygen/heygen-voice-1-turbo:free"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Read(path).AssistantName; got != "" {
		t.Fatalf("missing name %q", got)
	}
	cfg := Read(path)
	cfg.AssistantName = "  Ada  "
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if got := Read(path).AssistantName; got != "Ada" {
		t.Fatalf("trimmed name %q", got)
	}
	cfg = Read(path)
	cfg.AssistantName = ""
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"assistantName": ""`) {
		t.Fatalf("empty name was dropped: %s", saved)
	}
	if got := Read(path).AssistantName; got != "" {
		t.Fatalf("cleared name %q", got)
	}
}

func TestEmptyAddressesKeepDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := []byte(`{"toolEndpoint":"  ","speechEndpoint":""}`)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Read(path)
	if cfg.ToolEndpoint != turn.DefaultEndpoint || cfg.SpeechEndpoint != turn.DefaultSpeechEndpoint {
		t.Fatalf("%+v", cfg)
	}
}
