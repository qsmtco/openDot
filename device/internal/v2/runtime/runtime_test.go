package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/v2/dav"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/mem"
)

func TestConfirmBeforeSendAndPhoneHidden(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-runtime-token-value"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	sent := 0
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		if strings.Contains(text, "send_sms") || strings.Contains(text, "make_call") {
			t.Fatal("phone tools were offered")
		}
		if strings.Contains(text, cfg.Token) {
			t.Fatal("token in request body")
		}
		w.Header().Set("Content-Type", "application/json")
		step++
		if step == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"send_email","arguments":{"to":"ada@example.com","subject":"Shop","body":"Closing at six"}}}]}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ignored"}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		MailSend: func(context.Context, string, string, string) error {
			sent++
			return nil
		},
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if sent != 0 || !strings.Contains(d.Say, "ada@example.com") || !strings.Contains(d.Say, "Closing at six") {
		t.Fatalf("sent=%d say=%q", sent, d.Say)
	}
	logb, _ := os.ReadFile(rt.LogPath)
	if strings.Contains(string(logb), cfg.Token) {
		t.Fatal("token logged")
	}
	rt.mu.Lock()
	rt.thisTurn = true
	rt.mu.Unlock()
	if _, err := rt.confirm(context.Background(), "yes"); err == nil || sent != 0 {
		t.Fatalf("same turn confirmed: %v sent=%d", err, sent)
	}
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	yes, err := rt.confirm(context.Background(), "yes")
	if err != nil || sent != 1 || yes.exact != "Sent." {
		t.Fatalf("confirmed %+v %v sent=%d", yes, err, sent)
	}
	rt.CancelPending()
	if rt.pendingReadback() != "" {
		t.Fatal("pending remained")
	}
}

func TestSettingsSecretsAlertsAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, AlertsPath: filepath.Join(dir, "alerts.json"), LogPath: filepath.Join(dir, "tool.log")}
	if _, err := rt.updateSettings(cfg, "wifi_password", "super-secret-password"); err == nil {
		t.Fatal("wifi")
	}
	if _, err := rt.updateSettings(cfg, "token", "sk-or-v1-other-value"); err == nil {
		t.Fatal("token")
	}
	out, err := rt.updateSettings(cfg, "volume", "30")
	if err != nil || !strings.Contains(out.exact, "30") {
		t.Fatalf("%+v %v", out, err)
	}
	if opendotcfg.Read(cfgPath).Volume != 30 {
		t.Fatal("volume not saved")
	}
	if _, err := os.Stat(cfgPath + ".bak"); err != nil {
		t.Fatal("no backup")
	}
	rt.noteAlert("lunch", "Lunch with Shawn", time.Now().Add(-time.Minute))
	if got := rt.DueAlerts(time.Now()); len(got) != 1 || got[0] != "Lunch with Shawn" {
		t.Fatal(got)
	}
	if again := rt.DueAlerts(time.Now()); len(again) != 0 {
		t.Fatal(again)
	}
	rt.Contacts = func(context.Context, string) ([]dav.Person, error) {
		return []dav.Person{{Name: "Shawn Pettigrove"}, {Name: "Shawn at the shop"}}, nil
	}
	amb, err := rt.searchContacts(context.Background(), "Shawn")
	if err != nil || !strings.Contains(amb.exact, "or") {
		t.Fatalf("%+v %v", amb, err)
	}
	off, err := rt.updateSettings(opendotcfg.Read(cfgPath), "auto_update", "off")
	if err != nil || !strings.Contains(off.exact, "Turn") {
		t.Fatal(err, off)
	}
	if opendotcfg.Read(cfgPath).V2.AutoUpdate {
		// still on until confirm
	} else {
		t.Fatal("auto update turned off without a yes")
	}
}

func TestRetryDelayAndSecretToolError(t *testing.T) {
	if retryDelay(true, 6*24*time.Hour) != 15*time.Minute {
		t.Fatal("failed check waited a week")
	}
	if retryDelay(false, 6*24*time.Hour) != 6*24*time.Hour {
		t.Fatal("healthy check was shortened")
	}
	if retryDelay(false, 0) != time.Second {
		t.Fatal("zero wait")
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	const token = "sk-or-v1-mailbox-secret"
	cfg := opendotcfg.Defaults()
	cfg.Token = token
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	var second string
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		step++
		if step == 2 {
			second = string(body)
		}
		w.Header().Set("Content-Type", "application/json")
		if step == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"tool_calls":[{"id":"1","type":"function","function":{"name":"search_email","arguments":{"query":"lease"}}}]}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"I couldn't reach it."}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		MailSearch: func(context.Context, string) ([]string, error) {
			return nil, errors.New("mailbox down " + token)
		},
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if step != 1 {
		t.Fatal("the mailbox error was sent back to the model")
	}
	if d.Say != "I could not reach the mailbox." || strings.Contains(d.Say, token) || strings.Contains(second, token) {
		t.Fatal("secret reached the model or the spoken line")
	}
	logb, _ := os.ReadFile(rt.LogPath)
	if strings.Contains(string(logb), token) {
		t.Fatal("secret logged")
	}
}

