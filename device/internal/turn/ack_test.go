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
	"reflect"
	"strings"
	"sync"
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
	res, err := postDecision(context.Background(), Config{Token: "tok", DecisionModel: AckTurboModel}, wav)
	if err != nil {
		t.Fatal(err)
	}
	if res.choice != "none" {
		t.Fatalf("raw choice %q, want none (postDecision no longer maps to a clip label)", res.choice)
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
	res, err := postDecision(context.Background(), Config{Token: "sk-or-v1-secret", DecisionModel: AckTurboModel}, []byte("RIFFwav"))
	if err != nil || res.choice != "task" {
		t.Fatalf("choice %q err %v", res.choice, err)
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
	res, err = postDecision(context.Background(), Config{Token: "sk-or-v1-secret", DecisionModel: AckTurboModel}, []byte("RIFFwav"))
	if err != nil || res.choice != "none" {
		t.Fatalf("silence choice %q err %v", res.choice, err)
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

// --- Phase 1: extra ack labels (SPEC-decision-extensions §3.1, §6) ---

func TestAckLabelSetAndCriteria(t *testing.T) {
	off := Config{}
	labels := ackLabels(off)
	crit := ackCriteria(off)
	for _, want := range []string{"task", "lookup", "memory", "confirm"} {
		found := false
		for _, l := range labels {
			if l == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("ackLabels(off) missing %q: %v", want, labels)
		}
		if crit[want] == "" {
			t.Fatalf("ackCriteria(off) missing criterion for %q", want)
		}
	}
	if _, ok := crit["none"]; !ok {
		t.Fatal("none must be in criteria")
	}
	for _, l := range labels {
		if l == "none" {
			t.Fatal("none must not be in ackLabels")
		}
	}
	if crit["none"] != "A greeting, a later question, or a short question that needs no tool." {
		t.Fatalf("none criterion changed: %q", crit["none"])
	}
	on := Config{AckFastPath: true}
	for _, want := range []string{"thanks", "bye"} {
		found := false
		for _, l := range ackLabels(on) {
			if l == want {
				found = true
			}
		}
		if !found || ackCriteria(on)[want] == "" {
			t.Fatalf("AckFastPath must add %q to labels and criteria", want)
		}
	}
	// Static phrase lookup: present with the switch off too.
	for label, want := range map[string]string{
		"memory": AckMemoryPhrase, "confirm": AckConfirmPhrase,
		"thanks": AckThanksPhrase, "bye": AckByePhrase,
		"task": AckTaskPhrase, "lookup": AckLookupPhrase,
	} {
		if got := ackPhrase(off, label); got != want {
			t.Fatalf("ackPhrase(off,%q) = %q, want %q", label, got, want)
		}
	}
	if got := ackPhrase(off, "none"); got != "" {
		t.Fatalf("ackPhrase none = %q, want empty", got)
	}
}

func TestParseAckResultLabels(t *testing.T) {
	allowed := ackLabels(Config{})
	if len(allowed) != 4 {
		t.Fatalf("allowed %v, want the four phase-1 labels", allowed)
	}
	// Five-key body (0.10×3 + 0.35 + 0.35 = 1.0) sums over the union once
	// and parses; the tied 0.35 pair yields choice == "".
	body := []byte(`{"id":"x","answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.10,"lookup":0.10,"none":0.10,"memory":0.35,"confirm":0.35}}}}`)
	res, err := parseAckResult(body, allowed)
	if err != nil || !res.tie || res.choice != "" {
		t.Fatalf("tie body: res=%+v err=%v", res, err)
	}
	// A unique five-key winner parses with its raw choice.
	body = []byte(`{"answers":{"ack":{"type":"choice","choice":"memory","probabilities":{"task":0.10,"lookup":0.10,"none":0.10,"memory":0.60,"confirm":0.10}}}}`)
	res, err = parseAckResult(body, allowed)
	if err != nil || res.tie || res.choice != "memory" || res.probs["memory"] != 0.60 {
		t.Fatalf("memory winner: res=%+v err=%v", res, err)
	}
	if _, bad := res.probs["extra"]; bad {
		t.Fatal("unknown key leaked into probs")
	}
	// Choice outside the offered set errors.
	body = []byte(`{"answers":{"ack":{"type":"choice","choice":"thanks","probabilities":{"task":0.10,"lookup":0.10,"none":0.80}}}}`)
	if _, err := parseAckResult(body, allowed); err == nil {
		t.Fatal("choice outside the offered set accepted")
	}
	// Rule 5 (choice in keys) is load-bearing ONLY here: a TIED
	// distribution with an unoffered choice. The body above (none .80) is
	// already rejected by rule 6 (choice != unique winner none), so
	// deleting the rule-5 check goes unnoticed there. With task .50 /
	// lookup .50 the winner is tied, parseAckResult returns before the
	// rule-6 choice check, and only rule 5 rejects "thanks". (Sum 1.0;
	// none absent counts 0.)
	body = []byte(`{"answers":{"ack":{"type":"choice","choice":"thanks","probabilities":{"task":0.50,"lookup":0.50,"none":0.0}}}}`)
	if _, err := parseAckResult(body, allowed); err == nil {
		t.Fatal("tied distribution with an unoffered choice accepted: rule 5 (choice in keys) not enforcing")
	}
	// Unknown keys are ignored, even with a higher probability.
	body = []byte(`{"answers":{"ack":{"type":"choice","choice":"lookup","probabilities":{"task":0.1,"lookup":0.8,"none":0.1,"extra":9}}}}`)
	res, err = parseAckResult(body, allowed)
	if err != nil || res.choice != "lookup" {
		t.Fatalf("extra-key body: res=%+v err=%v", res, err)
	}
	// A refusal (or missing for_me) leaves hasForMe false, never an error.
	for _, b := range []string{
		`{"answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.8,"lookup":0.1,"none":0.1}},"for_me":{"type":"refusal"}}}`,
		`{"answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.8,"lookup":0.1,"none":0.1}}}}`,
	} {
		res, err = parseAckResult([]byte(b), allowed)
		if err != nil || res.hasForMe || res.choice != "task" {
			t.Fatalf("for_me-less body: res=%+v err=%v", res, err)
		}
	}
	// A well-formed noul sets forMe/hasForMe (phase 1 parses it; nothing
	// consumes it yet).
	res, err = parseAckResult([]byte(`{"answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.8,"lookup":0.1,"none":0.1}},"for_me":{"type":"noul","noul":0.03}}}`), allowed)
	if err != nil || !res.hasForMe || res.forMe != 0.03 {
		t.Fatalf("noul body: res=%+v err=%v", res, err)
	}
}

func TestAckClipLabelNewLabels(t *testing.T) {
	for _, want := range []string{"task", "lookup", "memory", "confirm"} {
		if got := ackClipLabel(AckTurboModel, want, false); got != want {
			t.Fatalf("ackClipLabel(%q) = %q", want, got)
		}
	}
	for _, quiet := range []string{"thanks", "bye", "none"} {
		if got := ackClipLabel(AckTurboModel, quiet, false); got != "" {
			t.Fatalf("ackClipLabel(%q) = %q, want silent", quiet, got)
		}
	}
	if got := ackClipLabel(AckTurboModel, "memory", true); got != "" {
		t.Fatal("tie played a clip")
	}
	if got := ackClipLabel("google/gemini-decision-1", "memory", false); got != "" {
		t.Fatal("another model id played a clip")
	}
}

func TestParseAckResultUnionDecidesTheWinner(t *testing.T) {
	// "extra": 9 is the highest probability in the object, yet the winner
	// comes from the union keys only (rule 6).
	body := []byte(`{"id":"x","answers":{"ack":{"type":"choice","choice":"lookup","probabilities":{"task":0.1,"lookup":0.8,"none":0.1,"extra":9}}}}`)
	res, err := parseAckResult(body, ackLabels(Config{}))
	if err != nil || res.choice != "lookup" || res.probs["lookup"] != 0.8 {
		t.Fatalf("union winner: res=%+v err=%v", res, err)
	}
	// A five-key body validates against allowed = ackLabels(cfg): the
	// union counts task/lookup once (double-counting would sum 1.9).
	body = []byte(`{"answers":{"ack":{"type":"choice","choice":"confirm","probabilities":{"task":0.10,"lookup":0.10,"none":0.10,"memory":0.10,"confirm":0.60}}}}`)
	res, err = parseAckResult(body, ackLabels(Config{}))
	if err != nil || res.choice != "confirm" {
		t.Fatalf("five-key body: res=%+v err=%v", res, err)
	}
	// parseAckChoice stays on the old three-key path (not runAck's parser).
	choice, _, tie, err := parseAckChoice([]byte(`{"answers":{"ack":{"type":"choice","choice":"lookup","probabilities":{"task":0.1,"lookup":0.8,"none":0.1,"extra":9}}}}`))
	if err != nil || tie || choice != "lookup" {
		t.Fatalf("parseAckChoice three-key path: %q tie=%v err=%v", choice, tie, err)
	}
}

func TestDecisionModelWorksGate(t *testing.T) {
	for _, id := range []string{
		"heygen/heygen-decision-1-turbo", "heygen/heygen-decision-1",
		"google/gemini-decision-1", "google/gemini-decision-2",
		"cloudflare/clef-omni",
	} {
		if !decisionModelWorks(id) {
			t.Fatalf("%s must be on the allowlist", id)
		}
	}
	for _, id := range []string{
		"openai/gpt-audio", // text-only decision model
		"liquid/d1.2",      // noul-only
		"google/gemini-decision-latest",
		"",
	} {
		if decisionModelWorks(id) {
			t.Fatalf("%q must not be on the allowlist", id)
		}
	}
}

func TestDecisionModelWithoutAudioSkipsThePost(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		_, _ = io.WriteString(w, `{"answers":{"ack":{"type":"choice","choice":"task","probabilities":{"task":0.8,"lookup":0.1,"none":0.1}}}}`)
	}))
	defer srv.Close()
	prev := decisionURL
	decisionURL = srv.URL
	defer func() { decisionURL = prev }()
	var lines []string
	prevLog := logf
	logf = func(format string, args ...any) { lines = append(lines, sprintf(format, args...)) }
	defer func() { logf = prevLog }()
	s := &session{ctx: context.Background(), spk: &memSpeaker{}}
	s.runAck(context.Background(), Config{Token: "tok", DecisionModel: "liquid/d1.2"}, []byte("wav"), newAckGate())
	if posts.Load() != 0 {
		t.Fatalf("decision POST sent %d times for a model without audio", posts.Load())
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "liquid/d1.2 cannot read audio; no ack, side talk skip disabled") {
		t.Fatalf("logs %v, want the single combined line", lines)
	}
}

