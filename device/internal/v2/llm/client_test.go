package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