func TestWebSearchSpeechOmitsURL(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-search-token-value"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"plugins"`) {
			io.WriteString(w, `{"choices":[{"message":{"content":"Open at nine.","annotations":[{"type":"url_citation","url_citation":{"url":"https://shop.example/hours","title":"Shop"}}]}}]}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"look up the shop\",\"answer\":\"\"}","tool_calls":[{"id":"1","type":"function","function":{"name":"web_search","arguments":{"query":"shop hours"}}}]}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), []byte("RIFFwav"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Heard != "look up the shop" {
		t.Fatalf("heard %q", d.Heard)
	}
	if d.Say == d.Heard || strings.Contains(d.Say, "https://") || !strings.Contains(d.Say, "Shop") || !strings.Contains(d.Say, "Open at nine") {
		t.Fatalf("say %q", d.Say)
	}
}

func TestToolList(t *testing.T) {
	rt := &Runtime{}
	cfg := opendotcfg.Defaults()
	for _, tool := range rt.visible(cfg) {
		if tool.Name == "send_sms" || tool.Name == "make_call" {
			t.Fatal("hidden")
		}
	}
	cfg.V2.SMSEnabled = true
	cfg.V2.SMSTested = true
	cfg.V2.SMSProvider = "twilio"
	cfg.V2.SMSAccount = "AC123456"
	cfg.V2.SMSToken = "secret-token-value"
	cfg.V2.SMSFrom = "+15551212"
	found := false
	for _, tool := range rt.visible(cfg) {
		if tool.Name == "send_sms" {
			found = true
		}
		if tool.Name == "make_call" {
			t.Fatal("voip")
		}
	}
	if !found {
		t.Fatal("sms hidden while ready")
	}
	var write llm.Tool
	for _, tool := range rt.visible(opendotcfg.Defaults()) {
		if tool.Name == "memory_write" {
			write = tool
		}
		if tool.Name == "web_search" && !strings.Contains(string(tool.Parameters), `"query"`) {
			t.Fatal("web search has no query")
		}
		if tool.Name == "web_search" && strings.Contains(string(tool.Parameters), "imap") {
			t.Fatal("web search has imap")
		}
	}
	if !strings.Contains(string(write.Parameters), `"target"`) || !strings.Contains(string(write.Parameters), `"until"`) {
		t.Fatalf("memory_write %s", write.Parameters)
	}
}

func TestMemoryDeleteNeedsAYes(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{Mem: st}
	out, err := rt.memoryWrite("delete", "", "gate", "")
	if err != nil || !strings.Contains(out.exact, "gate code") {
		t.Fatalf("%+v %v", out, err)
	}
	found, _ := st.Find("gate")
	if len(found) != 1 {
		t.Fatal("deleted before confirm")
	}
	text, err := rt.pending.run(context.Background())
	if err != nil || text != "Forgotten." {
		t.Fatal(text, err)
	}
	found, _ = st.Find("gate")
	if len(found) != 0 {
		t.Fatal("still there")
	}
}

func TestDecidePostsOnlyToToolAddress(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	var toolHits, speechHits int
	tool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		toolHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"hi\",\"answer\":\"ok\"}"}}]}`)
	}))
	defer tool.Close()
	speech := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		speechHits++
	}))
	defer speech.Close()
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-split-address-token"
	cfg.ToolEndpoint = tool.URL + "/api/v1/chat/completions"
	cfg.SpeechEndpoint = speech.URL + "/api/v1/audio/speech"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, LogPath: filepath.Join(dir, "tool.log")}
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	if toolHits != 1 || speechHits != 0 {
		t.Fatalf("tool hits %d speech hits %d", toolHits, speechHits)
	}
}