// countingSpeechCfg is greetTestCfg plus a request counter, so tests can
// prove a rebuild did (or did not) happen.
func countingSpeechCfg(t *testing.T) (Config, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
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
	return cfg, &calls
}

func assertLabelsOnDisk(t *testing.T, dir string, cfg Config) {
	t.Helper()
	man, err := readLabelsManifest()
	if err != nil {
		t.Fatal(err)
	}
	want := wantLabels(cfg)
	if man.Model != want.Model || man.Voice != want.Voice || man.Rate != want.Rate || !reflect.DeepEqual(man.Phrases, want.Phrases) {
		t.Fatalf("labels.json %+v, want %+v", man, want)
	}
	// phases from the constants, present even with AckFastPath off.
	for label, phrase := range map[string]string{
		"memory": AckMemoryPhrase, "confirm": AckConfirmPhrase,
		"thanks": AckThanksPhrase, "bye": AckByePhrase,
	} {
		if man.Phrases[label] != phrase {
			t.Fatalf("labels.json phrase %q = %q, want %q", label, man.Phrases[label], phrase)
		}
		b, err := os.ReadFile(filepath.Join(dir, label+".pcm"))
		if err != nil || string(b) != string(phrasePCM(phrase)) {
			t.Fatalf("%s.pcm len=%d err=%v", label, len(b), err)
		}
		loaded, err := loadAckPCM(cfg, label)
		if err != nil || string(loaded) != string(b) {
			t.Fatalf("loadAckPCM %s: len=%d err=%v", label, len(loaded), err)
		}
	}
}

