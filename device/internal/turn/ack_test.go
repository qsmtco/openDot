package turn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	decisionURL = srv.URL
	code := m.Run()
	srv.Close()
	os.Exit(code)
}

func TestDecisionBodyUsesTheSameWav(t *testing.T) {
	wav := []byte("RIFF-same-wav")
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth")
		}
		body, _ := io.ReadAll(r.Body)
		var got map[string]any
		if json.Unmarshal(body, &got) != nil {
			t.Fatalf("body %s", body)
		}
		if _, ok := got["messages"]; ok {
			t.Fatal("chat body")
		}
		qs := got["questions"].(map[string]any)
		if len(qs) != 1 || qs["ack"] == nil {
			t.Fatalf("questions %#v", qs)
		}
		state := got["state"].([]any)
		part := state[0].(map[string]any)
		audio := part["input_audio"].(map[string]any)
		if audio["format"] != "wav" || audio["data"] != base64.StdEncoding.EncodeToString(wav) {
			t.Fatalf("audio %#v", audio)
		}
		_, _ = io.WriteString(w, `{"answers":{"ack":{"type":"choice","choice":"none","probabilities":{"task":0.1,"lookup":0.1,"none":0.8}}}}`)
	}))
	defer srv.Close()
	prev := decisionURL
	decisionURL = srv.URL
	defer func() { decisionURL = prev }()
	_, err := postDecision(context.Background(), Config{Token: "tok", DecisionModel: AckTurboModel}, wav)
	if err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 {
		t.Fatalf("posts %d", posts.Load())
	}
}

func TestUniqueWinnerPlaysTurboClip(t *testing.T) {
	if ackClipLabel(AckTurboModel, "task", false) != "task" {
		t.Fatal("unique task did not play")
	}
	if ackClipLabel(AckTurboModel, "lookup", false) != "lookup" {
		t.Fatal("unique lookup did not play")
	}
	if ackClipLabel("google/gemini-decision-1", "task", false) != "" {
		t.Fatal("other model played")
	}
	if ackClipLabel(AckTurboModel, "none", false) != "" {
		t.Fatal("none played")
	}
	if ackClipLabel(AckTurboModel, "lookup", true) != "" {
		t.Fatal("tie played")
	}
	choice, probs, tie, err := parseAckChoice([]byte(`{"id":"x","answers":{"ack":{"type":"choice","choice":"lookup","confidence":0.99,"probabilities":{"task":0.1,"lookup":0.8,"none":0.1,"extra":9}}}}`))
	if err != nil || tie || choice != "lookup" || probs.lookup != 0.8 || probs.task != 0.1 || probs.none != 0.1 {
		t.Fatalf("%s %#v %v %v", choice, probs, tie, err)
	}
	if _, _, _, err := parseAckChoice([]byte(`{"answers":{"ack":{"type":"choice","choice":"task","confidence":1}}}`)); err == nil {
		t.Fatal("missing probabilities accepted")
	}
}

