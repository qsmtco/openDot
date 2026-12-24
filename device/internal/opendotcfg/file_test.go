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

// TestAckSwitchesRoundTrip covers SPEC §4: the three ack switches are
// top-level File fields that survive Save/Read, reach AsTurn, and default
// false — in Defaults(), in a fresh (missing) file, and in a saved file
// whose keys are absent (the overlay pointer stays nil). All three
// default false because phase 3 may not ship (7) and a bare turn.Config{}
// agrees with a fresh settings file.
func TestAckSwitchesRoundTrip(t *testing.T) {
	if d := Defaults(); d.AckPrefetch || d.AckSideTalk || d.AckFastPath {
		t.Fatalf("Defaults() ack switches must be false: prefetch=%v sideTalk=%v fastPath=%v", d.AckPrefetch, d.AckSideTalk, d.AckFastPath)
	}
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	if f := Read(missing); f.AckPrefetch || f.AckSideTalk || f.AckFastPath {
		t.Fatalf("fresh file ack switches must be false: %+v", f)
	}
	if cfg := Load(missing); cfg.AckPrefetch || cfg.AckSideTalk || cfg.AckFastPath {
		t.Fatalf("fresh file via Load: ack switches must be false: %+v", cfg)
	}
	// A saved file with the keys absent leaves all three false.
	absent := filepath.Join(dir, "absent.json")
	if err := os.WriteFile(absent, []byte(`{"model":"m","voice":"v"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f := Read(absent); f.AckPrefetch || f.AckSideTalk || f.AckFastPath {
		t.Fatalf("absent keys must stay false: %+v", f)
	}
	// A hand-written file (not via Save, which always writes the keys) is
	// the only way to exercise the overlay's nil-pointer path: an explicit
	// false must be copied as false, and an absent key must stay false.
	// The Save/Read assertions below never reach this path for a false
	// value, because Save always marshals the key.
	explicitFalse := filepath.Join(dir, "explicit-false.json")
	if err := os.WriteFile(explicitFalse, []byte(`{"model":"m","ackPrefetch":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f := Read(explicitFalse); f.AckPrefetch || f.AckSideTalk || f.AckFastPath {
		t.Fatalf("explicit false file: prefetch=%v sideTalk=%v fastPath=%v", f.AckPrefetch, f.AckSideTalk, f.AckFastPath)
	}
	explicitTrue := filepath.Join(dir, "explicit-true.json")
	if err := os.WriteFile(explicitTrue, []byte(`{"model":"m","ackPrefetch":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f := Read(explicitTrue); !f.AckPrefetch || f.AckSideTalk || f.AckFastPath {
		t.Fatalf("explicit true file: prefetch=%v sideTalk=%v fastPath=%v, want true/false/false", f.AckPrefetch, f.AckSideTalk, f.AckFastPath)
	}
	// Mixed values round-trip through Save/Read and reach AsTurn.
	path := filepath.Join(dir, "config.json")
	f := Defaults()
	f.AckPrefetch, f.AckSideTalk, f.AckFastPath = true, false, true
	if err := Save(path, f); err != nil {
		t.Fatal(err)
	}
	got := Read(path)
	if !got.AckPrefetch || got.AckSideTalk || !got.AckFastPath {
		t.Fatalf("round trip lost switches: prefetch=%v sideTalk=%v fastPath=%v", got.AckPrefetch, got.AckSideTalk, got.AckFastPath)
	}
	saved := mustRead(t, path)
	if !strings.Contains(saved, `"ackPrefetch": true`) || !strings.Contains(saved, `"ackSideTalk": false`) || !strings.Contains(saved, `"ackFastPath": true`) {
		t.Fatalf("saved JSON missing switch keys: %s", saved)
	}
	cfg := got.AsTurn()
	if !cfg.AckPrefetch || cfg.AckSideTalk || !cfg.AckFastPath {
		t.Fatalf("AsTurn did not carry the switches: prefetch=%v sideTalk=%v fastPath=%v", cfg.AckPrefetch, cfg.AckSideTalk, cfg.AckFastPath)
	}
	// Explicit false in the file is preserved, not treated as absent.
	f.AckPrefetch, f.AckSideTalk, f.AckFastPath = false, true, false
	if err := Save(path, f); err != nil {
		t.Fatal(err)
	}
	got = Read(path)
	if got.AckPrefetch || !got.AckSideTalk || got.AckFastPath {
		t.Fatalf("explicit false did not round-trip: prefetch=%v sideTalk=%v fastPath=%v", got.AckPrefetch, got.AckSideTalk, got.AckFastPath)
	}
	// apply must copy a non-nil pointer even when its value is false: an
	// explicit false in the file clears a value that is already true.
	// Read() cannot see this today, because all three defaults are false —
	// an explicit false and an absent key give the same answer — so the
	// false branch is only observable here.
	off := false
	for _, tc := range []struct {
		name string
		o    overlay
		got  func(*File) bool
	}{
		{"AckPrefetch", overlay{AckPrefetch: &off}, func(f *File) bool { return f.AckPrefetch }},
		{"AckSideTalk", overlay{AckSideTalk: &off}, func(f *File) bool { return f.AckSideTalk }},
		{"AckFastPath", overlay{AckFastPath: &off}, func(f *File) bool { return f.AckFastPath }},
	} {
		tgt := File{AckPrefetch: true, AckSideTalk: true, AckFastPath: true}
		apply(&tgt, tc.o)
		if tc.got(&tgt) {
			t.Fatalf("apply did not clear %s on an explicit false", tc.name)
		}
	}
}

// TestDefaultReasoningEffortSurvivesPartialV2 (node R-3): apply replaces the
// whole V2 block (`f.V2 = *o.V2`), so a v2 block written before the three
// bounded-reasoning keys existed — the device's live config.json shape —
// decodes them as zero values regardless of defaultV2(). The backfill in
// apply must turn "absent" into the defaults, or the headline improvement
// ships as a no-op on every existing device. A hand-written file is the only
// way to reach that path: Save always writes every key.
func TestDefaultReasoningEffortSurvivesPartialV2(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "partial.json")
	if err := os.WriteFile(path, []byte(`{"model":"m","v2":{"textModel":"x"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := Read(path)
	if got.V2.ReasoningEffort != defaultV2().ReasoningEffort {
		t.Fatalf("partial v2 left reasoningEffort %q, want backfilled %q", got.V2.ReasoningEffort, defaultV2().ReasoningEffort)
	}
	if got.V2.HearTimeoutSeconds != 25 {
		t.Fatalf("partial v2 left hearTimeoutSeconds %d, want backfilled 25", got.V2.HearTimeoutSeconds)
	}
	if got.V2.HearMaxTokens != 0 {
		t.Fatalf("partial v2 left hearMaxTokens %d, want 0", got.V2.HearMaxTokens)
	}
	if got.V2.TextModel != "x" {
		t.Fatalf("backfill must not touch the saved textModel: %q", got.V2.TextModel)
	}
	// A missing file uses Defaults(), which carries the same three values.
	if d := Defaults(); d.V2.ReasoningEffort != "minimal" || d.V2.HearTimeoutSeconds != 25 || d.V2.HearMaxTokens != 0 {
		t.Fatalf("Defaults v2: %+v", d.V2)
	}
	// A file with no v2 block at all keeps the default block untouched.
	noV2 := filepath.Join(dir, "nov2.json")
	if err := os.WriteFile(noV2, []byte(`{"model":"m"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if f := Read(noV2); f.V2.ReasoningEffort != "minimal" || f.V2.HearTimeoutSeconds != 25 {
		t.Fatalf("no-v2 file: %+v", f.V2)
	}
	// Save/Read round-trips an explicit value: a user's "high"/90/256 is
	// not regressed by the backfill.
	path2 := filepath.Join(dir, "explicit.json")
	f := Defaults()
	f.V2.ReasoningEffort = "high"
	f.V2.HearTimeoutSeconds = 90
	f.V2.HearMaxTokens = 256
	if err := Save(path2, f); err != nil {
		t.Fatal(err)
	}
	got = Read(path2)
	if got.V2.ReasoningEffort != "high" || got.V2.HearTimeoutSeconds != 90 || got.V2.HearMaxTokens != 256 {
		t.Fatalf("explicit values did not round-trip: %+v", got.V2)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