func TestLabelsEnsureAndRebuild(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, _ := countingSpeechCfg(t)
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	// A missing clip is rebuilt; a stale phrase in the manifest too.
	if err := os.Remove(filepath.Join(dir, "memory.pcm")); err != nil {
		t.Fatal(err)
	}
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	raw, err := os.ReadFile(filepath.Join(dir, "labels.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(strings.Replace(string(raw), AckMemoryPhrase, "Stale.", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	// A missing clip says nothing (load errors), as a corrupt clip does.
	if err := os.Remove(filepath.Join(dir, "confirm.pcm")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAckPCM(cfg, "confirm"); err == nil {
		t.Fatal("missing confirm clip must say nothing (load error)")
	}
	// EnsureAck on the bake identity still writes the four label clips.
	bakeCfg, _ := countingSpeechCfg(t)
	bakeCfg.Model, bakeCfg.Voice = DefaultModel, DefaultVoice
	bakeCfg.AckTask, bakeCfg.AckLookup = AckTaskPhrase, AckLookupPhrase
	EnsureAck(bakeCfg)
	assertLabelsOnDisk(t, dir, bakeCfg)
}

func TestLabelClipsSurviveNonBakeEnsureAck(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, _ := greetTestCfg(t) // non-bake identity (custom voice)
	if err := buildAck(context.Background(), cfg, clipIdentity(cfg)); err != nil {
		t.Fatal(err)
	}
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	removeAck() // the non-bake path's deleter must not touch the labels
	assertLabelsOnDisk(t, dir, cfg)
	EnsureAck(cfg) // rebuilds the ack clips; labels survive
	if !ackFilesReady(clipIdentity(cfg)) {
		t.Fatal("ack clips not ready after EnsureAck")
	}
	assertLabelsOnDisk(t, dir, cfg)
}

func TestEnsureAckRebuildsLabelsOnHealthyBoot(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, calls := countingSpeechCfg(t)
	if err := buildAck(context.Background(), cfg, clipIdentity(cfg)); err != nil {
		t.Fatal(err)
	}
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	// Ack clips current, label clips deleted: the healthy-boot exit
	// (ack_files.go second early return) must rebuild the labels.
	if err := os.Remove(filepath.Join(dir, "thanks.pcm")); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	EnsureAck(cfg)
	if calls.Load() <= before {
		t.Fatal("healthy-boot EnsureAck did not rebuild the missing label clip")
	}
	assertLabelsOnDisk(t, dir, cfg)
}

func TestEnsureLabelsDoesNotDeadlock(t *testing.T) {
	useTempAckDir(t)
	cfg, _ := countingSpeechCfg(t)
	// Stale identity: EnsureAck takes ackBuildMu and rebuilds inside it,
	// so only ensureLabelsLocked may run there. A deadlock here hangs
	// the test until the go test timeout.
	done := make(chan struct{})
	go func() {
		defer close(done)
		EnsureAck(cfg)
		EnsureLabels(cfg)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("EnsureAck/EnsureLabels deadlocked")
	}
}

// TestEnsureAckRecheckUnderLockRebuildsLabels drives the re-check exit of
// EnsureAck (ack_files.go:48), which TestEnsureLabelsDoesNotDeadlock never
// reaches: that test starts from a stale manifest, so EnsureAck falls
// through to buildAck instead. Here the test goroutine holds ackBuildMu
// while a concurrent build "lands" (the manifest and ack clips appear,
// as a real concurrent EnsureAck/RebuildAck would leave them) and the
// label clips are deleted. EnsureAck then blocks on ackBuildMu at its
// pre-checks, and once the lock is released its under-lock re-check sees
// the landed build and must rebuild the labels via ensureLabelsLocked.
// Replacing that call with EnsureLabels deadlocks (sync.Mutex is not
// reentrant) and this test times out.
func TestEnsureAckRecheckUnderLockRebuildsLabels(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, calls := countingSpeechCfg(t)
	id := clipIdentity(cfg)
	// Seed a stale ack manifest so EnsureAck's lock-free exits (bake
	// identity, healthy boot) cannot fire: only the under-lock re-check
	// can see the concurrent build land.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ackBuildMu.Lock()
	unlocked := false
	// Release the lock even if an assertion below fails: a held ackBuildMu
	// would hang every later test in the package.
	defer func() {
		if !unlocked {
			ackBuildMu.Unlock()
		}
	}()
	// Deterministic barrier: ackBeforeLock fires after the lock-free exits
	// and before ackBuildMu.Lock(). Waiting on it proves the worker has
	// passed both early returns and is about to block on the lock, so the
	// files landed below are guaranteed to be seen by the re-check. A
	// time.Sleep here raced: under load the worker could reach the
	// lock-free healthy-boot exit after the manifest landed, and the
	// deadlock mutant at ack_files.go:54 then went undetected.
	reached := make(chan struct{}, 1)
	ackBeforeLock = func() { reached <- struct{}{} }
	done := make(chan struct{})
	go func() {
		defer close(done)
		EnsureAck(cfg)
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		ackBuildMu.Unlock()
		unlocked = true
		<-done
		ackBeforeLock = nil
		t.Fatal("EnsureAck never reached the lock-free exit barrier")
	}
	// The "concurrent build" lands: real ack clips + a matching manifest.
	// (RebuildAck, which would take ackBuildMu, is unreachable while the
	// test holds it, so land the files directly.)
	for name, phrase := range map[string]string{
		"task.pcm":   AckTaskPhrase,
		"lookup.pcm": AckLookupPhrase,
		"greet.pcm":  AckGreetPhrase,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), phrasePCM(phrase), 0o600); err != nil {
			t.Fatalf("land %s: %v", name, err)
		}
	}
	raw, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	// No label clips on disk: the re-check exit must rebuild all four.
	before := calls.Load()
	ackBuildMu.Unlock()
	unlocked = true
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("EnsureAck deadlocked in the re-check-under-lock exit (EnsureLabels called with the lock held?)")
	}
	ackBeforeLock = nil // the worker is done: safe to clear the seam
	// Proof the labels were rebuilt by ensureLabelsLocked under the lock,
	// not skipped: four speech calls and a complete labels.json.
	if got := calls.Load() - before; got != 4 {
		t.Fatalf("speech calls during re-check exit = %d, want 4 (one per label clip)", got)
	}
	assertLabelsOnDisk(t, dir, cfg)
}