func TestLowUniqueWinnerIsLoggedAndPlays(t *testing.T) {
	var lines []string
	prev := logf
	logf = func(format string, args ...any) {
		lines = append(lines, sprintf(format, args...))
	}
	defer func() { logf = prev }()
	body := `{"answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.4,"lookup":0.3,"none":0.3}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing auth")
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	prevURL := decisionURL
	decisionURL = srv.URL
	defer func() { decisionURL = prevURL }()
	label, err := postDecision(context.Background(), Config{Token: "sk-or-v1-secret", DecisionModel: AckTurboModel}, []byte("RIFFwav"))
	if err != nil || label != "task" {
		t.Fatalf("label %q err %v", label, err)
	}
	if len(lines) != 1 {
		t.Fatalf("logs %v", lines)
	}
	line := lines[0]
	for _, want := range []string{"choice=task", "task=0.4", "lookup=0.3", "none=0.3"} {
		if !strings.Contains(line, want) {
			t.Fatalf("log %q missing %s", line, want)
		}
	}
	if strings.Contains(line, "sk-or") || strings.Contains(line, "RIFF") || strings.Contains(line, "Bearer") {
		t.Fatalf("secret in log %q", line)
	}
	silent := `{"answers":{"ack":{"type":"choice","choice":"none","probabilities":{"task":0.2,"lookup":0.2,"none":0.6}}}}`
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, silent)
	}))
	defer srv2.Close()
	decisionURL = srv2.URL
	label, err = postDecision(context.Background(), Config{Token: "sk-or-v1-secret", DecisionModel: AckTurboModel}, []byte("RIFFwav"))
	if err != nil || label != "" {
		t.Fatalf("silence label %q err %v", label, err)
	}
	if !strings.Contains(lines[1], "choice=none") || !strings.Contains(lines[1], "none=0.6") {
		t.Fatalf("silence log %q", lines[1])
	}
}

func TestClipWaitsForAnswerOnlyAfterStart(t *testing.T) {
	g := newAckGate()
	g.skipAndWait(context.Background())
	if g.beginClip() {
		t.Fatal("clip started after the answer was ready")
	}
	g2 := newAckGate()
	if !g2.beginClip() {
		t.Fatal("clip did not start")
	}
	done := make(chan struct{})
	go func() {
		g2.skipAndWait(context.Background())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("answer did not wait for the clip")
	case <-time.After(30 * time.Millisecond):
	}
	g2.finishClip()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("answer did not play after the clip")
	}
}

func TestDecisionFailureStillPlaysAnswer(t *testing.T) {
	const token = "super-secret-ack-token"
	var logs strings.Builder
	prevLog := logf
	logf = func(format string, args ...any) {
		logs.WriteString(sprintf(format, args...))
	}
	defer func() { logf = prevLog }()
	dec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "bad "+token)
	}))
	defer dec.Close()
	prev := decisionURL
	decisionURL = dec.URL
	defer func() { decisionURL = prev }()
	pcm := bytesOf(4096)
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(pcm)
	}))
	defer speech.Close()
	ring := &recRing{}
	s := &session{
		ctx:  context.Background(),
		spk:  &memSpeaker{},
		ring: ring,
		cfg: func() Config {
			return Config{SpeechEndpoint: speech.URL, Token: token, Model: "m", DecisionModel: AckTurboModel}
		},
		hooks: Hooks{Decide: fixedDecider{Decision{Say: "The number is 555-0100.", Heard: "look up the shop"}}},
	}
	if s.respond(s.cfg(), []byte("wav-bytes")) {
		t.Fatal("closed")
	}
	if strings.Contains(logs.String(), token) {
		t.Fatal("token logged")
	}
	for _, c := range ring.colors {
		if c == [3]uint8{180, 0, 0} {
			t.Fatal("decision failure painted the red ring")
		}
	}
	if s.spk.(*memSpeaker).calls.Load() == 0 {
		t.Fatal("answer did not play")
	}
}

func TestClipTextIsNotStored(t *testing.T) {
	sink := &failIfCalledSink{}
	s := &session{ctx: context.Background(), spk: &memSpeaker{}, sink: sink}
	pcm := bytesOf(64)
	if err := s.playPCM(context.Background(), pcm); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if sink.calls.Load() != 0 {
		t.Fatal("clip Play called the memory sink")
	}
}

type recRing struct {
	colors [][3]uint8
}

func (r *recRing) PaintSolid(rr, g, b uint8) error {
	r.colors = append(r.colors, [3]uint8{rr, g, b})
	return nil
}
func (r *recRing) IsMuted() bool    { return false }
func (r *recRing) RestoreMuteRing() {}

type failIfCalledSink struct{ calls atomic.Int32 }

func (f *failIfCalledSink) OnReplyStarted([]byte, string) { f.calls.Add(1) }
func (f *failIfCalledSink) OnReplyFinished(string, bool)  { f.calls.Add(1) }
func (f *failIfCalledSink) NoteHeard(string)              {}
func (f *failIfCalledSink) NoteAnswer(string)             {}

func bytesOf(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = 1
	}
	return b
}

// Greet clip identity (item 4 core): the manifest carries the greet phrase
// from both constructors, and a pre-greet on-disk manifest (greet absent)
// no longer matches, so stale clips rebuild.
func TestAckManifestCarriesGreet(t *testing.T) {
	if AckGreetPhrase != "Hi, what can I do for you?" {
		t.Fatalf("AckGreetPhrase %q", AckGreetPhrase)
	}
	if got := bakeAck().Greet; got != AckGreetPhrase {
		t.Fatalf("bakeAck Greet %q", got)
	}
	cfg := Config{
		Model: DefaultModel, Voice: DefaultVoice,
		AckTask: AckTaskPhrase, AckLookup: AckLookupPhrase,
	}
	if got := clipIdentity(cfg); got != bakeAck() {
		t.Fatalf("clipIdentity %+v != bakeAck %+v", got, bakeAck())
	}
	raw := []byte(`{"model":"` + DefaultModel + `","voice":"` + DefaultVoice +
		`","task":"I'm on it.","lookup":"Let me check.","rate":24000}`)
	var stale ackManifest
	if err := json.Unmarshal(raw, &stale); err != nil {
		t.Fatal(err)
	}
	if stale.Greet != "" || stale == bakeAck() {
		t.Fatalf("stale manifest must not match bakeAck: %+v", stale)
	}
}

// The bake identity installs all three embedded clips (greet included),
// each loadable under its label and byte-identical to the embed.
func TestInstallDefaultAckWritesAllThreeClips(t *testing.T) {
	dir := useTempAckDir(t)
	cfg := Config{
		Model: DefaultModel, Voice: DefaultVoice,
		AckTask: AckTaskPhrase, AckLookup: AckLookupPhrase,
	}
	InstallDefaultAck(cfg)
	for name, want := range map[string][]byte{
		"task.pcm":   defaultTaskPCM,
		"lookup.pcm": defaultLookupPCM,
		"greet.pcm":  defaultGreetPCM,
	} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(got) == 0 || string(got) != string(want) {
			t.Fatalf("%s: len=%d err=%v", name, len(got), err)
		}
	}
	if !ackFilesReady(bakeAck()) {
		t.Fatal("ackFilesReady(bakeAck) after install")
	}
	b, err := loadAckPCM(cfg, "greet")
	if err != nil || string(b) != string(defaultGreetPCM) {
		t.Fatalf("load greet: len=%d err=%v", len(b), err)
	}
}

