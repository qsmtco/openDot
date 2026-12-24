package turn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/clock"
)

const (
	firstByteTimeout = 25 * time.Second
	streamDeadline   = 70 * time.Second
)

var (
	errNoToken  = errors.New("turn: no token")
	errBadToken = errors.New("turn: bad token")
	errNoAudio  = errors.New("turn: response had no audio")
	errBadAudio = errors.New("turn: audio failed to decode")

	// logf records provider failures. It must not be given the token, the
	// Authorization header, or the request's base64 audio.
	logf = stdLog

	httpClient = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

type requestBody struct {
	Model       string            `json:"model"`
	Modalities  []string          `json:"modalities"`
	Audio       map[string]string `json:"audio"`
	Stream      bool              `json:"stream"`
	Messages    []chatMessage     `json:"messages"`
	Temperature *float64          `json:"temperature,omitempty"`
}

// exchange posts one streaming speech request to cfg.SpeechEndpoint.
// The caller has already applied defaults, so an empty address never reaches
// here as a zero string unless applyDefaults was skipped. An empty token
// returns errNoToken and does not dial. The audio tool request does not use
// this function.
func exchange(ctx context.Context, cfg Config, cx Context, wav []byte) (*decoder, error) {
	if cfg.Token == "" {
		return nil, errNoToken
	}
	if strings.HasPrefix(strings.ToLower(cfg.SpeechEndpoint), "https://") {
		if err := clock.EnsureSynced(ctx, cfg.SpeechEndpoint); err != nil {
			logf("turn: clock sync before tls failed: %v", err)
		}
	}
	voice := cfg.Voice
	if voice == "" {
		voice = DefaultVoice
	}
	payload := requestBody{
		Model:       cfg.Model,
		Modalities:  []string{"text", "audio"},
		Audio:       map[string]string{"voice": voice, "format": "pcm16"},
		Stream:      true,
		Messages:    messages(cx, wav),
		Temperature: cfg.Temperature,
	}
	return postJSON(ctx, cfg, payload)
}

// speechRequest is the body /api/v1/audio/speech accepts. input is the tool
// model's text. model is the speech model. voice is the configured voice.
// Nothing else is sent: the speech URL rejects a chat-completions body.
type speechRequest struct {
	Input string `json:"input"`
	Model string `json:"model"`
	Voice string `json:"voice"`
}

// exchangeSay asks the speech model to speak text exactly. It posts only to
// cfg.SpeechEndpoint. The token is redacted from any logged error, same as exchange.
func exchangeSay(ctx context.Context, cfg Config, text string) (*decoder, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("turn: nothing to say")
	}
	if cfg.Token == "" {
		return nil, errNoToken
	}
	voice := strings.TrimSpace(cfg.Voice)
	if voice == "" {
		voice = DefaultVoice
	}
	return postSpeech(ctx, cfg, speechRequest{Input: text, Model: cfg.Model, Voice: voice})
}

func postJSON(ctx context.Context, cfg Config, payload requestBody) (*decoder, error) {
	if strings.HasPrefix(strings.ToLower(cfg.SpeechEndpoint), "https://") {
		if err := clock.EnsureSynced(ctx, cfg.SpeechEndpoint); err != nil {
			logf("turn: clock sync before tls failed: %v", err)
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	streamCtx, cancel := context.WithTimeout(ctx, streamDeadline)
	headers := make(chan struct{})
	go func() {
		timer := time.NewTimer(firstByteTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-headers:
		case <-streamCtx.Done():
		}
	}()

	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, cfg.SpeechEndpoint, bytes.NewReader(raw))
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)

	resp, err := httpClient.Do(req)
	close(headers)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		redacted := redact(string(snippet), cfg.Token)
		if len(redacted) > 200 {
			redacted = redacted[:200]
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			logf("turn: bad token (http %d) %s", resp.StatusCode, redacted)
			return nil, errBadToken
		}
		logf("turn: http %d: %s", resp.StatusCode, redacted)
		return nil, fmt.Errorf("turn: http %d", resp.StatusCode)
	}

	kind := bodyKind(resp.Header.Get("Content-Type"))
	return &decoder{body: resp.Body, cancel: cancel, br: bufio.NewReaderSize(resp.Body, 64*1024), kind: kind}, nil
}