func TestBuildAckFailureRemovesLabels(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, _ := greetTestCfg(t)
	EnsureLabels(cfg)
	assertLabelsOnDisk(t, dir, cfg)
	// Point the speech endpoint at a dead server so buildAck fails.
	cfg.SpeechEndpoint = "http://127.0.0.1:1/speech"
	EnsureAck(cfg)
	for _, name := range []string{"memory.pcm", "confirm.pcm", "thanks.pcm", "bye.pcm", "labels.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s survived a failed buildAck (err=%v)", name, err)
		}
	}
}

// TestEnsureLabelsPartialBuildFailureCleansUp drives
// ensureLabelsLocked's partial-build cleanup: the speech server answers
// the FIRST label clip (memory) and then 500s on the second (confirm).
// At that point memory.pcm is already on disk, so only the
// removeLabels() in the writeOneAck error branch erases it.
// TestBuildAckFailureRemovesLabels fails on label 1 (a dead endpoint),
// so this cleanup path was invisible before.
func TestEnsureLabelsPartialBuildFailureCleansUp(t *testing.T) {
	dir := useTempAckDir(t)
	var calls atomic.Int32
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		phrase := ""
		if json.Unmarshal(body, &sent) == nil {
			if s, ok := sent["input"].(string); ok {
				phrase = s
			}
		}
		if calls.Add(1) == 1 {
			// First label (memory): succeeds, so memory.pcm lands on disk.
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write(phrasePCM(phrase))
			return
		}
		// Everything after: 500, so the second label build fails.
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "speech boom")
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
	EnsureLabels(cfg)
	// The failure really was the partial build (label 2), not label 1:
	// the server saw exactly two requests before ensureLabelsLocked
	// stopped — memory succeeded, confirm 500'd.
	if got := calls.Load(); got != 2 {
		t.Fatalf("speech calls = %d, want 2 (memory ok, confirm 500)", got)
	}
	for _, name := range []string{"memory.pcm", "confirm.pcm", "thanks.pcm", "bye.pcm", "labels.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s survived a partial label build failure (err=%v)", name, err)
		}
	}
	// Load-side: no label clip reads as a partial success either.
	for _, label := range []string{"memory", "confirm", "thanks", "bye"} {
		if _, err := loadAckPCM(cfg, label); err == nil {
			t.Fatalf("loadAckPCM(%q) succeeded after partial-build cleanup", label)
		}
	}
}