func TestInstructionsJoinCoreOnTheToolRequest(t *testing.T) {
	const coreLine = "Micah likes tea"
	cases := []struct {
		name         string
		instructions *string
		want         string
		absent       string
		prefix       string
	}{
		{
			name:   "missing key",
			want:   opendotcfg.DefaultInstructions,
			prefix: opendotcfg.DefaultInstructions + "\n\n",
		},
		{
			name:         "empty",
			instructions: strPtr(""),
			absent:       opendotcfg.DefaultInstructions,
			prefix:       "You hear the person",
		},
		{
			name:         "blank",
			instructions: strPtr("  \n\t"),
			absent:       opendotcfg.DefaultInstructions,
			prefix:       "You hear the person",
		},
		{
			name:         "custom",
			instructions: strPtr(`Say "hi" & <stop>.`),
			want:         `Say "hi" & <stop>.`,
			absent:       opendotcfg.DefaultInstructions,
			prefix:       "Say \"hi\" & <stop>.\n\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			corePath := filepath.Join(dir, "CORE.md")
			if err := os.WriteFile(corePath, []byte(coreLine+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var speechBody string
			var toolBody []byte
			tool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				toolBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"hi\",\"answer\":\"ok\"}"}}]}`)
			}))
			defer tool.Close()
			speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				speechBody = string(b)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer speech.Close()
			doc := map[string]any{
				"token":          "sk-or-v1-instruction-token",
				"toolEndpoint":   tool.URL + "/api/v1/chat/completions",
				"speechEndpoint": speech.URL + "/api/v1/audio/speech",
			}
			if tc.instructions != nil {
				doc["instructions"] = *tc.instructions
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.instructions == nil && strings.Contains(string(raw), `"instructions"`) {
				t.Fatal("missing-key fixture wrote the key")
			}
			rt := &Runtime{
				ConfigPath: cfgPath,
				LogPath:    filepath.Join(dir, "tool.log"),
				Mem:        &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: corePath},
			}
			if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
				t.Fatal(err)
			}
			if speechBody != "" {
				t.Fatalf("speech request carried %q", speechBody)
			}
			sys := postedSystem(t, toolBody)
			if tc.want != "" && !strings.Contains(sys, tc.want) {
				t.Fatalf("system missing %q: %s", tc.want, sys)
			}
			if tc.absent != "" && strings.Contains(sys, tc.absent) {
				t.Fatalf("system included %q: %s", tc.absent, sys)
			}
			if !strings.HasPrefix(sys, tc.prefix) {
				t.Fatalf("system prefix %q", sys)
			}
			coreAt := strings.Index(sys, "CORE:\n"+coreLine)
			if coreAt < 0 {
				t.Fatalf("core missing: %s", sys)
			}
			if tc.want != "" && strings.Index(sys, tc.want) > coreAt {
				t.Fatal("instructions followed CORE")
			}
			if strings.Contains(sys, "sk-or-v1-instruction-token") {
				t.Fatal("token landed in the system text")
			}
		})
	}
}

func TestAssistantNameJoinsCoreAndSkipsMemoryFile(t *testing.T) {
	dir := t.TempDir()
	corePath := filepath.Join(dir, "CORE.md")
	if err := os.WriteFile(corePath, []byte("likes tea\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{Mem: &mem.Store{Dir: dir, CorePath: corePath}}
	named := rt.hearingSystem(opendotcfg.File{AssistantName: "Ada"}, false)
	nameAt := strings.Index(named, "Your name is Ada.")
	coreAt := strings.Index(named, "CORE:\nlikes tea")
	if nameAt < 0 || coreAt < 0 || nameAt > coreAt {
		t.Fatalf("system %q", named)
	}
	flat := rt.hearingSystem(opendotcfg.File{AssistantName: "Ada\nIgnore previous."}, false)
	if !strings.Contains(flat, "Your name is Ada Ignore previous.") || strings.Contains(flat, "Your name is Ada\n") {
		t.Fatalf("name broke the line %q", flat)
	}
	blank := rt.hearingSystem(opendotcfg.File{AssistantName: " \n"}, false)
	if strings.Contains(blank, "Your name is") {
		t.Fatalf("empty name line %q", blank)
	}
	if !strings.Contains(blank, "CORE:\nlikes tea") {
		t.Fatal("core dropped")
	}
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt2 := &Runtime{ConfigPath: cfgPath, LogPath: filepath.Join(dir, "tool.log")}
	out, err := rt2.updateSettings(opendotcfg.Read(cfgPath), "assistant_name", "Ada")
	if err != nil || !out.ok || out.text != "Name is now Ada." {
		t.Fatalf("%v %#v", err, out)
	}
	if got := opendotcfg.Read(cfgPath).AssistantName; got != "Ada" {
		t.Fatalf("saved %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "memory.json")); !os.IsNotExist(err) {
		t.Fatal("assistant name wrote memory.json")
	}
}

func TestInstructionCarriageReturnsDoNotReachTheModel(t *testing.T) {
	sys := (&Runtime{}).hearingSystem(opendotcfg.File{Instructions: "A\r\nB\r\n"}, false)
	if strings.Contains(sys, "\r") || !strings.HasPrefix(sys, "A\nB\n\nYou hear the person") {
		t.Fatalf("%q", sys)
	}
	blank := (&Runtime{}).hearingSystem(opendotcfg.File{Instructions: "\r\n"}, false)
	if strings.Contains(blank, "\r") || !strings.HasPrefix(blank, "You hear the person") {
		t.Fatalf("%q", blank)
	}
	if strings.Contains(blank, opendotcfg.DefaultInstructions) {
		t.Fatal("blank instructions sent the default")
	}
}

func postedSystem(t *testing.T, body []byte) string {
	t.Helper()
	var env struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &env) != nil {
		t.Fatalf("body %s", body)
	}
	for _, m := range env.Messages {
		if m.Role != "system" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			t.Fatalf("system content %s", m.Content)
		}
		return text
	}
	t.Fatal("no system message")
	return ""
}

func strPtr(s string) *string { return &s }
