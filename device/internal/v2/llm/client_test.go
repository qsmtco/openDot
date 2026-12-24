package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatToolCallAndBodyError(t *testing.T) {
	const token = "sk-or-v1-test-token-value"
	var sawTool bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Fatal("auth header")
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), ":online") {
			t.Fatal("online suffix on the tool call")
		}
		var req map[string]any
		json.Unmarshal(body, &req)
		if req["model"] != "google/gemini-2.5-flash" {
			t.Fatalf("model %v", req["model"])
		}
		if _, ok := req["tools"]; ok {
			sawTool = true
		}
		if strings.Contains(string(body), "explode") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"error":{"message":"login fail `+token+`","code":1004}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"memory_search","arguments":{"query":"shop"}}}]}}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: token, HTTP: srv.Client()}
	msg, err := c.Chat(context.Background(), "google/gemini-2.5-flash", []Message{{Role: "user", Content: "hi"}}, []Tool{{Name: "memory_search", Description: "find", Parameters: []byte(`{"type":"object"}`)}})
	if err != nil || !sawTool || len(msg.Calls) != 1 || msg.Calls[0].Name != "memory_search" || !strings.Contains(msg.Calls[0].Args, "shop") {
		t.Fatalf("%+v %v", msg, err)
	}
	_, err = c.Chat(context.Background(), "google/gemini-2.5-flash", []Message{{Role: "user", Content: "explode"}}, nil)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "login fail") {
		t.Fatal(err)
	}
	if _, err := c.Chat(context.Background(), "foo:online", nil, nil); err == nil {
		t.Fatal("suffix accepted")
	}
	c.Token = ""
	if _, err := c.Chat(context.Background(), "m", nil, nil); err == nil {
		t.Fatal("empty token dialed")
	}
}

func TestWebPluginNotOnlineSuffix(t *testing.T) {
	const token = "sk-or-v1-web-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if json.Unmarshal(body, &req) != nil {
			t.Fatal("json")
		}
		if req["model"] != "google/gemini-2.5-flash" {
			t.Fatalf("model %v", req["model"])
		}
		plugins, _ := req["plugins"].([]any)
		if len(plugins) != 1 {
			t.Fatalf("plugins %#v", req["plugins"])
		}
		p, _ := plugins[0].(map[string]any)
		if p["id"] != "web" || p["engine"] != "exa" || p["max_results"] != float64(5) {
			t.Fatalf("plugin %#v", p)
		}
		if _, ok := req["tools"]; ok {
			t.Fatal("web request included the tool list")
		}
		// Spoken-answer contract: system pins ONE short sentence, the
		// query is the user message after it.
		msgs, _ := req["messages"].([]any)
		if len(msgs) != 2 {
			t.Fatalf("messages %#v, want system+user", req["messages"])
		}
		sys, _ := msgs[0].(map[string]any)
		usr, _ := msgs[1].(map[string]any)
		if sys["role"] != "system" {
			t.Fatalf("messages[0] role %v, want system", sys["role"])
		}
		sysText, _ := sys["content"].(string)
		if !strings.Contains(sysText, "short spoken sentence") || !strings.Contains(sysText, "25 words") {
			t.Fatalf("system prompt %q, want short-spoken-sentence + 25-word pin", sysText)
		}
		if usr["role"] != "user" || usr["content"] != "shop hours" {
			t.Fatalf("messages[1] %#v, want the query as user", usr)
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"Open until 6.","annotations":[{"type":"url_citation","url_citation":{"url":"https://example.com/hours","title":"Hours"}}]}}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: token, HTTP: srv.Client()}
	text, cites, err := c.Web(context.Background(), "google/gemini-2.5-flash", "shop hours", "exa", 5)
	if err != nil || text != "Open until 6." || len(cites) != 1 || cites[0].URL != "https://example.com/hours" {
		t.Fatalf("%q %#v %v", text, cites, err)
	}
	if _, _, err := c.Web(context.Background(), "m", "  ", "auto", 5); err == nil {
		t.Fatal("empty")
	}
	if _, _, err := c.Web(context.Background(), "m:online", "hours", "auto", 5); err == nil {
		t.Fatal("suffix")
	}
	if _, _, err := c.Web(context.Background(), "m", "hours", "google", 5); err == nil {
		t.Fatal("engine")
	}
	hits := 0
	c2 := &Client{Endpoint: srv.URL, Token: "", HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		hits++
		return nil, io.EOF
	})}}
	if _, _, err := c2.Web(context.Background(), "m", "hours", "auto", 5); err == nil || hits != 0 {
		t.Fatalf("err=%v hits=%d", err, hits)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func TestHearSendsAudioAndTools(t *testing.T) {
	const token = "sk-or-v1-hear-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), token) {
			t.Fatal("token in body")
		}
		if strings.Contains(string(body), ":online") || strings.Contains(string(body), "modalities") {
			t.Fatalf("old voice fields in %s", body)
		}
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		tools, _ := req["tools"].([]any)
		if len(tools) != 1 {
			t.Fatalf("tools %#v", req["tools"])
		}
		raw, _ := json.Marshal(req["messages"])
		if !strings.Contains(string(raw), `"format":"wav"`) || !strings.Contains(string(raw), "input_audio") {
			t.Fatalf("audio %s", raw)
		}
		if !strings.Contains(string(raw), "heard") || !strings.Contains(string(raw), "answer") {
			t.Fatal("heard/answer prompt missing")
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"bad `+token+`"}}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: token, HTTP: srv.Client()}
	_, err := c.Hear(context.Background(), "google/gemini-3.7-flash", "sys", nil, []byte("RIFFwav"), []Tool{{Name: "web_search", Description: "search", Parameters: []byte(`{"type":"object"}`)}})
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatal(err)
	}
}