// prefetchAckBody builds a decision response naming choice as the unique
// winner, so runAck's Prefetch gate sees exactly that label.
func prefetchAckBody(choice string) string {
	probs := map[string]float64{"task": 0.02, "lookup": 0.02, "none": 0.02, "memory": 0.02, "confirm": 0.02}
	probs[choice] = 0.92
	raw := map[string]any{"task": probs["task"], "lookup": probs["lookup"], "none": probs["none"], "memory": probs["memory"], "confirm": probs["confirm"]}
	body := map[string]any{"answers": map[string]any{"ack": map[string]any{"type": "choice", "choice": choice, "probabilities": raw}}}
	b, _ := json.Marshal(body)
	return string(b)
}

func TestRunAckPrefetchesOnLookupOnly(t *testing.T) {
	useTempAckDir(t)
	for _, tc := range []struct {
		name       string
		choice     string
		prefetchOn bool
		haveHook   bool
		want       int
	}{
		{"lookup on", "lookup", true, true, 1},
		{"task on", "task", true, true, 0},
		{"none on", "none", true, true, 0},
		{"lookup off", "lookup", false, true, 0},
		{"lookup nil hook", "lookup", true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var labels []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, prefetchAckBody(tc.choice))
			}))
			defer srv.Close()
			prevURL := decisionURL
			decisionURL = srv.URL
			defer func() { decisionURL = prevURL }()
			s := &session{ctx: context.Background(), spk: &memSpeaker{}, ring: &recRing{}}
			if tc.haveHook {
				s.hooks.Prefetch = func(ctx context.Context, label string) {
					calls.Add(1)
					labels = append(labels, label)
				}
			}
			cfg := Config{Token: "tok", DecisionModel: AckTurboModel, AckPrefetch: tc.prefetchOn}
			s.runAck(context.Background(), cfg, []byte("wav"), newAckGate())
			if got := int(calls.Load()); got != tc.want {
				t.Fatalf("Prefetch calls = %d, want %d", got, tc.want)
			}
			if tc.want == 1 && (len(labels) != 1 || labels[0] != "lookup") {
				t.Fatalf("labels = %v, want [lookup]", labels)
			}
		})
	}
}

