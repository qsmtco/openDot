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

// decisionModelWorks reports whether the model can serve the decision POST
// at all: it must read an input_audio state part, and it must serve the
// ack question's choice type. Every audio-capable decision model today
// also serves noul, so this one list covers the POST and the for_me
// question. The list is deliberately a subset: a capability the adapter
// lacks fails the WHOLE request with a 400, which would kill the ack
// question too. runAck checks it first and returns without posting.
func decisionModelWorks(model string) bool {
	switch model {
	case "heygen/heygen-decision-1-turbo", "heygen/heygen-decision-1",
		"google/gemini-decision-1", "google/gemini-decision-2",
		"cloudflare/clef-omni":
		return true
	}
	return false
}

// ackSpec is one offered label: its key, the criterion sent to the model,
// and the phrase whose spoken clip acknowledges it.
type ackSpec struct{ key, criterion, phrase string }

// ackSpecs is the single source of truth for the offered labels, in
// criteria order. "none" (say nothing) is added by ackLabels and
// ackCriteria; it is not a row here.
func ackSpecs(cfg Config) []ackSpec {
	out := []ackSpec{
		{"task", "The person asks for an action or a tool.", AckTaskPhrase},
		{"lookup", "The person asks for a search or a check.", AckLookupPhrase},
		{"memory", "The person asks what you remember, or about something said before.", AckMemoryPhrase},
		{"confirm", "The person answers a question you asked, or says yes or no.", AckConfirmPhrase},
	}
	if cfg.AckFastPath {
		out = append(out,
			ackSpec{"thanks", "The person thanks you or acknowledges your reply.", AckThanksPhrase},
			ackSpec{"bye", "The person says goodbye or ends the conversation.", AckByePhrase})
	}
	return out
}

// ackLabels is the accepted winner set, derived from ackSpecs. "none" is
// accepted too but is not listed: it is the silent outcome.
func ackLabels(cfg Config) []string {
	specs := ackSpecs(cfg)
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.key
	}
	return out
}

// ackCriteria is the question's criteria map: every ackSpecs key plus the
// "none" row. Derived from ackSpecs, never written out a second time.
func ackCriteria(cfg Config) map[string]string {
	out := make(map[string]string)
	for _, s := range ackSpecs(cfg) {
		out[s.key] = s.criterion
	}
	out["none"] = "A greeting, a later question, or a short question that needs no tool."
	return out
}

// ackPhrase is the phrase for a label, or "" when that label has no clip.
// It is a static label->phrase lookup over the six clipped labels (task,
// lookup, memory, confirm, thanks, bye) and does NOT depend on
// AckFastPath: the thanks/bye clips are built with the switch off, so
// their phrase must be readable with it off too. This is what
// EnsureLabels writes into labels.json.
func ackPhrase(cfg Config, label string) string {
	switch label {
	case "task":
		return AckTaskPhrase
	case "lookup":
		return AckLookupPhrase
	case "memory":
		return AckMemoryPhrase
	case "confirm":
		return AckConfirmPhrase
	case "thanks":
		return AckThanksPhrase
	case "bye":
		return AckByePhrase
	}
	return ""
}