func TestEmbed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") && !strings.Contains(r.URL.String(), "embeddings") {
			// httptest server URL has no path prefix; the client appends /embeddings
			// only when the chat endpoint ends in /chat/completions. This server is the root.
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "amazon/titan-embed-text-v2") {
			t.Fatalf("body %s", body)
		}
		io.WriteString(w, `{"data":[{"embedding":[0.25,0.5]}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL + "/chat/completions", Token: "sk-or-v1-embed-token", HTTP: srv.Client()}
	v, err := c.Embed(context.Background(), "", "shop")
	if err != nil || len(v) != 2 || v[1] != 0.5 {
		t.Fatalf("%v %v", v, err)
	}
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		io.WriteString(w, `{"error":{"message":"no such model sk-or-v1-embed-token"}}`)
	}))
	defer srvErr.Close()
	c.Endpoint = srvErr.URL
	_, err = c.Embed(context.Background(), "amazon/titan-embed-text-v2", "shop")
	if err == nil || strings.Contains(err.Error(), "sk-or-v1-embed-token") {
		t.Fatal(err)
	}
}

// R-1: Hear carries reasoning.effort from the client field, and a zero-value
// client sends neither key — the existing zero-field tests depend on that.
func TestHearSendsReasoningEffort(t *testing.T) {
	var gotEffort, gotTokens any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if json.Unmarshal(body, &req) != nil {
			t.Fatal("json")
		}
		gotEffort, _ = req["reasoning"]
		gotTokens = req["max_tokens"]
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"{\"heard\":\"hi\",\"answer\":\"yo\"}"}}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client(), ReasoningEffort: "minimal", MaxTokens: 256}
	if _, err := c.Hear(context.Background(), "m", "", nil, []byte("wav"), nil); err != nil {
		t.Fatal(err)
	}
	reasoning, ok := gotEffort.(map[string]any)
	if !ok || reasoning["effort"] != "minimal" {
		t.Fatalf("reasoning %#v, want {effort: minimal}", gotEffort)
	}
	if gotTokens != float64(256) {
		t.Fatalf("max_tokens %#v, want 256", gotTokens)
	}

	// A zero-value client (the shape every existing test and the runtime
	// fakes build) must send NEITHER key.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if json.Unmarshal(body, &req) != nil {
			t.Fatal("json")
		}
		if _, ok := req["reasoning"]; ok {
			t.Fatalf("empty effort still sent reasoning: %s", body)
		}
		if _, ok := req["max_tokens"]; ok {
			t.Fatalf("zero MaxTokens still sent max_tokens: %s", body)
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"{\"heard\":\"hi\",\"answer\":\"yo\"}"}}]}`)
	}))
	defer srv2.Close()
	c2 := &Client{Endpoint: srv2.URL, Token: "tok", HTTP: srv2.Client()}
	if _, err := c2.Hear(context.Background(), "m", "", nil, []byte("wav"), nil); err != nil {
		t.Fatal(err)
	}
}

