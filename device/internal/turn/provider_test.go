package turn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExchangeSSEChunks(t *testing.T) {
	a := base64.StdEncoding.EncodeToString([]byte{0x01, 0x00})
	b := base64.StdEncoding.EncodeToString([]byte{0x02, 0x00, 0x03, 0x00})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		if req["stream"] != true {
			t.Fatalf("stream %#v", req["stream"])
		}
		if _, ok := req["temperature"]; ok {
			t.Fatal("temperature should be omitted")
		}
		if _, ok := req["max_tokens"]; ok {
			t.Fatal("max_tokens was sent")
		}
		msgs, _ := req["messages"].([]any)
		if len(msgs) < 2 {
			t.Fatalf("messages %#v", req["messages"])
		}
		last, _ := msgs[len(msgs)-1].(map[string]any)
		parts, _ := last["content"].([]any)
		if len(parts) != 2 {
			t.Fatalf("parts %#v", last["content"])
		}
		p0, _ := parts[0].(map[string]any)
		p1, _ := parts[1].(map[string]any)
		if p0["type"] != "text" || p0["text"] != "Reply in speech." {
			t.Fatalf("text part %#v", p0)
		}
		if p1["type"] != "input_audio" {
			t.Fatalf("audio part %#v", p1)
		}
		audio, _ := p1["input_audio"].(map[string]any)
		if audio["format"] != "wav" || audio["data"] == "" {
			t.Fatalf("input_audio %#v", audio)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"audio\":{\"data\":\""+a+"\",\"transcript\":\"Hel\"}}}]}\n\n")
		io.WriteString(w, "\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"audio\":{\"data\":\""+b+"\",\"transcript\":\"lo\"}}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n")
	}))
	defer srv.Close()

	src, err := exchange(context.Background(), Config{
		SpeechEndpoint: srv.URL + "/v1/chat/completions",
		Model:          "openai/gpt-audio",
		Token:          "tok",
		Voice:          "",
	}, Context{System: DefaultSystem}, WAV([]byte{1, 2}))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var pcm, tr []byte
	for {
		p, piece, err := src.Next()
		pcm = append(pcm, p...)
		tr = append(tr, piece...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(pcm) != string([]byte{0x01, 0x00, 0x02, 0x00, 0x03, 0x00}) {
		t.Fatalf("pcm %x", pcm)
	}
	if string(tr) != "Hello" {
		t.Fatalf("transcript %q", tr)
	}
}

func TestExchangePerChunkBase64(t *testing.T) {
	// Each chunk is valid on its own. Concatenating the base64 strings is not
	// the same bytes, so a single decode of the joined strings would be wrong.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"audio\":{\"data\":\"YQ==\",\"transcript\":\"a\"}}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"audio\":{\"data\":\"Yg==\",\"transcript\":\"b\"}}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n")
	}))
	defer srv.Close()
	src, err := exchange(context.Background(), Config{SpeechEndpoint: srv.URL, Model: "m", Token: "t"}, Context{}, WAV(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var pcm []byte
	var tr string
	for {
		p, piece, err := src.Next()
		pcm = append(pcm, p...)
		tr += piece
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(pcm) != "ab" || tr != "ab" {
		t.Fatalf("pcm %q transcript %q", pcm, tr)
	}
}

func TestExchangeJSONAudio(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte{9, 0, 8, 0})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"audio":{"data":"`+data+`","transcript":"Hi"}}}]}`)
	}))
	defer srv.Close()
	src, err := exchange(context.Background(), Config{SpeechEndpoint: srv.URL, Model: "m", Token: "t"}, Context{}, WAV([]byte{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	pcm, tr, err := src.Next()
	if err != nil {
		t.Fatal(err)
	}
	if string(pcm) != string([]byte{9, 0, 8, 0}) || tr != "Hi" {
		t.Fatalf("pcm %x tr %q", pcm, tr)
	}
	_, _, err = src.Next()
	if err != io.EOF {
		t.Fatalf("second next %v", err)
	}
}

func TestExchange401OmitsToken(t *testing.T) {
	const token = "super-secret-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "Bearer "+token {
			t.Errorf("auth header")
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "bad "+token+" here")
	}))
	defer srv.Close()
	var buf strings.Builder
	prev := logf
	logf = func(format string, args ...any) {
		buf.WriteString(sprintf(format, args...))
	}
	defer func() { logf = prev }()

	_, err := exchange(context.Background(), Config{SpeechEndpoint: srv.URL, Model: "m", Token: token}, Context{}, WAV(nil))
	if err != errBadToken {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(buf.String(), "bad token") {
		t.Fatalf("log %q", buf.String())
	}
	if strings.Contains(buf.String(), token) {
		t.Fatal("token leaked into the log")
	}
}

func TestExchangeTextOnlyIsOneRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"hello"}}]}`)
	}))
	defer srv.Close()
	src, err := exchange(context.Background(), Config{SpeechEndpoint: srv.URL, Model: "text", Token: "t"}, Context{}, WAV([]byte{1, 0}))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, _, err = src.Next()
	if err != errNoAudio {
		t.Fatalf("err %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits %d", hits.Load())
	}
}

func TestEmptyTokenDoesNotDial(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	_, err := exchange(context.Background(), Config{SpeechEndpoint: srv.URL, Model: "m"}, Context{}, WAV(nil))
	if err != errNoToken {
		t.Fatalf("err %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("dialed with an empty token")
	}
}

func TestBadURLDoesNotPanic(t *testing.T) {
	_, err := exchange(context.Background(), Config{SpeechEndpoint: "://not a url", Model: "m", Token: "t"}, Context{}, WAV(nil))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestDefaultsFillEndpoint(t *testing.T) {
	got := applyDefaults(Config{})
	if got.ToolEndpoint != DefaultEndpoint || got.SpeechEndpoint != DefaultSpeechEndpoint || got.Model != DefaultModel || got.System != DefaultSystem {
		t.Fatalf("%+v", got)
	}
	if got.WakeModel != DefaultWake || got.WakeThr != DefaultWakeThr {
		t.Fatalf("wake %+v", got)
	}
	custom := applyDefaults(Config{
		ToolEndpoint:   "https://tool.example/v1/chat/completions",
		SpeechEndpoint: "https://speech.example/v1/audio/speech",
	})
	if custom.ToolEndpoint != "https://tool.example/v1/chat/completions" || custom.SpeechEndpoint != "https://speech.example/v1/audio/speech" {
		t.Fatalf("custom addresses were replaced: %+v", custom)
	}
}

func TestSpeechPosterPostsOnlyToSpeechAddress(t *testing.T) {
	var toolHits, speechHits atomic.Int32
	tool := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		toolHits.Add(1)
	}))
	defer tool.Close()
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		if r.URL.Path != "/api/v1/audio/speech" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"hello"}}]}`)
	}))
	defer speech.Close()
	cfg := Config{
		ToolEndpoint:   tool.URL + "/api/v1/chat/completions",
		SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
		Model:          "m",
		Token:          "t",
	}
	src, err := exchangeSay(context.Background(), cfg, "hello")
	if err != nil {
		t.Fatal(err)
	}
	src.Close()
	src, err = exchange(context.Background(), cfg, Context{}, WAV(nil))
	if err != nil {
		t.Fatal(err)
	}
	src.Close()
	if toolHits.Load() != 0 || speechHits.Load() != 2 {
		t.Fatalf("tool hits %d speech hits %d", toolHits.Load(), speechHits.Load())
	}
}

func sprintf(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}