// ackClipLabel is the clip to play, or "" to say nothing. A unique
// task/lookup/memory/confirm winner plays; none, thanks and bye never
// play as a bare ack (thanks/bye are the fast path's, phase 2). There is
// no confidence floor.
func ackClipLabel(model, choice string, tie bool) string {
	if tie || choice == "" || choice == "none" {
		return ""
	}
	if model != AckTurboModel {
		return ""
	}
	switch choice {
	case "task", "lookup", "memory", "confirm":
		return choice
	}
	return ""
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

type ackResult struct {
	choice   string             // winner; "" on a tie or a refused ack
	probs    map[string]float64 // as sent, unknown keys excluded
	tie      bool
	forMe    float64
	hasForMe bool
}

// fastMinForMe is the side-talk threshold: a for_me probability below it
// means the utterance was not addressed to the assistant (3.4).
const fastMinForMe = 0.10

// acksSkip reports whether the decision result says the utterance was
// side talk: for_me present and below fastMinForMe. A refusal or a
// missing for_me never skips.
func acksSkip(r ackResult) bool { return r.hasForMe && r.forMe < fastMinForMe }

// Fast-path thresholds (3.2). A wrong fast claim cancels the tool model
// and ends the turn, so both floors must hold: they bind in different
// regions (p=0.89 with runner-up 0.02 fails the floor; p=0.90 with
// runner-up 0.10 fails the margin).
const (
	fastMinProb   = 0.90
	fastMinMargin = 0.85
)

// ackFastConfident reports whether a thanks/bye result is confident
// enough to claim the turn: the turbo (calibrated) model, no tie, the
// winner at or above fastMinProb, and a margin over the runner-up —
// the highest probability among every key of r.probs other than the
// choice, none included — of at least fastMinMargin. The threshold is
// on the calibrated probabilities, never on the confidence field.
func ackFastConfident(cfg Config, r ackResult) bool {
	if decisionModel(cfg) != AckTurboModel || r.tie {
		return false
	}
	p := r.probs[r.choice]
	if p < fastMinProb {
		return false
	}
	runnerUp := 0.0
	for k, v := range r.probs {
		if k != r.choice && v > runnerUp {
			runnerUp = v
		}
	}
	return p-runnerUp >= fastMinMargin
}

func ackAnswerAck(body []byte) (*ackChoice, error) {
	var env struct {
		Answers struct {
			Ack *ackChoice `json:"ack"`
		} `json:"answers"`
	}
	if json.Unmarshal(body, &env) != nil || env.Answers.Ack == nil || env.Answers.Ack.Type != "choice" {
		return nil, errors.New("turn: ack response shape")
	}
	return env.Answers.Ack, nil
}

// parseAckResult is the new parser and the only one on the request path:
// runAck (via postDecision) calls it with ackLabels(cfg), exactly the
// label set the server was asked about. One key set is used by rules 4-6:
// the union of {task, lookup, none} and allowed, each key counted once.
// The sum runs over that set's present keys, and the winner is the unique
// highest of that set's present keys — an unknown key is ignored even if
// its probability is higher. A tie yields choice == "" (not an error).
// answers.for_me, when present with type "noul" and a number in 0..1, sets
// forMe/hasForMe; any other shape leaves hasForMe false, never an error.
func parseAckResult(body []byte, allowed []string) (ackResult, error) {
	ack, err := ackAnswerAck(body)
	if err != nil {
		return ackResult{}, err
	}
	// Rule 2: numeric, non-negative task/lookup/none. A missing or
	// non-numeric value decodes as absent/0 here; the old parser required
	// presence, so check presence for the three base keys explicitly.
	for _, k := range []string{"task", "lookup", "none"} {
		v, ok := ack.Probabilities[k]
		if !ok || math.IsNaN(v) || v < 0 {
			return ackResult{}, errors.New("turn: ack response shape")
		}
	}
	// Rule 4: the union key set, each key counted once.
	keySet := map[string]bool{"task": true, "lookup": true, "none": true}
	for _, k := range allowed {
		keySet[k] = true
	}
	probs := make(map[string]float64, len(keySet))
	var sum float64
	for k := range keySet {
		if v, ok := ack.Probabilities[k]; ok {
			if math.IsNaN(v) || v < 0 {
				return ackResult{}, errors.New("turn: ack response shape")
			}
			probs[k] = v
			sum += v
		}
	}
	if sum < 0.99 || sum > 1.01 {
		return ackResult{}, errors.New("turn: ack response shape")
	}
	// Rule 5: choice is in keys.
	if !keySet[ack.Choice] {
		return ackResult{}, errors.New("turn: ack response shape")
	}
	// Rule 6: winner is the unique highest of the present keys.
	best, bestP, tie := "", -1.0, false
	for k, v := range probs {
		switch {
		case v > bestP:
			best, bestP, tie = k, v, false
		case v == bestP:
			tie = true
		}
	}
	res := ackResult{probs: probs, tie: tie}
	// Rule 7: for_me is best-effort, never an error.
	var env struct {
		Answers struct {
			ForMe *struct {
				Type string   `json:"type"`
				Noul *float64 `json:"noul"`
			} `json:"for_me"`
		} `json:"answers"`
	}
	if json.Unmarshal(body, &env) == nil && env.Answers.ForMe != nil &&
		env.Answers.ForMe.Type == "noul" && env.Answers.ForMe.Noul != nil &&
		*env.Answers.ForMe.Noul >= 0 && *env.Answers.ForMe.Noul <= 1 {
		res.forMe, res.hasForMe = *env.Answers.ForMe.Noul, true
	}
	if tie {
		return res, nil
	}
	if ack.Choice != best {
		return ackResult{}, errors.New("turn: ack response shape")
	}
	res.choice = ack.Choice
	return res, nil
}

// parseAckChoice is the original three-key parser. It is kept unchanged
// for the shipped tests and is NOT on the request path: allowed must
// match the criteria the server was asked about, and the request now
// offers more than task/lookup/none. A wrapper pinning allowed to
// {task,lookup} would compute the sum over only part of the distribution.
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

func postDecision(ctx context.Context, cfg Config, wav []byte) (ackResult, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return ackResult{}, errNoToken
	}
	if strings.HasPrefix(strings.ToLower(decisionURL), "https://") {
		if err := clock.EnsureSynced(ctx, decisionURL); err != nil {
			logf("turn: clock sync before tls failed: %v", err)
		}
	}
	questions := map[string]any{
		"ack": map[string]any{
			"type":         "choice",
			"instructions": "Pick one label for this utterance.",
			"criteria":     ackCriteria(cfg),
		},
	}
	// The for_me question rides the SAME POST (3.4) — no extra request.
	// runAck has already gated on decisionModelWorks, so the POST is only
	// made for a model that can serve it; the works check is repeated
	// here so postDecision stays correct standalone.
	if cfg.AckSideTalk && decisionModelWorks(decisionModel(cfg)) {
		questions["for_me"] = map[string]any{
			"type":         "noul",
			"instructions": "Is this utterance addressed to the assistant?",
			"criteria": map[string]string{
				"true":  "The person is speaking to the assistant.",
				"false": "Side talk, or speech addressed to someone else.",
			},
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
		"questions": questions,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ackResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, decisionURL, bytes.NewReader(raw))
	if err != nil {
		return ackResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ackResult{}, ctx.Err()
		}
		return ackResult{}, errors.New("turn: ack: " + redact(err.Error(), cfg.Token))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := redact(string(body), cfg.Token)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		logf("turn: ack http %d: %s", resp.StatusCode, snippet)
		return ackResult{}, errors.New("turn: ack http")
	}
	res, err := parseAckResult(body, ackLabels(cfg))
	if err != nil {
		return ackResult{}, err
	}
	logged := res.choice
	if res.tie {
		logged = "tie"
	}
	logf("turn: ack decision choice=%s task=%g lookup=%g none=%g", logged, res.probs["task"], res.probs["lookup"], res.probs["none"])
	// Raw choice: "none" is returned as "none" (the old code returned ""
	// for none and for any non-turbo model; runAck now maps via
	// ackClipLabel).
	return res, nil
}