// R-1's Chat half: the same keys on the non-audio path, and absent when unset.
func TestChatSendsReasoningEffort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if json.Unmarshal(body, &req) != nil {
			t.Fatal("json")
		}
		reasoning, _ := req["reasoning"].(map[string]any)
		if reasoning["effort"] != "low" {
			t.Fatalf("reasoning %#v, want {effort: low}", req["reasoning"])
		}
		if req["max_tokens"] != float64(80) {
			t.Fatalf("max_tokens %#v, want 80", req["max_tokens"])
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client(), ReasoningEffort: " low ", MaxTokens: 80}
	if _, err := c.Chat(context.Background(), "m", []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
		t.Fatal(err)
	}
}

// R-2: Client.Timeout bounds one post; zero Timeout does not.
func TestPostTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Unconditional write, no select on r.Context(): with Timeout
		// cleared the call must succeed however long the handler slept,
		// so the second half below proves zero Timeout does not bound
		// the request. (Selecting on r.Context() would race the write
		// and flake this half.)
		time.Sleep(2 * time.Second)
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"late"}}]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client(), Timeout: 50 * time.Millisecond}
	if _, err := c.Chat(context.Background(), "m", nil, nil); !errors.Is(err, ErrHearTimeout) {
		t.Fatalf("err %v, want ErrHearTimeout", err)
	}
	// Zero Timeout must not bound the request: the caller ctx gets far
	// more headroom than the handler's 2 s sleep, so the response lands
	// and the error is nil (a caller-deadline race would surface as
	// context deadline exceeded).
	c.Timeout = 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.Chat(ctx, "m", nil, nil); err != nil {
		t.Fatalf("no timeout set, got %v", err)
	}
}

// R-10's llm half: the DOMINANT timeout case is a slow BODY, not slow
// headers. A Do-only guard never fires here — the sentinel must come from
// the ReadAll exit.
func TestPostTimeoutBodySlowReturnsSentinel(t *testing.T) {
	bodySent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Flush the headers now; dribble the body past the deadline.
		w.(http.Flusher).Flush()
		close(bodySent)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
		io.WriteString(w, `{"choices":[]}`)
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client(), Timeout: 100 * time.Millisecond}
	_, err := c.Chat(context.Background(), "m", nil, nil)
	if !errors.Is(err, ErrHearTimeout) {
		t.Fatalf("err %v, want ErrHearTimeout from the slow-body exit", err)
	}
	select {
	case <-bodySent:
	default:
		t.Fatal("handler never flushed its headers")
	}
}

// The cancel classification: when the CALLER's ctx is cancelled, post
// keeps the flattened transport error (ErrHearTimeout must not fire) —
// the caller classifies its own cancel via ctx.Err().
func TestPostCallerCancelIsNotTheSentinel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client(), Timeout: 5 * time.Second}
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err := c.Chat(ctx, "m", nil, nil)
	if err == nil || errors.Is(err, ErrHearTimeout) {
		t.Fatalf("err %v, want the caller's cancel, not the sentinel", err)
	}
}