// postSpeech posts the speech body to cfg.SpeechEndpoint and returns the raw
// pcm16 the endpoint sends back. A JSON body is an error, not audio.
func postSpeech(ctx context.Context, cfg Config, payload speechRequest) (*decoder, error) {
	if strings.HasPrefix(strings.ToLower(cfg.SpeechEndpoint), "https://") {
		if err := clock.EnsureSynced(ctx, cfg.SpeechEndpoint); err != nil {
			logf("turn: clock sync before tls failed: %v", err)
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	streamCtx, cancel := context.WithTimeout(ctx, streamDeadline)
	headers := make(chan struct{})
	go func() {
		timer := time.NewTimer(firstByteTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-headers:
		case <-streamCtx.Done():
		}
	}()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, cfg.SpeechEndpoint, bytes.NewReader(raw))
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := httpClient.Do(req)
	close(headers)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		redacted := redact(string(snippet), cfg.Token)
		if len(redacted) > 200 {
			redacted = redacted[:200]
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			logf("turn: bad token (http %d) %s", resp.StatusCode, redacted)
			return nil, errBadToken
		}
		logf("turn: http %d: %s", resp.StatusCode, redacted)
		return nil, fmt.Errorf("turn: http %d", resp.StatusCode)
	}
	if speechJSON(resp.Header.Get("Content-Type")) {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		redacted := redact(string(snippet), cfg.Token)
		if len(redacted) > 200 {
			redacted = redacted[:200]
		}
		logf("turn: speech json: %s", redacted)
		return nil, errors.New("turn: speech response was not audio")
	}
	return &decoder{
		body: resp.Body, cancel: cancel,
		br: bufio.NewReaderSize(resp.Body, 64*1024), kind: kindPCM,
		pcmRate: speechRateHz(payload.Model),
		ctype:   resp.Header.Get("Content-Type"),
	}, nil
}

func speechJSON(ctype string) bool {
	c := strings.ToLower(ctype)
	return strings.Contains(c, "application/json") || strings.Contains(c, "text/")
}

// speechRateHz is the pcm rate /api/v1/audio/speech returns for this model.
// HeyGen Voice is 44.1 kHz mono. Everything else we play is the 24 kHz pcm
// the speaker path already resamples to 48 kHz.
func speechRateHz(model string) int {
	if strings.Contains(strings.ToLower(model), "heygen/") {
		return 44100
	}
	return pcm16RateHz
}

func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}

const (
	kindUnknown = 0
	kindSSE     = 1
	kindJSON    = 2
	kindPCM     = 3
)

func bodyKind(ctype string) int {
	if strings.Contains(strings.ToLower(ctype), "text/event-stream") {
		return kindSSE
	}
	if strings.Contains(strings.ToLower(ctype), "application/json") {
		return kindJSON
	}
	return kindUnknown
}

// decoder yields pcm16 chunks. Next returns io.EOF after a reply that
// contained audio. A 200 with no decoded audio is errNoAudio.
type decoder struct {
	body     io.ReadCloser
	cancel   context.CancelFunc
	br       *bufio.Reader
	kind     int
	pcmRate  int
	ctype    string
	prefetch string
	done     bool
	sawAudio bool
	audioN   int
	badN     int
	closed   bool
	rs       *resampleStream // the streamed 44.1 kHz resampler, built lazily
}

func (d *decoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	err := d.body.Close()
	if d.cancel != nil {
		d.cancel()
	}
	return err
}

func (d *decoder) Next() ([]byte, string, error) {
	if d.done {
		return nil, "", io.EOF
	}
	if d.kind == kindUnknown {
		if err := d.detect(); err != nil {
			d.done = true
			return nil, "", err
		}
	}
	if d.kind == kindPCM {
		return d.readPCM()
	}
	if d.kind == kindJSON {
		return d.readJSON()
	}
	return d.readSSE()
}

