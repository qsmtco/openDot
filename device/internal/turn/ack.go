package turn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/wilbowes/EchoMuse/internal/clock"
)

const (
	decisionURLDefault = "https://openrouter.ai/api/alpha/decisions"
	ackDirDefault      = "/data/opendot/ack"
)

// decisionURL is the alpha decisions endpoint. Tests point it at a local server.
var decisionURL = decisionURLDefault

// ackDir is where the cached clips live. Tests use a temp directory.
var ackDir = ackDirDefault

var ackBuildMu sync.Mutex

type ackManifest struct {
	Model  string `json:"model"`
	Voice  string `json:"voice"`
	Task   string `json:"task"`
	Lookup string `json:"lookup"`
	Greet  string `json:"greet"`
	Rate   int    `json:"rate"`
}

func bakeAck() ackManifest {
	return ackManifest{
		Model: DefaultModel, Voice: DefaultVoice,
		Task: AckTaskPhrase, Lookup: AckLookupPhrase, Greet: AckGreetPhrase, Rate: pcm16RateHz,
	}
}

func clipIdentity(cfg Config) ackManifest {
	cfg = applyDefaults(cfg)
	return ackManifest{
		Model: cfg.Model, Voice: cfg.Voice,
		Task: strings.TrimSpace(cfg.AckTask), Lookup: strings.TrimSpace(cfg.AckLookup),
		Greet: AckGreetPhrase,
		Rate:  pcm16RateHz,
	}
}

func decisionModel(cfg Config) string {
	id := strings.TrimSpace(cfg.DecisionModel)
	if id == "" {
		return AckTurboModel
	}
	return id
}

// ackClipLabel is the clip to play, or "" to say nothing.
// A unique task or lookup winner plays. There is no confidence floor.
func ackClipLabel(model, choice string, tie bool) string {
	if tie || choice == "" || choice == "none" {
		return ""
	}
	if model != AckTurboModel {
		return ""
	}
	if choice != "task" && choice != "lookup" {
		return ""
	}
	return choice
}

type ackChoice struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    *float64           `json:"confidence,omitempty"`
}

type ackProbs struct {
	task   float64
	lookup float64
	none   float64
}

func parseAckChoice(body []byte) (choice string, probs ackProbs, tie bool, err error) {
	var env struct {
		Answers struct {
			Ack *ackChoice `json:"ack"`
		} `json:"answers"`
	}
	if json.Unmarshal(body, &env) != nil || env.Answers.Ack == nil {
		return "", ackProbs{}, false, errors.New("turn: ack response shape")
	}
	ack := env.Answers.Ack
	if ack.Type != "choice" {
		return "", ackProbs{}, false, errors.New("turn: ack response shape")
	}
	switch ack.Choice {
	case "task", "lookup", "none":
	default:
		return "", ackProbs{}, false, errors.New("turn: ack response shape")
	}
	keys := []string{"task", "lookup", "none"}
	var sum float64
	for _, k := range keys {
		v, ok := ack.Probabilities[k]
		if !ok || math.IsNaN(v) || v < 0 {
			return "", ackProbs{}, false, errors.New("turn: ack response shape")
		}
		sum += v
	}
	if sum < 0.99 || sum > 1.01 {
		return "", ackProbs{}, false, errors.New("turn: ack response shape")
	}
	best, bestP := "", -1.0
	for _, k := range keys {
		v := ack.Probabilities[k]
		if v > bestP {
			best, bestP = k, v
			tie = false
		} else if v == bestP {
			tie = true
		}
	}
	probs = ackProbs{task: ack.Probabilities["task"], lookup: ack.Probabilities["lookup"], none: ack.Probabilities["none"]}
	if tie {
		return "", probs, true, nil
	}
	if ack.Choice != best {
		return "", ackProbs{}, false, errors.New("turn: ack response shape")
	}
	return ack.Choice, probs, false, nil
}

func postDecision(ctx context.Context, cfg Config, wav []byte) (string, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return "", errNoToken
	}
	if strings.HasPrefix(strings.ToLower(decisionURL), "https://") {
		if err := clock.EnsureSynced(ctx, decisionURL); err != nil {
			logf("turn: clock sync before tls failed: %v", err)
		}
	}
	payload := map[string]any{
		"model": decisionModel(cfg),
		"state": []any{
			map[string]any{
				"type": "input_audio",
				"input_audio": map[string]string{
					"data":   base64.StdEncoding.EncodeToString(wav),
					"format": "wav",
				},
			},
		},
		"questions": map[string]any{
			"ack": map[string]any{
				"type":         "choice",
				"instructions": "Pick one label for this utterance.",
				"criteria": map[string]string{
					"task":   "The person asks for an action or a tool.",
					"lookup": "The person asks for a search or a check.",
					"none":   "A greeting, a later question, or a short question that needs no tool.",
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, decisionURL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("turn: ack: " + redact(err.Error(), cfg.Token))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := redact(string(body), cfg.Token)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		logf("turn: ack http %d: %s", resp.StatusCode, snippet)
		return "", errors.New("turn: ack http")
	}
	choice, probs, tie, err := parseAckChoice(body)
	if err != nil {
		return "", err
	}
	logged := choice
	if tie {
		logged = "tie"
	}
	logf("turn: ack decision choice=%s task=%g lookup=%g none=%g", logged, probs.task, probs.lookup, probs.none)
	return ackClipLabel(decisionModel(cfg), choice, tie), nil
}

type ackGate struct {
	mu      sync.Mutex
	skip    bool
	started bool
	done    chan struct{}
}

func newAckGate() *ackGate {
	return &ackGate{done: make(chan struct{})}
}

func (g *ackGate) beginClip() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.skip {
		return false
	}
	g.started = true
	return true
}

func (g *ackGate) skipAndWait(ctx context.Context) {
	g.mu.Lock()
	g.skip = true
	started := g.started
	g.mu.Unlock()
	if !started {
		return
	}
	select {
	case <-g.done:
	case <-ctx.Done():
	}
}

func (g *ackGate) finishClip() {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.done:
	default:
		close(g.done)
	}
}

func (s *session) runAck(ctx context.Context, cfg Config, wav []byte, gate *ackGate) {
	label, err := postDecision(ctx, cfg, wav)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		logf("turn: ack: %v", err)
		return
	}
	if label == "" || s.endReq.Load() {
		return
	}
	pcm, err := loadAckPCM(cfg, label)
	if err != nil || len(pcm) == 0 {
		return
	}
	if !gate.beginClip() {
		return
	}
	defer gate.finishClip()
	if err := s.playPCM(ctx, pcm); err != nil && ctx.Err() == nil {
		logf("turn: ack clip: %v", err)
	}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (s *session) playPCM(ctx context.Context, pcm []byte) error {
	src := &decoder{
		body:    io.NopCloser(bytes.NewReader(nil)),
		br:      bufio.NewReader(ctxReader{ctx: ctx, r: bytes.NewReader(pcm)}),
		kind:    kindPCM,
		pcmRate: pcm16RateHz,
	}
	_, err := Play(s.spk, nil, s.ring, &s.playing, nil, src)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