func TestRespondCallsTurnBeginBeforeRunAck(t *testing.T) {
	useTempAckDir(t)
	var mu sync.Mutex
	var order []string
	seenAtDecide := -1
	posted := make(chan struct{}, 1)
	record := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(bytesOf(4096))
	}))
	defer speech.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("post")
		select {
		case posted <- struct{}{}:
		default:
		}
		_, _ = io.WriteString(w, prefetchAckBody("none"))
	}))
	defer srv.Close()
	prevURL := decisionURL
	decisionURL = srv.URL
	defer func() { decisionURL = prevURL }()
	decider := &decideObserver{order: &order, mu: &mu, seen: &seenAtDecide}
	s := &session{
		ctx:  context.Background(),
		spk:  &memSpeaker{},
		ring: &recRing{},
		cfg: func() Config {
			return Config{SpeechEndpoint: speech.URL, Token: "tok", Model: "m", DecisionModel: AckTurboModel}
		},
		hooks: Hooks{
			Decide: decider,
			TurnBegin: func() {
				// With the correct order TurnBegin runs before `go s.runAck`,
				// so no ack POST can arrive while this hook runs. If
				// TurnBegin is called after `go s.runAck` (the mutant), the
				// goroutine posts and this wait sees it.
				select {
				case <-posted:
					record("turnbegin-after-post")
				case <-time.After(200 * time.Millisecond):
					record("turnbegin")
				}
			},
		},
	}
	s.respond(s.cfg(), []byte("wav"))
	mu.Lock()
	defer mu.Unlock()
	// Deterministic: seenAtDecide is sampled synchronously in Decide, on
	// respond's goroutine, after respond has issued both TurnBegin and
	// go s.runAck. The mutant (TurnBegin after go s.runAck) leaves
	// seenAtDecide == 0.
	if seenAtDecide != 1 {
		t.Fatalf("at Decide time %d TurnBegin record(s) seen, want 1: order = %v", seenAtDecide, order)
	}
	if len(order) == 0 || order[0] != "turnbegin" {
		t.Fatalf("order = %v, want TurnBegin first (before the ack POST)", order)
	}
	for _, v := range order {
		if v == "turnbegin-after-post" {
			t.Fatalf("TurnBegin ran after runAck was launched: order = %v", order)
		}
	}
}