func (d *decoder) readPCM() ([]byte, string, error) {
	if d.pcmRate != 0 && d.pcmRate != pcm16RateHz {
		return d.readResampled()
	}
	buf := make([]byte, 32*1024)
	n, err := d.br.Read(buf)
	if n > 0 {
		d.sawAudio = true
		if err == io.EOF {
			d.done = true
		}
		return buf[:n], "", nil
	}
	return d.finish(err)
}

// readResampled is the streaming resampler: readResampled used to
// io.ReadAll the whole body before the first sample left, which is the
// buffered-TTS latency this file exists to remove. The output must stay
// byte-identical to the batch path (resampleLE16 over the whole body), so
// the resampleStream carries the GLOBAL output index and input base across
// calls — per-chunk resampling produces different bytes (measured, SPEC
// §2.4.1). d.done is set only when the stream has ended, and the next Next
// returns io.EOF; an empty or 1-byte body returns errNoAudio, never io.EOF
// and never a panic.
func (d *decoder) readResampled() ([]byte, string, error) {
	if d.rs == nil {
		d.rs = newResampleStream(d.pcmRate, pcm16RateHz)
	}
	pcm, err := d.rs.next(d.br)
	if err != nil {
		d.done = true
		return nil, "", err
	}
	if len(pcm) > 0 {
		d.sawAudio = true
	}
	if d.rs.eof && len(pcm) == 0 {
		d.done = true
		if d.rs.out == 0 {
			return nil, "", errNoAudio
		}
		return nil, "", io.EOF
	}
	return pcm, "", nil
}

// resampleStream reproduces resampleLE16's GLOBAL index mapping one read at a
// time. It is not a per-chunk resample: output sample i is a function of
// input samples int(i*from/to) and int(i*from/to)+1 counted from the start of
// the body, so the stream must carry a global output index and a global input
// base. Per-chunk resampling produces different bytes (measured, SPEC §2.4.1).
type resampleStream struct {
	from, to int
	base     int64   // global index of in[0]
	in       []int16 // input samples read but not yet consumed by an output
	odd      byte    // a stray byte carried to the next read
	hasOdd   bool
	read     int64 // input BYTES read so far, for the cap
	limit    int64 // input-byte cap, identical to the batch path's arithmetic
	out      int64 // output samples emitted so far (the global i)
	eof      bool
}

func newResampleStream(from, to int) *resampleStream {
	limit := int64(maxDecodedPCM())
	if from > pcm16RateHz && limit > 0 {
		if scaled := limit * int64(from) / int64(pcm16RateHz); scaled > limit {
			limit = scaled
		}
	}
	return &resampleStream{from: from, to: to, limit: limit}
}

// next returns the output that became decodable since the last call: it
// reads at most one chunk (and never past limit-read bytes, so read lands
// exactly on the cap), then runs the emit rule. The rule is the batch
// computation applied incrementally: output i is emitted when i is inside
// outN(n) for the input seen SO FAR — conservative, because more input can
// only raise outN — and, before EOF, only when its partner sample j+1 has
// arrived. At EOF the clamp branch copies the last input sample exactly as
// resampleLE16 does. An empty body emits nothing: the decoder turns that
// into errNoAudio before the clamp could ever index in[-1].
func (r *resampleStream) next(br *bufio.Reader) ([]byte, error) {
	if !r.eof {
		if err := r.fill(br); err != nil {
			return nil, err
		}
	}
	return r.emit()
}

