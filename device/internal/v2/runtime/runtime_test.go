package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/turn"
	"github.com/wilbowes/EchoMuse/internal/v2/dav"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/mail"
	"github.com/wilbowes/EchoMuse/internal/v2/mem"
	"github.com/wilbowes/EchoMuse/internal/v2/remind"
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
	if err != nil || !strings.Contains(out.text, "30") {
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
	// Single hit: text and exact are the same deterministic labeled
	// line, so speakCalls speaks it verbatim instead of letting the
	// model paraphrase (which dropped the email).
	for _, tc := range []struct {
		person dav.Person
		want   string
	}{
		{dav.Person{Name: "Pat Example", Email: "pat@ex.com", Phone: "9490001111"},
			"Pat Example, email pat@ex.com, phone 9490001111"},
		{dav.Person{Name: "Pat Example", Email: "pat@ex.com"},
			"Pat Example, email pat@ex.com"},
		{dav.Person{Name: "Pat Example", Phone: "9490001111"},
			"Pat Example, phone 9490001111"},
		{dav.Person{Name: "Pat Example"}, "Pat Example"},
		// No name: no leading comma before the labeled parts.
		{dav.Person{Email: "pat@ex.com"}, "email pat@ex.com"},
		// No name, email, or phone: empty line pins the documented
		// speak-nothing outcome in searchContacts.
		{dav.Person{}, ""},
	} {
		person := tc.person
		rt.Contacts = func(context.Context, string) ([]dav.Person, error) {
			return []dav.Person{person}, nil
		}
		one, err := rt.searchContacts(context.Background(), "Pat")
		if err != nil || one.exact != tc.want || one.text != tc.want {
			t.Fatalf("single hit %+v %v, want %q", one, err, tc.want)
		}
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
	// CONTRACT REVERSED (brief web speech): the citation title and URL
	// are NOT spoken anymore — only the cleaned answer text is. The old
	// contract asserted "Shop" (the citation title) WAS in Say.
	if d.Say == d.Heard || !strings.Contains(d.Say, "Open at nine") ||
		strings.Contains(d.Say, "Shop") || strings.Contains(d.Say, "Source:") || strings.Contains(d.Say, "https") {
		t.Fatalf("say %q", d.Say)
	}
}

// spokenWebText: Markdown links/bold and bare URLs stripped, whitespace
// collapsed, first two sentences and 40 words kept.
func TestSpokenWebText(t *testing.T) {
	// Pinned fixture: bold name, nested-link phone in parens. The
	// phone sentence is first, a legitimate second sentence follows,
	// and the source-ish extra is THIRD — the 2-sentence cap drops it.
	// (As sentence 2 it was correctly retained; placement was the bug.)
	md := "**Snowy Mountain Tattoo** — phone [[x](https://x.co)](https://x.co) **(530) 587-6453**. Walk-ins welcome.\nSource-ish extra sentence three four."
	got := spokenWebText(md)
	if !strings.HasPrefix(got, "Snowy Mountain Tattoo") {
		t.Fatalf("starts %q", got)
	}
	if !strings.Contains(got, "(530) 587-6453") {
		t.Fatalf("phone lost: %q", got)
	}
	if strings.Contains(got, "**") || strings.Contains(got, "http") || strings.Contains(got, "Source-ish") {
		t.Fatalf("markdown/url/source survived: %q", got)
	}
	if n := len(strings.Fields(got)); n > 40 {
		t.Fatalf("%d words, want <=40: %q", n, got)
	}
	// Two sentences retained => exactly one internal ". " boundary.
	if n := strings.Count(got, ". "); n != 1 {
		t.Fatalf("%d internal sentence boundaries, want exactly 1 (2 sentences): %q", n, got)
	}
	// Sentence truncation: 4 sentences -> first 2 only.
	sent := spokenWebText("One here. Two here. Three here. Four here.")
	if sent != "One here. Two here." {
		t.Fatalf("sentences %q, want first two", sent)
	}
	// Exactly two terminated sentences pass through unchanged.
	two := spokenWebText("One here. Two here.")
	if two != "One here. Two here." {
		t.Fatalf("two sentences %q, want unchanged", two)
	}
	// Unterminated second sentence: kept whole, final '.' appended.
	unterminated := spokenWebText("One here. Two here")
	if unterminated != "One here. Two here." {
		t.Fatalf("unterminated %q, want %q", unterminated, "One here. Two here.")
	}
	// Single unterminated sentence: kept whole, final '.' appended.
	single := spokenWebText("One here")
	if single != "One here." {
		t.Fatalf("single unterminated %q, want %q", single, "One here.")
	}
	// Mixed terminators count the same way: '!' then '?' are the two
	// retained sentences, the '.' third is cut.
	mixed := spokenWebText("Open nine to five! Closed Sundays? Extra detail here.")
	if mixed != "Open nine to five! Closed Sundays?" {
		t.Fatalf("mixed terminators %q", mixed)
	}
	// Exactly two !/?-terminated sentences pass through unchanged.
	bang := spokenWebText("Open nine to five! Closed Sundays?")
	if bang != "Open nine to five! Closed Sundays?" {
		t.Fatalf("bang two %q, want unchanged", bang)
	}
	// First sentence '!', unterminated second: kept whole, '.' appended.
	bangUnterm := spokenWebText("Open nine to five! Closed Sundays")
	if bangUnterm != "Open nine to five! Closed Sundays." {
		t.Fatalf("bang unterminated %q", bangUnterm)
	}
	// Word cap: 60 words, one sentence -> <=40 words, ends with '.'.
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString("word ")
	}
	long := spokenWebText(strings.TrimSpace(b.String()) + ".")
	words := strings.Fields(long)
	if len(words) != 40 || !strings.HasSuffix(long, ".") {
		t.Fatalf("word cap: %d words %q", len(words), long)
	}
	// Triple-nested link needs three passes; the capped rescan loop
	// must fully unwrap it.
	triple := spokenWebText("call [[[x](https://x.co)](https://x.co)](https://x.co) now")
	if triple != "call x now." {
		t.Fatalf("triple nested: %q", triple)
	}
	// Depth-5 nested link unwraps fully within the 8-pass cap. Built
	// programmatically: '['*5 + label + ']('+url+')' repeated outward.
	nest := func(depth int) string {
		s := "x"
		for i := 0; i < depth; i++ {
			s = "[" + s + "](https://x.co)"
		}
		return "call " + s + " now"
	}
	if d5 := spokenWebText(nest(5)); d5 != "call x now." {
		t.Fatalf("depth-5: %q", d5)
	}
	// Depth-9 exceeds the cap: residue must not leak '[' / '](' / http
	// into speech (the ']('-containing field is dropped whole).
	d9 := spokenWebText(nest(9))
	if strings.Contains(d9, "[") || strings.Contains(d9, "](") || strings.Contains(d9, "http") {
		t.Fatalf("depth-9 residue survived: %q", d9)
	}
	// Bare URL dropped, heading marker removed, empty stays empty.
	if bare := spokenWebText("# Hours\nsee https://ex.com/hours now"); bare != "Hours see now." {
		t.Fatalf("bare url/heading: %q", bare)
	}
	if e := spokenWebText("  \n "); e != "" {
		t.Fatalf("empty: %q", e)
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
	if !strings.Contains(string(write.Parameters), `"target"`) || !strings.Contains(string(write.Parameters), `"until"`) || !strings.Contains(string(write.Parameters), `"ordinal"`) {
		t.Fatalf("memory_write %s", write.Parameters)
	}
}

func TestMemoryOffIsAKillSwitch(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-killswitch-token"
	cfg.MemoryOn = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := os.WriteFile(st.CorePath, []byte("# Core\n2026-12-10 | the gate code is 1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("the vet is closed on Monday", time.Time{}); err != nil {
		t.Fatal(err)
	}
	historyCalled := false
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"hi\",\"answer\":\"ok\"}"}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		Mem:        st,
		LogPath:    filepath.Join(dir, "tool.log"),
		History: func() []turn.Turn {
			historyCalled = true
			return []turn.Turn{{Role: "user", Text: "SECRET HISTORY LINE"}}
		},
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	if historyCalled {
		t.Fatal("History called while memory off")
	}
	s := string(body)
	if strings.Contains(s, "the gate code is 1234") {
		t.Fatal("CORE reached the model while memory off")
	}
	if strings.Contains(s, "SECRET HISTORY LINE") {
		t.Fatal("history reached the model while memory off")
	}
	if strings.Contains(s, `"memory_search"`) || strings.Contains(s, `"memory_write"`) {
		t.Fatal("memory tool advertised while memory off")
	}
	// Stale tool calls are refused as outcomes, and write nothing.
	for _, call := range []llm.Call{
		{Name: "memory_write", Args: `{"op":"append","text":"new secret note"}`},
		{Name: "memory_search", Args: `{"query":"gate"}`},
	} {
		out, err := rt.exec(context.Background(), rt.cfg(), call)
		if err != nil || out.ok || out.text != "Memory is off." {
			t.Fatalf("%s: %+v %v", call.Name, out, err)
		}
	}
	if found, _ := st.Find("new secret note"); len(found) != 0 {
		t.Fatal("store write while memory off")
	}
	if found, _ := st.Find("gate"); len(found) != 1 {
		t.Fatal("CORE lost while memory off")
	}
}

func TestMemoryOffPreservesFiles(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-preserve-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	memDir := filepath.Join(dir, "memory")
	st := &mem.Store{Dir: memDir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := os.WriteFile(st.CorePath, []byte("# Core\n2026-12-10 | the gate code is 1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("the vet is closed on Monday", time.Time{}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "tool.log")
	snapshot := func() map[string]string {
		out := map[string]string{}
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || p == cfgPath || p == logPath {
				return nil
			}
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			out[p] = string(b)
			return nil
		})
		return out
	}
	before := snapshot()
	// Memory off: a full Decide plus direct write/search calls.
	cfg.MemoryOn = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"remember the shed key\",\"answer\":\"\"}","tool_calls":[{"id":"1","type":"function","function":{"name":"memory_write","arguments":{"op":"append","text":"the shed key is under the mat"}}}]}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		Mem:        st,
		LogPath:    logPath,
		History:    func() []turn.Turn { return []turn.Turn{{Role: "user", Text: "earlier exchange"}} },
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	for _, call := range []llm.Call{
		{Name: "memory_write", Args: `{"op":"append","text":"another secret"}`},
		{Name: "memory_search", Args: `{"query":"gate"}`},
	} {
		out, err := rt.exec(context.Background(), rt.cfg(), call)
		if err != nil || out.ok || out.text != "Memory is off." {
			t.Fatalf("%s: %+v %v", call.Name, out, err)
		}
	}
	if after := snapshot(); len(after) != len(before) {
		t.Fatalf("files changed while off: before %v after %v", keys(before), keys(after))
	} else {
		for p, want := range before {
			if after[p] != want {
				t.Fatalf("file %s changed while memory off", p)
			}
		}
	}
	// Re-enable: CORE and history are read back exactly.
	cfg.MemoryOn = true
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if got := st.CoreText(); got != before[st.CorePath] {
		t.Fatalf("CORE not restored exactly: %q", got)
	}
	if sys := rt.hearingSystem(rt.cfg(), false); !strings.Contains(sys, "the gate code is 1234") {
		t.Fatal("CORE not injected after re-enable")
	}
	if found, _ := st.Find("vet"); len(found) != 1 {
		t.Fatal("week line lost while memory off")
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestMemorySearchOffHidesTool(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-searchoff-token"
	cfg.V2.MemorySearch = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: &mem.Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md")}}
	names := map[string]bool{}
	for _, tool := range rt.visible(rt.cfg()) {
		names[tool.Name] = true
	}
	if names["memory_search"] {
		t.Fatal("memory_search advertised while search off")
	}
	if !names["memory_write"] {
		t.Fatal("memory_write hidden while only search off")
	}
	out, err := rt.memorySearch(context.Background(), "gate")
	if err != nil || out.ok || out.text != "Memory is off." {
		t.Fatalf("search refusal: %+v %v", out, err)
	}
	// The write tool still works.
	wout, err := rt.memoryWrite("append", "written while search off", "", "", 0, false, false)
	if err != nil || !wout.ok {
		t.Fatalf("write while search off: %+v %v", wout, err)
	}
	if found, _ := rt.Mem.Find("search off"); len(found) != 1 {
		t.Fatal("memory_write refused while only search off")
	}
}

// memorySearch speech is the single top hit, verbatim (text == exact):
// one line, with no date and no file path. Regression test for the old
// "%s (%s): %s" format, which spoke the date and file name aloud, and for
// the multi-hit paraphrase path, which spoke raw memory text.
func TestMemorySearchOutputIsTextOnly(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-searchtext-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := os.WriteFile(st.CorePath, []byte("# Core\n2026-12-10 | the gate code is 1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("the back gate sticks in winter", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits, err := st.Search(context.Background(), "gate", 5)
	if err != nil || len(hits) != 2 {
		t.Fatalf("fixture search: %v hits, %v", len(hits), err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	out, err := rt.memorySearch(context.Background(), "gate")
	if err != nil || !out.ok {
		t.Fatalf("memorySearch: %+v %v", out, err)
	}
	for _, h := range hits {
		if d := h.Date.Format("2006-01-02"); strings.Contains(out.text, d) {
			t.Fatalf("search output contains date %s: %q", d, out.text)
		}
		if strings.Contains(out.text, h.File) || strings.Contains(out.text, filepath.Base(h.File)) {
			t.Fatalf("search output contains file %q: %q", h.File, out.text)
		}
	}
	// Single top-ranked hit, spoken verbatim: text == exact, exactly the
	// first hit's text, one line.
	if out.exact != out.text {
		t.Fatalf("search output must be exact: text %q exact %q", out.text, out.exact)
	}
	if out.text != hits[0].Text {
		t.Fatalf("search output %q, want top hit %q only", out.text, hits[0].Text)
	}
	if strings.Contains(out.text, "\n") {
		t.Fatalf("search output is not one line: %q", out.text)
	}
}

// A week-note hit speaks its answer part only (no Heard:/Answer:
// scaffold), verbatim, and only the top hit. An entry whose cleaned text
// is empty (a bare label) speaks the nothing-remembered line.
func TestMemorySearchSpeaksAnswerOnly(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-searchanswer-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	note := mem.TurnNote("what is my name", "Your name is Jason.")
	if _, err := st.Append(note, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("the name tag says Micah", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	out, err := rt.memorySearch(context.Background(), "name")
	if err != nil || !out.ok {
		t.Fatalf("memorySearch: %+v %v", out, err)
	}
	if out.text != "Your name is Jason." || out.exact != out.text {
		t.Fatalf("week-note hit: text %q exact %q, want the answer part only", out.text, out.exact)
	}
	if strings.Contains(out.text, "Heard:") || strings.Contains(out.text, "Answer:") || strings.Contains(out.text, "\n") {
		t.Fatalf("week-note hit speaks scaffold or multiple lines: %q", out.text)
	}
	// Empty cleaned text: a bare-label entry speaks nothing remembered.
	dir2 := t.TempDir()
	cfgPath2 := filepath.Join(dir2, "config.json")
	if err := opendotcfg.Save(cfgPath2, cfg); err != nil {
		t.Fatal(err)
	}
	st2 := &mem.Store{Dir: filepath.Join(dir2, "memory"), CorePath: filepath.Join(dir2, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st2.Append("Answer:", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st2.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt2 := &Runtime{ConfigPath: cfgPath2, Mem: st2}
	out2, err := rt2.memorySearch(context.Background(), "Answer")
	if err != nil || !out2.ok || out2.log != "none" {
		t.Fatalf("empty cleaned: %+v %v", out2, err)
	}
	wantNone := "I don't have anything remembered about that."
	if out2.text != wantNone || out2.exact != wantNone {
		t.Fatalf("empty cleaned: text %q exact %q, want the nothing-remembered line", out2.text, out2.exact)
	}
}

// A hit longer than 240 runes is cut at a word boundary: no partial word,
// no ellipsis, at most 240 runes.
func TestMemorySearchTruncates(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-searchtruncate-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	// "zebra" repeated: 50 words of 5 runes + spaces = 299 runes. The cut
	// at rune 240 lands inside a word; the boundary cut keeps whole words.
	long := strings.TrimSpace(strings.Repeat("zebra ", 50))
	if _, err := st.Append(long, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	out, err := rt.memorySearch(context.Background(), "zebra")
	if err != nil || !out.ok {
		t.Fatalf("memorySearch: %+v %v", out, err)
	}
	// Independent asserts (no reimplementation of truncate240): the cap
	// holds, the cut lands on a whole word, and text == exact.
	if out.exact != out.text {
		t.Fatalf("truncated: text %q exact %q must match", out.text, out.exact)
	}
	if n := len([]rune(out.text)); n > 240 {
		t.Fatalf("truncated length %d runes > 240", n)
	}
	if !strings.HasSuffix(out.text, "zebra") {
		t.Fatalf("truncated output does not end on a whole word: %q", out.text)
	}
	if strings.HasSuffix(out.text, "…") || strings.HasSuffix(out.text, "...") {
		t.Fatalf("truncated text carries an ellipsis: %q", out.text)
	}
	// No partial word: every word in the output is a whole "zebra".
	for _, w := range strings.Fields(out.text) {
		if w != "zebra" {
			t.Fatalf("partial word in truncated output: %q in %q", w, out.text)
		}
	}
	// Multibyte fixture: 300 runes of é (600 bytes) hard-cut at 240 runes —
	// a byte-counting mutant returns 120 runes (240 bytes) and fails here.
	dir3 := t.TempDir()
	cfgPath3 := filepath.Join(dir3, "config.json")
	if err := opendotcfg.Save(cfgPath3, cfg); err != nil {
		t.Fatal(err)
	}
	st3 := &mem.Store{Dir: filepath.Join(dir3, "memory"), CorePath: filepath.Join(dir3, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	// Spaced multibyte tokens are required: BM25 matches whole tokens and
	// tokens() drops 1-rune tokens, so a single 300-rune "é" run is not a
	// hit. "café " x100 = 499 runes / 599 bytes; the cut at rune 240 lands
	// mid-word and keeps whole words. A byte-counting mutant cuts at 240
	// bytes (~200 runes) and fails the rune asserts below.
	if _, err := st3.Append(strings.TrimSpace(strings.Repeat("café ", 100)), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st3.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt3 := &Runtime{ConfigPath: cfgPath3, Mem: st3}
	out3, err := rt3.memorySearch(context.Background(), "café")
	if err != nil || !out3.ok {
		t.Fatalf("multibyte truncation: %+v %v", out3, err)
	}
	if n := len([]rune(out3.text)); n > 240 {
		t.Fatalf("multibyte truncated length %d runes > 240", n)
	}
	if !utf8.ValidString(out3.text) {
		t.Fatalf("multibyte truncation split a rune: %q", out3.text)
	}
	for _, w := range strings.Fields(out3.text) {
		if w != "café" {
			t.Fatalf("partial word in multibyte output: %q", w)
		}
	}
	// Rune-vs-byte discriminator: 239-ish runes is > 240 bytes only when
	// runes are counted; a byte cap would leave ~200 runes.
	if n := len([]rune(out3.text)); n < 230 {
		t.Fatalf("multibyte truncated to %d runes — byte-count cut? want ~239", n)
	}
	// Boundary fixture: a space at rune index 240 (the 241st rune), so an
	// r[:241] mutant keeps the word before it (239 runes ending "xyz")
	// where the correct 240-rune cut stops at the previous space (236
	// runes ending "ab").
	dir4 := t.TempDir()
	cfgPath4 := filepath.Join(dir4, "config.json")
	if err := opendotcfg.Save(cfgPath4, cfg); err != nil {
		t.Fatal(err)
	}
	st4 := &mem.Store{Dir: filepath.Join(dir4, "memory"), CorePath: filepath.Join(dir4, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	boundary := strings.Repeat("ab ", 79) + "xyz " + strings.Repeat("tail ", 10)
	if _, err := st4.Append(boundary, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st4.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt4 := &Runtime{ConfigPath: cfgPath4, Mem: st4}
	out4, err := rt4.memorySearch(context.Background(), "xyz")
	if err != nil || !out4.ok {
		t.Fatalf("boundary truncation: %+v %v", out4, err)
	}
	if n := len([]rune(out4.text)); n > 240 {
		t.Fatalf("boundary truncated length %d runes > 240", n)
	}
	if n := len([]rune(out4.text)); n != 236 {
		t.Fatalf("boundary truncated length %d runes, want 236 (r[:241] mutant gives 239)", n)
	}
	if !strings.HasSuffix(out4.text, "ab") {
		t.Fatalf("boundary truncated output ends %q, want whole word \"ab\"", out4.text)
	}
}

// Every call executes: memory_search (exact) followed by memory_write
// still writes, and the last exact is spoken. Reverse order: the write's
// readback is the last exact and is spoken, and the search still ran.
func TestSpeakCallsExecutesEveryCall(t *testing.T) {
	setup := func(t *testing.T) (*Runtime, *mem.Store) {
		t.Helper()
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		cfg := opendotcfg.Defaults()
		cfg.Token = "sk-or-v1-speakcalls-token"
		if err := opendotcfg.Save(cfgPath, cfg); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
		if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := st.Rebuild(context.Background()); err != nil {
			t.Fatal(err)
		}
		return &Runtime{ConfigPath: cfgPath, Mem: st}, st
	}
	search := llm.Call{Name: "memory_search", Args: `{"query":"gate"}`}
	write := llm.Call{Name: "memory_write", Args: `{"op":"append","text":"the porch light is green"}`}

	// Search then write: the write must land (the HIGH regression), and
	// the write's exact readback is the last exact spoken.
	rt, st := setup(t)
	say, end := rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{search, write}, nil)
	if end {
		t.Fatal("end set unexpectedly")
	}
	if found, _ := st.Find("porch light"); len(found) != 1 {
		t.Fatalf("search+write: write dropped, found %d porch entries", len(found))
	}
	if say != "Got it. I'll remember the porch light is green." {
		t.Fatalf("search+write: spoke %q, want the write readback", say)
	}

	// Write then search: the write lands, the search answer (last exact)
	// is spoken.
	rt, st = setup(t)
	say, end = rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{write, search}, nil)
	if end {
		t.Fatal("end set unexpectedly")
	}
	if found, _ := st.Find("porch light"); len(found) != 1 {
		t.Fatalf("write+search: write dropped, found %d porch entries", len(found))
	}
	if say != "the gate code is 1234" {
		t.Fatalf("write+search: spoke %q, want the search answer", say)
	}
}

// Two calls both with exact: the LAST exact wins the spoken text.
func TestSpeakCallsLastExactWins(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-speakexact-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("first exact entry", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("second exact entry", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	say, end := rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{
		{Name: "memory_search", Args: `{"query":"first"}`},
		{Name: "memory_search", Args: `{"query":"second"}`},
	}, nil)
	if end {
		t.Fatal("end set unexpectedly")
	}
	if say != "second exact entry" {
		t.Fatalf("last exact: spoke %q, want %q", say, "second exact entry")
	}
}

// A call with end ends the session (end true on return), and calls after
// it still execute.
func TestSpeakCallsEndFlag(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-speakend-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	say, end := rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{
		{Name: "end_session", Args: `{"line":"Goodbye."}`},
		{Name: "memory_write", Args: `{"op":"append","text":"after goodbye note"}`},
	}, nil)
	if !end {
		t.Fatal("end_session did not set end")
	}
	if found, _ := st.Find("after goodbye"); len(found) != 1 {
		t.Fatalf("call after end_session did not execute, found %d", len(found))
	}
	if say != "Goodbye." {
		t.Fatalf("end flag: spoke %q, want the terminal goodbye", say)
	}
}

// A terminal utterance is terminal: [end_session, memory_search] speaks
// the goodbye, not the later memory answer.
func TestSpeakCallsEndSessionGoodbyeWins(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-speakgoodbye-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	say, end := rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{
		{Name: "end_session", Args: `{"line":"Goodbye."}`},
		{Name: "memory_search", Args: `{"query":"gate"}`},
	}, nil)
	if !end {
		t.Fatal("end_session did not set end")
	}
	if say != "Goodbye." {
		t.Fatalf("goodbye wins: spoke %q, want %q", say, "Goodbye.")
	}
}

// An exec error after end_session still ends the session: the error text
// is spoken, the list stops, and end is preserved.
func TestSpeakCallsExecErrorPreservesEnd(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-speakenderror-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	say, end := rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{
		{Name: "end_session", Args: `{"line":"Goodbye."}`},
		{Name: "memory_write", Args: `{"op":"append","text":""}`},
	}, nil)
	if !end {
		t.Fatal("exec error discarded the collected end flag")
	}
	if say == "" || say == "Goodbye." {
		t.Fatalf("exec error: spoke %q, want the redacted error text", say)
	}
}

func TestSalvageAnswer(t *testing.T) {
	// Broken JSON (trailing comma) still yields its answer via regex
	// extraction + JSON decode.
	if got := salvageAnswer(`{"heard":"what is my name?","answer":"Your name is Jason.",}`); got != "Your name is Jason." {
		t.Fatalf("broken JSON: %q", got)
	}
	// Truncated JSON with no answer yields nothing (never prose).
	if got := salvageAnswer(`{"heard":"what is my name?","ans`); got != "" {
		t.Fatalf("truncated JSON: %q, want empty", got)
	}
	// JSON-escaped quotes and \n decode correctly.
	if got := salvageAnswer("{\"answer\":\"say \\\"hi\\\"\\nnow\"}"); got != `say "hi" now` {
		t.Fatalf("escaped JSON: %q", got)
	}
	// Code-fenced broken JSON still salvages.
	if got := salvageAnswer("```json\n{\"answer\":\"fenced answer\",}\n```"); got != "fenced answer" {
		t.Fatalf("fenced JSON: %q", got)
	}
	// Garbled transcript: labels stripped, content kept, capped.
	garbled := salvageAnswer("Answer, answer. Got it. Heard, what is my name? Answer, your name is Jason. Heard: what is my name?")
	if garbled == "" {
		t.Fatal("garbled transcript salvaged empty")
	}
	if strings.Contains(garbled, "Heard") || strings.Contains(garbled, "Answer:") {
		t.Fatalf("garbled transcript keeps a label: %q", garbled)
	}
	// The label followed by a full stop must be stripped too: the live
	// debris spoke "answer. Got it." and a [:,-]-only strip left the word
	// "answer." in the spoken text.
	if strings.Contains(strings.ToLower(garbled), "answer") || strings.Contains(strings.ToLower(garbled), "heard") {
		t.Fatalf("garbled transcript keeps a bare label word: %q", garbled)
	}
	if n := len(strings.Fields(garbled)); n > 40 {
		t.Fatalf("garbled transcript %d words > 40", n)
	}
	// Plain prose is kept as-is: no stripping, no extraction.
	prose := "The answer, according to the map, is nine."
	if got := salvageAnswer(prose); got != prose {
		t.Fatalf("plain prose changed: %q", got)
	}
	// Prose quoting the key is NOT extracted.
	quoted := `he said "answer": "yes"`
	if got := salvageAnswer(quoted); got != quoted {
		t.Fatalf("quoted-key prose extracted/changed: %q", got)
	}
	// 60 words cap at exactly 40.
	long := strings.TrimSpace(strings.Repeat("word ", 60))
	if got := salvageAnswer(long); len(strings.Fields(got)) != 40 {
		t.Fatalf("word cap: %d words, want 40", len(strings.Fields(got)))
	}
	// 41 words cap at exactly 40 (pins the > 40 threshold, not the slice).
	long41 := strings.TrimSpace(strings.Repeat("word ", 41))
	if got := salvageAnswer(long41); len(strings.Fields(got)) != 40 {
		t.Fatalf("41-word cap: %d words, want 40", len(strings.Fields(got)))
	}
	// Valid JSON takes the struct path.
	if got := salvageAnswer(`{"answer":"Your name is Jason."}`); got != "Your name is Jason." {
		t.Fatalf("valid JSON: %q", got)
	}
	// Valid JSON escapes decode via json.Unmarshal (not strconv.Unquote):
	// \u00e9 and \/ only decode under JSON rules.
	if got := salvageAnswer(`{"answer":"caf\u00e9 \/ ok"}`); got != "café / ok" {
		t.Fatalf("JSON escapes: %q", got)
	}
	// Anchored strip: mid-sentence words survive; "unanswer." keeps its
	// word boundary intact.
	if got := salvageAnswer("Answer: The answer. It is nine."); got != "The answer. It is nine." {
		t.Fatalf("anchored strip deleted a real word: %q", got)
	}
	if got := salvageAnswer("Answer: I heard. That was the door."); got != "I heard. That was the door." {
		t.Fatalf("anchored strip deleted a real word: %q", got)
	}
	if got := salvageAnswer("Answer: unanswer. The rest."); got != "unanswer. The rest." {
		t.Fatalf("word boundary broken: %q", got)
	}
	// Empty salvage at helper level (pins the sorry-line path upstream).
	if got := salvageAnswer("Answer:"); got != "" {
		t.Fatalf("bare label: %q, want empty", got)
	}
	// Gate/strip class parity: dot-form debris enters the branch and its
	// label is stripped (a [:,-] gate speaks it verbatim).
	if got := salvageAnswer("Answer. Got it."); got != "Got it." {
		t.Fatalf("dot-form answer debris: %q", got)
	}
	if got := salvageAnswer("Heard. Got it."); got != "Got it." {
		t.Fatalf("dot-form heard debris: %q", got)
	}
	// Widened anchor: labels after ';' and '-' are stripped, $1 kept.
	if got := salvageAnswer("Answer: yes; Answer: no"); got != "yes; no" {
		t.Fatalf("semicolon anchor: %q", got)
	}
	if got := salvageAnswer("Answer: one - answer: two"); got != "one - two" {
		t.Fatalf("dash anchor: %q", got)
	}
	// $1 retention: the captured prefix survives (a mutant replacing
	// with "" glues "Got it." onto the preceding debris).
	if got := salvageAnswer("Answer, answer. Got it."); got != "Got it." {
		t.Fatalf("$1 retention: %q", got)
	}
	// Depth beyond 2 passes (a fixed 8-pass budget leaves debris at
	// depth 9; the rune-count bound covers any depth).
	deep := strings.Repeat("Answer, ", 9) + "payload."
	if got := salvageAnswer(deep); got != "payload." {
		t.Fatalf("deep nesting: %q", got)
	}
	// Exactly 40 words stay 40 (pins the > 40 threshold from below).
	exact40 := strings.TrimSpace(strings.Repeat("word ", 40))
	if got := salvageAnswer(exact40); len(strings.Fields(got)) != 40 {
		t.Fatalf("40-word input: %d words, want 40", len(strings.Fields(got)))
	}
	// Broken JSON with an escape on the regex-decode path decodes via
	// json.Unmarshal (strconv.Unquote rejects \u escapes in this
	// position / mangles them).
	if got := salvageAnswer(`{"answer":"caf\u00e9",}`); got != "café" {
		t.Fatalf("broken JSON escape: %q", got)
	}
	// Prose keeps BOTH its code fences (fence strip is shape-detection
	// only). The count pins it: an unconditional TrimPrefix/TrimSuffix
	// removes the leading fence and leaves one, still "contains ```".
	fenced := "Use this:\n```\ngo test ./...\n```"
	if got := salvageAnswer(fenced); strings.Count(got, "```") != 2 {
		t.Fatalf("prose fences mangled (%d fences): %q", strings.Count(got, "```"), got)
	}
	// A paren is not an inner separator: a label-shaped word after '(' in
	// prose survives ("answer( y" would be deleted by a paren-widened class).
	if got := salvageAnswer("Answer: x. answer( y"); got != "x. answer( y" {
		t.Fatalf("paren separator widened: %q", got)
	}
	// Exactly 40 words stay 40 and the threshold is 40, not 39: a 40-word
	// input is not cut, and a 39-word cap would drop its last word.
	if got := salvageAnswer(strings.TrimSpace(strings.Repeat("word ", 40))); len(strings.Fields(got)) != 40 {
		t.Fatalf("40-word threshold: %d words, want 40", len(strings.Fields(got)))
	}
	// Indented later lines strip too: the strip's ^ branch tolerates the
	// same leading whitespace as the gate.
	if got := salvageAnswer("\tHeard: what is your name?\n\tAnswer: Your name is Jason."); got != "what is your name? Your name is Jason." {
		t.Fatalf("indented transcript: %q", got)
	}
	// The gate's own ^[ \t]* is load-bearing when a LATER line is indented:
	// TrimSpace de-indents only the first line, so without the gate's
	// tolerance the label would be spoken ("Sure.\n\tAnswer: Got it." is
	// admitted only by the gate's ^[ \t]*).
	if got := salvageAnswer("Sure.\n\tAnswer: Got it."); got != "Sure. Got it." {
		t.Fatalf("indented later line: %q", got)
	}
	// "Answer" with no punctuation is prose; "Answer:" IS a scaffold here
	// (the colon is a separator) and salvages to "" (sorry line).
	if got := salvageAnswer("Answer"); got != "Answer" {
		t.Fatalf("bare word prose: %q", got)
	}
	if got := salvageAnswer("Answer:"); got != "" {
		t.Fatalf("colon-only scaffold: %q", got)
	}
	// Separator class covers ';': labels followed by ';' complete and strip.
	if got := salvageAnswer("Answer; answer; Got it."); got != "Got it." {
		t.Fatalf("semicolon-form debris: %q", got)
	}
	// Parentheses are grouping in prose, not anchors/separators (round 4
	// narrow-down): a label-shaped word after '(' is a real word and the
	// gate never admits a paren separator.
	if got := salvageAnswer("Answer: I asked (heard: a car)"); got != "I asked (heard: a car)" {
		t.Fatalf("paren anchor deleted a real word: %q", got)
	}
	if got := salvageAnswer("Answer: see [heard: x]"); got != "see [heard: x]" {
		t.Fatalf("bracket anchor deleted a real word: %q", got)
	}
	if got := salvageAnswer("Answer: one (two) three"); got != "one (two) three" {
		t.Fatalf("paren grouping changed: %q", got)
	}
	if got := salvageAnswer("Answer) the door is open"); got != "Answer) the door is open" {
		t.Fatalf("close-paren gate admitted prose: %q", got)
	}
	if got := salvageAnswer("Answer (the door is open)"); got != "Answer (the door is open)" {
		t.Fatalf("paren gate admitted prose: %q", got)
	}
	// ';' IS an anchor (audit round 3): debris "Answer; answer; Got it."
	// must strip. The cost is that a label-shaped word after ';' in an
	// already-scaffold reply goes too.
	if got := salvageAnswer("Answer: yes; answer: no"); got != "yes; no" {
		t.Fatalf("semicolon anchor stripped prose: %q", got)
	}
	if got := salvageAnswer("Answer (the door) is open mics"); got != "Answer (the door) is open mics" {
		t.Fatalf("paren prose admitted/changed: %q", got)
	}
	if got := salvageAnswer("Answer: (the door) is open"); got != "(the door) is open" {
		t.Fatalf("paren grouping after strip changed: %q", got)
	}
	// Dash separator: the gate admits "Answer - …" and the strip removes
	// the label, keeping the content.
	if got := salvageAnswer("Answer - the garden gate"); got != "the garden gate" {
		t.Fatalf("dash-form debris: %q", got)
	}
	// Bang/question separators at a line start strip (round 6): the
	// separator class carries the anchor's '!'/'?'.
	if got := salvageAnswer("Answer! Got it."); got != "Got it." {
		t.Fatalf("bang-form debris: %q", got)
	}
	if got := salvageAnswer("Answer? Got it."); got != "Got it." {
		t.Fatalf("question-form debris: %q", got)
	}
	if got := salvageAnswer("Heard! Got it."); got != "Got it." {
		t.Fatalf("bang-form heard debris: %q", got)
	}
	// Round 7: the inner separator class is symmetric with the gate and
	// the line-start strip ([:.,;!?\-]), superseding round 6's
	// line-start-only '!'/'?' rule. A label-shaped word after ". " in an
	// already-scaffold reply goes too ("Answer? yes." -> "yes."), like
	// the ';' trade-off — accepted, because the gate already saw a
	// protocol label in that reply.
	if got := salvageAnswer("Answer: You asked. Answer? yes."); got != "You asked. yes." {
		t.Fatalf("internal question-form label kept: %q", got)
	}
	// Internal '?'-form labels must complete, not match the anchor class
	// and leave the label spoken: both Heard? and Answer? strip here.
	if got := salvageAnswer("Answer: q. Heard? what is my name? Answer? Your name is Jason."); got != "q. what is my name? Your name is Jason." {
		t.Fatalf("internal question-form debris spoken: %q", got)
	}
	// '!' is likewise a symmetric inner separator: "answer:" after "!"
	// goes (the mirror cost of the '?'-form fix), accepted like ';'.
	if got := salvageAnswer("Answer: Yes! answer: no"); got != "Yes! no" {
		t.Fatalf("bang-anchored inner label kept: %q", got)
	}
	if got := salvageAnswer("Answer: q. Heard! what is my name?"); got != "q. what is my name?" {
		t.Fatalf("internal bang-form label spoken: %q", got)
	}
	// Gate opens on the first label; the strip loop then removes the
	// second, and the line survives (not label-only after stripping).
	if got := salvageAnswer("heard: answer, the door is open"); got != "the door is open" {
		t.Fatalf("two-label line: %q", got)
	}
	// Gate-before-strip ordering: mid-sentence prose never enters the
	// branch even though ", answer:" matches the strip anchor.
	if got := salvageAnswer("He said, answer: nine."); got != "He said, answer: nine." {
		t.Fatalf("mid-sentence prose changed: %q", got)
	}
}

// A non-JSON model reply with zero tool calls never reaches the speaker
// raw: Say is the salvaged text (or the sorry line) and Heard is empty.
func TestDecideGarbledNoRawSpeech(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-garbled-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	raw := "Answer, answer. Got it. Heard, what is my name? Answer, your name is Jason. Heard: what is my name?"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"`+raw+`"}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Say == raw || strings.Contains(d.Say, "Heard") || strings.Contains(d.Say, "Answer:") {
		t.Fatalf("raw garbled content spoken: %q", d.Say)
	}
	if d.Say == "" {
		t.Fatal("garbled content salvaged empty; want salvaged text or the sorry line")
	}
	if d.Heard != "" {
		t.Fatalf("fallback Heard = %q, want empty", d.Heard)
	}
}

// A reply that salvages to empty ("Answer:" alone) speaks the sorry
// line, never the raw content, and Heard stays empty.
func TestDecideEmptySalvageSpeaksSorry(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-emptysalvage-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"Answer:"}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Say != "Sorry, I didn't get that." {
		t.Fatalf("empty salvage: Say = %q, want the sorry line", d.Say)
	}
	if d.Heard != "" {
		t.Fatalf("empty salvage: Heard = %q, want empty", d.Heard)
	}
}

// Valid JSON with a tool call takes the tool path (the salvage fallback
// is guarded by len(msg.Calls)==0), and Heard is set from the JSON —
// cleared only on the fallback path.
func TestDecideValidJSONToolCallAndHeard(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-validjson-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	content := `{"heard":"what is my name?","answer":"Your name is Jason."}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":`+strconv.Quote(content)+`,"tool_calls":[{"id":"c1","type":"function","function":{"name":"memory_search","arguments":{"query":"gate"}}}]}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		Mem:        st,
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	d, err := rt.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Tool path taken: the search answer is spoken, not the JSON answer.
	if d.Say != "the gate code is 1234" {
		t.Fatalf("valid JSON + tool call: Say = %q, want the tool result", d.Say)
	}
	// Heard survives on the valid-JSON path (cleared only on fallback).
	if d.Heard != "what is my name?" {
		t.Fatalf("valid JSON: Heard = %q, want %q", d.Heard, "what is my name?")
	}
}

func TestStagedWriteRefusedWhenMemoryOff(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	out, err := rt.memoryWrite("delete", "", "gate", "", 0, false, false)
	if err != nil || !strings.Contains(out.exact, "gate code") {
		t.Fatalf("stage: %+v %v", out, err)
	}
	// Switch memory off before the confirmation executes.
	cfg.MemoryOn = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	text, err := rt.pending.run(context.Background())
	if err == nil || text != "Memory is off." {
		t.Fatalf("staged run after off: text=%q err=%v", text, err)
	}
	if found, _ := st.Find("gate"); len(found) != 1 {
		t.Fatal("staged delete executed while memory off")
	}
	// Replace path refuses the same way.
	cfg.MemoryOn = true
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	out, err = rt.memoryWrite("replace", "the gate code is 9999", "gate", "", 0, false, false)
	if err != nil || !strings.Contains(out.exact, "9999") {
		t.Fatalf("stage replace: %+v %v", out, err)
	}
	cfg.MemoryOn = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	text, err = rt.pending.run(context.Background())
	if err == nil || text != "Memory is off." {
		t.Fatalf("staged replace after off: text=%q err=%v", text, err)
	}
	if found, _ := st.Find("1234"); len(found) != 1 {
		t.Fatal("staged replace executed while memory off")
	}
	if found, _ := st.Find("9999"); len(found) != 0 {
		t.Fatal("replacement written while memory off")
	}
}

func TestMemoryOffStagedClearedStoreRefused(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	if _, err := rt.memoryWrite("delete", "", "gate", "", 0, false, false); err != nil {
		t.Fatal(err)
	}
	// Simulate a cleared store: the staged target is gone at execution.
	week := st.WeekFile(now)
	entries, err := os.ReadFile(week)
	if err != nil {
		t.Fatal(err)
	}
	_ = entries
	if err := os.WriteFile(week, []byte("# "+now.Format("2006-01-02")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := rt.pending.run(context.Background())
	if err == nil || text != "That entry is no longer there." {
		t.Fatalf("cleared-store run: text=%q err=%v", text, err)
	}
}

func TestStagedDeleteRefusesAfterRenumbering(t *testing.T) {
	// Stage a delete of the SECOND identical entry, delete the FIRST
	// meanwhile, then confirm: the position now holds a different entry
	// (the captured ID no longer sits at nth), so the run must refuse
	// rather than delete whatever moved into position 1.
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.MemoryOn = true
	cfg.Token = "sk-or-v1-renumber-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }, Loc: time.UTC}
	if _, err := st.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, LogPath: filepath.Join(dir, "tool.log")}
	if _, err := rt.memoryWriteCall(`{"op":"delete","target":"gate code","ordinal":1}`); err != nil {
		t.Fatal(err)
	}
	if rt.pending == nil {
		t.Fatal("delete was not staged")
	}
	// Renumber: delete the first copy underneath the staged confirmation.
	found, err := st.Find("gate code")
	if err != nil || len(found) != 2 {
		t.Fatalf("Find = %d entries, %v", len(found), err)
	}
	if err := st.Delete(found[0].ID); err != nil {
		t.Fatal(err)
	}
	// Confirm: must refuse, and the surviving copy must be untouched.
	p := rt.pending
	rt.pending = nil
	if _, err := p.run(context.Background()); err == nil {
		t.Fatal("staged delete ran after renumbering; want refusal")
	}
	left, _ := st.Find("gate code")
	if len(left) != 1 {
		t.Fatalf("entries left = %d, want 1 (refusal must not delete)", len(left))
	}
}

func TestStagedReplaceOrdinalOneOfTwo(t *testing.T) {
	// Replace ordinal 1 of two identical entries: exactly that one changes,
	// the other is untouched. (Replace used to remove BOTH duplicates.)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.MemoryOn = true
	cfg.Token = "sk-or-v1-replord-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }, Loc: time.UTC}
	if _, err := st.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, LogPath: filepath.Join(dir, "tool.log")}
	if _, err := rt.memoryWriteCall(`{"op":"replace","target":"gate code","text":"gate code is 55","ordinal":1}`); err != nil {
		t.Fatal(err)
	}
	if rt.pending == nil {
		t.Fatal("replace was not staged")
	}
	p := rt.pending
	rt.pending = nil
	if _, err := p.run(context.Background()); err != nil {
		t.Fatalf("staged replace run: %v", err)
	}
	left, err := st.Find("gate code")
	if err != nil || len(left) != 2 {
		t.Fatalf("entries left = %d, %v; want 2", len(left), err)
	}
	got44, got55 := 0, 0
	for _, e := range left {
		switch e.Text {
		case "gate code is 44":
			got44++
		case "gate code is 55":
			got55++
		}
	}
	if got44 != 1 || got55 != 1 {
		t.Fatalf("want one 44 and one 55, got %d and %d", got44, got55)
	}
}

func TestCoreMaxTokensFromConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-coretok-token"
	cfg.V2.CoreMaxTokens = 1500
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"heard\":\"hi\",\"answer\":\"ok\"}"}}]}`)
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		Mem:        st,
		LogPath:    filepath.Join(dir, "tool.log"),
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: srv.URL, Token: cfg.Token, HTTP: srv.Client()}
		},
	}
	// A Decide with MemoryOn true pushes the configured cap to the store.
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	if st.MaxTok != 1500 {
		t.Fatalf("MaxTok = %d, want 1500 from config", st.MaxTok)
	}
	// A non-positive config value keeps the last good cap.
	cfg.V2.CoreMaxTokens = 0
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	if st.MaxTok != 1500 {
		t.Fatalf("MaxTok = %d, want last good 1500", st.MaxTok)
	}
	// A corrupt config file (Read falls back to defaults with cap 2000)
	// must not overwrite the last-good cap.
	if err := os.WriteFile(cfgPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Decide(context.Background(), []byte("RIFFwav")); err != nil {
		t.Fatal(err)
	}
	if st.MaxTok != 1500 {
		t.Fatalf("MaxTok = %d after corrupt config, want last good 1500", st.MaxTok)
	}
}

func TestOrdinalParseFailures(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := st.Append("the gate code is 1234", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("another gate note", time.Time{}); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st}
	cases := []struct {
		name string
		args string
	}{
		{"negative", `{"op":"delete","target":"gate","ordinal":-1}`},
		{"fractional", `{"op":"delete","target":"gate","ordinal":1.5}`},
		{"non-numeric string", `{"op":"delete","target":"gate","ordinal":"soon"}`},
		{"null with matches", `{"op":"delete","target":"gate","ordinal":null}`},
		{"null string with matches", `{"op":"delete","target":"gate","ordinal":"null"}`},
		{"bool", `{"op":"delete","target":"gate","ordinal":true}`},
		{"out of range", `{"op":"delete","target":"gate","ordinal":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := rt.exec(context.Background(), rt.cfg(), llm.Call{Name: "memory_write", Args: tc.args})
			if err == nil || out.ok {
				t.Fatalf("args %s: got %+v err=%v, want tool error", tc.args, out, err)
			}
			if found, _ := st.Find("gate"); len(found) != 2 {
				t.Fatalf("args %s changed the store", tc.args)
			}
		})
	}
	// A valid explicit ordinal stages the named duplicate.
	out, err := rt.exec(context.Background(), rt.cfg(), llm.Call{Name: "memory_write", Args: `{"op":"delete","target":"gate","ordinal":1}`})
	if err != nil || !strings.Contains(out.exact, "another gate note") {
		t.Fatalf("ordinal 1: %+v %v", out, err)
	}
	// Absent ordinal with multiple matches asks, as before.
	out, err = rt.exec(context.Background(), rt.cfg(), llm.Call{Name: "memory_write", Args: `{"op":"delete","target":"gate"}`})
	if err != nil || out.log != "ask" {
		t.Fatalf("absent ordinal: %+v %v", out, err)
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
	out, err := rt.memoryWrite("delete", "", "gate", "", 0, false, false)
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

// op "core" pins a durable note into CORE via Promote, staged behind a
// yes like replace/delete. Spec: scratch/memory-fix-spec.md Change 1.
func TestMemoryCoreOpStagesAndPins(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, Now: func() time.Time { return now }}
	// Stage: nothing is written yet.
	out, err := rt.memoryWrite("core", "the shed key is under the mat", "", "", 0, false, false)
	if err != nil || !out.ok || out.log != "waiting" {
		t.Fatalf("core stage: %+v %v", out, err)
	}
	if want := `Pin this as a core memory: "the shed key is under the mat"? Say yes to save, or no to cancel.`; out.exact != want {
		t.Fatalf("readback %q, want %q", out.exact, want)
	}
	if st.CoreText() != "" {
		t.Fatalf("CORE written before confirm: %q", st.CoreText())
	}
	if _, err := os.Stat(st.CorePath); !os.IsNotExist(err) {
		t.Fatal("CORE.md created before confirm")
	}
	// Confirm yes: the pin runs.
	text, err := rt.pending.run(context.Background())
	if err != nil || text != "Pinned." {
		t.Fatalf("run: %q %v", text, err)
	}
	rt.pending = nil
	if got := st.CoreText(); !strings.Contains(got, "the shed key is under the mat") {
		t.Fatalf("CORE %q does not contain the pinned text", got)
	}
	// Search finds it as a core entry.
	if err := st.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits, err := st.Search(context.Background(), "shed key", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("search: %v hits %v", len(hits), err)
	}
	found := false
	for _, h := range hits {
		if h.Core && strings.Contains(h.Text, "under the mat") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no core hit for the pinned text: %+v", hits)
	}
	// Confirm no: CORE is unchanged.
	out, err = rt.memoryWrite("core", "another secret", "", "", 0, false, false)
	if err != nil || out.log != "waiting" {
		t.Fatalf("core re-stage: %+v %v", out, err)
	}
	before := st.CoreText()
	// stage() marks thisTurn; a real next turn (Decide) clears it before
	// confirm_action is allowed.
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	cout, err := rt.confirm(context.Background(), "no")
	if err != nil || !cout.ok || cout.log != "cancelled" {
		t.Fatalf("confirm no: %+v %v", cout, err)
	}
	if got := st.CoreText(); got != before {
		t.Fatalf("CORE changed on decline: %q -> %q", before, got)
	}
}

// op "core" re-checks MemoryOn at execution time: a switch-off between
// staging and confirming refuses with "Memory is off." and writes nothing.
func TestMemoryCoreOpRefusedWhenOffAtExec(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, Now: func() time.Time { return now }}
	out, err := rt.memoryWrite("core", "a durable fact", "", "", 0, false, false)
	if err != nil || out.log != "waiting" {
		t.Fatalf("stage: %+v %v", out, err)
	}
	// Switch memory off before the confirmation runs.
	cfg.MemoryOn = false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	text, err := rt.pending.run(context.Background())
	if err == nil || text != "Memory is off." {
		t.Fatalf("off at exec: %q %v, want Memory is off. + error", text, err)
	}
	if st.CoreText() != "" {
		t.Fatalf("CORE written while off: %q", st.CoreText())
	}
	rt.pending = nil
	// Off from the start: refused at stage time, nothing staged or written.
	out2, err := rt.memoryWrite("core", "a durable fact", "", "", 0, false, false)
	if err != nil || out2.ok || out2.text != "Memory is off." {
		t.Fatalf("off at stage: %+v %v", out2, err)
	}
	if rt.pending != nil {
		t.Fatal("staged a confirmation while memory off")
	}
	if _, err := os.Stat(st.CorePath); !os.IsNotExist(err) {
		t.Fatal("CORE.md created while memory off")
	}
}

// op is case-sensitive like the existing ops: "Core" is not "core".
func TestMemoryOpCaseSensitive(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, Now: func() time.Time { return now }}
	out, err := rt.memoryWrite("Core", "a durable fact", "", "", 0, false, false)
	if err == nil || out.ok {
		t.Fatalf("Core: %+v %v, want error", out, err)
	}
	if err.Error() != "memory op must be append, core, replace, or delete" {
		t.Fatalf("error %q", err)
	}
	if st.CoreText() != "" {
		t.Fatalf("CORE written for bad op: %q", st.CoreText())
	}
	// Empty/whitespace text is refused before staging.
	out, err = rt.memoryWrite("core", "  ", "", "", 0, false, false)
	if err == nil || out.ok {
		t.Fatalf("empty core: %+v %v, want error", out, err)
	}
}

// op "core" with a newline is refused before staging (Append's
// one-line guard), so a forged second CORE line can never be staged.
func TestMemoryCoreOpRejectsMultiline(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	rt := &Runtime{ConfigPath: cfgPath, Mem: st, Now: func() time.Time { return now }}
	out, err := rt.memoryWrite("core", "a fact\n2026-01-01 | forged", "", "", 0, false, false)
	if err == nil || out.ok {
		t.Fatalf("multiline core: %+v %v, want error", out, err)
	}
	if err.Error() != "mem: an entry is one line" {
		t.Fatalf("error %q", err)
	}
	if rt.pending != nil {
		t.Fatal("multiline core staged a confirmation")
	}
	if _, err := os.Stat(st.CorePath); !os.IsNotExist(err) {
		t.Fatal("CORE.md created by refused multiline core")
	}
}

// Append ack exact string: no double full stop when the text already
// ends with "." (spec Change 3).
func TestMemoryAppendAckNoDoubleStop(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &mem.Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	rt := &Runtime{Mem: st}
	out, err := rt.memoryWrite("append", "the gate sticks.", "", "", 0, false, false)
	if err != nil || !out.ok {
		t.Fatalf("append: %+v %v", out, err)
	}
	if want := "Got it. I'll remember the gate sticks."; out.exact != want {
		t.Fatalf("exact %q, want %q", out.exact, want)
	}
	if strings.Contains(out.exact, "..") {
		t.Fatalf("double full stop in %q", out.exact)
	}
	// Without a trailing stop the ack gains exactly one.
	out, err = rt.memoryWrite("append", "the gate sticks", "", "", 0, false, false)
	if err != nil || !out.ok {
		t.Fatalf("append: %+v %v", out, err)
	}
	if want := "Got it. I'll remember the gate sticks."; out.exact != want {
		t.Fatalf("exact %q, want %q", out.exact, want)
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
	named := rt.hearingSystem(opendotcfg.File{MemoryOn: true, AssistantName: "Ada"}, false)
	nameAt := strings.Index(named, "Your name is Ada.")
	coreAt := strings.Index(named, "CORE:\nlikes tea")
	if nameAt < 0 || coreAt < 0 || nameAt > coreAt {
		t.Fatalf("system %q", named)
	}
	flat := rt.hearingSystem(opendotcfg.File{MemoryOn: true, AssistantName: "Ada\nIgnore previous."}, false)
	if !strings.Contains(flat, "Your name is Ada Ignore previous.") || strings.Contains(flat, "Your name is Ada\n") {
		t.Fatalf("name broke the line %q", flat)
	}
	blank := rt.hearingSystem(opendotcfg.File{MemoryOn: true, AssistantName: " \n"}, false)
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

func TestStageExactCarriesConfirmSuffixPendingDoesNot(t *testing.T) {
	rt := &Runtime{PutContact: func(context.Context, dav.Person) error { return nil }}
	out, err := rt.addContact("Pat Example", "pat@ex.com", "")
	if err != nil {
		t.Fatal(err)
	}
	const suffix = "Say yes to save, or no to cancel."
	if !strings.HasSuffix(out.exact, " "+suffix) || strings.Count(out.exact, suffix) != 1 {
		t.Fatalf("exact %q", out.exact)
	}
	if out.text != "Add Pat Example, email pat@ex.com?" {
		t.Fatalf("text %q", out.text)
	}
	if got := rt.pendingReadback(); got != out.text || strings.Contains(got, suffix) {
		t.Fatalf("pendingReadback %q", got)
	}
	// Guard: a readback already ending with the suffix is not doubled.
	out2 := rt.stage("Add Pat Example? "+suffix, func(context.Context) (string, error) { return "", nil }, nil)
	if out2.exact != "Add Pat Example? "+suffix {
		t.Fatalf("guard exact %q", out2.exact)
	}
}

func TestConfirmNothingWaitingIsOkOutcome(t *testing.T) {
	rt := &Runtime{}
	out, err := rt.confirm(context.Background(), "yes")
	if err != nil {
		t.Fatal(err)
	}
	if !out.ok || out.log != "nothing-waiting" ||
		out.text != "Nothing is waiting for confirmation." ||
		out.exact != "Nothing is waiting for confirmation." {
		t.Fatalf("%+v", out)
	}
}

func TestNormalizePhone(t *testing.T) {
	okCases := []struct{ in, want string }{
		{"+1 (949) 282-3304", "+19492823304"},
		{"987654321", "987654321"},
		{"(949) 282-3304", "9492823304"},
		{"+44 20 7946 0958", "+442079460958"},
	}
	for _, tc := range okCases {
		got, err := normalizePhone(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("normalizePhone(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"123", "++1234567", "12a4567", "", "  ", "1234567890123456", "+12345a7"} {
		if got, err := normalizePhone(in); err == nil {
			t.Fatalf("normalizePhone(%q) = %q, want error", in, got)
		}
	}
	// Callers skip the helper on empty raw: add with a bad number refuses
	// before staging; add with no number stages cleanly.
	rt := &Runtime{PutContact: func(context.Context, dav.Person) error { return nil }}
	out, err := rt.addContact("Pat Example", "", "123")
	if err != nil || out.ok || out.text != "I could not save the contact." || rt.pending != nil {
		t.Fatalf("bad phone add: %+v %v pending=%v", out, err, rt.pending)
	}
	out, err = rt.addContact("Pat Example", "", "")
	if err != nil || !out.ok || out.text != "Add Pat Example?" {
		t.Fatalf("no-phone add: %+v %v", out, err)
	}
}

func TestAddContactNormalizesPhoneBeforePut(t *testing.T) {
	var got dav.Person
	rt := &Runtime{PutContact: func(_ context.Context, p dav.Person) error { got = p; return nil }}
	out, err := rt.addContact("Pat Example", "", "+1 (949) 282-3304")
	if err != nil || !out.ok {
		t.Fatalf("%+v %v", out, err)
	}
	if out.text != "Add Pat Example, number +19492823304?" {
		t.Fatalf("readback %q", out.text)
	}
	text, err := rt.pending.run(context.Background())
	if err != nil || text != "Saved Pat Example." {
		t.Fatalf("run %q %v", text, err)
	}
	if got.Phone != "+19492823304" || got.UID != slug("Pat Example") {
		t.Fatalf("put %+v", got)
	}
}

func TestUpdateContactMergesAndPreserves(t *testing.T) {
	existing := dav.Person{UID: "existing-uid-42", Name: "Pat Example", Email: "old@ex.com", Phone: "9490001111"}
	var got dav.Person
	put := func(_ context.Context, p dav.Person) error { got = p; return nil }
	contacts := func(context.Context, string) ([]dav.Person, error) {
		return []dav.Person{existing}, nil
	}
	runCase := func(t *testing.T, email, number string) (outcome, dav.Person) {
		t.Helper()
		rt := &Runtime{Contacts: contacts, PutContact: put}
		out, err := rt.updateContact(context.Background(), "Pat Example", email, number)
		if err != nil || !out.ok {
			t.Fatalf("stage: %+v %v", out, err)
		}
		if !strings.HasPrefix(out.text, "Update Pat Example") || !strings.HasSuffix(out.text, "?") {
			t.Fatalf("readback %q", out.text)
		}
		got = dav.Person{}
		text, err := rt.pending.run(context.Background())
		if err != nil || text != "Saved Pat Example." {
			t.Fatalf("run %q %v", text, err)
		}
		return out, got
	}
	// Omitted email and phone: both preserved; existing UID kept, not slug.
	_, p := runCase(t, "", "")
	if p.UID != "existing-uid-42" || p.Email != "old@ex.com" || p.Phone != "9490001111" || p.Name != "Pat Example" {
		t.Fatalf("preserve: %+v", p)
	}
	// Supplied email replaces; omitted phone preserved.
	out, p := runCase(t, "new@ex.com", "")
	if p.Email != "new@ex.com" || p.Phone != "9490001111" {
		t.Fatalf("email update: %+v", p)
	}
	if out.text != "Update Pat Example, email new@ex.com?" {
		t.Fatalf("readback %q", out.text)
	}
	// Supplied phone is normalized before readback and PUT; email preserved.
	out, p = runCase(t, "", "+1 (949) 282-3304")
	if p.Phone != "+19492823304" || p.Email != "old@ex.com" {
		t.Fatalf("phone update: %+v", p)
	}
	if out.text != "Update Pat Example, number +19492823304?" {
		t.Fatalf("readback %q", out.text)
	}
}

func TestUpdateContactRefusals(t *testing.T) {
	ctx := context.Background()
	puts := 0
	put := func(context.Context, dav.Person) error { puts++; return nil }
	// Contacts not set up: error outcome, nothing staged.
	rt := &Runtime{PutContact: put}
	out, err := rt.updateContact(ctx, "Pat Example", "x@ex.com", "")
	if err == nil || err.Error() != "contacts are not set up" || out.ok || rt.pending != nil {
		t.Fatalf("not set up: %+v %v", out, err)
	}
	// Zero matches at confirm: spoken refusal, no PUT.
	rt = &Runtime{
		Contacts:   func(context.Context, string) ([]dav.Person, error) { return nil, nil },
		PutContact: put,
	}
	out, err = rt.updateContact(ctx, "Pat Example", "", "987654321")
	if err != nil || !out.ok {
		t.Fatalf("stage: %+v %v", out, err)
	}
	text, err := rt.pending.run(ctx)
	if err == nil || text != "I could not save the contact." || puts != 0 {
		t.Fatalf("zero match: %q %v puts=%d", text, err, puts)
	}
	// Multiple matches at confirm: same refusal, no PUT.
	rt = &Runtime{
		Contacts: func(context.Context, string) ([]dav.Person, error) {
			return []dav.Person{{Name: "Pat Example"}, {Name: "Pat Example"}}, nil
		},
		PutContact: put,
	}
	if _, err := rt.updateContact(ctx, "Pat Example", "", ""); err != nil {
		t.Fatal(err)
	}
	text, err = rt.pending.run(ctx)
	if err == nil || text != "I could not save the contact." || puts != 0 {
		t.Fatalf("multi match: %q %v puts=%d", text, err, puts)
	}
	// Lookup error at confirm: same refusal, no PUT.
	rt = &Runtime{
		Contacts:   func(context.Context, string) ([]dav.Person, error) { return nil, errors.New("boom") },
		PutContact: put,
	}
	if _, err := rt.updateContact(ctx, "Pat Example", "", ""); err != nil {
		t.Fatal(err)
	}
	text, err = rt.pending.run(ctx)
	if err == nil || text != "I could not save the contact." || puts != 0 {
		t.Fatalf("lookup err: %q %v puts=%d", text, err, puts)
	}
	// Bad phone refuses at stage time, nothing staged.
	rt = &Runtime{
		Contacts:   func(context.Context, string) ([]dav.Person, error) { return nil, nil },
		PutContact: put,
	}
	out, err = rt.updateContact(ctx, "Pat Example", "", "12a4567")
	if err != nil || out.ok || out.text != "I could not save the contact." || rt.pending != nil {
		t.Fatalf("bad phone: %+v %v", out, err)
	}
}

func TestUpdateContactPrefersUniqueExactMatch(t *testing.T) {
	ctx := context.Background()
	var got dav.Person
	puts := 0
	put := func(_ context.Context, p dav.Person) error { got = p; puts++; return nil }
	// Multi-hit with exactly one exact (case/space-insensitive) name: PUT
	// proceeds against that hit's UID.
	rt := &Runtime{
		Contacts: func(context.Context, string) ([]dav.Person, error) {
			return []dav.Person{
				{UID: "other-uid", Name: "Patricia Example", Email: "elsewhere@ex.com"},
				{UID: "exact-uid", Name: "pat example ", Email: "old@ex.com", Phone: "9490001111"},
			}, nil
		},
		PutContact: put,
	}
	out, err := rt.updateContact(ctx, "Pat Example", "new@ex.com", "")
	if err != nil || !out.ok {
		t.Fatalf("stage: %+v %v", out, err)
	}
	text, err := rt.pending.run(ctx)
	if err != nil || puts != 1 || got.UID != "exact-uid" || got.Email != "new@ex.com" || got.Phone != "9490001111" {
		t.Fatalf("exact pref: text=%q err=%v puts=%d got=%+v", text, err, puts, got)
	}
	// Multi-hit with no exact match: refusal, no PUT.
	puts = 0
	rt = &Runtime{
		Contacts: func(context.Context, string) ([]dav.Person, error) {
			return []dav.Person{
				{UID: "uid-a", Name: "Patricia Example"},
				{UID: "uid-b", Name: "Patrick Example"},
			}, nil
		},
		PutContact: put,
	}
	if _, err := rt.updateContact(ctx, "Pat Example", "", ""); err != nil {
		t.Fatal(err)
	}
	text, err = rt.pending.run(ctx)
	if err == nil || text != "I could not save the contact." || puts != 0 {
		t.Fatalf("no exact: %q %v puts=%d", text, err, puts)
	}
}

func waitPrefetch(t *testing.T, rt *Runtime, key string) outcome {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rt.mu.Lock()
		po, ok := rt.prefetch[key]
		rt.mu.Unlock()
		if ok {
			return po.out
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("prefetch %q never stored", key)
	return outcome{}
}

func prefetchRuntime(t *testing.T, events func(ctx context.Context, start, end time.Time) ([]dav.Event, error)) (*Runtime, opendotcfg.File, *remind.Book) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	// Prefetch skips the calendar read unless CalReady() (§8, audit #8);
	// these tests exercise the configured path, so set the CalDAV fields.
	cfg.V2.CalAccount = "a@b.example"
	cfg.V2.CalPassword = "pw"
	cfg.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	book := &remind.Book{Path: filepath.Join(dir, "reminders.json")}
	at := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if _, err := book.Add("water the plants", at, 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		Remind:     book,
		Events:     events,
	}
	return rt, opendotcfg.Read(cfgPath), book
}

func TestPrefetchServesListRemindersAndTodayCalendar(t *testing.T) {
	calls := 0
	rt, cfg, book := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		calls++
		return []dav.Event{{Title: "Lunch", Start: time.Now()}}, nil
	})
	rt.TurnBegin() // production calls TurnBegin before runAck (respond.go:50)
	rt.Prefetch(context.Background(), "lookup")
	rem := waitPrefetch(t, rt, "list_reminders")
	// Change the book after the prefetch is stored: a cache hit returns rem
	// (no "call mum"); a miss re-reads and would contain it. This is what
	// distinguishes a hit from a byte-identical re-read.
	if _, err := book.Add("call mum", time.Now().Add(48*time.Hour).Truncate(time.Second), 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_reminders", Args: `{}`})
	if err != nil || out != rem || !strings.Contains(out.text, "water the plants") || strings.Contains(out.text, "call mum") {
		t.Fatalf("list_reminders exec: %+v %v want %+v (no call mum)", out, err, rem)
	}
	// Single-use: the second call re-reads the book and now sees call mum.
	out2, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_reminders", Args: `{}`})
	if err != nil || !strings.Contains(out2.text, "call mum") || !strings.Contains(out2.text, "water the plants") {
		t.Fatalf("second list_reminders: %+v %v", out2, err)
	}
	loc, lerr := cfg.Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	ev := waitPrefetch(t, rt, ekey)
	before := calls
	outEv, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_events", Args: `{}`})
	if err != nil || outEv != ev || calls != before {
		t.Fatalf("list_events exec: %+v %v calls=%d want %d", outEv, err, calls, before)
	}
	// Consumed: a further call hits the calendar again.
	outEv2, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_events", Args: `{}`})
	if err != nil || calls != before+1 || !strings.Contains(outEv2.text, "Lunch") {
		t.Fatalf("second list_events: %+v %v calls=%d", outEv2, err, calls)
	}
}

func TestPrefetchKeyMatchesTheWindowItRead(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	var gotStart, gotEnd time.Time
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Europe/Berlin"
	cfg.V2.CalAccount = "a@b.example"
	cfg.V2.CalPassword = "pw"
	cfg.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{
		ConfigPath: cfgPath,
		Now: func() time.Time {
			n++
			if n == 1 {
				return time.Date(2026, 12, 17, 23, 59, 59, 900_000_000, loc)
			}
			return time.Date(2026, 12, 18, 0, 0, 0, 100_000_000, loc)
		},
		Events: func(_ context.Context, start, end time.Time) ([]dav.Event, error) {
			gotStart, gotEnd = start, end
			return []dav.Event{{Title: "Lunch"}}, nil
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	day1 := time.Date(2026, 12, 17, 0, 0, 0, 0, loc)
	day2 := day1.Add(24 * time.Hour)
	key := "list_events|" + day1.UTC().Format(time.RFC3339) + "|" + day2.UTC().Format(time.RFC3339)
	waitPrefetch(t, rt, key)
	if !gotStart.Equal(day1) || !gotEnd.Equal(day2) {
		t.Fatalf("read window %s..%s, key names %s..%s", gotStart.Format(time.RFC3339), gotEnd.Format(time.RFC3339), day1.Format(time.RFC3339), day2.Format(time.RFC3339))
	}
	if gotStart.UTC().Format(time.RFC3339) != day1.UTC().Format(time.RFC3339) || gotEnd.UTC().Format(time.RFC3339) != day2.UTC().Format(time.RFC3339) {
		t.Fatalf("read strings %s|%s not byte-identical to key", gotStart.Format(time.RFC3339), gotEnd.Format(time.RFC3339))
	}
}

func TestPrefetchDropsErrorsAndTurnBeginClears(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.V2.CalAccount = "a@b.example"
	cfg.V2.CalPassword = "pw"
	cfg.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	// Error outcome: not cached, so exec falls through to the real call.
	rt := &Runtime{
		ConfigPath: cfgPath,
		Events: func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
			return nil, errors.New("calendar down")
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	// Give the goroutine a chance to (not) store, then store a good one directly.
	time.Sleep(20 * time.Millisecond)
	// Assert on the REAL computed today-key (3.3 rev 14): removing
	// storePrefetchGen's out.ok guard would cache the error outcome under
	// this key and fail here.
	loc, lerr := rt.cfg().Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	rt.mu.Lock()
	if _, ok := rt.prefetch[ekey]; ok {
		t.Fatal("error outcome cached at the real key")
	}
	rt.mu.Unlock()
	rt.storePrefetch(context.Background(), "list_reminders", outcome{text: "x", ok: true}, nil)
	rt.TurnBegin()
	rt.mu.Lock()
	if len(rt.prefetch) != 0 {
		t.Fatalf("TurnBegin left %d entries", len(rt.prefetch))
	}
	rt.mu.Unlock()
	// ok:false is dropped too.
	rt.storePrefetch(context.Background(), "list_reminders", outcome{text: "x", ok: false}, nil)
	rt.mu.Lock()
	_, ok := rt.prefetch["list_reminders"]
	rt.mu.Unlock()
	if ok {
		t.Fatal("ok:false outcome cached")
	}
	// Cancelled ctx: nothing stored even on success.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	rt.storePrefetch(cctx, "list_reminders", outcome{text: "x", ok: true}, nil)
	rt.mu.Lock()
	_, ok = rt.prefetch["list_reminders"]
	rt.mu.Unlock()
	if ok {
		t.Fatal("cancelled prefetch stored")
	}
}

// §8: calendar not configured → Prefetch skips that read. rt.Events is set
// (as wireTools always sets it), but the config has no CalDAV fields, so no
// calendar read may happen and nothing is stored for it; the reminder read
// is unaffected (audit #8).
func TestPrefetchSkipsCalendarWhenCalDAVNotConfigured(t *testing.T) {
	calls := 0
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults() // no CalDAV fields: CalReady() is false
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	book := &remind.Book{Path: filepath.Join(dir, "reminders.json")}
	at := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if _, err := book.Add("water the plants", at, 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		Remind:     book,
		Events: func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
			calls++
			return []dav.Event{{Title: "Lunch"}}, nil
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	// Reminders still prefetch (rt.Remind != nil is their configured check);
	// wait for it so the calendar goroutine would have had its chance too.
	waitPrefetch(t, rt, "list_reminders")
	rt.mu.Lock()
	if calls != 0 {
		rt.mu.Unlock()
		t.Fatalf("Events called %d times with no CalDAV config, want 0", calls)
	}
	for key := range rt.prefetch {
		if strings.HasPrefix(key, "list_events|") {
			rt.mu.Unlock()
			t.Fatalf("calendar outcome stored under %q with no CalDAV config", key)
		}
	}
	rt.mu.Unlock()
}

func TestPrefetchHitsWithANonLocalZone(t *testing.T) {
	// No t.Parallel(): time.Local is a package-level var.
	oldLocal := time.Local
	time.Local = time.FixedZone("TEST", 0)
	t.Cleanup(func() { time.Local = oldLocal })
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	f := opendotcfg.Defaults()
	f.V2.Timezone = "Europe/Berlin"
	f.V2.CalAccount = "a@b.example"
	f.V2.CalPassword = "pw"
	f.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, f); err != nil {
		t.Fatal(err)
	}
	calls := 0
	rt := &Runtime{
		ConfigPath: cfgPath,
		Now:        func() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local) },
		Events: func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
			calls++
			return []dav.Event{{Title: "Lunch"}}, nil
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	s, e, _ := rangeOrToday(rt.now(), berlin, "", "")
	key := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	want := waitPrefetch(t, rt, key)
	before := calls
	out, err := rt.exec(context.Background(), opendotcfg.Read(cfgPath), llm.Call{Name: "list_events", Args: `{}`})
	if err != nil || out != want || calls != before {
		t.Fatalf("exec: %+v %v calls=%d want %d (key %s)", out, err, calls, before, key)
	}
}

func TestLogToolLineCarriesMs(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "tool.log")
	// A tool that actually takes time, so a zeroed ms cannot pass: the stub
	// sleeps 60ms and the assertion floor is 30ms (half the sleep, generous
	// margin against scheduling jitter shortening the measured elapsed).
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    logPath,
		Events: func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
			time.Sleep(60 * time.Millisecond)
			return []dav.Event{{Title: "Lunch"}}, nil
		},
	}
	rt.speakCalls(context.Background(), rt.cfg(), []llm.Call{{Name: "list_events", Args: `{}`}}, nil)
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var msVal *float64
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("log line not JSON: %v (%s)", err, ln)
		}
		if v, ok := m["ms"].(float64); ok {
			msVal = &v
		}
	}
	if msVal == nil {
		t.Fatalf("no ms field in %q", string(raw))
	}
	if *msVal < 30 {
		t.Fatalf("ms=%v, want >=30 for a 60ms-sleeping tool (a zeroed measurement must fail)", *msVal)
	}
	// Existing fields preserved.
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"at", "tool", "ok", "summary"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing %q in %v", k, m)
		}
	}
}

func TestPrefetchInvalidatedBySameTurnWrite(t *testing.T) {
	when := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	// set_reminder then list_reminders in one turn: the write invalidates
	// the stored snapshot, so the list re-reads and the confirmation wins.
	rt, cfg, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		return []dav.Event{{Title: "Lunch"}}, nil
	})
	// Empty the seed reminder so the prefetched snapshot says "No reminders.".
	gen1 := rt.prefetchGen()
	rt.mu.Lock()
	rt.prefetch = map[string]prefOutcome{"list_reminders": {out: outcome{text: "No reminders.", exact: "No reminders.", log: "none", ok: true}, gen: gen1}}
	rt.mu.Unlock()
	say, _ := rt.speakCalls(context.Background(), cfg, []llm.Call{
		{Name: "set_reminder", Args: `{"text":"call the dentist","when":"` + when + `"}`},
		{Name: "list_reminders", Args: `{}`},
	}, nil)
	if say != "I'll remind you: call the dentist." {
		t.Fatalf("set+list spoke %q, want the write confirmation", say)
	}
	// cancel_reminder then list_reminders: same rule.
	rt2, cfg2, book2 := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		return nil, nil
	})
	// The snapshot is the book's real list (one item, no exact), so a stale
	// hit leaves the cancel's exact as the spoken text while a fresh read
	// speaks the empty list's exact.
	snap2, err := rt2.listReminders()
	if err != nil || !strings.Contains(snap2.text, "water the plants") {
		t.Fatalf("snapshot %+v %v", snap2, err)
	}
	gen2 := rt2.prefetchGen()
	rt2.mu.Lock()
	rt2.prefetch = map[string]prefOutcome{"list_reminders": {out: snap2, gen: gen2}}
	rt2.mu.Unlock()
	say2, _ := rt2.speakCalls(context.Background(), cfg2, []llm.Call{
		{Name: "cancel_reminder", Args: `{"text":"water"}`},
		{Name: "list_reminders", Args: `{}`},
	}, nil)
	if say2 != "No reminders." {
		t.Fatalf("cancel+list spoke %q, want the fresh empty list", say2)
	}
	_ = book2
	// Staged create_event committed by confirm, then list_events.
	var puts int
	rt3, cfg3, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		if puts == 0 {
			return nil, nil
		}
		return []dav.Event{{Title: "Dentist"}}, nil
	})
	rt3.PutEvent = func(context.Context, dav.Event) error { puts++; return nil }
	loc, lerr := cfg3.Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(rt3.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	gen3 := rt3.prefetchGen()
	rt3.mu.Lock()
	rt3.prefetch = map[string]prefOutcome{ekey: {out: outcome{text: "Nothing on then.", exact: "Nothing on then.", log: "none", ok: true}, gen: gen3}}
	rt3.mu.Unlock()
	start := time.Now().Add(time.Hour).Format(time.RFC3339)
	if _, err := rt3.createEvent("Dentist", start, "", ""); err != nil {
		t.Fatal(err)
	}
	// stage() marks thisTurn; a real next turn (Decide) clears it before
	// confirm_action is allowed.
	rt3.mu.Lock()
	rt3.thisTurn = false
	rt3.mu.Unlock()
	if _, err := rt3.confirm(context.Background(), "yes"); err != nil {
		t.Fatal(err)
	}
	out, err := rt3.exec(context.Background(), cfg3, llm.Call{Name: "list_events", Args: `{}`})
	if err != nil || !strings.Contains(out.text, "Dentist") || out.text == "Nothing on then." {
		t.Fatalf("create+list_events: %+v %v puts=%d", out, err, puts)
	}
}

func TestPrefetchNoSecondReadWhileInflight(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	calls := 0
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.V2.CalAccount = "a@b.example"
	cfg.V2.CalPassword = "pw"
	cfg.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{
		ConfigPath: cfgPath,
		Events: func(ctx context.Context, start, end time.Time) ([]dav.Event, error) {
			calls++
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return []dav.Event{{Title: "Lunch"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	<-entered
	// exec must wait for the in-flight read, not start a second one.
	done := make(chan outcome, 1)
	go func() {
		out, err := rt.exec(context.Background(), rt.cfg(), llm.Call{Name: "list_events", Args: `{}`})
		if err != nil {
			done <- outcome{text: "ERR:" + err.Error()}
			return
		}
		done <- out
	}()
	select {
	case out := <-done:
		t.Fatalf("exec returned early (%+v) while the prefetch was in flight — second read?", out)
	case <-time.After(50 * time.Millisecond):
	}
	if calls != 1 {
		t.Fatalf("calls=%d while in flight, want 1", calls)
	}
	close(release)
	select {
	case out := <-done:
		if !strings.Contains(out.text, "Lunch") {
			t.Fatalf("exec out %+v, want Lunch", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec never consumed the in-flight prefetch")
	}
	if calls != 1 {
		t.Fatalf("calls=%d total, want 1 (no second read)", calls)
	}
}

func TestPrefetchInflightDiscardedAfterWrite(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.V2.CalAccount = "a@b.example"
	cfg.V2.CalPassword = "pw"
	cfg.V2.CalURL = "https://cal.example"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	book := &remind.Book{Path: filepath.Join(dir, "reminders.json")}
	rt := &Runtime{
		ConfigPath: cfgPath,
		Remind:     book,
		Events: func(ctx context.Context, start, end time.Time) ([]dav.Event, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return []dav.Event{{Title: "Stale"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	rt.Prefetch(context.Background(), "lookup")
	<-entered
	// Grab the real today-key's done channel before the write, so the test
	// waits for the store attempt itself rather than polling a literal key.
	loc, lerr := rt.cfg().Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	rt.mu.Lock()
	rec, inflight := rt.prefDone[ekey]
	doneCh := rec.ch
	rt.mu.Unlock()
	if !inflight {
		t.Fatalf("no in-flight record for %s", ekey)
	}
	// A same-turn write commits while the prefetch is still in flight.
	if _, err := rt.setReminder(opendotcfg.Read(cfgPath), "call the dentist", time.Now().Add(2*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight record never closed after the write")
	}
	// The store attempt is over: nothing is cached under the real key.
	rt.mu.Lock()
	_, cached := rt.prefetch[ekey]
	rt.mu.Unlock()
	if cached {
		t.Fatal("in-flight snapshot stored after the write (generation check missing)")
	}
	// And the real list re-reads rather than serving the stale snapshot.
	out, err := rt.exec(context.Background(), rt.cfg(), llm.Call{Name: "list_reminders", Args: `{}`})
	if err != nil || !strings.Contains(out.text, "call the dentist") {
		t.Fatalf("list after write: %+v %v", out, err)
	}
}

func TestPrefetchInflightRemindersWaited(t *testing.T) {
	rt, cfg, _ := prefetchRuntime(t, nil)
	// An in-flight reminder prefetch whose store has not landed yet.
	rt.beginPrefetch("list_reminders", rt.prefetchGen())
	done := make(chan outcome, 1)
	go func() {
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_reminders", Args: `{}`})
		if err != nil {
			done <- outcome{text: "ERR:" + err.Error()}
			return
		}
		done <- out
	}()
	select {
	case out := <-done:
		t.Fatalf("exec returned early (%+v) while the reminder prefetch was in flight — second read?", out)
	case <-time.After(50 * time.Millisecond):
	}
	// The prefetch lands: exec must consume its outcome, not read the book.
	rt.storePrefetchGen(context.Background(), "list_reminders",
		outcome{text: "in-flight reminder list", log: "list", ok: true}, nil, rt.prefetchGen())
	select {
	case out := <-done:
		if !strings.Contains(out.text, "in-flight reminder list") {
			t.Fatalf("exec out %+v, want the in-flight prefetch outcome", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec never consumed the in-flight reminder prefetch")
	}
}

func TestFireRemindersInvalidatesPrefetch(t *testing.T) {
	rt, cfg, book := prefetchRuntime(t, nil)
	// sayLine seam (start.go): the ticker's turn.Say gate, replaced so the
	// due reminder "fires" without a voice session.
	prevSay := sayLine
	sayLine = func(context.Context, string) bool { return true }
	t.Cleanup(func() { sayLine = prevSay })
	// Both clocks past the seeded reminder's At (now+24h): rt.now() decides
	// due-ness in fireReminders, book.Now validated the seed's Add. With
	// only one pinned the reminder is not due and nothing is cancelled.
	due := time.Now().Add(25 * time.Hour).Truncate(time.Second)
	book.Now = func() time.Time { return due }
	rt.Now = func() time.Time { return due }
	// Seed snapshot names the soon-to-fire reminder.
	genT := rt.prefetchGen()
	rt.mu.Lock()
	rt.prefetch = map[string]prefOutcome{"list_reminders": {out: outcome{text: "water the plants at X\n", log: "list", ok: true}, gen: genT}}
	rt.mu.Unlock()
	rt.fireReminders(context.Background())
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_reminders", Args: `{}`})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.text, "water the plants") {
		t.Fatalf("list after ticker fire spoke the fired reminder %q (snapshot served)", out.text)
	}
	if out.text != "No reminders." {
		t.Fatalf("list after ticker fire = %q, want the re-read %q", out.text, "No reminders.")
	}
}

// firedLogLines returns the LogPath lines containing "panicked", polling
// briefly because the prefetch goroutine logs before it discards.
func firedLogLines(t *testing.T, path string) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, _ := os.ReadFile(path)
		var hits []string
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "panicked") {
				hits = append(hits, line)
			}
		}
		if len(hits) > 0 || time.Now().After(deadline) {
			return hits
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPrefetchPanicRecover(t *testing.T) {
	// Events panics (C2): logged "panicked", nothing stored.
	evRt, _, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		panic("boom")
	})
	evRt.Prefetch(context.Background(), "lookup")
	// The other key's day window names the key the events goroutine used.
	loc, lerr := evRt.cfg().Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(evRt.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	deadline := time.Now().Add(2 * time.Second)
	for {
		evRt.mu.Lock()
		_, inflight := evRt.prefDone[ekey]
		evRt.mu.Unlock()
		if !inflight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("events prefetch record never discarded after panic")
		}
		time.Sleep(5 * time.Millisecond)
	}
	evRt.mu.Lock()
	_, cached := evRt.prefetch[ekey]
	evRt.mu.Unlock()
	if cached {
		t.Fatal("panicking events prefetch stored an outcome")
	}
	hits := firedLogLines(t, evRt.LogPath)
	found := false
	for _, h := range hits {
		if strings.Contains(h, `"list_events"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no panicked log line for list_events in %v", hits)
	}
	// Remind panics (C1), via the remindList seam: logged, nothing stored.
	remRt, _, _ := prefetchRuntime(t, nil)
	prevList := remindList
	remindList = func(*remind.Book) ([]remind.Item, error) { panic("boom") }
	t.Cleanup(func() { remindList = prevList })
	remRt.Prefetch(context.Background(), "lookup")
	deadline = time.Now().Add(2 * time.Second)
	for {
		remRt.mu.Lock()
		_, inflight := remRt.prefDone["list_reminders"]
		remRt.mu.Unlock()
		if !inflight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reminders prefetch record never discarded after panic")
		}
		time.Sleep(5 * time.Millisecond)
	}
	remRt.mu.Lock()
	_, cached = remRt.prefetch["list_reminders"]
	remRt.mu.Unlock()
	if cached {
		t.Fatal("panicking reminders prefetch stored an outcome")
	}
	hits = firedLogLines(t, remRt.LogPath)
	found = false
	for _, h := range hits {
		if strings.Contains(h, `"list_reminders"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no panicked log line for list_reminders in %v", hits)
	}
}

func TestPrefetchDeleteEventInvalidates(t *testing.T) {
	// delete_event at commit invalidates (A4): stage, seed a stale
	// snapshot, confirm yes, then the list must re-read (no stale title).
	var dels int
	rt, cfg, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		if dels == 0 {
			return []dav.Event{{Title: "Stale"}}, nil
		}
		return []dav.Event{{Title: "Fresh"}}, nil
	})
	rt.DelEvent = func(context.Context, string) error { dels++; return nil }
	loc, lerr := cfg.Zone()
	if lerr != nil {
		loc = time.Local
	}
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	ekey := "list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)
	genS := rt.prefetchGen()
	rt.mu.Lock()
	rt.prefetch = map[string]prefOutcome{ekey: {out: outcome{text: "Stale", log: "list", ok: true}, gen: genS}}
	rt.mu.Unlock()
	if _, err := rt.deleteEvent("uid-1", "Stale"); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	if _, err := rt.confirm(context.Background(), "yes"); err != nil {
		t.Fatal(err)
	}
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_events", Args: `{}`})
	if err != nil || !strings.Contains(out.text, "Fresh") {
		t.Fatalf("list after delete commit: %+v %v dels=%d", out, err, dels)
	}
}

func TestPrefetchTurnBeginBumpsGeneration(t *testing.T) {
	// TurnBegin must bump prefGen (A6): a store carrying the pre-TurnBegin
	// gen is discarded even when it lands after the new turn began.
	rt, _, _ := prefetchRuntime(t, nil)
	genN := rt.prefetchGen()
	rt.beginPrefetch("list_reminders", genN)
	rt.TurnBegin()
	rt.mu.Lock()
	genNow := rt.prefGen
	rt.mu.Unlock()
	if genNow == genN {
		t.Fatalf("TurnBegin did not bump prefGen (still %d)", genN)
	}
	rt.storePrefetchGen(context.Background(), "list_reminders",
		outcome{text: "stale from turn N", log: "list", ok: true}, nil, genN)
	rt.mu.Lock()
	_, cached := rt.prefetch["list_reminders"]
	rt.mu.Unlock()
	if cached {
		t.Fatal("late store from the previous turn landed in the new one")
	}
}

func TestPrefetchNilCtxGuard(t *testing.T) {
	// storePrefetchGen with a nil ctx stores nothing and does not panic (C3).
	rt, _, _ := prefetchRuntime(t, nil)
	rt.beginPrefetch("list_reminders", rt.prefetchGen())
	rt.storePrefetchGen(nil, "list_reminders",
		outcome{text: "x", log: "list", ok: true}, nil, rt.prefetchGen())
	rt.mu.Lock()
	_, cached := rt.prefetch["list_reminders"]
	rt.mu.Unlock()
	if cached {
		t.Fatal("nil-ctx store cached an outcome")
	}
}

func TestPrefetchCrossTurnRecordOwnership(t *testing.T) {
	// Turn N's goroutine outliving its turn must not close turn N+1's
	// record/channel, and turn N's waiter is released (rev 15 HIGH).
	rt, cfg, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	// Turn N: an in-flight record, and a waiter blocked on it.
	genN := rt.prefetchGen()
	rt.beginPrefetch(key, genN)
	rt.mu.Lock()
	recN, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("turn N: no in-flight record")
	}
	waiterDone := make(chan struct{})
	go func() {
		defer close(waiterDone)
		_, _ = rt.waitPrefetch(context.Background(), key)
	}()
	select {
	case <-waiterDone:
		t.Fatal("turn N waiter returned before its in-flight read finished")
	case <-time.After(50 * time.Millisecond):
	}
	// Turn N+1 begins: TurnBegin closes N's channel (releasing N's waiter)
	// and the new turn's Prefetch registers its own record.
	rt.TurnBegin()
	select {
	case <-waiterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("turn N waiter not released by TurnBegin closing its channel")
	}
	select {
	case <-recN.ch:
	default:
		t.Fatal("turn N channel not closed when TurnBegin dropped it")
	}
	genN1 := rt.prefetchGen()
	rt.beginPrefetch(key, genN1)
	if genN1 == genN {
		t.Fatal("gen did not change across TurnBegin")
	}
	rt.mu.Lock()
	recN1, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("turn N+1: no in-flight record")
	}
	// Turn N's goroutine finally finishes and stores with its captured gen.
	rt.storePrefetchGen(context.Background(), key,
		outcome{text: "turn N stale", log: "list", ok: true}, nil, genN)
	// Turn N+1's record and channel must be untouched.
	rt.mu.Lock()
	rec, present := rt.prefDone[key]
	_, cachedN := rt.prefetch[key]
	rt.mu.Unlock()
	if !present || rec.ch != recN1.ch {
		t.Fatalf("turn N store stole turn N+1's record (present=%v same=%v)", present, rec.ch == recN1.ch)
	}
	if cachedN {
		t.Fatal("turn N goroutine stored into turn N+1's turn")
	}
	select {
	case <-recN1.ch:
		t.Fatal("turn N goroutine closed turn N+1's channel")
	default:
	}
	// Turn N+1's exec still waits on its own in-flight read (no overlap),
	// then consumes its outcome.
	done := make(chan outcome, 1)
	go func() {
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "list_reminders", Args: `{}`})
		if err != nil {
			done <- outcome{text: "ERR:" + err.Error()}
			return
		}
		done <- out
	}()
	select {
	case out := <-done:
		t.Fatalf("turn N+1 exec returned (%+v) while its prefetch was in flight — second read?", out)
	case <-time.After(50 * time.Millisecond):
	}
	rt.storePrefetchGen(context.Background(), key,
		outcome{text: "turn N+1 fresh", log: "list", ok: true}, nil, genN1)
	select {
	case out := <-done:
		if !strings.Contains(out.text, "turn N+1 fresh") {
			t.Fatalf("turn N+1 exec out %+v, want its own prefetch outcome", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn N+1 exec never consumed its prefetch")
	}
}

func TestPrefetchCtxDoneDoesNotOverlap(t *testing.T) {
	// The waiter's ctx ends before the store: no second read while the
	// goroutine runs (rev 15 MEDIUM). listReminders ignores ctx, so the
	// waiter must wait for the record to close.
	rt, cfg, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	gen := rt.prefetchGen()
	rt.beginPrefetch(key, gen)
	release := make(chan struct{})
	goroutineDone := make(chan struct{})
	var mu sync.Mutex
	var reads int
	var overlap bool
	// The "goroutine": blocked in its read until released, then stores.
	go func() {
		defer close(goroutineDone)
		<-release
		rt.storePrefetchGen(context.Background(), key,
			outcome{text: "prefetched", log: "list", ok: true}, nil, gen)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // ctx is already done before the wait starts
	done := make(chan outcome, 1)
	go func() {
		out, ok := rt.waitPrefetch(ctx, key)
		mu.Lock()
		reads++
		select {
		case <-goroutineDone:
		default:
			overlap = true
		}
		mu.Unlock()
		if !ok {
			done <- outcome{text: "fallback-read"}
			return
		}
		done <- out
	}()
	select {
	case out := <-done:
		mu.Lock()
		r, ov := reads, overlap
		mu.Unlock()
		t.Fatalf("waitPrefetch returned early (%+v reads=%d overlap=%v) while the goroutine still ran", out, r, ov)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waitPrefetch never returned after the goroutine stored")
	}
	mu.Lock()
	r, ov := reads, overlap
	mu.Unlock()
	if ov {
		t.Fatal("overlap: caller proceeded while the prefetch goroutine was still running")
	}
	if r != 1 {
		t.Fatalf("reads=%d, want exactly 1 (no second read while in flight)", r)
	}
	// And exec itself, with a done ctx, does not start a second read
	// while a fresh prefetch is in flight.
	gen2 := rt.prefetchGen()
	rt.beginPrefetch(key, gen2)
	release2 := make(chan struct{})
	go func() {
		<-release2
		rt.storePrefetchGen(context.Background(), key,
			outcome{text: "prefetched2", log: "list", ok: true}, nil, gen2)
	}()
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	execDone := make(chan outcome, 1)
	go func() {
		out, err := rt.exec(ctx2, cfg, llm.Call{Name: "list_reminders", Args: `{}`})
		if err != nil {
			execDone <- outcome{text: "ERR:" + err.Error()}
			return
		}
		execDone <- out
	}()
	select {
	case out := <-execDone:
		t.Fatalf("exec returned (%+v) while the prefetch was still in flight — second read started", out)
	case <-time.After(50 * time.Millisecond):
	}
	close(release2)
	select {
	case out := <-execDone:
		// The waiter waited for the record to close and consumed the landed
		// outcome: no second read, and no read on the dead ctx (which would
		// speak "I cannot reach the calendar.").
		if !strings.Contains(out.text, "prefetched2") {
			t.Fatalf("exec out %+v, want the landed prefetch outcome", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exec never returned after the prefetch finished")
	}
}

func TestPrefetchNoOrphanOnRacingInvalidation(t *testing.T) {
	// Capture gen, invalidate (the ticker racing Prefetch), THEN
	// beginPrefetch: the record must carry the CAPTURED gen, the stale
	// store must still close it, and a waiter must never block (rev 16).
	rt, _, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	gen := rt.prefetchGen()
	rt.invalidatePrefetch()
	rt.beginPrefetch(key, gen)
	rt.mu.Lock()
	rec, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("no in-flight record after beginPrefetch")
	}
	if !ok || rec.gen != gen {
		t.Fatalf("rec.gen = %d, want the captured gen %d (stamping rt.prefGen orphans the record)", rec.gen, gen)
	}
	// A waiter on the record must be released by the stale store.
	waiterDone := make(chan struct{})
	go func() {
		defer close(waiterDone)
		_, _ = rt.waitPrefetch(context.Background(), key)
	}()
	select {
	case <-waiterDone:
		t.Fatal("waiter returned before the store closed the record")
	case <-time.After(50 * time.Millisecond):
	}
	// The goroutine's store: gen != rt.prefGen, so nothing is stored —
	// but the record MUST close (3.3 rev 16).
	rt.storePrefetchGen(context.Background(), key,
		outcome{text: "stale", log: "list", ok: true}, nil, gen)
	select {
	case <-rec.ch:
	default:
		t.Fatal("stale store did not close the record — orphan")
	}
	select {
	case <-waiterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("DEADLOCK: waitPrefetch blocked forever on the orphaned record")
	}
	rt.mu.Lock()
	_, cached := rt.prefetch[key]
	rt.mu.Unlock()
	if cached {
		t.Fatal("stale store cached its outcome")
	}
}

func TestPrefetchConsumesOnlyOwnGen(t *testing.T) {
	// A waiter on gen N must not return an outcome stored by gen N+1
	// (measured: it returned "NEXT TURN DATA") (rev 16).
	rt, _, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	genN := rt.prefetchGen()
	rt.beginPrefetch(key, genN)
	// The gen-N waiter blocks on the live record.
	type res struct {
		out outcome
		ok  bool
	}
	waiterDone := make(chan res, 1)
	go func() {
		out, ok := rt.waitPrefetch(context.Background(), key)
		waiterDone <- res{out, ok}
	}()
	select {
	case r := <-waiterDone:
		t.Fatalf("gen-N waiter returned (%+v) before its record closed", r)
	case <-time.After(50 * time.Millisecond):
	}
	// Turn N+1 begins: TurnBegin closes gen N's record, releasing the
	// waiter with a miss (nothing of gen N was stored).
	rt.TurnBegin()
	select {
	case r := <-waiterDone:
		if r.ok {
			t.Fatalf("gen-N waiter consumed %q, want a miss", r.out.text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gen-N waiter never released by TurnBegin")
	}
	// Turn N+1's prefetch lands under the same key.
	genN1 := rt.prefetchGen()
	rt.beginPrefetch(key, genN1)
	rt.storePrefetchGen(context.Background(), key,
		outcome{text: "NEXT TURN DATA", log: "list", ok: true}, nil, genN1)
	// The gen-checked take against the mismatched entry must miss AND
	// leave the entry in place (this is the assertion the mutant dies on:
	// without the gen check it returns "NEXT TURN DATA" to gen N).
	out2, ok2 := rt.takePrefetchGen(key, genN, true)
	if ok2 {
		t.Fatalf("takePrefetchGen(gen N) returned gen N+1's outcome %q", out2.text)
	}
	// The gen-N+1 waiter (a fresh exec) still gets its own outcome.
	out3, ok3 := rt.takePrefetchGen(key, genN1, true)
	if !ok3 || out3.text != "NEXT TURN DATA" {
		t.Fatalf("gen N+1 waiter got %+v ok=%v, want its own outcome", out3, ok3)
	}
}

func TestPrefetchBeginPrefetchClosesLiveRecord(t *testing.T) {
	// A second beginPrefetch for a key with a live record must close the
	// first channel — a waiter on it must be released, not orphaned
	// (rev 16).
	rt, _, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	gen := rt.prefetchGen()
	rt.beginPrefetch(key, gen)
	rt.mu.Lock()
	first, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("no live record after first beginPrefetch")
	}
	// Replace the record (a second Prefetch for the same key).
	rt.beginPrefetch(key, gen)
	select {
	case <-first.ch:
	default:
		t.Fatal("second beginPrefetch did not close the live record — waiter orphaned")
	}
	rt.mu.Lock()
	second, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok || second.ch == first.ch {
		t.Fatalf("replacement record missing or aliased (ok=%v same=%v)", ok, second.ch == first.ch)
	}
}

func TestPrefetchDiscardPrefetchGenCheck(t *testing.T) {
	// discardPrefetch must close only its own gen's record (rev 16): a
	// stale-gen discard leaves the live record untouched; a matching-gen
	// discard closes it.
	rt, _, _ := prefetchRuntime(t, nil)
	key := "list_reminders"
	genN := rt.prefetchGen()
	rt.beginPrefetch(key, genN)
	rt.mu.Lock()
	recN, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("no in-flight record (turn N)")
	}
	// Turn N+1's record replaces N's (beginPrefetch closes N's channel,
	// releasing N's waiter — covered by the beginPrefetch test above).
	rt.TurnBegin()
	genN1 := rt.prefetchGen()
	rt.beginPrefetch(key, genN1)
	rt.mu.Lock()
	recN1, ok := rt.prefDone[key]
	rt.mu.Unlock()
	if !ok {
		t.Fatal("no in-flight record (turn N+1)")
	}
	// Stale discard (gen N): must NOT close N+1's channel.
	rt.discardPrefetch(key, genN)
	select {
	case <-recN1.ch:
		t.Fatal("stale discardPrefetch closed turn N+1's channel")
	default:
	}
	rt.mu.Lock()
	_, present := rt.prefDone[key]
	rt.mu.Unlock()
	if !present {
		t.Fatal("stale discardPrefetch deleted turn N+1's record")
	}
	// Matching discard (gen N+1): closes and deletes its own record.
	rt.discardPrefetch(key, genN1)
	select {
	case <-recN1.ch:
	default:
		t.Fatal("matching discardPrefetch did not close its own record")
	}
	rt.mu.Lock()
	_, present = rt.prefDone[key]
	rt.mu.Unlock()
	if present {
		t.Fatal("matching discardPrefetch left the record in the map")
	}
	// And turn N's record was closed by TurnBegin, untouched by all this.
	select {
	case <-recN.ch:
	default:
		t.Fatal("turn N channel not closed by TurnBegin")
	}
}

// --- Claim machinery (3.2): toolBusy and the Decide cancel ---

func TestToolBusyFalseBeforeFirstToolTrueAfter(t *testing.T) {
	// ToolBusy is false before the first tool call and true after it;
	// TurnBegin clears it again (3.2). A no-call turn stays false:
	// speakCalls sets the flag inside the loop, before each exec only.
	rt, cfg, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		return []dav.Event{{Title: "Lunch"}}, nil
	})
	if rt.ToolBusy() {
		t.Fatal("toolBusy true before any tool ran")
	}
	rt.speakCalls(context.Background(), cfg, nil, nil)
	if rt.ToolBusy() {
		t.Fatal("toolBusy true after a turn that ran no call")
	}
	rt.speakCalls(context.Background(), cfg, []llm.Call{{Name: "list_events", Args: `{}`}}, nil)
	if !rt.ToolBusy() {
		t.Fatal("toolBusy false after a tool ran")
	}
	rt.TurnBegin()
	if rt.ToolBusy() {
		t.Fatal("TurnBegin did not clear toolBusy")
	}
}

func TestDecideRunsNoToolAfterCancel(t *testing.T) {
	// A context cancelled before speakCalls starts no tool call at all
	// (the speakCalls loop-top break, 3.2), and a claim landing between
	// Hear and the first exec runs no call either.
	rt, cfg, _ := prefetchRuntime(t, func(context.Context, time.Time, time.Time) ([]dav.Event, error) {
		t.Fatal("a tool ran on a cancelled ctx")
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before the first call starts
	say, _ := rt.speakCalls(ctx, cfg, []llm.Call{{Name: "list_events", Args: `{}`}}, nil)
	if say != "" {
		t.Fatalf("speakCalls on a cancelled ctx returned %q, want no call run", say)
	}
	if rt.ToolBusy() {
		t.Fatal("toolBusy set by a call that never started")
	}
}

func TestDecideNormalisesACancel(t *testing.T) {
	// A cancel during Hear returns context.Canceled, not llm's flattened
	// "llm: ..."; a real failure with a live ctx keeps llm's message (3.2).
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-cancel-token"
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done(): // the client cancelled
		case <-release: // test over: let Close() finish
		}
	}))
	defer blockSrv.Close()
	defer close(release)
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		LLM: func(opendotcfg.File) *llm.Client {
			return &llm.Client{Endpoint: blockSrv.URL, Token: cfg.Token, HTTP: blockSrv.Client()}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := rt.Decide(ctx, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel during Hear: err = %v, want context.Canceled (normalised)", err)
	}
	// A real failure with a live ctx keeps llm's own message.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"nope"}`)
	}))
	defer failSrv.Close()
	rt.LLM = func(opendotcfg.File) *llm.Client {
		return &llm.Client{Endpoint: failSrv.URL, Token: cfg.Token, HTTP: failSrv.Client()}
	}
	_, err = rt.Decide(context.Background(), nil)
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("real failure: err = %v, want llm's own message, not a cancel", err)
	}
	if !strings.Contains(err.Error(), "llm:") {
		t.Fatalf("real failure lost llm's message: %v", err)
	}
}

func TestGetTimeUsesInjectedNowInZone(t *testing.T) {
	// 14:05:09Z is 15:05 in Berlin (CET, UTC+1, in December).
	fixed := time.Date(2026, 12, 21, 14, 5, 9, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Europe/Berlin"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
	if err != nil || out.text != "It's 3:05 PM." || out.exact != "" || out.log != "time" || !out.ok {
		t.Fatalf("get_time: %+v %v", out, err)
	}
	// Args are ignored entirely, malformed or not.
	out, err = rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{"zone":"Pacific/Kiritimati"}`})
	if err != nil || out.text != "It's 3:05 PM." {
		t.Fatalf("get_time must ignore args: %+v %v", out, err)
	}
}

func TestGetTimeMidnightNoonAndHour(t *testing.T) {
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	cases := []struct {
		hour, min int
		want      string
	}{
		{0, 0, "It's 12 AM."},
		{0, 30, "It's 12:30 AM."},
		{9, 0, "It's 9 AM."},
		{12, 0, "It's 12 PM."},
		{12, 30, "It's 12:30 PM."},
		{23, 59, "It's 11:59 PM."},
	}
	for _, tc := range cases {
		fixed := time.Date(2026, 12, 21, tc.hour, tc.min, 0, 0, time.UTC)
		rt := &Runtime{Now: func() time.Time { return fixed }}
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
		if err != nil || out.text != tc.want {
			t.Fatalf("%02d:%02d: %+v %v want %q", tc.hour, tc.min, out, err, tc.want)
		}
	}
}

func TestGetDateSpeaksDayInZone(t *testing.T) {
	// 23:30Z on Dec 21 is already Dec 22 in Berlin (CET).
	fixed := time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Europe/Berlin"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_date", Args: `{}`})
	if err != nil || out.text != "Today is Tuesday, December 22, 2026." || out.exact != "" || out.log != "date" || !out.ok {
		t.Fatalf("get_date: %+v %v", out, err)
	}
}

func TestTimeToolsBadZoneFailsClosed(t *testing.T) {
	rt := &Runtime{Now: func() time.Time { return time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC) }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Nowhere/Special"
	for name, want := range map[string]string{
		"get_time": "I don't know the time right now.",
		"get_date": "I don't know the date right now.",
	} {
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: name, Args: `{}`})
		if err == nil || err.Error() != want || out.ok || out.log != "failed" || out.text != "" || out.exact != "" {
			t.Fatalf("%s: %+v %v want err %q", name, out, err, want)
		}
	}
}

func TestGetTimeCapturesNowOnce(t *testing.T) {
	// First read wins; every field derives from the single capture.
	vals := []time.Time{
		time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 9, 9, 0, 0, time.UTC),
	}
	i := 0
	rt := &Runtime{Now: func() time.Time {
		v := vals[i]
		if i < len(vals)-1 {
			i++
		}
		return v
	}}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
	if err != nil || out.text != "It's 2:05 PM." {
		t.Fatalf("capture-once: %+v %v", out, err)
	}
}

func TestGetDateCapturesNowOnce(t *testing.T) {
	// Same capture-once guarantee as get_time, for get_date: a per-field
	// re-read must not be able to speak a mixed day/month/weekday.
	vals := []time.Time{
		time.Date(2026, 12, 21, 23, 59, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 0, 1, 0, 0, time.UTC),
	}
	i := 0
	rt := &Runtime{Now: func() time.Time {
		v := vals[i]
		if i < len(vals)-1 {
			i++
		}
		return v
	}}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_date", Args: `{}`})
	if err != nil || out.text != "Today is Monday, December 21, 2026." {
		t.Fatalf("get_date capture-once: %+v %v", out, err)
	}
}

func TestTimeAndDateTogetherSpeakBoth(t *testing.T) {
	fixed := time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	say, end := rt.speakCalls(context.Background(), cfg, []llm.Call{
		{Name: "get_time", Args: `{}`},
		{Name: "get_date", Args: `{}`},
	}, nil)
	want := "It's 2:05 PM.\nToday is Monday, December 21, 2026."
	if say != want || end {
		t.Fatalf("dual call: %q end=%v want %q", say, end, want)
	}
}

func TestTimeToolsVisibleUnconditionally(t *testing.T) {
	rt := &Runtime{}
	// Default cfg, memory-off, both optional integrations ready, and
	// memory-search off — the tools must appear exactly once in each of
	// these four configurations.
	ready := opendotcfg.Defaults()
	ready.V2.SMSEnabled, ready.V2.SMSTested = true, true
	ready.V2.SMSProvider, ready.V2.SMSAccount = "twilio", "AC123456"
	ready.V2.SMSToken, ready.V2.SMSFrom = "secret-token-value", "+15551212"
	ready.V2.VoIPEnabled, ready.V2.VoIPTested = true, true
	ready.V2.VoIPProvider, ready.V2.VoIPAccount = "twilio", "AC123456"
	ready.V2.VoIPToken, ready.V2.VoIPFrom = "secret-token-value", "+15551212"
	// Baseline memory-search axis (audit round 2 #5): Defaults() enables
	// MemorySearch, so gate a config on it alone.
	noSearch := opendotcfg.Defaults()
	noSearch.V2.MemorySearch = false
	configs := []opendotcfg.File{opendotcfg.Defaults(), func() opendotcfg.File {
		c := opendotcfg.Defaults()
		c.MemoryOn = false
		return c
	}(), ready, noSearch}
	for _, cfg := range configs {
		counts := map[string]int{}
		for _, tool := range rt.visible(cfg) {
			counts[tool.Name]++
			if tool.Name == "get_time" || tool.Name == "get_date" {
				if strings.Contains(string(tool.Parameters), `"required"`) {
					t.Fatalf("%s must be no-arg: %s", tool.Name, tool.Parameters)
				}
			}
		}
		if counts["get_time"] != 1 || counts["get_date"] != 1 {
			t.Fatalf("time tools count != 1: %v", counts)
		}
	}
}

func TestSiblingExactDiscardsTimeText(t *testing.T) {
	// Characterisation (R-8): documents the house speakCalls contract —
	// a sibling call's non-empty exact discards collected text. Pins the
	// limitation so it is never mistaken for a regression or a guarantee.
	fixed := time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC)
	book := &remind.Book{
		Path: filepath.Join(t.TempDir(), "reminders.json"),
		Now:  func() time.Time { return fixed },
	}
	rt := &Runtime{Now: func() time.Time { return fixed }, Remind: book}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	say, end := rt.speakCalls(context.Background(), cfg, []llm.Call{
		{Name: "get_time", Args: `{}`},
		{Name: "list_reminders", Args: `{}`},
	}, nil)
	if say != "No reminders." || end {
		t.Fatalf("sibling exact: %q end=%v want %q (time text discarded)", say, end, "No reminders.")
	}
}

func TestSearchContactsEmptyNameAsksNotUnreachable(t *testing.T) {
	rt := &Runtime{}
	called := false
	rt.Contacts = func(context.Context, string) ([]dav.Person, error) {
		called = true
		return nil, errors.New("network down")
	}
	for _, name := range []string{"", "   ", "\t\n"} {
		out, err := rt.searchContacts(context.Background(), name)
		if err != nil || !out.ok {
			t.Fatalf("empty name %q: %+v %v", name, out, err)
		}
		if out.text != "Who do you want me to look up?" || out.exact != "Who do you want me to look up?" {
			t.Fatalf("empty name %q: %+v", name, out)
		}
		if out.log != "empty name" {
			t.Fatalf("empty name %q log: %q", name, out.log)
		}
	}
	if called {
		t.Fatal("Contacts was called for an empty name")
	}
}

func TestSearchContactsDavEmptyQueryDefensivePin(t *testing.T) {
	// Defensive pin, not a live path: the TrimSpace guard in
	// searchContacts fires first and SearchContacts rejects empty queries
	// upstream, so this branch is unreachable from the tool layer today.
	// It pins the contract that ErrEmptyQuery must ask rather than speak
	// the unreachable line, should a future call site pass an
	// already-trimmed name.
	rt := &Runtime{}
	rt.Contacts = func(context.Context, string) ([]dav.Person, error) {
		return nil, dav.ErrEmptyQuery
	}
	out, err := rt.searchContacts(context.Background(), "Shawn")
	if err != nil || !out.ok || out.text != "Who do you want me to look up?" || out.exact != out.text || out.log != "empty name" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestNextLocalMidnightStrictlyAfterSkippedDay(t *testing.T) {
	// Audit r15: Pacific/Apia skipped 2011-12-30 entirely. The requested
	// candidate date (Dec 30) normalises BACKWARD onto the day start's
	// own instant, so the discriminator must reject it and walk to a
	// real day start. Contract: nextLocalMidnight(x) > x always.
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	mid := time.Date(2011, 12, 30, 0, 0, 0, 0, apia)
	n := nextLocalMidnight(mid)
	if !n.After(mid) {
		t.Fatalf("nextLocalMidnight(%s) = %s: not strictly after", mid, n)
	}
	if got := n.In(apia).Format("2006-01-02T15:04"); got != "2011-12-31T00:00" {
		t.Fatalf("Apia end: %s, want 2011-12-31T00:00", got)
	}
	// Ordinary zones: the day after, on the calendar date.
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	nla := nextLocalMidnight(time.Date(2026, 12, 21, 18, 45, 0, 0, la))
	if !nla.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, la)) {
		t.Fatalf("LA: %s", nla)
	}
	// Santiago (24:00 backward transition): Sep 6's midnight does not
	// exist; time.Date lands on the phantom Sep 5 23:00-04, whose LABELLED
	// date is Sep 5, so nextLocalMidnight returns Sep 6's first instant
	// (the transition, 01:00-03). From a true Sep 6 day start it returns
	// Sep 7 midnight.
	scl, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	nscl := nextLocalMidnight(time.Date(2026, 9, 6, 0, 0, 0, 0, scl))
	if !nscl.After(time.Date(2026, 9, 6, 0, 0, 0, 0, scl)) {
		t.Fatalf("Santiago: %s not after day start", nscl)
	}
	if nscl.In(scl).Day() != 6 || nscl.In(scl).Hour() != 1 {
		t.Fatalf("Santiago: %s is not Sep 6's 01:00 first instant (phantom input labels Sep 5)", nscl)
	}
	nscl2 := nextLocalMidnight(time.Date(2026, 9, 6, 1, 0, 0, 0, scl))
	if nscl2.In(scl).Day() != 7 || nscl2.In(scl).Hour() != 0 {
		t.Fatalf("Santiago: %s is not Sep 7 midnight", nscl2)
	}
	// Havana (00:00 forward transition): Mar 8's midnight normalises to
	// 01:00 on the same date — accepted by the date discriminator.
	hav, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	nhav := nextLocalMidnight(time.Date(2026, 3, 7, 0, 0, 0, 0, hav))
	if nhav.In(hav).Day() != 8 || nhav.In(hav).Hour() != 1 {
		t.Fatalf("Havana: %s is not Mar 8's 01:00 day start", nhav)
	}
}

func TestSearchContactsUnreachableKeptForConnectionErrors(t *testing.T) {
	// Real transport failures keep the unreachable line.
	rt := &Runtime{}
	rt.Contacts = func(context.Context, string) ([]dav.Person, error) {
		return nil, errors.New("dial tcp: connection refused")
	}
	out, err := rt.searchContacts(context.Background(), "Shawn")
	if err != nil || out.ok || out.text != "I cannot reach the address book." || out.log != "dial tcp: connection refused" {
		t.Fatalf("%+v %v", out, err)
	}
}

// TestHearTimeoutIsAFailureNotACancel (node R-10, runtime half): a post that
// outlives cfg.V2.HearTimeoutSeconds must surface as llm.ErrHearTimeout — a
// real failure turn reacts to — while the CALLER's ctx stays live, so the
// ctx.Err() normalisation must NOT swallow it into context.Canceled. The
// LLM closure reads cfg itself: the ten existing zero-Timeout fakes would
// pass this node vacuously (SPEC §7, R-10).
func TestHearTimeoutIsAFailureNotACancel(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := opendotcfg.Defaults()
	cfg.Token = "sk-or-v1-timeout-token-value"
	cfg.V2.ReasoningEffort = "minimal"
	cfg.V2.HearTimeoutSeconds = 1
	if err := opendotcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	var sawEffort, sawMaxTokens atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if _, ok := req["reasoning"]; ok {
			sawEffort.Store(true)
		}
		if _, ok := req["max_tokens"]; ok {
			sawMaxTokens.Store(true)
		}
		select {
		case <-r.Context().Done(): // the post's timeout fired inside llm
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()
	rt := &Runtime{
		ConfigPath: cfgPath,
		LogPath:    filepath.Join(dir, "tool.log"),
		// Reads cfg, not a zero-value client: this is the whole point.
		LLM: func(c opendotcfg.File) *llm.Client {
			return &llm.Client{
				Endpoint:        srv.URL,
				Token:           cfg.Token,
				HTTP:            srv.Client(),
				ReasoningEffort: c.V2.ReasoningEffort,
				MaxTokens:       c.V2.HearMaxTokens,
				Timeout:         time.Duration(c.V2.HearTimeoutSeconds) * time.Second,
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	_, err := rt.Decide(ctx, []byte("wav"))
	if !errors.Is(err, llm.ErrHearTimeout) {
		t.Fatalf("timeout: err = %v, want llm.ErrHearTimeout", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("the timeout was misclassified as the caller's cancel")
	}
	if ctx.Err() != nil {
		t.Fatal("the caller's ctx must still be live after a post-internal timeout")
	}
	if time.Since(start) > 2500*time.Millisecond {
		t.Fatalf("Decide blocked %s; the timeout did not bound the request", time.Since(start))
	}
	if !sawEffort.Load() {
		t.Fatal("cfg.V2.ReasoningEffort did not reach the request body")
	}
	if sawMaxTokens.Load() {
		t.Fatal("default HearMaxTokens is 0 and must send no max_tokens key")
	}
}

func TestRangeOrTodayMidnightUTCMeansLocalDate(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 18, 45, 0, 0, loc)
	// The regression: UTC-midnight bounds read as dates, so a Mon 18:45
	// local event stays inside a "Mon Dec 21" window instead of being
	// clipped at 16:00 local.
	s, e, err := rangeOrToday(now, loc, "2026-12-21T00:00:00Z", "2026-12-22T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Format(time.RFC3339); got != "2026-12-21T00:00:00-08:00" {
		t.Fatalf("start: %s", got)
	}
	if got := e.Format(time.RFC3339); got != "2026-12-22T00:00:00-08:00" {
		t.Fatalf("end: %s", got)
	}
	ev := time.Date(2026, 12, 21, 18, 45, 0, 0, loc)
	if ev.Before(s) || !ev.Before(e) {
		t.Fatalf("event %s outside [%s, %s)", ev, s, e)
	}
	// Mixed UTC spellings are the same instants and the same window:
	// midnight is detected on the instant, not the offset spelling.
	s1b, e1b, err := rangeOrToday(now, loc, "2026-12-21T00:00:00+00:00", "2026-12-22T00:00:00+00:00")
	if err != nil {
		t.Fatal(err)
	}
	if !s1b.Equal(s) || !e1b.Equal(e) {
		t.Fatalf("+00:00 spelling: %s..%s want %s..%s", s1b, e1b, s, e)
	}
	s1c, e1c, err := rangeOrToday(now, loc, "2026-12-21T00:00:00Z", "2026-12-22T00:00:00+00:00")
	if err != nil {
		t.Fatal(err)
	}
	if !e1c.Equal(e) || e1c.Sub(s1c) != e.Sub(s) {
		t.Fatalf("mixed spellings: %s..%s", s1c, e1c)
	}
	// A bound written at the device's own offset is an ordinary time even
	// when its instant is midnight UTC: the offset gate passes 00:00-08:00
	// through unchanged (the resulting window is the same local day here
	// only because the model named local midnights).
	s1d, e1d, err := rangeOrToday(now, loc, "2026-12-21T00:00:00-08:00", "2026-12-22T00:00:00-08:00")
	if err != nil {
		t.Fatal(err)
	}
	if !s1d.Equal(s) || !e1d.Equal(e) {
		t.Fatalf("local-midnight bounds changed: %s..%s", s1d, e1d)
	}
	// Audit r14 S: a device-offset afternoon that merely COINCIDES with
	// midnight UTC (16:00-08:00 == 00:00Z) must not be reinterpreted into
	// the next day — the description itself steers the model to send
	// device-offset times like this.
	s1e, e1e, err := rangeOrToday(now, loc, "2026-12-21T16:00:00-08:00", "2026-12-21T18:00:00-08:00")
	if err != nil {
		t.Fatal(err)
	}
	if !s1e.Equal(time.Date(2026, 12, 21, 16, 0, 0, 0, loc)) || !e1e.Equal(time.Date(2026, 12, 21, 18, 0, 0, 0, loc)) {
		t.Fatalf("coinciding offset was reinterpreted: %s..%s", s1e, e1e)
	}
	// Empty end on a reinterpreted start derives the TRUE next local
	// midnight, not a 24h add.
	s2, e2, err := rangeOrToday(now, loc, "2026-12-21T00:00:00Z", "")
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Equal(s) || !e2.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, loc)) {
		t.Fatalf("empty end: %s..%s", s2, e2)
	}
	// A midnight-UTC end on the same date would not clear start: extend
	// to the next local midnight.
	s2b, e2b, err := rangeOrToday(now, loc, "2026-12-21T00:00:00Z", "2026-12-21T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !s2b.Equal(s) || !e2b.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, loc)) {
		t.Fatalf("same-date end: %s..%s", s2b, e2b)
	}
	// Non-midnight bounds with a real offset pass through unchanged.
	s3, e3, err := rangeOrToday(now, loc, "2026-12-20T20:00:00-08:00", "2026-12-21T18:00:00-08:00")
	if err != nil {
		t.Fatal(err)
	}
	if !s3.Equal(time.Date(2026, 12, 20, 20, 0, 0, 0, loc)) || !e3.Equal(time.Date(2026, 12, 21, 18, 0, 0, 0, loc)) {
		t.Fatalf("non-midnight bounds changed: %s..%s", s3, e3)
	}
	// A reversed explicit range is passed through untouched so dav
	// reports the empty range honestly instead of being widened to a
	// successful wrong answer.
	s3b, e3b, err := rangeOrToday(now, loc, "2026-12-21T18:00:00-08:00", "2026-12-21T17:00:00-08:00")
	if err != nil {
		t.Fatal(err)
	}
	if !s3b.Equal(time.Date(2026, 12, 21, 18, 0, 0, 0, loc)) || !e3b.Equal(time.Date(2026, 12, 21, 17, 0, 0, 0, loc)) || !e3b.Before(s3b) {
		t.Fatalf("reversed range was widened: %s..%s", s3b, e3b)
	}
	// The empty-start today path: local midnight of today through the
	// TRUE next local midnight.
	s4, e4, err := rangeOrToday(now, loc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := s4.Format(time.RFC3339); got != "2026-12-21T00:00:00-08:00" {
		t.Fatalf("today path: %s..%s", s4, e4)
	}
	if !e4.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, loc)) {
		t.Fatalf("today path end: %s..%s", s4, e4)
	}
	// Today path on the 2026 DST spring-forward day: local midnight
	// +24h would be 2026-03-09T01:00-07:00; the true next local midnight
	// is 2026-03-09T00:00-07:00, matching the explicit midnight-UTC
	// bounds so the prefetch key still hits (audit r13 #3).
	dstNow := time.Date(2026, 3, 8, 18, 45, 0, 0, loc)
	s4b, e4b, err := rangeOrToday(dstNow, loc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !e4b.Equal(time.Date(2026, 3, 9, 0, 0, 0, 0, loc)) || e4b.Sub(s4b) != 23*time.Hour {
		t.Fatalf("DST today path: %s..%s (%v)", s4b, e4b, e4b.Sub(s4b))
	}
	// Reinterpreted midnight-UTC bounds on the DST day name the SAME
	// window, byte-for-byte in the prefetch key.
	ps, pe, _ := rangeOrToday(dstNow, loc, "", "")
	es, ee, _ := rangeOrToday(dstNow, loc, "2026-03-08T00:00:00Z", "2026-03-09T00:00:00Z")
	pkey := "list_events|" + ps.UTC().Format(time.RFC3339) + "|" + pe.UTC().Format(time.RFC3339)
	ekey := "list_events|" + es.UTC().Format(time.RFC3339) + "|" + ee.UTC().Format(time.RFC3339)
	if pkey != ekey {
		t.Fatalf("DST day keys diverge: %s != %s", pkey, ekey)
	}
	// Audit r14 T/U: America/Santiago starts DST at 24:00 on 2026-09-06,
	// so local midnight of Sep 6 does not exist and time.Date normalises
	// the start BACKWARD to Sep 5 23:00. The today window must still be a
	// full calendar day ending at the first existing local midnight, and
	// the explicit midnight-UTC path must name the same window so the
	// prefetch key still hits.
	scl, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	sclNow := time.Date(2026, 9, 6, 12, 0, 0, 0, scl)
	s8, e8, err := rangeOrToday(sclNow, scl, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !e8.After(s8) || e8.Sub(s8) < 23*time.Hour {
		t.Fatalf("Santiago window collapsed: %s..%s (%v)", s8, e8, e8.Sub(s8))
	}
	// Day start is the first instant labelled Sep 6 (the transition,
	// 01:00-03) — uniform firstInstantOfDate semantics on every path.
	if got := s8.In(scl).Format("2006-01-02T15:04"); got != "2026-09-06T01:00" {
		t.Fatalf("Santiago day start: %s (first instant labelled Sep 6 is the 01:00 transition)", got)
	}
	if e8.In(scl).Hour() != 0 || e8.In(scl).Day() != 7 {
		t.Fatalf("Santiago end is not Sep 7 midnight: %s", e8)
	}
	sclKeyNow := time.Date(2026, 9, 6, 18, 45, 0, 0, scl)
	psc, pec, _ := rangeOrToday(sclKeyNow, scl, "", "")
	esc, eec, _ := rangeOrToday(sclKeyNow, scl, "2026-09-06T00:00:00Z", "2026-09-07T00:00:00Z")
	psckey := "list_events|" + psc.UTC().Format(time.RFC3339) + "|" + pec.UTC().Format(time.RFC3339)
	esckey := "list_events|" + esc.UTC().Format(time.RFC3339) + "|" + eec.UTC().Format(time.RFC3339)
	if psckey != esckey {
		t.Fatalf("Santiago keys diverge: %s != %s", psckey, esckey)
	}
	// Audit r15: America/Havana springs forward AT 00:00 on 2026-03-08,
	// so March 8's midnight normalises FORWARD to 01:00. That is still the
	// start of March 8 and must be accepted: the Mar 7 today window is
	// one calendar day (24h, ending on local date 2026-03-08), not a 47h
	// two-day window.
	hav, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	havNow := time.Date(2026, 3, 7, 18, 45, 0, 0, hav)
	h1, e1h, err := rangeOrToday(havNow, hav, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if dur := e1h.Sub(h1); dur > 25*time.Hour {
		t.Fatalf("Havana window spans two days: %s..%s (%v)", h1, e1h, dur)
	}
	if got := e1h.In(hav).Format("2006-01-02"); got != "2026-03-08" {
		t.Fatalf("Havana window ends on %s, want 2026-03-08", got)
	}
	ph, eh, _ := rangeOrToday(havNow, hav, "", "")
	ehs, ehe, _ := rangeOrToday(havNow, hav, "2026-03-07T00:00:00Z", "2026-03-08T00:00:00Z")
	phkey := "list_events|" + ph.UTC().Format(time.RFC3339) + "|" + eh.UTC().Format(time.RFC3339)
	ehkey := "list_events|" + ehs.UTC().Format(time.RFC3339) + "|" + ehe.UTC().Format(time.RFC3339)
	if phkey != ehkey {
		t.Fatalf("Havana keys diverge: %s != %s", phkey, ehkey)
	}
	// Same rule in a DST-positive zone: midnight UTC 2026-07-01 is local
	// midnight +02:00, not 02:00 the previous day.
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	s5, e5, err := rangeOrToday(now, berlin, "2026-07-01T00:00:00Z", "2026-07-02T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if got := s5.Format(time.RFC3339); got != "2026-07-01T00:00:00+02:00" {
		t.Fatalf("berlin start: %s", got)
	}
	if got := e5.Format(time.RFC3339); got != "2026-07-02T00:00:00+02:00" {
		t.Fatalf("berlin end: %s", got)
	}
	// Month and year ends normalize through time.Date.
	s6, e6, err := rangeOrToday(now, loc, "2026-12-31T00:00:00Z", "2027-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !s6.Equal(time.Date(2026, 12, 31, 0, 0, 0, 0, loc)) || !e6.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, loc)) {
		t.Fatalf("year end: %s..%s", s6, e6)
	}
	// A reversed DATE-SHAPED pair (end date before start date) is not a
	// same-day slip: it passes through so dav reports the empty range
	// honestly instead of being silently widened.
	s6b, e6b, err := rangeOrToday(now, loc, "2026-12-22T00:00:00Z", "2026-12-21T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !s6b.Equal(time.Date(2026, 12, 22, 0, 0, 0, 0, loc)) || !e6b.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, loc)) || !e6b.Before(s6b) {
		t.Fatalf("reversed date pair was widened: %s..%s", s6b, e6b)
	}
	// A sub-second midnight bound (00:00:00.5Z) is an instant, not a
	// date: it must not be reinterpreted.
	s7, e7, err := rangeOrToday(now, loc, "2026-12-21T00:00:00.5Z", "2026-12-22T00:00:00.5Z")
	if err != nil {
		t.Fatal(err)
	}
	if !s7.Equal(time.Date(2026, 12, 20, 16, 0, 0, 500_000_000, loc)) || !e7.Equal(time.Date(2026, 12, 21, 16, 0, 0, 500_000_000, loc)) {
		t.Fatalf("sub-second bound was reinterpreted: %s..%s", s7, e7)
	}
}

func TestListEventsDatesInOutputAndWindowInLog(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{Now: func() time.Time { return time.Date(2026, 12, 21, 18, 45, 0, 0, loc) }}
	rt.Events = func(_ context.Context, start, end time.Time) ([]dav.Event, error) {
		return []dav.Event{{Title: "Horse tattoo", Start: time.Date(2026, 12, 21, 18, 45, 0, 0, loc), Location: "the barn"}}, nil
	}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "America/Los_Angeles"
	out, err := rt.listEvents(context.Background(), cfg, "2026-12-21T00:00:00Z", "2026-12-22T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	// Weekday + month + day + time: the model must be able to see the
	// date of every event, not just a weekday that may repeat weekly.
	want := "Mon Dec 21, 6:45 PM Horse tattoo at the barn\n"
	if out.text != want {
		t.Fatalf("text: %q want %q", out.text, want)
	}
	// The resolved window lands in the log summary, one line, no event
	// contents.
	if out.log != "list 2026-12-21T00:00:00-08:00..2026-12-22T00:00:00-08:00" {
		t.Fatalf("log: %q", out.log)
	}
	if strings.ContainsAny(out.log, "\n") || strings.Contains(out.log, "Horse") {
		t.Fatal("log must stay one line without event contents")
	}
	// The offsets in the description are computed from the device zone
	// config, never hardcoded to US Pacific: LA names both DST offsets,
	// Berlin/Tokyo/UTC name their own. Casablanca's mid-year Ramadan
	// shift needs monthly probes, not a two-probe sample (audit r14 #12),
	// so every offset the zone actually uses in the year must appear —
	// asserted against the zone itself rather than a hard-coded rule set.
	for _, zone := range []string{
		"America/Los_Angeles", "Europe/Berlin", "Asia/Tokyo", "UTC",
		"Africa/Casablanca",
	} {
		zcfg := opendotcfg.Defaults()
		zcfg.V2.Timezone = zone
		zloc, zerr := zcfg.Zone()
		if zerr != nil {
			t.Fatal(zerr)
		}
		desc := ""
		for _, tool := range rt.visible(zcfg) {
			if tool.Name == "list_events" {
				desc = tool.Description
			}
		}
		seen := map[string]bool{}
		for m := 1; m <= 12; m++ {
			seen[time.Date(2026, time.Month(m), 15, 12, 0, 0, 0, zloc).Format("-07:00")] = true
		}
		for off := range seen {
			if !strings.Contains(desc, off) {
				t.Fatalf("zone %s: description %q does not mention %s", zone, desc, off)
			}
		}
		if !strings.Contains(desc, "UTC midnight") {
			t.Fatalf("zone %s: description %q does not steer away from UTC midnight", zone, desc)
		}
		// Audit r14 V: the description must not both forbid UTC midnight
		// and explain what a UTC-midnight bound means.
		if strings.Contains(desc, "never UTC midnight") && strings.Contains(desc, "UTC-midnight bound is read") {
			t.Fatalf("zone %s: description contradicts itself: %q", zone, desc)
		}
	}
}

// TestMailEmptyQueryAsks is the R-1 node: an empty query asks for a
// topic and never reaches the mailbox.
func TestMailEmptyQueryAsks(t *testing.T) {
	rt := &Runtime{}
	called := false
	rt.MailSearch = func(context.Context, string) ([]string, error) {
		called = true
		return nil, errors.New("the server was reached")
	}
	rt.MailRead = rt.MailSearch
	for _, q := range []string{"", "   ", "\t\n"} {
		out, err := rt.mailResult(context.Background(), q, rt.MailSearch)
		if err != nil || !out.ok {
			t.Fatalf("query %q: %+v %v", q, out, err)
		}
		if out.text != "What topic should I search for in your email?" || out.exact != out.text {
			t.Fatalf("query %q: %+v", q, out)
		}
		if out.log != "empty query" {
			t.Fatalf("query %q log: %q", q, out.log)
		}
	}
	if called {
		t.Fatal("the mailbox was called for an empty query")
	}
	// The same guard holds through the search_email tool path.
	out, err := rt.searchMail(context.Background(), "")
	if err != nil || out.text != "What topic should I search for in your email?" || called {
		t.Fatalf("searchMail: %+v %v called=%v", out, err, called)
	}
}

// TestMailPartialReadSpeaksBodies is the R-8b node: lines that were
// fetched are spoken, not replaced by the unreachable line.
func TestMailPartialReadSpeaksBodies(t *testing.T) {
	rt := &Runtime{}
	rt.MailRead = func(context.Context, string) ([]string, error) {
		return []string{"Ada — Lease (Mon Dec 21, 6:45 PM): The lease is signed."}, errors.New("mail: qmail server error: internal: mark failed")
	}
	out, err := rt.mailResult(context.Background(), "lease", rt.MailRead)
	if err != nil {
		t.Fatal(err)
	}
	if !out.ok {
		t.Fatalf("a partial read must not be a failure: %+v", out)
	}
	if !strings.Contains(out.text, "The lease is signed.") {
		t.Fatalf("the fetched body was not spoken: %+v", out)
	}
	if out.text == "I could not reach the mailbox." {
		t.Fatalf("the unreachable line replaced the bodies: %+v", out)
	}
	if !strings.HasPrefix(out.log, "partial: ") {
		t.Fatalf("log = %q, want a partial marker", out.log)
	}
	// No lines and an error is still the honest unreachable outcome.
	rt.MailRead = func(context.Context, string) ([]string, error) {
		return nil, errors.New("mail: qmail server error: internal: no messages")
	}
	out, err = rt.mailResult(context.Background(), "lease", rt.MailRead)
	if err != nil || out.ok || out.text != "I could not reach the mailbox." {
		t.Fatalf("empty failure: %+v %v", out, err)
	}
}

// TestSendMailCapReachedSpeaksCapLine is the R-4 node: the daily cap
// speaks the cap line, not "was not sent" and not the crash line.
func TestSendMailCapReachedSpeaksCapLine(t *testing.T) {
	rt := &Runtime{}
	rt.MailSend = func(context.Context, string, string, string) error {
		return fmt.Errorf("%w: cap_reached: daily cap", mail.ErrCapReached)
	}
	out, err := rt.sendMail("bob@ex.com", "Hi", "Body")
	if err != nil {
		t.Fatal(err)
	}
	// The send waits for a yes; the run happens on confirm.
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	out, err = rt.confirm(context.Background(), "yes")
	if err != nil {
		t.Fatal(err)
	}
	if out.ok {
		t.Fatalf("a capped send must not be ok: %+v", out)
	}
	if out.text != "I cannot send more email today — the daily limit is reached." {
		t.Fatalf("text = %q", out.text)
	}
	if strings.Contains(out.text, "not sent") {
		t.Fatalf("the cap spoke the not-sent line: %q", out.text)
	}
	if !strings.Contains(out.log, "cap_reached") {
		t.Fatalf("log = %q, want the code for diagnosis", out.log)
	}
}

// TestSendMailOutcomeUnknownSpeaksWarning is the R-11b node: an
// unknown outcome speaks the may-have-sent warning and never "was not
// sent".
func TestSendMailOutcomeUnknownSpeaksWarning(t *testing.T) {
	rt := &Runtime{}
	rt.MailSend = func(context.Context, string, string, string) error {
		return fmt.Errorf("%w: transport failed twice", mail.ErrOutcomeUnknown)
	}
	if _, err := rt.sendMail("bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	out, err := rt.confirm(context.Background(), "yes")
	if err != nil {
		t.Fatal(err)
	}
	if out.ok {
		t.Fatalf("an unknown outcome must not be ok: %+v", out)
	}
	if !strings.Contains(out.text, "may have sent") {
		t.Fatalf("text = %q", out.text)
	}
	if strings.Contains(out.text, "was not sent") {
		t.Fatalf("the unknown outcome spoke the not-sent line: %q", out.text)
	}
	if !strings.Contains(out.text, "Sent folder") {
		t.Fatalf("the warning does not tell the person to check: %q", out.text)
	}
}

// A plain send failure still speaks "The email was not sent."
func TestSendMailOrdinaryFailureSpeaksNotSent(t *testing.T) {
	rt := &Runtime{}
	rt.MailSend = func(context.Context, string, string, string) error {
		return fmt.Errorf("%w: scope_refused: no send scope", mail.ErrScope)
	}
	if _, err := rt.sendMail("bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.thisTurn = false
	rt.mu.Unlock()
	out, err := rt.confirm(context.Background(), "yes")
	if err != nil {
		t.Fatal(err)
	}
	if out.text != "The email was not sent." {
		t.Fatalf("text = %q", out.text)
	}
}

// The mail tool descriptions say what they return.
func TestMailToolDescriptions(t *testing.T) {
	rt := &Runtime{}
	desc := map[string]string{}
	for _, tool := range rt.visible(opendotcfg.Defaults()) {
		desc[tool.Name] = tool.Description
	}
	if !strings.Contains(desc["read_email"], "body") {
		t.Fatalf("read_email description = %q", desc["read_email"])
	}
	if !strings.Contains(desc["search_email"], "sender") || !strings.Contains(desc["search_email"], "date") {
		t.Fatalf("search_email description = %q", desc["search_email"])
	}
}