// Claim kinds (3.2). claimClip ends the turn with a played clip (the
// fast path, phase 5); claimSkip ends it silently (side talk, 3.4).
const (
	claimClip = "clip"
	claimSkip = "skip"
)

type ackGate struct {
	mu      sync.Mutex
	skip    bool
	started bool
	done    chan struct{}

	// Claim state (3.2). answered is set by answerReturned: from then
	// on no claim is possible. A claim already made survives
	// answerReturned, so claimed() stays true and respond still takes
	// the claimed branch when Decide returns the claim's cancel.
	answered  bool
	kind      string
	end       bool
	claimMade bool
}

func newAckGate() *ackGate {
	return &ackGate{done: make(chan struct{})}
}

// answerReturned marks that Decide has returned: from here no claim is
// possible. It never clears a claim already made.
func (g *ackGate) answerReturned() {
	g.mu.Lock()
	g.answered = true
	g.skip = true
	g.mu.Unlock()
}

// claimed reports whether runAck claimed the turn (fast clip or skip).
func (g *ackGate) claimed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.claimMade
}

// claimKind is the kind of the claim made, or "" when unclaimed.
func (g *ackGate) claimKind() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.kind
}

// claimEnd reports whether the claim ends the session (bye), false when
// unclaimed.
func (g *ackGate) claimEnd() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.end
}