// fill reads once, capped at limit-read so the truncation lands on exactly
// limit input bytes the way io.LimitReader did. eof is set by io.EOF or by
// reaching the cap; a trailing odd byte is dropped there, matching the
// batch path's raw[:len(raw)-1].
func (r *resampleStream) fill(br *bufio.Reader) error {
	room := r.limit - r.read
	if room <= 0 {
		r.eof = true // the cap truncates: no more input, same as LimitReader
		return nil
	}
	if room > 32*1024 {
		room = 32 * 1024
	}
	buf := make([]byte, room)
	n, err := br.Read(buf)
	if n > 0 {
		r.read += int64(n)
		r.appendBytes(buf[:n])
	}
	if err == io.EOF {
		r.eof = true
		return nil
	}
	if err != nil {
		return err
	}
	if r.read >= r.limit {
		r.eof = true
	}
	return nil
}

// appendBytes joins a carried odd byte, drops a new trailing one, and
// decodes whole samples onto the global input buffer.
func (r *resampleStream) appendBytes(b []byte) {
	if r.hasOdd && len(b) > 0 {
		b = append([]byte{r.odd}, b...)
		r.hasOdd = false
	}
	if len(b)%2 == 1 {
		r.odd = b[len(b)-1]
		r.hasOdd = true
		b = b[:len(b)-1]
	}
	for i := 0; i+2 <= len(b); i += 2 {
		r.in = append(r.in, int16(binary.LittleEndian.Uint16(b[i:])))
	}
}

func (r *resampleStream) emit() ([]byte, error) {
	var out []byte
	for {
		i := r.out
		n := r.base + int64(len(r.in))
		outN := n * int64(r.to) / int64(r.from)
		if outN < 1 {
			outN = 1
		}
		if i >= outN {
			break
		}
		pos := float64(i) * float64(r.from) / float64(r.to)
		j := int64(pos)
		if j >= n-1 {
			if !r.eof {
				break // the sample the clamp would copy has not arrived
			}
			if n <= 0 {
				break // an empty body: never index in[-1]
			}
			out = putI16(out, r.in[n-1-r.base])
		} else {
			if !r.eof && j+1 >= n {
				break // the partner sample has not arrived; wait for it
			}
			frac := pos - float64(j)
			out = putI16(out, sampleI16(r.in[j-r.base], r.in[j+1-r.base], frac))
		}
		r.out++
	}
	// Output indexes only grow, so everything before the next output's
	// lower partner is consumed. Trimming keeps `in` bounded on long bodies;
	// base keeps the global indices intact.
	if j := int64(float64(r.out) * float64(r.from) / float64(r.to)); j > r.base {
		drop := j - r.base
		if drop > int64(len(r.in)) {
			drop = int64(len(r.in))
		}
		r.in = r.in[drop:]
		r.base += drop
	}
	return out, nil
}

// resampleLE16 converts little-endian pcm16 from one rate to another.
// A matching rate is returned unchanged. The player then upsamples 24 kHz to 48 kHz.
func resampleLE16(pcm []byte, from, to int) []byte {
	if from <= 0 || to <= 0 || from == to || len(pcm) < 2 {
		return pcm
	}
	n := len(pcm) / 2
	outN := int(int64(n) * int64(to) / int64(from))
	if outN < 1 {
		outN = 1
	}
	out := make([]byte, outN*2)
	for i := 0; i < outN; i++ {
		pos := float64(i) * float64(from) / float64(to)
		j := int(pos)
		if j >= n-1 {
			copy(out[i*2:(i+1)*2], pcm[(n-1)*2:(n)*2])
			continue
		}
		frac := pos - float64(j)
		a := int16(binary.LittleEndian.Uint16(pcm[j*2:]))
		b := int16(binary.LittleEndian.Uint16(pcm[(j+1)*2:]))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(sampleI16(a, b, frac)))
	}
	return out
}

// sampleI16 interpolates one output sample between a and b at frac, with the
// rounding/clamping resampleLE16 has always used. Factored out so the
// streaming path (resampleStream) cannot drift from the batch path: both call
// this one function for the arithmetic.
func sampleI16(a, b int16, frac float64) int16 {
	v := float64(a) + (float64(b)-float64(a))*frac
	return clampI16(v)
}

func clampI16(v float64) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(math.Round(v))
}

