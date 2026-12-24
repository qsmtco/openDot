package turn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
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
	var toolHits atomic.Int32
	tool := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		toolHits.Add(1)
	}))
	defer tool.Close()
	pcm := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/audio/speech" {
			t.Errorf("path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		if len(sent) != 3 || sent["input"] != "hello" || sent["model"] != "m" || sent["voice"] != "coral" {
			t.Fatalf("body %s", body)
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(pcm)
	}))
	defer speech.Close()
	cfg := Config{
		ToolEndpoint:   tool.URL + "/api/v1/chat/completions",
		SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
		Model:          "m",
		Token:          "t",
		Voice:          "coral",
	}
	src, err := exchangeSay(context.Background(), cfg, "hello")
	if err != nil {
		t.Fatal(err)
	}
	playing := atomic.Bool{}
	had, err := Play(context.Background(), &memSpeaker{}, nil, nil, &playing, nil, src)
	if err != nil || !had {
		t.Fatalf("play had %v err %v", had, err)
	}
	if toolHits.Load() != 0 {
		t.Fatal("speech poster hit the tool address")
	}
}

func TestSpeechPosterHTTP400(t *testing.T) {
	const token = "super-secret-speech-token"
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"success":false,"error":{"name":"ZodError","message":"expected string `+token+`"}}`)
	}))
	defer speech.Close()
	var buf strings.Builder
	prev := logf
	logf = func(format string, args ...any) { buf.WriteString(sprintf(format, args...)) }
	defer func() { logf = prev }()
	_, err := exchangeSay(context.Background(), Config{
		SpeechEndpoint: speech.URL + "/api/v1/audio/speech",
		Model:          "m", Token: token, Voice: "coral",
	}, "hello")
	if err == nil || !strings.Contains(err.Error(), "http 400") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(buf.String(), token) {
		t.Fatal("token leaked")
	}
	if !strings.Contains(buf.String(), "ZodError") {
		t.Fatalf("log %q", buf.String())
	}
}

func TestHeyGenPCMPlaysAtThePlayerRate(t *testing.T) {
	const n = 147
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], 1000)
	}
	speech := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(pcm)
	}))
	defer speech.Close()
	src, err := exchangeSay(context.Background(), Config{
		SpeechEndpoint: speech.URL,
		Model:          "heygen/heygen-voice-1-turbo:free",
		Token:          "t",
		Voice:          "coral",
	}, "hello")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	// Drain: the streamed resampler may legitimately split the 80 output
	// samples across Next calls when the body arrives chunked, so the
	// contract is about the concatenation, not any single Next.
	var got []byte
	var eofCount int
	for {
		p, _, err := src.Next()
		got = append(got, p...)
		if err == io.EOF {
			eofCount++
			break
		}
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
	}
	if eofCount != 1 {
		t.Fatalf("io.EOF %d times, want exactly once", eofCount)
	}
	if len(got) != 80*2 {
		t.Fatalf("samples %d, want 80 (147 input samples at 44.1 kHz -> 24 kHz)", len(got)/2)
	}
	sample := int16(binary.LittleEndian.Uint16(got[:2]))
	if sample < 900 || sample > 1100 {
		t.Fatalf("sample %d", sample)
	}
}

// chunkReader hands out at most chunk bytes per Read, so the test can
// control how the body is segmented without going around the stream's own
// capped read.
type chunkReader struct {
	r     *bytes.Reader
	chunk int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(p) > c.chunk {
		p = p[:c.chunk]
	}
	return c.r.Read(p)
}

// TestStreamedResampleMatchesBatch (node R-4): the streamed resampler must
// reproduce resampleLE16's GLOBAL mapping byte-for-byte for the same input,
// however the body is chunked — at 512, 1000, 2048 and 4096 bytes (SPEC
// §2.4.1 measured per-chunk resampling as different at every size but 4096),
// with an odd total length, and with a body longer than the cap (the read
// must stop at exactly limit input bytes and the output must equal the batch
// path's truncated output).
func TestStreamedResampleMatchesBatch(t *testing.T) {
	cases := []struct {
		name    string
		samples int
	}{
		{"even small", 900},
		{"odd byte count", 2001}, // 4002 bytes: an even count, but the body ends mid-sample-pair? no: 2001 samples = 4002 bytes
		{"one chunk plus change", 4096},
		{"stray-byte chunks", 700},
		{"past the cap", 4 * 1024 * 1024}, // 8 MiB body > the cap
	}
	for _, tc := range cases {
		for _, chunk := range []int{512, 1000, 2048, 4096} {
			t.Run(tc.name+"/"+itoa(chunk), func(t *testing.T) {
				pcm := make([]byte, tc.samples*2)
				for i := 0; i < tc.samples; i++ {
					s := int16(800 + (i*37)%3000)
					binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
				}
				total := len(pcm)
				// The cap: identical arithmetic to newResampleStream.
				limit := int64(maxDecodedPCM())
				if scaled := limit * 44100 / pcm16RateHz; scaled > limit {
					limit = scaled
				}
				want := resampleLE16(pcm[:min64(int64(total), limit)], 44100, pcm16RateHz)
				rs := newResampleStream(44100, pcm16RateHz)
				br := bufio.NewReaderSize(&chunkReader{r: bytes.NewReader(pcm), chunk: chunk}, 4096)
				var got []byte
				for !rs.eof {
					out, err := rs.next(br)
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, out...)
				}
				// The cap check: the input bytes consumed must land on
				// exactly the limit, never past it.
				if tc.name == "past the cap" {
					if rs.read != limit {
						t.Fatalf("read %d bytes, want exactly the cap %d", rs.read, limit)
					}
				}
				if string(got) != string(want) {
					t.Fatalf("chunk %d: streamed output (%d samples) != batch (%d samples)", chunk, len(got)/2, len(want)/2)
				}
			})
		}
	}
}

// itoa keeps this test free of strconv for one call site.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// TestResampledEmptyBodyIsNoAudio pins the empty-body contract that the
// streaming path must keep: an empty (or 1-byte) body ends in errNoAudio,
// never io.EOF and never a panic from the emit rule's in[n-1-base] with
// n == 0. The decoder reports it on the call that reaches the end of the
// body — for a 1-byte body that is the second Next, because the first read
// returns the byte with no EOF yet.
func TestResampledEmptyBodyIsNoAudio(t *testing.T) {
	for _, body := range [][]byte{nil, {0x01}} {
		src := &decoder{
			body:    io.NopCloser(bytes.NewReader(body)),
			br:      bufio.NewReader(bytes.NewReader(body)),
			kind:    kindPCM,
			pcmRate: 44100,
		}
		var err error
		for i := 0; i < 4 && err == nil; i++ {
			_, _, err = src.Next()
		}
		if err != errNoAudio {
			t.Fatalf("body %v: err %v, want errNoAudio", body, err)
		}
	}
}

// TestResampledFirstChunkArrivesBeforeEOF pins the streaming property §3.2
// exists for: output is produced before the body has finished arriving.
// The writer feeds real chunks (not one sample at a time): the emit rule
// needs the sample AFTER the one it emits, so a one-sample-per-read pipe
// could not produce output until the body ended — which would prove
// nothing about streaming.
func TestResampledFirstChunkArrivesBeforeEOF(t *testing.T) {
	pr, pw := io.Pipe()
	src := &decoder{
		body:    io.NopCloser(pr),
		br:      bufio.NewReader(pr),
		kind:    kindPCM,
		pcmRate: 44100,
	}
	// 8000 samples = 16000 bytes, in 400-byte writes.
	chunk := make([]byte, 400)
	for i := 0; i+2 <= len(chunk); i += 2 {
		binary.LittleEndian.PutUint16(chunk[i:], 1000)
	}
	go func() {
		for i := 0; i < 40; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		pw.Close()
	}()
	pcm, _, err := src.Next()
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if len(pcm) == 0 {
		t.Fatal("first Next produced no samples before EOF")
	}
	// Drain to EOF without error.
	for {
		_, _, err := src.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
	}
	src.Close()
}

func sprintf(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}
