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

func (d *decoder) readResampled() ([]byte, string, error) {
	d.done = true
	limit := maxDecodedPCM()
	if d.pcmRate > pcm16RateHz && limit > 0 {
		scaled := int(int64(limit) * int64(d.pcmRate) / int64(pcm16RateHz))
		if scaled > limit {
			limit = scaled
		}
	}
	raw, err := io.ReadAll(io.LimitReader(d.br, int64(limit)))
	if err != nil {
		return nil, "", err
	}
	if len(raw)%2 == 1 {
		raw = raw[:len(raw)-1]
	}
	if len(raw) == 0 {
		return nil, "", errNoAudio
	}
	pcm := resampleLE16(raw, d.pcmRate, pcm16RateHz)
	if len(pcm) == 0 {
		return nil, "", errNoAudio
	}
	d.sawAudio = true
	return pcm, "", nil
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
		v := float64(a) + (float64(b)-float64(a))*frac
		binary.LittleEndian.PutUint16(out[i*2:], uint16(clampI16(v)))
	}
	return out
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