func (d *decoder) detect() error {
	for {
		line, err := d.br.ReadString('\n')
		trim := strings.TrimSpace(line)
		if trim != "" {
			if strings.HasPrefix(trim, "data: ") {
				d.kind = kindSSE
				d.prefetch = trim
				return nil
			}
			rest, _ := io.ReadAll(d.br)
			d.prefetch = string(append([]byte(line), rest...))
			d.kind = kindJSON
			return nil
		}
		if err != nil {
			d.kind = kindJSON
			return errNoAudio
		}
	}
}

func (d *decoder) readJSON() ([]byte, string, error) {
	d.done = true
	var raw []byte
	var err error
	if d.prefetch != "" {
		raw = []byte(d.prefetch)
	} else {
		raw, err = io.ReadAll(d.br)
		if err != nil {
			return nil, "", err
		}
	}
	pcm, tr, perr := parseJSONAudio(raw)
	if perr != nil {
		return nil, tr, perr
	}
	d.sawAudio = true
	return pcm, tr, nil
}

func (d *decoder) readSSE() ([]byte, string, error) {
	for {
		var trim string
		if d.prefetch != "" {
			trim = d.prefetch
			d.prefetch = ""
		} else {
			line, err := d.br.ReadString('\n')
			trim = strings.TrimSpace(line)
			if trim == "" || !strings.HasPrefix(trim, "data: ") {
				if err != nil {
					return d.finish(err)
				}
				continue
			}
		}
		payload := strings.TrimPrefix(trim, "data: ")
		if payload == "[DONE]" {
			return d.finish(io.EOF)
		}
		pcm, tr, perr := parseSSEData(payload)
		if perr == errSkipLine {
			continue
		}
		if perr == errBadChunk {
			d.audioN++
			d.badN++
			continue
		}
		if perr != nil {
			d.done = true
			return nil, "", perr
		}
		if len(pcm) > 0 {
			d.audioN++
			d.sawAudio = true
		}
		if len(pcm) == 0 && tr == "" {
			continue
		}
		return pcm, tr, nil
	}
}

func (d *decoder) finish(err error) ([]byte, string, error) {
	d.done = true
	if d.audioN > 0 && d.badN == d.audioN {
		return nil, "", errBadAudio
	}
	if !d.sawAudio {
		return nil, "", errNoAudio
	}
	if err == nil || errors.Is(err, io.EOF) {
		return nil, "", io.EOF
	}
	return nil, "", err
}

var (
	errSkipLine = errors.New("skip")
	errBadChunk = errors.New("bad chunk")
)

type envelope struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			Audio   struct {
				Data       string `json:"data"`
				Transcript string `json:"transcript"`
			} `json:"audio"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
			Audio   struct {
				Data       string `json:"data"`
				Transcript string `json:"transcript"`
			} `json:"audio"`
		} `json:"message"`
	} `json:"choices"`
}

func parseSSEData(payload string) ([]byte, string, error) {
	var env envelope
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, "", errSkipLine
	}
	if len(env.Choices) == 0 {
		return nil, "", errSkipLine
	}
	a := env.Choices[0].Delta.Audio
	if a.Data == "" && a.Transcript == "" {
		return nil, "", errSkipLine
	}
	if a.Data == "" {
		return nil, a.Transcript, nil
	}
	pcm, err := base64.StdEncoding.DecodeString(a.Data)
	if err != nil {
		return nil, a.Transcript, errBadChunk
	}
	return pcm, a.Transcript, nil
}

func parseJSONAudio(raw []byte) ([]byte, string, error) {
	var env envelope
	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		return nil, "", err
	}
	if len(env.Choices) == 0 {
		return nil, "", errNoAudio
	}
	msg := env.Choices[0].Message
	if msg.Audio.Data == "" {
		return nil, msg.Audio.Transcript, errNoAudio
	}
	pcm, err := base64.StdEncoding.DecodeString(msg.Audio.Data)
	if err != nil {
		return nil, msg.Audio.Transcript, errBadAudio
	}
	return pcm, msg.Audio.Transcript, nil
}