// useTempAckDir points ackDir at a fresh temp dir for the caller, restoring
// the previous value on cleanup. Returns the dir.
func useTempAckDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := ackDir
	ackDir = dir
	t.Cleanup(func() { ackDir = prev })
	return dir
}

// phrasePCM derives distinct, deterministic pcm bytes from a phrase
// (FNV-1a hash repeated), so a task/greet/lookup swap in buildAck wiring
// changes the bytes a label loads and fails the assertions below.
func phrasePCM(phrase string) []byte {
	var h uint32 = 2166136261
	for i := 0; i < len(phrase); i++ {
		h ^= uint32(phrase[i])
		h *= 16777619
	}
	b := make([]byte, 64)
	for i := range b {
		b[i] = byte(h >> (8 * (i % 4)))
		if i%4 == 3 {
			h ^= h << 13
			h ^= h >> 17
			h ^= h << 5
		}
	}
	return b
}

// greetTestCfg builds a Config whose speech endpoint is a fake echoing
// distinct pcm per request phrase (see phrasePCM), plus the identity that
// clipIdentity derives from it. The voice differs from DefaultVoice so
// InstallDefaultAck (inside loadAckPCM) does not overwrite the built clips
// with the embedded bake.
func greetTestCfg(t *testing.T) (Config, ackManifest) {
	t.Helper()
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		phrase := ""
		if json.Unmarshal(body, &sent) == nil {
			if s, ok := sent["input"].(string); ok {
				phrase = s
			}
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(phrasePCM(phrase))
	}))
	t.Cleanup(speech.Close)
	cfg := Config{
		SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
		Model:          "test-model",
		Token:          "t",
		Voice:          "coral",
		AckTask:        AckTaskPhrase,
		AckLookup:      AckLookupPhrase,
	}
	return cfg, clipIdentity(cfg)
}

func TestBuildAckWritesGreetClipAndManifest(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, id := greetTestCfg(t)
	if id.Greet != AckGreetPhrase {
		t.Fatalf("identity Greet %q", id.Greet)
	}
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	// Distinct bytes per phrase: a task/greet swap would put phrasePCM(task)
	// in greet.pcm and fail here.
	got, err := os.ReadFile(filepath.Join(dir, "greet.pcm"))
	if err != nil || len(got) == 0 || string(got) != string(phrasePCM(AckGreetPhrase)) {
		t.Fatalf("greet.pcm len=%d err=%v", len(got), err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"greet":"Hi, what can I do for you?"`) {
		t.Fatalf("manifest %s", raw)
	}
	// Each label loads exactly its own phrase's bytes.
	for label, want := range map[string][]byte{
		"greet":  phrasePCM(AckGreetPhrase),
		"task":   phrasePCM(AckTaskPhrase),
		"lookup": phrasePCM(AckLookupPhrase),
	} {
		b, err := loadAckPCM(cfg, label)
		if err != nil || string(b) != string(want) {
			t.Fatalf("load %s: len=%d err=%v", label, len(b), err)
		}
	}
}

func TestLoadAckGreetMissingFallsBackTaskIntact(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, id := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "greet.pcm")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAckPCM(cfg, "greet"); err == nil {
		t.Fatal("greet load must error when greet.pcm is absent (fallback contract)")
	}
	if b, err := loadAckPCM(cfg, "task"); err != nil || string(b) != string(phrasePCM(AckTaskPhrase)) {
		t.Fatalf("task load after greet removal: len=%d err=%v", len(b), err)
	}
}

func TestLoadAckStaleManifestWithoutGreet(t *testing.T) {
	dir := useTempAckDir(t)
	// Hand-written pre-greet clips: manifest has no greet field; task and
	// lookup clips exist but the identity (which now carries Greet) must
	// mismatch, so every load errors exactly as today.
	// Literal pre-greet manifest bytes (no greet key at all — marshaling
	// ackManifest would emit "greet":"", which a real old manifest lacks).
	raw := []byte(`{"model":"test-model","voice":"coral",` +
		`"task":"I'm on it.","lookup":"Let me check.","rate":24000}` + "\n")
	if strings.Contains(string(raw), "greet") {
		t.Fatalf("fixture unexpectedly carries greet: %s", raw)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task.pcm", "lookup.pcm", "greet.pcm"} {
		if err := os.WriteFile(filepath.Join(dir, name), bytesOf(64), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		Model:   "test-model",
		Voice:   "coral",
		AckTask: AckTaskPhrase, AckLookup: AckLookupPhrase,
	}
	for _, label := range []string{"greet", "task", "lookup"} {
		if _, err := loadAckPCM(cfg, label); err == nil {
			t.Fatalf("load %s must error on stale (greet-less) manifest via identity mismatch", label)
		}
	}
}