// decideObserver records "decide" and snapshots, under mu, how many
// "turnbegin" entries exist at that synchronous moment.
type decideObserver struct {
	order *[]string
	mu    *sync.Mutex
	seen  *int
}

func (d *decideObserver) Decide(context.Context, []byte) (Decision, error) {
	d.mu.Lock()
	n := 0
	for _, v := range *d.order {
		if v == "turnbegin" {
			n++
		}
	}
	*d.seen = n
	*d.order = append(*d.order, "decide")
	d.mu.Unlock()
	return Decision{Say: "hello"}, nil
}

func TestPrefetchGetsThePostCtx(t *testing.T) {
	useTempAckDir(t)
	got := make(chan context.Context, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, prefetchAckBody("lookup"))
	}))
	defer srv.Close()
	prevURL := decisionURL
	decisionURL = srv.URL
	defer func() { decisionURL = prevURL }()
	s := &session{
		ctx:   context.Background(),
		spk:   &memSpeaker{},
		ring:  &recRing{},
		hooks: Hooks{Prefetch: func(ctx context.Context, label string) { got <- ctx }},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := Config{Token: "tok", DecisionModel: AckTurboModel, AckPrefetch: true}
	s.runAck(ctx, cfg, []byte("wav"), newAckGate())
	select {
	case pctx := <-got:
		if pctx.Err() != nil {
			t.Fatal("prefetch ctx already cancelled before cancel")
		}
		cancel()
		if pctx.Err() == nil {
			t.Fatal("prefetch ctx not cancelled by the post ctx's cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("Prefetch hook never called")
	}
}

func TestRemoveAckLeavesLabels(t *testing.T) {
	dir := useTempAckDir(t)
	cfg, _ := greetTestCfg(t)
	if err := buildAck(context.Background(), cfg, clipIdentity(cfg)); err != nil {
		t.Fatal(err)
	}
	EnsureLabels(cfg)
	removeAck()
	for _, name := range []string{"task.pcm", "lookup.pcm", "greet.pcm", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed by removeAck (err=%v)", name, err)
		}
	}
	assertLabelsOnDisk(t, dir, cfg)
}