// claim records the turn-ending decision. It returns false when the
// answer already returned (skip set), when a clip already started, when
// answerReturned was called, or when busy reports a tool already
// started. busy is consulted INSIDE claim, under the gate's mutex, so
// the busy check and the claim are atomic with each other: a tool
// cannot start between them. busy nil means "not busy". For claimClip
// it sets started, so skipAndWait waits for the fast clip.
func (g *ackGate) claim(kind string, end bool, busy func() bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.skip || g.started || g.answered {
		return false
	}
	if busy != nil && busy() {
		return false
	}
	g.claimMade = true
	g.kind = kind
	g.end = end
	if kind == claimClip {
		g.started = true
	}
	return true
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

// runAck runs on its own goroutine from respond. The decision POST and
// the prefetch run on postCtx (cancelled when the answer is ready or by
// a claim); playback runs on playCtx, so a claim's cancel of the tool
// model never cuts a clip that has already started (3.2).
func (s *session) runAck(postCtx, playCtx context.Context, cfg Config, wav []byte, gate *ackGate, cancelDecide context.CancelFunc) {
	if !decisionModelWorks(decisionModel(cfg)) {
		logf("turn: decision: %s cannot read audio; no ack, side talk skip disabled", decisionModel(cfg))
		return
	}
	res, err := postDecision(postCtx, cfg, wav)
	if err != nil {
		if postCtx.Err() != nil {
			return
		}
		logf("turn: ack: %v", err)
		return
	}
	if cfg.AckPrefetch && s.hooks.Prefetch != nil && res.choice == "lookup" {
		s.hooks.Prefetch(postCtx, res.choice)
	}
	// Fast path (3.2): a confident thanks/bye IS the whole reply. The
	// clip loads BEFORE claiming, and ToolBusy is passed INTO claim so
	// the busy check and the claim take the same lock — a tool cannot
	// start between them. Playback runs on playCtx, so the claim's
	// cancelDecide cannot cut the clip.
	if cfg.AckFastPath && (res.choice == "thanks" || res.choice == "bye") &&
		ackFastConfident(cfg, res) {
		pcm, err := loadAckPCM(cfg, res.choice) // load BEFORE claiming
		if err == nil && len(pcm) > 0 &&
			gate.claim(claimClip, res.choice == "bye", s.hooks.ToolBusy) {
			defer gate.finishClip()
			cancelDecide()
			if err := s.playPCM(playCtx, pcm); err != nil && playCtx.Err() == nil {
				logf("turn: fast clip: %v", err)
			}
			return
		}
	}
	// Side-talk skip (3.4): the utterance was addressed to someone else.
	// Claim, cancel the tool model so it must not hear it, and play
	// nothing. ToolBusy is consulted inside claim, under the gate's
	// mutex, so a skip never discards a call that already started.
	if cfg.AckSideTalk && acksSkip(res) {
		if gate.claim(claimSkip, false, s.hooks.ToolBusy) {
			cancelDecide() // the tool model must not hear it
			return
		}
	}
	label := ackClipLabel(decisionModel(cfg), res.choice, res.tie)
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
	if err := s.playPCM(playCtx, pcm); err != nil && playCtx.Err() == nil {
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
	_, err := Play(ctx, s.spk, nil, s.ring, &s.playing, nil, src)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
