# SPEC: Decision-model extensions — faster turns from the audio decision model

Date: 2026-12-17. Author: Supervisor. Status: Draft for implementation (rev 17).
Depends on: SPEC-ack-clips.md (shipped, commits 9289943 and 5f91b82),
SPEC-memory-speech.md §3.3 (end-session rule).
Target branch: `feature/decision-extensions` from `main`.

DISCOVERY:
- Read `device/internal/turn/respond.go` (13-106, 210-249): `respond` builds `turnCtx` (stored in `playCancel`), a child `decisionCtx`, an `ackGate`, then `go s.runAck(decisionCtx, cfg, wav, gate)` and `s.hooks.Decide.Decide(turnCtx, wav)` concurrently. `markSpeaking()` (122) calls `sm.AnswerReady()`. `PlaybackDone(false)` opens the follow-up window; a silent turn still counts as a turn. Lines 48-62 are the head the spec changes; from `if d.Heard != ""` (63) down is untouched. The answer-ready branches (72, 86) call `cancelDecision()` **before** `gate.skipAndWait(turnCtx)`.
- Read `device/internal/turn/ack.go` (19-213, 215-309): `postDecision` posts `{model, state:[input_audio], questions:{ack:{type:choice,instructions,criteria:{task,lookup,none}}}}` to `https://openrouter.ai/api/alpha/decisions` (const `decisionURLDefault`, line 20 — the spec keeps this URL). `parseAckChoice` requires `answers.ack.type == "choice"`, `choice` in {task,lookup,none}, the three probabilities summing 0.99..1.01, and `choice` equal to the unique best; unknown probability keys are ignored. `ackClipLabel(model, choice, tie)` returns `task`/`lookup` only, and only for `AckTurboModel`. `ackGate` = `beginClip`/`skipAndWait`/`finishClip`; `skipAndWait` returns at once unless `started` is set. `runAck` (260) posts, loads the clip, `beginClip`, `playPCM`; `playPCM` (297) wraps the reader in `ctxReader{ctx}` so the clip is cut whenever that ctx is cancelled.
- Read `device/internal/turn/ack_files.go` (32-53, 69-206): `EnsureAck` has **three** exits — the bake branch (35-38, after `InstallDefaultAck`), the "ack clips already current" branch (39-41, the one that fires on every healthy boot), and the fall-through after the build. The locked region uses `defer ackBuildMu.Unlock()`, so a `Lock()` taken inside it self-deadlocks (`sync.Mutex` is not reentrant). `loadAckPCM` requires `manifest.json` == `clipIdentity`; `InstallDefaultAck` is also called from `loadAckPCM` (70), so it must stay offline. `removeAck` deletes the three clips + manifest and nothing else (the label clips keep their own manifest, `labels.json`).
- Read `device/internal/turn/turn.go` (8-25, 64-106): `AckTurboModel`, `AckTaskPhrase`, `AckLookupPhrase`, `AckGreetPhrase` are constants; `Config` carries `DecisionModel/AckTask/AckLookup`; `applyDefaults` fills empty fields.
- Read `device/internal/turn/hooks.go` (37-44): `Hooks{Decide, Follow, Announce, OnClose, OnBarge}`; every existing hook is nil-checked at its call site (respond.go:18, 184).
- Read `device/internal/opendotcfg/file.go` (25-62, 75-93, 145-205) and `v2.go` (10-64, 74-120): `File` has top-level `AckTask`/`AckLookup`; `overlay` uses `*T` pointers; `apply` copies non-nil; `Defaults()` sets them; `AsTurn()` maps the voice loop's subset.
- Read `device/internal/setup/page.html` (587-592, 565-702) and `http.go` (492-501, 561-593): one `<form action="/settings">` spans all tab panels, so an unchecked box is absent; `postSettings` reads `memoryOn` as `f.Get("memoryOn") == "1"`; `RebuildAck` fires when `ackIdentityChanged`; `changedFields` lists changed keys.
- Read `device/internal/v2/runtime/runtime.go` (90-155, 162-196, 376-436, 520-545, 788, 1242-1270, 1346-1369, 1552-1569): `Decide` runs `client.Hear` then `speakCalls` (every call, in order); `exec` switches on tool name; `listEvents(ctx,cfg,start,end)` and `listReminders()` are the only tools whose arguments default to today / nothing (`rangeOrToday` returns local midnight and +24h for `("", "")`, and with both `start` and `end` non-empty it takes the parse branch and returns those instants unchanged (runtime.go:1557-1568) — that is what lets `Prefetch` pass its one window to `listEvents`); `memoryWrite` `append` calls `rt.Mem.Append` and `setReminder` calls `rt.Remind.Add` — **neither takes a ctx**, so a call already in flight cannot be cancelled. `speakCalls` (162-196) has **no** `ctx.Err()` check (grep: zero hits in runtime.go) and there is no `toolBusy` field or `ToolBusy`/`TurnBegin` method yet — all three are changes this spec makes (3.2), not existing facts.
- Read OpenRouter Decisions docs (2026-12-17), v1 route `POST /api/v1/decisions` plus the migration note ("From `/api/alpha/decisions`: change the URL. The body and the answers are the same."): one request may carry several questions of mixed types, one answer each or `{type:"refusal"}`; `noul` answers `0..1` plus `confidence`; `choice` answers `choice`, `probabilities`, `confidence`; `confidence` is NOT accuracy; probabilities are calibrated. `heygen/heygen-decision-1-turbo` accepts text/image/video/audio and question types `noul`, `choice`, `score`. The per-adapter capability table shows `HeyGenDecisionsAdapter` = `noul, choice, score`; a question type an endpoint cannot serve fails the **whole** request with a 400.
- Read `docs/specs/SPEC-ack-clips.md` §2.2/§2.3: "Do not compute a confidence number. Do not use 0.5 or 2/3 as a gate" (written for the clip-only path); "the two `Play` calls must not run at the same time"; clip `Play` uses a nil sink; `errorLED` is not used for a decision failure.
- Read `device/internal/v2/llm/client.go` (336): `Hear` returns `errors.New("llm: " + redact.Apply(err.Error(), ...))`, which **flattens** the cause — an in-flight request cancelled by `decideCtx` is NOT `errors.Is(err, context.Canceled)`. `llm.Hear` is out of scope (§2), so the spec normalises the cancel inside `Runtime.Decide` (3.2) and `respond` then uses `errors.Is`. `runtime.go:122-125` is the existing `Hear` call and its `if err != nil` check that the normalisation replaces.

## 1. Problem

The decision model hears the utterance and answers one `choice`
(`task`/`lookup`/`none`) that only picks two clips. Four gaps remain:

1. Only two kinds of turn get an acknowledgement. Memory questions,
   confirmations, thanks and goodbyes stay silent until the tool model replies.
2. A thanks or a goodbye costs a full tool-model round trip plus TTS, though
   the reply is a fixed phrase and no tool is needed.
3. `list_reminders` and today's `list_events` cannot start until the tool model
   has returned a transcript, though neither argument depends on it.
4. In the follow-up window the microphone is open; side talk addressed to
   someone else runs the whole tool loop.

## 2. Scope

In: `device/internal/turn/{ack.go,ack_files.go,respond.go,turn.go,hooks.go}`,
`device/internal/v2/runtime/runtime.go`, `device/internal/opendotcfg/file.go`,
`device/internal/setup/{page.html,http.go}`, `device/cmd/server.go`, and tests.

Out: the decision POST URL (`/api/alpha/decisions`) and auth; `mem`, `llm.Hear`,
the tool registry, the speech POST, the embedded clips, `manifest.json`,
`memory.json`.

## 3. Design

### 3.1 Extra ack labels — one table, one source of truth

The offered labels and their criteria come from **one** ordered table, so the
model can never be offered a label the parser rejects, or vice versa.

```go
// ackSpec is one offered label: its key, the criterion sent to the model,
// and the phrase whose spoken clip acknowledges it.
type ackSpec struct{ key, criterion, phrase string }

// ackSpecs is the single source of truth for the offered labels, in criteria
// order. "none" (say nothing) is added by ackLabels and ackCriteria; it is
// not a row here.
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
func ackLabels(cfg Config) []string

// ackCriteria is the question's criteria map: every ackSpecs key plus the
// "none" row. Derived from ackSpecs, never written out a second time.
func ackCriteria(cfg Config) map[string]string

// ackPhrase is the phrase for a label, or "" when that label has no clip.
// It is a static label->phrase lookup over the six clipped labels (task,
// lookup, memory, confirm, thanks, bye) and does NOT depend on AckFastPath:
// the thanks/bye clips are built with the switch off, so their phrase must be
// readable with it off too. This is what EnsureLabels writes into labels.json.
func ackPhrase(cfg Config, label string) string
```

The "none" basis string stays as it is today: `"A greeting, a later question,
or a short question that needs no tool."`

| label | phrase | clip |
|---|---|---|
| `task` | `I'm on it.` | `task.pcm` (embedded) |
| `lookup` | `Let me check.` | `lookup.pcm` (embedded) |
| `memory` | `Let me think.` | `memory.pcm` (built) |
| `confirm` | `Got it.` | `confirm.pcm` (built) |
| `thanks` | `You're welcome.` | `thanks.pcm` (built, 3.2) |
| `bye` | `Goodbye.` | `bye.pcm` (built, 3.2) |
| `none` | — | — |

Phrases are constants in `turn.go`, like `AckGreetPhrase`: `AckMemoryPhrase`,
`AckConfirmPhrase`, `AckThanksPhrase`, `AckByePhrase`.

`Config` gains three bool fields, all **false** by default, so `applyDefaults`
needs no change: `AckPrefetch bool`, `AckSideTalk bool`, `AckFastPath bool`.
They are zero-valued the same way the other switches are; the settings-file
defaults (§4) are what the device actually boots with, and `AsTurn` copies them
in. The `Config` zero value and the file default are allowed to differ
(`memoryOn` works the same way today): a bare `Config{}` in a test means "all
three off".

`postDecision` builds `questions.ack.criteria` from `ackCriteria(cfg)`. Its
signature changes to return the parsed result:

```go
func postDecision(ctx context.Context, cfg Config, wav []byte) (ackResult, error)
```

The body is otherwise unchanged: it still sends `model`, one `input_audio` state
part, and `questions.ack` (plus `questions.for_me` in 3.4), and still logs
`choice=%s task=%g lookup=%g none=%g` on every parsed decision.

**Parser.** `parseAckResult(body []byte, allowed []string) (ackResult, error)`
is the new parser and the only one on the request path: `runAck` calls it with
`ackLabels(cfg)`, i.e. **exactly the label set the server was asked about**.
`parseAckChoice` is **not** a wrapper over the new parser — it stays the
existing three-key function, used only by the shipped three-key tests:

```go
// parseAckChoice is the original three-key parser. It is kept unchanged for
// the shipped tests and is NOT on the request path: allowed must match the
// criteria the server was asked about, and the request now offers more than
// task/lookup/none. A wrapper pinning allowed to {task,lookup} would compute
// the sum over only part of the distribution.
func parseAckChoice(body []byte) (choice string, probs ackProbs, tie bool, err error)
```

Note the semantic change: the old `postDecision` returned the **clip label**
(`""` for `none` and for any non-turbo model); the new one returns the **raw
choice** (`"none"` is returned as `"none"`).

```go
type ackResult struct {
	choice   string             // winner; "" on a tie or a refused ack
	probs    map[string]float64 // as sent, unknown keys excluded
	tie      bool
	forMe    float64
	hasForMe bool
}
```

Rules; any failure is a failed decision:

1. `answers.ack` exists and `type` is `"choice"`.
2. `probabilities` has numeric, non-negative `task`, `lookup`, `none`.
3. Unknown probability keys are ignored (unchanged from SPEC-ack-clips).
4. **One key set, used by rules 4-6.** Let `keys` be the **union** of
   `{task, lookup, none}` and `allowed`, each key counted **once** (`allowed`
   already contains `task` and `lookup` — do not add them twice). Every rule
   below means `keys` when it says "the keys"; treat any other set name as a
   spec bug.
   - **Sum rule.** The sum of `probabilities[k]` over the keys of `keys` present
     in the response is in `0.99 .. 1.01`. Duplicate counting would make every
     response fail: a 3-key body sums to 1.0, but
     `task+lookup+none+task+lookup` is 1.9.
5. `choice` is in `keys`. A tie for highest is not an error and yields
   `choice == ""`.
6. `choice` equals the unique highest of the keys of `keys` present in the
   response — **not** of every key in the object. An unknown key (e.g. `"extra"`)
   is ignored here too: today's code computes the winner over the three known
   keys only, and the shipped test body, which carries `"extra": 9`, passes only
   under that reading.
7. `answers.for_me`, when present with `type == "noul"` and `noul` a number in
   `0..1`, sets `forMe`/`hasForMe`. Any other shape leaves `hasForMe` false and
   is **not** an error — a refusal must not fail the ack.

`ackClipLabel` keeps its signature and its `AckTurboModel` and tie gates. It
returns the label for `task`, `lookup`, `memory`, `confirm`; `none`, `thanks`
and `bye` return `""` (thanks/bye are answered by 3.2, never as a bare ack).
Because `postDecision` now returns the result rather than a label, `runAck`
calls `ackClipLabel(decisionModel(cfg), res.choice, res.tie)` itself for the
existing clip path.

**Clips.** The embedded three and `manifest.json` do not change. The built
labels use a second manifest, `/data/opendot/ack/labels.json`:

```json
{"model":"openai/gpt-audio","voice":"alloy","rate":24000,
 "phrases":{"memory":"Let me think.","confirm":"Got it.",
            "thanks":"You're welcome.","bye":"Goodbye."}}
```

- `EnsureLabels(cfg)` builds any label clip whose file is missing or whose
  `labels.json` model, voice, rate or phrase does not match; it calls
  `exchangeSay` and writes `<label>.pcm` exactly as `writeOneAck` does.
  **The four built labels are a fixed set** — `memory`, `confirm`, `thanks`,
  `bye` — and their phrases come from the phrase constants (`ackPhrase(cfg,
  label)`), **not from `ackSpecs(cfg)`**: with `AckFastPath` off (the default)
  `ackSpecs(cfg)` has no `thanks`/`bye` row, so a manifest derived from it
  would carry no phrase for those two clips and `loadAckPCM` would find
  nothing. `labels.json` therefore does not depend on `AckFastPath`: all four
  clips are built even when the switch is off, so turning the switch on later
  finds its clips.
- **`removeAck` must NOT delete the label clips.** A label clip has its own
  manifest (`labels.json`) and its own identity, and `removeAck` runs on a
  different condition (the speech identity). Deleting them there would destroy
  every label clip on every non-bake boot — `EnsureAck`'s non-bake path calls
  `removeAck()` at ack_files.go:48, after any top-of-function build.
  So `removeAck()` keeps its current body: `task.pcm`, `lookup.pcm`,
  `greet.pcm`, `manifest.json` only. The label files get their own deleter:

```go
// removeAck deletes the three ack clips and manifest.json. It never touches
// the label clips or labels.json: those have their own manifest and identity.
func removeAck()

// removeLabels deletes memory/confirm/thanks/bye .pcm and labels.json.
func removeLabels()

// ensureLabelsLocked builds any label clip that is missing or stale. The
// caller holds ackBuildMu.
func ensureLabelsLocked(cfg Config)

// EnsureLabels takes ackBuildMu and calls ensureLabelsLocked.
func EnsureLabels(cfg Config)
```

- **Call sites and locking.** `EnsureLabels` owns `ackBuildMu`; it must never
  be called while the caller holds that lock. Inside a locked region, use
  `ensureLabelsLocked`. `EnsureAck` has **three** exits, not two
  (ack_files.go:32-53) — the bake branch, the "ack clips already current"
  branch at lines 39-41 (the one that fires on every healthy boot), and the
  fall-through after the build. All three must ensure the labels. The edited
  function, in full:

```go
func EnsureAck(cfg Config) {
	cfg = applyDefaults(cfg)
	id := clipIdentity(cfg)
	if id == bakeAck() {
		InstallDefaultAck(cfg)
		EnsureLabels(cfg) // no lock held here
		return
	}
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		EnsureLabels(cfg) // no lock held here; the common healthy boot
		return
	}
	ackBuildMu.Lock()
	defer ackBuildMu.Unlock() // keep the defer: the re-check below returns
	if man, err := readAckManifest(); err == nil && man == id && ackFilesReady(id) {
		ensureLabelsLocked(cfg) // lock ALREADY held: the locked variant
		return
	}
	removeAck()
	if err := buildAck(context.Background(), cfg, id); err != nil {
		logf("turn: ack ensure: %v", err)
		removeAck()
		removeLabels() // the ack identity failed: drop the labels too
		return
	}
	ensureLabelsLocked(cfg) // lock ALREADY held
}
```

  Two rules this code depends on:

  - The existing `defer ackBuildMu.Unlock()` is **kept**. It fires at function
    return, so a call to `EnsureLabels` (which locks) anywhere inside the
    locked region deadlocks — `sync.Mutex` is not reentrant. Everything inside
    the region calls `ensureLabelsLocked`. Do not convert the defer to an
    explicit unlock: the re-check `return` above would then skip the unlock.
  - **If `buildAck` fails, the labels are removed, not rebuilt.** Both clips
    are rendered by the same speech endpoint, so a failure there means the
    new speech identity is not usable; leaving label clips built with the new
    identity while the ack clips are gone would put the two manifests at odds.
    `removeLabels()` there is the rule; `RebuildAck` gets the same rule (below).

- `RebuildAck` already holds `ackBuildMu`: after a successful `buildAck` it
  calls `ensureLabelsLocked(cfg)`; on a failed `buildAck` it calls
  `removeLabels()` with its `removeAck()` and does not rebuild. It does not
  call `EnsureLabels`.
- `ensureLabelsLocked` calls `removeLabels()` on a label build failure, exactly
  as `buildAck`'s caller does for the ack clips.
- `EnsureLabels` is not called from `InstallDefaultAck` or `loadAckPCM`: those
  run on every load and must stay offline.
- `loadAckPCM` keeps its behaviour for `task`/`lookup`/`greet`, and reads the
  four new labels from `labels.json` + `<label>.pcm`. A missing label clip is
  "say nothing" for that label, as a corrupt clip is today.

### 3.2 One claim rule for both fast path and side-talk skip

Two decisions end the turn early, and both must avoid the tool model. They
share one mechanism, and neither adds latency when the switch is off.

**Two contexts, not one.** The decision POST and the prefetch run on
`decisionCtx` (cancelling the POST cancels them). Playback must **not** run on
`decisionCtx`: a claim cancels `decisionCtx`, and `playPCM` cuts the clip as
soon as its ctx is cancelled (`ctxReader`, ack.go:285-295). So `runAck` takes
both contexts and plays on `playCtx` (= `turnCtx`, cancelled only by barge):

```go
func (s *session) runAck(postCtx, playCtx context.Context, cfg Config,
	wav []byte, gate *ackGate, cancelDecide context.CancelFunc)
```

`playPCM(playCtx, pcm)` is then safe to call *after* `cancelDecide()`, and an
ack clip is no longer cut by `cancelDecision()` (which is the §2.3 fix below).

`ackGate` gains, under its existing mutex: `claimed()`, `claim(kind string,
end bool, busy func() bool) bool`, `claimKind() string`, `claimEnd() bool`.
`claim` returns false when `skip` is set, when a clip already started, when
`answerReturned` was called, or when `busy != nil && busy()`. For `claimClip`
it sets `started = true`, because `skipAndWait` returns immediately unless
`started` is set — this is what makes `respond`'s `gate.skipAndWait(turnCtx)`
wait for the fast clip before the caller proceeds. `answerReturned()` sets
`skip` but **never clears a claim already made** — `claimed()` stays true, so
`respond` still takes the claimed branch when `Decide` returns a cancel — which
`Decide` normalises to `context.Canceled` (3.2 below), whether the cancel landed
before, during, or after `Hear`. The kinds are the two constants
`claimClip = "clip"` and `claimSkip = "skip"`; an unclaimed gate returns
`claimKind() == ""` and `claimEnd() == false`.

**`respond` — this replaces lines 48-62 only.** Everything from
`if d.Heard != ""` (line 63) down — the `noteHeard`, `markSpeaking`, the
`d.Say == ""` branch, `exchangeSay`, the answer `Play`, `d.After()`, `return
d.End` — is unchanged and must not be deleted:

```go
decisionCtx, cancelDecision := context.WithCancel(turnCtx)
defer cancelDecision()
decideCtx, cancelDecide := context.WithCancel(turnCtx)
defer cancelDecide()
if s.hooks.TurnBegin != nil {
	s.hooks.TurnBegin() // clears the prefetch cache for this turn
}
gate := newAckGate()
go s.runAck(decisionCtx, turnCtx, cfg, wav, gate, cancelDecide)

d, err := s.hooks.Decide.Decide(decideCtx, wav)
gate.answerReturned() // from here no claim is possible
if s.endReq.Load() {
	return true
}
if gate.claimed() { // the decision model answered the turn
	// Decide normalises a cancel to context.Canceled (3.2 below), so this
	// test is exact: a cancel is not logged, a real failure is.
	if err != nil && !errors.Is(err, context.Canceled) {
		logf("turn: tools: %v", err) // real failures stay visible
	}
	if gate.claimKind() == claimClip {
		gate.skipAndWait(turnCtx)
	}
	s.markSpeaking()
	return gate.claimEnd()
}
if err != nil {
	logf("turn: tools: %v", err)
	s.errorLED()
	s.markSpeaking()
	return false
}
```

The `endReq` check stays first, as it is today (a button press always closes the
session). The claimed check comes **before** the `err` check, so a cancel of
`decideCtx` never reaches `errorLED`; a **real** tool error inside the claimed
window is still logged, without a red ring.

**Why this test is exact — Decide normalises the cancel.** `llm.Hear` returns
`errors.New("llm: " + ...)` (client.go:336), which flattens the cause, so an
in-flight request cancelled by `decideCtx` arrives as a plain `"llm: ..."`
error — indistinguishable from a real failure by value. And `respond` cannot
tell them apart by context either: every claim cancels `decideCtx` synchronously
(`cancelDecide()` runs before `respond` reads the result), so `decideCtx.Err()`
is **non-nil in both cases** — a real failure that landed before the claim, and
a cancel the claim caused. The distinction must be made where it is still
knowable, inside `Decide`, while `ctx.Err()` tells the truth about the call it
just made:

```go
// in Runtime.Decide, replacing the existing call and its err check
// (runtime.go:122-125):
msg, err := client.Hear(ctx, model, rt.hearingSystem(cfg, interrupted), hist, wav, rt.visible(cfg))
if err != nil {
	if ctx.Err() != nil {
		return turn.Decision{}, context.Canceled // the cancel caused it
	}
	return turn.Decision{}, err // a real failure: keep the message
}
if ctx.Err() != nil {
	return turn.Decision{}, context.Canceled // Hear returned, but the turn was claimed
}
```

`context` is already imported in `runtime.go`, and `Decide` already returns
`turn.Decision{}` on the error paths, so this is a drop-in replacement for the
two existing lines (`if err != nil { return turn.Decision{}, err }`).

With that, `errors.Is(err, context.Canceled)` in `respond` is exact: a claim's
cancel is `context.Canceled`, and a real failure that arrived while the ctx was
live keeps the llm client's own error.

**The accepted cost: a failure that races the claim is reported as a cancel.**
Once `cancelDecide()` has run, `ctx.Err()` is non-nil for every subsequent
error, so a real `Hear` failure that arrives *after* the claim is
indistinguishable from the cancel and is returned as `context.Canceled` — not
logged. Only a failure that arrives *before* the claim keeps its message. This
is the same trade the spec already accepts for a tool call already inside
`exec` ("its outcome is discarded by the claiming turn"), and §8 states both
rows.

**The guard goes AFTER the `if err != nil` branch, not before it.** Placed
before, it would swallow the in-flight flattened error and return
`context.Canceled` for a real failure that arrived while the ctx happened to be
cancelled — losing the diagnostic. Inside the err branch, `ctx.Err() != nil`
means the cancellation caused the failure (the transport was aborted), so
returning `context.Canceled` there is correct; and a real failure with a live
ctx keeps its message. A cancel that lands after `Hear` returned cleanly is the
second guard, which is the "Hear returned, but the turn was claimed" case.

Fixing the client to wrap with `%w` would also work but `llm.Hear` is out of
scope (§2); the normalisation lives in `runtime.go`, which is in scope.

**Fast path** (`cfg.AckFastPath`, off by default). In `runAck`, before the
existing clip path:

```go
if cfg.AckFastPath && (res.choice == "thanks" || res.choice == "bye") &&
	ackFastConfident(cfg, res) {
	pcm, err := loadAckPCM(cfg, res.choice) // load BEFORE claiming
	// ToolBusy is passed INTO claim, so the busy check and the claim take
	// the same lock: a tool cannot start between them.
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
```

`claim(kind string, end bool, busy func() bool) bool` — the gate holds its own
mutex, and `busy` is the runtime's predicate (`rt.ToolBusy`, reading `rt.mu`).
The two mutexes are never held at the same time in the other order (nothing
takes the gate's mutex from inside `rt`), so `claim` calling `busy` under the
gate's mutex cannot deadlock. **Calling `busy` inside `claim` is required**: a
check made before `loadAckPCM` (disk I/O) leaves a window in which a tool
starts and commits, and the claim would then land and discard it. `busy` nil
means "not busy" (the predicate is optional, for tests). **Both `claimClip` and
`claimSkip` pass `s.hooks.ToolBusy`** — a turn whose tool already started is
neither claimable by the fast path nor skippable by side talk, because a skip
also cancels `decideCtx` and would discard the committed call.

`ackFastConfident(cfg, r) bool` — all of:

- **`decisionModel(cfg) == AckTurboModel`.** The clip path's turbo gate
  (`ackClipLabel`) is bypassed here, so the fast path must repeat it: a model
  whose probabilities are not the calibrated ones gets no fast path.
- `r.tie == false`.
- `r.probs[r.choice] >= fastMinProb` (`0.90`).
- `r.probs[r.choice] - runnerUp >= fastMinMargin` (`0.85`), where
  **`runnerUp` is the highest probability among every key of `r.probs` other
  than `r.choice`, `none` included** (so `thanks=0.95, none=0.04, task=0.01`
  has runner-up `0.04`, margin `0.91`). Both thresholds are kept: they bind in
  different regions (`p=0.89` with runner-up `0.02` fails the floor;
  `p=0.90` with runner-up `0.10` fails the margin).

**This is a deliberate departure from SPEC-ack-clips §2.2.** That rule ("do not
compute a confidence number, do not use a gate") protects the *clip* path,
where a wrong pick only costs a stray clip. Here a wrong pick **cancels the
tool model and ends the turn**, so a threshold is required, and it is a
threshold on the calibrated `probabilities` — still never on the `confidence`
field, which is not accuracy. That is why the fast path is (a) off by default,
(b) restricted to `AckFastPath` + the turbo model, and (c) restricted to the
two labels whose right answer is a fixed phrase.

The clip is the whole reply: `noteHeard`/`noteAnswer` stay empty, so nothing is
written to `turns.json` or the week file, and the clip plays with a nil sink as
an ack clip does today. `claimEnd()` true closes the session with `ReasonExit`
(`d.End` true was the end-session rule in SPEC-memory-speech §3.3).

**What a claim guarantees — and what it does not.** The exact guarantee is:
*once the claim lands, no tool call that had not yet started can start.* Two
mechanism changes deliver it, and three hook methods plus two helpers are new:

- `runAck` calls `cancelDecide()` as soon as it claims;
- **`speakCalls` gains a `ctx.Err()` check at the top of its loop** — this does
  not exist today (`runtime.go:162-196` starts the body at
  `out, err := rt.exec(ctx, cfg, call)`; `ctx.Err()` appears nowhere in
  `runtime.go`), so it is a **change**, not a fact. Without it a cancelled ctx
  still runs every call:

```go
// Runtime.speakCalls, top of the per-call loop (runtime.go:162-196)
for _, call := range calls {
	if ctx.Err() != nil {
		break // the turn was claimed (or barged): start no further call
	}
	rt.mu.Lock()
	rt.toolBusy = true // ToolBusy() is true from here on this turn
	rt.mu.Unlock()
	out, err := rt.exec(ctx, cfg, call)
	... // unchanged
}
```

  The check is at the **top** of the loop, before the first `exec`, so a claim
  that lands between `Hear` returning and the first call stops call 1 too;
  a call already inside `exec` finishes.
- a call **already inside `exec`** cannot be stopped: `memory_write` `append`
  (runtime.go:788) and `set_reminder` (runtime.go:1346) commit immediately and
  take no ctx.

Five new `Runtime` methods, with their bodies (three hook methods plus the
`storePrefetch` and `takePrefetch` helpers):

```go
// ToolBusy reports whether a tool call has started this turn. speakCalls sets
// it before each exec (inside the loop, so a turn that runs no call stays
// false); TurnBegin clears it. It takes rt.mu, so a caller holding the gate
// mutex acquires rt.mu (never the other way round).
func (rt *Runtime) ToolBusy() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.toolBusy
}

// TurnBegin starts a turn: it clears the prefetch cache and detaches any
// in-flight records (their stores are discarded by the generation check).
// respond calls it before launching runAck, so the clear is ordered before
// the prefetch store (3.3).
func (rt *Runtime) TurnBegin() {
	rt.mu.Lock()
	rt.prefetch = nil
	rt.prefGen++
	rt.prefDone = nil
	rt.mu.Unlock()
}

// invalidatePrefetch drops every prefetched outcome and bumps the generation
// so a prefetch that started earlier and stores later is discarded. A call
// that commits a reminder/calendar change invokes it (3.3 rev 14).
func (rt *Runtime) invalidatePrefetch() {
	rt.mu.Lock()
	rt.prefetch = nil
	rt.prefGen++
	rt.mu.Unlock()
}

// Prefetch starts the no-argument lookups for a lookup turn. It reads the
// config itself (rt.cfg()) because the hook signature carries no cfg. It does
// not block: each read runs in its own goroutine, and an outcome is stored
// only when ok is true and the ctx is still live — the ctx check is inside the
// same rt.mu critical section as the store (3.3).
func (rt *Runtime) Prefetch(ctx context.Context, label string) {
	cfg := rt.cfg()
	loc, err := cfg.Zone()
	if err != nil {
		loc = time.Local
	}
	// ONE rangeOrToday call: the key and the read must come from the same
	// computation, or a turn that straddles local midnight would store day
	// D+1's events under the day D key. The RFC3339 strings are passed to
	// listEvents, which parses them back to the same instants.
	s, e, _ := rangeOrToday(rt.now(), loc, "", "")
	start, end := s.UTC().Format(time.RFC3339), e.UTC().Format(time.RFC3339)
	eKey := "list_events|" + start + "|" + end
	gen := rt.prefetchGen()
	if rt.Remind != nil {
		rt.beginPrefetch("list_reminders")
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					rt.logTool("list_reminders", "panicked", false)
					rt.discardPrefetch("list_reminders")
				}
			}()
			out, err := rt.listReminders()
			rt.storePrefetchGen(ctx, "list_reminders", out, err, gen)
		}()
	}
	if rt.Events != nil {
		rt.beginPrefetch(eKey)
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					rt.logTool("list_events", "panicked", false)
					rt.discardPrefetch(eKey)
				}
			}()
			out, err := rt.listEvents(ctx, cfg, start, end)
			rt.storePrefetchGen(ctx, eKey, out, err, gen)
		}()
	}
}

// storePrefetchGen keeps an outcome only when the read succeeded (ok), the
// ctx is still live, and the generation still matches the one captured at
// Prefetch start — a same-turn write (or TurnBegin) bumps it, discarding a
// snapshot that would otherwise store after the write (3.3 rev 14). All
// checks share one rt.mu critical section with the store. The in-flight
// record is always closed so a waiter unblocks.
func (rt *Runtime) storePrefetchGen(ctx context.Context, key string, out outcome, err error, gen uint64) {
	rt.mu.Lock()
	if done, ok := rt.prefDone[key]; ok {
		delete(rt.prefDone, key)
		close(done)
	}
	if err != nil || !out.ok || ctx == nil || ctx.Err() != nil || gen != rt.prefGen {
		rt.mu.Unlock()
		return
	}
	if rt.prefetch == nil {
		rt.prefetch = map[string]outcome{}
	}
	rt.prefetch[key] = out
	rt.mu.Unlock()
}

// waitPrefetch waits for key's in-flight prefetch (bounded by ctx) and then
// consumes its outcome. It reports false when no prefetch is in flight, when
// ctx ends during the wait, or when the prefetch stored nothing — the caller
// then does its own read, which cannot overlap the finished prefetch.
func (rt *Runtime) waitPrefetch(ctx context.Context, key string) (outcome, bool) {
	if out, ok := rt.takePrefetch(key); ok {
		return out, true
	}
	done, ok := rt.inflightPrefetch(key)
	if !ok {
		return outcome{}, false
	}
	select {
	case <-done:
	case <-ctx.Done():
		return outcome{}, false
	}
	return rt.takePrefetch(key)
}

// takePrefetch consumes a prefetched outcome. It takes rt.mu: storePrefetch
// writes the same map, and an unsynchronised read would be a Go "concurrent
// map read and map write" panic, not a wrong answer. The delete is what makes
// the entry single-use.
func (rt *Runtime) takePrefetch(key string) (outcome, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out, ok := rt.prefetch[key]
	if ok {
		delete(rt.prefetch, key)
	}
	return out, ok
}
```

  (Plus the helpers `prefetchGen`, `beginPrefetch`, `discardPrefetch`,
  `inflightPrefetch`, and `storePrefetch` as a thin wrapper over
  `storePrefetchGen` for tests. `waitPrefetch` never holds `rt.mu` across the
  wait: `storePrefetchGen` needs the lock to close the channel.)

  `Runtime` gains `toolBusy bool`, `prefetch map[string]outcome`,
  `prefGen uint64` and `prefDone map[string]chan struct{}`, all guarded by
  `mu`. `toolBusy` (phase 5) is cleared by `TurnBegin` (turn-scoped, like the
  prefetch clear) — not by `Decide`, which runs concurrently with `runAck`.
  **The `rt.toolBusy = true` set stays inside the `speakCalls` loop**, after the
  `ctx.Err()` break: hoisted above the loop it would mark a turn busy that ran
  no call at all, and the fast path could never claim it. Phase 3 ships the
  prefetch bodies above WITHOUT `toolBusy` (it is not a field yet); phase 5
  adds the `rt.toolBusy = false` line back into `TurnBegin`.

  `Prefetch` ignores the `label` argument: the caller has already checked it is
  `"lookup"` (3.3). `listEvents` and `listReminders` are the existing methods
  (runtime.go:1242, 1353); `listReminders` takes no ctx and is called with the
  goroutine's own lifetime.

- **`Hooks.ToolBusy func() bool`** is wired to `rt.ToolBusy`. `claim` consults
  it under the gate mutex, so the busy check and the claim are atomic with
  each other: a turn whose tool already started is not claimable, and `runAck`
  falls through to the ordinary ack clip path.

`Runtime.Decide` also normalises a cancel to `context.Canceled` (the code block
above) — that is a **logging** change, not part of the guarantee: it makes
`errors.Is(err, context.Canceled)` in `respond` exact so a cancel is not logged
as a tool failure. It does not stop a tool.

Two residual windows, both accepted and both stated in §8: a tool that starts
in the instant between the busy read and the tool's own `exec` (the check is
atomic with the claim, not with the commit), and a tool already running when
the claim lands (its outcome is discarded by the claiming turn).

**Also fix the ack-clip cut.** `respond` currently calls `cancelDecision()`
before `gate.skipAndWait(turnCtx)`, and the clip plays on the cancelled
context — cutting a clip that has already started, against SPEC-ack-clips
§2.3. With playback on `playCtx` the clip is no longer cancelled; still order
the two calls `gate.skipAndWait(turnCtx)` then `cancelDecision()` in both the
`d.Say == ""` (respond.go:72-73) and the answer-ready (86-87) branches.

Those two branches are **outside** the snippet above (it replaces lines 48-62
only). They are edited too, and this is their exact new order:

```go
if d.Say == "" {
	gate.skipAndWait(turnCtx)
	cancelDecision()
} else {
	src, err := exchangeSay(turnCtx, cfg, d.Say)
	if err != nil { ...unchanged... }
	gate.skipAndWait(turnCtx)
	cancelDecision()
	if s.endReq.Load() || turnCtx.Err() != nil { ...unchanged... }
	...unchanged...
}
```

`cancelDecision()` is still needed: it stops the decision POST and any prefetch
on `decisionCtx` **when the answer is ready**, rather than letting them run for
the whole TTS duration. That is what makes §3.3's "a prefetch still running
when the answer is ready is cancelled" true.

### 3.3 Prefetch — start the no-argument lookup on the ack label

The transcript does not exist until the tool model returns, so the only work
that can start early is a call whose arguments are already known:

- `list_reminders` (no arguments);
- `list_events` with today's range (`rangeOrToday(rt.now(), loc, "", "")`).

`Hooks` gains three fields (3.2 gives their `Runtime` bodies):
`Prefetch func(ctx context.Context, label string)`, `ToolBusy func() bool`, and
`TurnBegin func()`. `cmd/server.go` wires `Prefetch: rt.Prefetch`,
`ToolBusy: rt.ToolBusy`, `TurnBegin: rt.TurnBegin`. `runAck` calls `Prefetch`
**only when `s.hooks.Prefetch != nil`**, on `postCtx` (so stopping the POST also
stops it), when `cfg.AckPrefetch` and `res.choice == "lookup"` — not on `task`,
where a list call is unlikely and the extra calendar traffic is wasted.

The prefetch map is `rt.prefetch` (3.2), keyed `"list_reminders"` or
`"list_events|<start RFC3339 UTC>|<end RFC3339 UTC>"` — both ends formatted
with `.UTC()` so the key names INSTANTS, not spellings (rev 17): the same
instant written with a different zone offset must produce the same key.

- `Prefetch` takes no `cfg` in its hook signature
  (`func(ctx context.Context, label string)`), so it reads the configuration
  itself with `cfg := rt.cfg()` (runtime.go:73-78). It runs each read **only
  when its client is configured** (`rt.Remind != nil` for reminders,
  `rt.Events != nil && cfg.CalReady()` for the calendar — `rt.Events` is
  wired unconditionally in production, so `CalReady()` is the configured
  check, rev 17; `CalAccount`/`CalPassword`/`CalURL` all non-empty) and in its
  own goroutine on `ctx`. It
  stores an outcome only when `ok` is true, and the `ctx.Err() == nil` check
  is made **inside the same `rt.mu` critical section as the store** — the
  `storePrefetch` helper whose body is given in 3.2. A check before the lock
  (check-then-store) would let a goroutine that passed the check store an
  outcome after `cancelDecision()`, breaking the §8 row above. Errors and
  `ok:false` outcomes are dropped so the real call re-runs.
- **Cost:** at most one reminder read and one calendar read per `lookup` turn,
  once each, and only on a device with those tools configured. The switch
  defaults `false` (§4), so no device pays this until the user turns it on; the
  phase-3 measurement decides whether the default later flips to `true`.
- **A prefetched outcome is a SNAPSHOT (rev 14).** It was read at ack time;
  the tool model answers ~1 s later. Serving it to a turn that already changed
  the data in this turn speaks the pre-change state — and because `speakCalls`
  lets the **last** non-empty `exact` win (runtime.go:256-259), the stale
  list's `exact` (`"No reminders."`, runtime.go:1452; `"Nothing on then."`,
  runtime.go:1349) **overwrites** the write's own confirmation
  (`"I'll remind you: …"`, runtime.go:1440). Measured: `set_reminder` then
  `list_reminders` in one turn with a stored prefetch speaks `"No reminders."`
  where the same turn with the prefetch off speaks `"I'll remind you: call the
  dentist."` Same for `cancel_reminder`, `create_event`, `update_event`,
  `delete_event`, and a reminder the ticker cancels between prefetch and exec
  (start.go:190-210).

  **Rule:** a call that can change reminders or calendar data invalidates the
  prefetch cache, so a later list in the same turn re-reads. Invalidate at the
  point the change **commits**, not at `stage` time: `set_reminder`
  (runtime.go:1424) and `cancel_reminder` (runtime.go:1455) write immediately;
  `create_event`/`update_event`/`delete_event` stage and commit inside
  `confirm`'s `p.run` (runtime.go:680), so the invalidation belongs where the
  write happens, not in the staged readback. Invalidating both entries (the
  reminder key and the calendar today-key) is acceptable; it is cheaper than
  tracking which tool touches which store, and the miss re-read is then
  bounded by the one-read rule below.

  **The ticker is a writer too (rev 14).** `fireReminders` (start.go:190-210)
  calls `rt.Remind.Cancel`/`Add` straight on the `Book`, never through
  `cancelReminder`/`setReminder`, so it does not invalidate. It is reachable
  inside a turn: `turn.Say` succeeds whenever the voice session is idle
  (`!playing && !capturing`, say.go:8-11), which holds during the ack clip and
  the `Hear` round trip. A reminder fired there is invisible to a prefetch
  that already stored — the list speaks a reminder that has just been
  cancelled. **Rule:** `fireReminders` calls `rt.invalidatePrefetch()` after
  the `Cancel` and any repeating `Add` it commits (one call after the block;
  the `Cancel` alone must invalidate). The gate is `sayLine(ctx, it.Text)`,
  a package-level `var sayLine = turn.Say` so the test can drive
  `fireReminders` without a voice session (same idiom as `openWake`/`newVAD`,
  listen.go:47-51).
- **A miss must not start a second, overlapping read (rev 14).** §3.3's "at
  most one calendar read per `lookup` turn" is a hard requirement. The rev-13
  code broke it: `exec` checked `takePrefetch(key)`, missed because the
  goroutine had not stored yet, and called `listEvents` itself — measured
  **2 reads** for one lookup turn at 1500 ms CalDAV latency, with the two
  requests **always overlapping** (6/6 at 50/200/800 ms). The overlap also
  lets both paths write `/data/opendot/calendar-cache.json` concurrently
  (`v2wire.go:155` → `atomicfile.Write`, whose temp path is a FIXED
  `path+".tmp"`, atomicfile.go:24 → 7.6 % of rounds left the cache
  unparseable). **Rule:** `exec` must not issue its own read while the key's
  prefetch is still in flight. It **waits for the in-flight prefetch**
  (`waitPrefetch`: a per-key `chan struct{}` in `prefDone`, closed when the
  store attempt finishes, wait bounded by `ctx` and never holding `rt.mu`)
  and consumes the outcome; only when that read stored nothing does `exec`
  read once itself. Never both at once. The same applies to `list_reminders`.
- **Invalidation covers an in-flight prefetch too (rev 14).** A prefetch that
  started before a same-turn write and stores after it is stale in the same
  way. Invalidating a key must therefore also stop a later store for that key
  (a generation counter or a discarded entry), or the write-then-list turn
  re-reads and then serves the older snapshot.
- **An in-flight record is OWNED by its turn (rev 15).** `prefDone` is a
  plain `map[string]chan struct{}`, and `TurnBegin` sets it to `nil` **without
  closing the channels**. So a turn-N goroutine that is still running closes
  and deletes **turn N+1's** record (measured: `THEFT: turn N's goroutine
  closed turn N+1's channel`), and a waiter on turn N's orphaned channel
  blocks until its ctx. Turn N+1's `exec` then finds no record and starts a
  second read while its own prefetch is still running — the round-1 overlap
  re-opened across turns. `listReminders` takes no ctx, so its goroutine
  always outlives its turn.
  **Rule:** the record carries its generation —
  `prefDone map[string]prefRecord` with `type prefRecord struct { ch chan struct{}; gen uint64 }`.
  `storePrefetchGen`/`discardPrefetch` close and delete **only the record
  whose `gen` equals their captured gen** (a record with a different gen
  belongs to a later turn — leave it alone). `TurnBegin` and
  `invalidatePrefetch` close every channel they drop, so a waiter is always
  released.
- **A wait that times out must not leave the goroutine running (rev 15).**
  `waitPrefetch` returns `false` on `ctx.Done()` while the prefetch goroutine
  still runs; `exec` then reads on its own — a real overlap (measured:
  `reads=2 overlap=true` after a cancelled wait). **Rule:** on the `ctx.Done()`
  branch the waiter must not start a second read: wait for the record to close
  (it closes when the goroutine stores or panics), then **consume** whatever
  landed — `takePrefetch(key)` and report it when ok. Do NOT return `false`
  straight after the wait: that leaves the landed outcome in `rt.prefetch` for
  the NEXT lookup to take (a stale hit), and sends `exec` to read on a dead
  ctx — measured: the calendar's re-read on the cancelled ctx speaks
  `"I cannot reach the calendar."`. Note `listReminders` ignores ctx entirely,
  so "cancel it" cannot be relied on for the reminder path — waiting for the
  record to close and then consuming it is the general fix.
- **The record is stamped with the CAPTURED generation (rev 16).** `Prefetch`
  captures `gen := rt.prefetchGen()` (runtime.go:142) and then registers the
  records (runtime.go:144/157); `beginPrefetch` stamps `rec.gen = rt.prefGen`
  **at registration time** (runtime.go:187). If `prefGen` moves in that window
  — a 1-second ticker calls `fireReminders` → `invalidatePrefetch`
  (start.go:187, 215) — the record carries the LATER gen while the goroutine
  holds the OLD gen, so `storePrefetchGen`'s `rec.gen == gen` and
  `discardPrefetch`'s both fail to close. **Measured: 9 orphaned records in
  3000 real `Prefetch` calls with a racing invalidation.** And `waitPrefetch`
  blocks on a bare `<-rec.ch` with no escape (runtime.go:285), so the next
  `exec` on that key waits forever — the voice loop wedges permanently, and
  nothing can close the orphan (the next `TurnBegin` can never run).
  **Rule:** `beginPrefetch(key, gen)` takes the captured gen and stamps
  `rec.gen = gen`. `storePrefetchGen` must still **close** the record when
  `gen != rt.prefGen` (it stores nothing, but it releases the waiter). Give
  the `ctx.Done()` branch a bounded escape so a waiter can never block
  forever — shipped as `prefetchWaitBound = 30 * time.Second` (a backstop;
  with the captured-gen stamp and close-on-replace the goroutine always
  closes its record). Also: `beginPrefetch` must not overwrite a live record
  without closing it (measured: the live channel is orphaned — a waiter on it
  blocks); close the existing record before replacing it. Measured after the
  fix: **0 still-open records in 3000 racing `Prefetch` calls** (was 9).
- **`waitPrefetch` consumes only its own generation's outcome (rev 16).**
  The ctx-done fall-through calls `takePrefetch(key)`, which has no gen check
  — measured: a waiter on gen 1 consumed turn N+1's outcome (`"NEXT TURN
  DATA"`). **Rule:** the stored outcome carries the gen that produced it
  (`map[string]prefOutcome{out, gen}` or equivalent); `waitPrefetch` consumes
  only when it matches the gen of the record it waited on, and discards a
  mismatched entry (or leaves it — but never returns it).
- **The prefetch ctx must outlive the exec (rev 15, design note).** `runAck`
  calls `Prefetch(decisionCtx, …)` (ack.go:467) and `respond` cancels
  `decisionCtx` at respond.go:75/89, **after** `Decide` returns. `exec` runs
  inside `Decide` on `turnCtx`, so on the normal ordering the prefetch is
  still alive and is consumed (measured: 1 read). But the window is not
  closed by construction: if `Decide` ever returns before the prefetch
  finishes, `cancelDecision()` kills it. Do not widen the wait's bounds by
  relying on `turnCtx` alone; the waiter's `ctx` is the tool call's.
- **Load-bearing assertions must not be vacuous (rev 14).**
  `TestPrefetchDropsErrorsAndTurnBeginClears` used to check
  `rt.prefetch["list_events|anything"]`, a key the code never writes:
  replacing the `out.ok` guard in `storePrefetch` with `err == nil` left that
  test **green** (verified). The assertion now uses the real computed
  today-key, and removing the `out.ok` guard fails it (verified).
  `TestPrefetchKeyMatchesTheWindowItRead` **is** discriminating: passing
  `("", "")` to `listEvents` makes it fail (verified), so its "two clock
  reads" claim stands.
- **The key and the read use ONE `rangeOrToday` call.** `Prefetch` computes
  `s, e, _ := rangeOrToday(rt.now(), loc, "", "")`, formats both with
  `time.RFC3339`, and passes those strings to `listEvents(ctx, cfg, start,
  end)`. `listEvents` calls `rangeOrToday` again, but with both strings
  non-empty it takes the parse branch and returns the same instants
  (runtime.go:1557-1568), so the window the key names is the window that was
  read. Two separate clock reads would let a turn that straddles local
  midnight store day D+1's events under the day D key — tomorrow's events
  spoken as today's.
- `exec` for `list_reminders` checks `takePrefetch("list_reminders")` first.
  For `list_events` it takes `loc` from **`cfg.Zone()`** with the same
  `time.Local` fallback `listEvents` uses (runtime.go:1246-1249) — the **same
  location `Prefetch` used** — and computes `s, e` with
  `rangeOrToday(rt.now(), loc, start, end)` — **the call's own arguments**,
  exactly as `listEvents` does (runtime.go:1250) — **before** the cache check,
  builds the key `"list_events|" + s.UTC().Format(time.RFC3339) + "|" + e.UTC().Format(time.RFC3339)`,
  and checks `takePrefetch(key)`. `takePrefetch` deletes the entry so a second
  call cannot reuse it. An explicit-range call therefore computes a key that is
  not the prefetch's today-key and misses the cache — the §8 row. Both fall
  through to the existing call on a miss.

  **`loc` must come from `cfg.Zone()`, not `time.Local`.** The key must use the
  same location the read does (`listEvents` uses `cfg.Zone()`), and the
  settings page exposes a `timezone` input (page.html:632) which
  `opendotcfg` defaults to `"Local"`. On a device whose configured zone differs
  from the OS zone (a travelling Dot, or one configured to a home zone), a
  `time.Local` key never matches the prefetch's `cfg.Zone()` key: the prefetch
  silently never hits and phase 3's ≥150 ms measurement would report nothing
  for a reason unrelated to the measurement.

  **The `time.Local` fallback is load-bearing, not a convenience.**
  `cfg.Zone()` already returns `time.Local` for an empty or `"Local"`
  timezone (v2.go:129-131); it returns a **nil** `*time.Location` together
  with the error for an unknown zone, and `time.Time.In(nil)` panics
  (`time: missing Location in call to Time.In`). So `if err != nil { loc =
  time.Local }` is what keeps a hand-edited bad `timezone` from panicking the
  turn. Do not drop it because `Zone()` "already handles Local".
- **Known narrow miss: a turn that straddles local midnight.** The key embeds
  the date, and `exec` reads the clock at its own instant, so a prefetch
  computed at 23:59:59 and executed at 00:00:01 do not match — the entry is
  dropped and the normal call runs (one late answer per day, at worst). §8
  states it as accepted.
- **Clearing is turn-scoped, not `Decide`-scoped.** `Decide` runs concurrently
  with `runAck`, so clearing inside it races the prefetch store. `Hooks` gains
  `TurnBegin func()`, wired to `rt.TurnBegin()` (which clears the map **and**
  the `toolBusy` flag — see the method bodies in 3.2), and `respond`
  calls it before launching `runAck` (see 3.2). One turn runs at a time in the
  session loop, so the clear and the store are ordered.

A prefetch still running when the answer is ready is cancelled by
`cancelDecision()`, because it runs on `decisionCtx`.

### 3.4 Side-talk skip — a second question in the same POST

Off by default (`Config.AckSideTalk`). When on, `postDecision` adds a second
question to the same request (no extra POST):

```json
"for_me": {
  "type": "noul",
  "instructions": "Is this utterance addressed to the assistant?",
  "criteria": {
    "true": "The person is speaking to the assistant.",
    "false": "Side talk, or speech addressed to someone else."
  }
}
```

**One capability list, not two.** The decision POST sends the wav as a top-level
`input_audio` state part (ack.go:153-175), and OpenRouter's rule is that a
model whose adapter does not list `input_audio` rejects the request with a 400
capability mismatch. Every audio-capable decision model today also serves
`noul` (all five ids), so a single list covers both the POST and the `for_me`
question; a second `supportsNoul` list with the seven noul-only ids would be
dead code (they fail the audio gate before `for_me` is considered) and would
make the promised "does not serve noul" log unreachable.

```go
// decisionModelWorks reports whether the model can serve the decision POST at
// all: it must read an input_audio state part, and it must serve the ack
// question's choice type. Every audio-capable decision model today also
// serves noul, so this one list covers the POST and the for_me question.
// The list is deliberately a subset: a capability the adapter lacks fails the
// WHOLE request with a 400, which would kill the ack question too.
// ~google/gemini-decision-latest is audio-capable too but is not listed.
func decisionModelWorks(model string) bool {
	switch model {
	case "heygen/heygen-decision-1-turbo", "heygen/heygen-decision-1",
		"google/gemini-decision-1", "google/gemini-decision-2",
		"cloudflare/clef-omni":
		return true
	}
	return false
}
```

**This also fixes a pre-existing hole:** today a text-only decision model 400s
every POST because the wav is always sent as `input_audio`, and a failed
decision is silent. `runAck` checks `decisionModelWorks(decisionModel(cfg))`
first and, when false, logs once per turn and returns without posting:

```go
if !decisionModelWorks(decisionModel(cfg)) {
	logf("turn: decision: %s cannot read audio; no ack, side talk skip disabled", decisionModel(cfg))
	return
}
```

That single log covers the inert side-talk switch too: if the model cannot
serve the POST there is no `for_me` question, so the skip is disabled by
definition. There is no second "does not serve noul" log line. A model not on
the list is "no decision model", not "a 400 on every turn". The `AckTurboModel`
default is on the list, so the shipped configuration is unaffected.

`for_me` is added when `cfg.AckSideTalk && decisionModelWorks(decisionModel(cfg))`,
i.e. whenever the POST is made at all. For a model not on the list no POST is
sent, and `acksSkip` is always false (`hasForMe` is false).

`acksSkip(r ackResult) bool` is `r.hasForMe && r.forMe < fastMinForMe`, with
`fastMinForMe = 0.10`.

In `runAck`, after the fast-path block and before the clip path:

```go
if cfg.AckSideTalk && acksSkip(res) {
	if gate.claim(claimSkip, false, s.hooks.ToolBusy) {
		cancelDecide() // the tool model must not hear it
		return
	}
}
```

A skip plays nothing and stores nothing. `respond` reaches `s.markSpeaking()`
from the claimed branch, so the session advances exactly as for a silent
answer: `PlaybackDone(false)` opens the follow-up window and counts the turn.

## 4. Settings

Three top-level `File` fields (not `V2`), with `overlay` pointers, `apply`
lines, `Defaults`, and `AsTurn`:

| key | json | default | meaning |
|---|---|---|---|
| `AckPrefetch` | `ackPrefetch` | `false` | 3.3 |
| `AckSideTalk` | `ackSideTalk` | `false` | 3.4 |
| `AckFastPath` | `ackFastPath` | `false` | 3.2 |

**All three default false.** `AckPrefetch` is false because phase 3 may be
dropped on its measurement (7): a switch that defaults on for a phase that may
not ship would leave an enabled setting with no code behind it. A device that
wants the prefetch turns it on; the phase-3 gate decides whether the default
later flips to true. This also matches the `Config` zero value (3.1), so a bare
`Config{}` in a test and a fresh settings file agree.

`page.html` Voice tab, beside the two phrase inputs, three checkboxes using the
existing `label.check` pattern (`value="1"`, `{{if .Cfg.X}}checked{{end}}`).
`postSettings` reads each with `next.X = f.Get("x") == "1"`, beside `memoryOn`.
`changedFields` gains `ackPrefetch`, `ackSideTalk`, `ackFastPath`.

`ackIdentityChanged` is unchanged (phrases and voice only). A change to a
switch rebuilds no clip — because `EnsureLabels` builds all four labels
regardless of the switches (3.1).

## 5. Verification

```
cd device && gofmt -l internal/turn internal/v2/runtime internal/opendotcfg internal/setup
go vet ./internal/turn/... ./internal/v2/runtime/... ./internal/opendotcfg/... ./internal/setup/...
go test ./internal/turn/... ./internal/v2/runtime/... ./internal/opendotcfg/... ./internal/setup/... -count=1
```

No claim of success without the pasted output. On this machine the Go
toolchain is at `~/.local/go/bin` and is not on `PATH` by default; export
`PATH="$HOME/.local/go/bin:$PATH"` first (or use the full path).

## 6. Test requirements

**Rewriting the existing `postDecision` callers (ack_test.go) — a semantic
change, not just a type change.** The old return was the clip label (`""` for
`none`); the new return is the raw choice (`"none"`). In the three callers
(lines 60, 112, 134):

- `label, err := postDecision(...)` → `res, err := postDecision(...)`;
- `label != "task"` → `res.choice != "task"`;
- the silent case (lines 134-136) is **`res.choice != "none"`**, not `!= ""`;
- the "another model id plays nothing" assertion belongs to `ackClipLabel`
  (it still has it), not to `postDecision`.

Turn (`device/internal/turn/ack_test.go`):
- `TestAckLabelSetAndCriteria` — `ackLabels` and `ackCriteria` are both derived
  from `ackSpecs`: every label has a criterion, `none` is in `criteria` and not
  in `ackLabels`; `AckFastPath` adds `thanks,bye` to both.
- `TestParseAckResultLabels` — a five-key response parses; the sum rule counts
  the union once (a 0.10/0.10/0.10/0.35/0.35 body sums to 1.0 and parses);
  `choice` outside the offered set errors; unknown keys are ignored; a tie
  yields `choice == ""`; a `refusal` or a missing `for_me` leaves `hasForMe`
  false and does not error.
- `TestAckClipLabelNewLabels` — `memory`/`confirm` return their label;
  `thanks`/`bye`/`none`/a tie/another model id return `""`.
- `TestFastPathClipWinsAndCancelsToolModel` — `thanks` at 0.95 plays the clip
  **and the speaker receives periods** (not only "no tool ran"), cancels
  `Decide`, runs no tool, returns end false.
- `TestFastPathByeSetsEnd` — the same with `bye`, returns end true.
- `TestFastPathRequiresTurboModel` — the same response with another decision
  model id does not claim.
- `TestFastPathRefusedWhenToolBusy` — with `ToolBusy` true the turn falls back
  to the ordinary ack clip and the answer.
- `TestFastPathDoesNotClaimAfterDecideReturns` — when `Decide` returns first,
  no fast clip plays and the answer is spoken.
- `TestFastPathBelowThresholdPlaysNoClip` — 0.80/0.10 does not claim.
- `TestClaimedBranchLogsRealError` — a `Hear` failure that arrives **before**
  the claim (the ctx is still live) keeps the llm client's message, and the
  claimed branch logs it and paints no red ring.
- `TestClaimedBranchSwallowsAFailureAfterTheClaim` — a `Hear` failure that
  arrives **after** the claim is returned as `context.Canceled` by `Decide`
  and is **not** logged: that is the accepted cost stated in 3.2 and §8.
- `TestDecideNormalisesACancel` — `Decide` returns `context.Canceled`, not the
  llm client's flattened `"llm: ..."`, when `ctx` is cancelled during or right
  after `Hear`; a real `Hear` failure with a live ctx keeps its own message.
- `TestClaimedBranchDoesNotLogACancel` — a fast-path claim while the tool
  model's `Hear` is **in flight** produces **no** `turn: tools:` log line,
  because `Decide` returns `context.Canceled` and the branch skips it.
- `TestSideTalkSkipCancelsToolModel` — `for_me` 0.03 claims a skip, cancels
  `Decide`, plays nothing, returns end false.
- `TestDecisionModelWorksGate` — `decisionModelWorks` is true for the five
  listed ids and false for a text-only decision model and for a noul-only one
  (e.g. `liquid/d1.2`).
- `TestLabelsEnsureAndRebuild` — `labels.json` written, a missing or stale clip
  is rebuilt, a missing clip says nothing; **and `EnsureAck` on the bake
  identity still writes the four label clips**; **with `AckFastPath` off,
  `labels.json` still carries the `thanks` and `bye` phrases** (they come from
  the phrase constants, not from `ackSpecs`).
- `TestLabelClipsSurviveNonBakeEnsureAck` — with a non-bake identity (a custom
  voice), `EnsureAck` ends with the four label clips and `labels.json` still on
  disk. This is the path where `removeAck()` runs; it must not delete them.
- `TestEnsureAckRebuildsLabelsOnHealthyBoot` — a non-bake device whose ack clips
  are current (the second early return, ack_files.go:39-41) but whose label
  clips were deleted: the next `EnsureAck` rebuilds them. This is the exit that
  fires on every healthy boot.
- `TestEnsureLabelsDoesNotDeadlock` — `EnsureAck` with a stale identity (the
  rebuild path, `ackBuildMu` held) returns; `ensureLabelsLocked` is used inside
  the lock and `EnsureLabels` only outside it.
- `TestBuildAckFailureRemovesLabels` — when `buildAck` fails, `removeAck()` and
  `removeLabels()` both run and no label clip survives with the new identity.
- `TestDecisionModelWithoutAudioSkipsThePost` — a `decisionModelWorks`-false
  model sends no decision POST and logs once with the combined
  "cannot read audio; no ack, side talk skip disabled" line.
- `TestSideTalkQuestionOmittedForUnknownModel` — with a model outside
  `decisionModelWorks` the request body is not sent at all, and the single log
  line names the inert switch.
- `TestParseAckResultUnionDecidesTheWinner` — a response carrying an unknown
  key with the highest probability (`"extra": 9`) still parses with the winner
  taken from `keys` (rule 6), and a five-key body validates with
  `allowed = ackLabels(cfg)`. `parseAckChoice` stays on the three-key path and
  is not used by `runAck`.
- `TestRemoveAckLeavesLabels` — `removeAck()` deletes the three ack clips and
  `manifest.json` only; the four label files and `labels.json` remain.
- `TestFastPathClaimIsAtomicWithToolBusy` — a `ToolBusy` that becomes true in
  the window before the claim makes the claim fail (the busy predicate is
  consulted inside `claim`).

Runtime (`device/internal/v2/runtime/runtime_test.go`):
- `TestPrefetchServesListRemindersAndTodayCalendar` — a prefetched outcome is
  returned by `exec` without a second call, and the entry is consumed once.
- `TestPrefetchKeyMatchesTheWindowItRead` — catches the two-clock-read bug
  (the key from one `rt.now()` read, the payload from a second one inside
  `listEvents`). A **pinned** `rt.now` is NOT enough: with the clock pinned,
  the buggy version's second read returns the same instant and the test
  passes. Use an **advancing** clock, or assert on the call arguments:

```go
// advancing clock: the first read is just before local midnight, the next
// just after, so a second clock read lands on a different day.
var n int
rt.Now = func() time.Time {
	n++
	if n == 1 {
		return time.Date(2026, 12, 17, 23, 59, 59, 900_000_000, loc)
	}
	return time.Date(2026, 12, 18, 0, 0, 0, 100_000_000, loc)
}
```

  Assert both: the `start`/`end` strings handed to `listEvents` are
  byte-identical to the two ends of the stored key, and the stored key's start
  is the 2026-12-17T00:00:00 day. The old implementation (key from one read,
  payload from a second `rt.now()` inside `listEvents`) fails this: the key
  says day D while the read was of day D+1.
- `TestPrefetchDropsErrorsAndTurnBeginClears` — an error outcome is not cached;
  `TurnBegin` clears the map.
- `TestPrefetchHitsWithANonLocalZone` — pins `time.Local` to a zone that
  differs from the configured one, so the test is host-independent:

```go
oldLocal := time.Local
time.Local = time.FixedZone("TEST", 0) // UTC+0 on every host
t.Cleanup(func() { time.Local = oldLocal })
f.V2.Timezone = "Europe/Berlin" // UTC+1 in December
```

  Then a prefetched `list_events` outcome **is** hit by `exec`. Fails if either
  side sources `loc` from `time.Local` instead of `cfg.Zone()`: the keys would
  be `...T00:00:00Z...` vs `...T00:00:00+01:00...`. Without the pin the test
  is vacuous on a host whose zone shares an offset with the configured zone
  (`Europe/Berlin` and `Europe/Paris` both format as `+01:00`). `time.Local`
  is a package-level var, so the test must **not** call `t.Parallel()`.
- `TestDecideRunsNoToolAfterCancel` — a context cancelled after `Hear` starts
  no tool; and a claim that lands between `Hear` returning and the first
  `exec` runs **no** call (the `speakCalls` loop-top break).
- `TestToolBusyFalseBeforeFirstToolTrueAfter` — `ToolBusy()` is false before
  the first tool and true after it; `TurnBegin` clears it again.
- `TestPrefetchInvalidatedBySameTurnWrite` (rev 14) — store a prefetch, then
  run `set_reminder` followed by `list_reminders` in **one** `speakCalls`, and
  assert the spoken text is the write's confirmation
  (`"I'll remind you: …"`), not `"No reminders."`. A second case with
  `cancel_reminder`, and one with a staged `create_event` committed by
  `confirm` then `list_events`. Without the invalidation this test speaks the
  stale list's `exact`.
- `TestPrefetchNoSecondReadWhileInflight` (rev 14) — an `Events` stub that
  blocks until released and counts calls: `Prefetch` then `exec` for the same
  today-key must issue **one** read total (the in-flight one), and a release
  must let the outcome be consumed. A stub counter of 2 fails this test. Same
  shape for `list_reminders` — `TestPrefetchInflightRemindersWaited` (rev 14).
- `TestPrefetchErrorNotCachedAtTheRealKey` (rev 14) — the existing error case
  must assert on the **computed** today-key, not the literal
  `"list_events|anything"`; removing `storePrefetch`'s `out.ok` guard must make
  it fail. (In the tree this is folded into
  `TestPrefetchDropsErrorsAndTurnBeginClears`.)
- `TestPrefetchInflightRemindersWaited` (rev 14) — the `list_reminders`
  in-flight branch: `beginPrefetch`, an `exec` that blocks on the wait, then a
  store whose outcome must be consumed. Removing `waitPrefetch` here (back to
  `takePrefetch`) must fail it.
- `TestFireRemindersInvalidatesPrefetch` (rev 14) — **must drive
  `fireReminders` itself**, not call `rt.invalidatePrefetch()` from the test:
  a test that calls the invalidation helper directly leaves the `start.go`
  call sites uncovered (verified: deleting both lines there still passes such
  a test). The ticker's `turn.Say` gate needs a test seam — a package-level
  `var sayLine = turn.Say` in `start.go` (same idiom as `openWake`/`newVAD`,
  listen.go:47-51) — replaced in the test to return true. Then: a due
  reminder + a stored `list_reminders` snapshot naming it → `fireReminders`
  → `exec list_reminders` must not speak it. Deleting the `invalidatePrefetch`
  after `Cancel` in `fireReminders` must fail this test.
- `TestPrefetchSkipsCalendarWhenCalDAVNotConfigured` (rev 17) — `rt.Events` set
  and counting calls, config bare `Defaults()` (no CalDAV): `calls == 0`, no
  `list_events|` key stored, and `list_reminders` still prefetches. Fails if
  the `cfg.CalReady()` guard is removed.
- UTC key (rev 17) — the prefetch key is UTC-normalised: the same instant
  written with a different offset yields the same key, so an explicit
  today-range spelled in UTC hits. In the tree this is covered by the
  hand-built `.UTC()` keys in the existing prefetch tests; deleting the
  `.UTC()` from EITHER site (Prefetch or exec) fails them.
- Turn-side hook tests (rev 14) — the phase-3 hooks have **zero** turn-side
  coverage today (`grep "Prefetch\|TurnBegin" internal/turn/*_test.go` is
  empty). In `device/internal/turn/ack_test.go`:
  - `TestRunAckPrefetchesOnLookupOnly` — `Prefetch` is called exactly once for
    `choice == "lookup"` with `AckPrefetch` on; **not** for `task`, `none`, or
    with `AckPrefetch` off; a nil hook is safe.
  - `TestRespondCallsTurnBeginBeforeRunAck` — `TurnBegin` runs once per
    `respond`, and is ordered before the ack POST (record both in one slice).
  - `TestPrefetchGetsThePostCtx` — the ctx handed to `Prefetch` is the `runAck`
    ctx, so `cancelDecision()` cancels it.
- **Guard tests (rev 15)** — audit round 2 mutated 26 production lines and 8
  survived; each was a *guard*, not a happy path. Add one test per guard and
  confirm the named mutant fails:
  - **`TestPrefetchNoOrphanOnRacingInvalidation` (rev 16)** — capture the gen,
    then invalidate, then `beginPrefetch`: the record's `gen` must equal the
    CAPTURED gen, and the goroutine's `storePrefetchGen` must close it (no
    orphan; a waiter is released). Also assert `waitPrefetch` returns (never
    blocks) on an orphaned record. Mutant: `beginPrefetch` stamps
    `rt.prefGen` instead of the captured gen (measured: 9 orphans in 3000
    racing Prefetch calls).
  - **`TestPrefetchConsumesOnlyOwnGen` (rev 16)** — a waiter on gen N must
    not return an outcome stored by gen N+1 (measured: returned
    `"NEXT TURN DATA"`).
  - **`TestPrefetchBeginPrefetchClosesLiveRecord` (rev 16)** — a second
    `beginPrefetch` for a key with a live record must close the first
    channel (measured: orphaned, a waiter blocked).
  - **`TestPrefetchDiscardPrefetchGenCheck` (rev 16)** — `discardPrefetch`
    must close only its own gen's record (the one mutant that survived round
    3; no test touches `discardPrefetch` today).
  - `TestPrefetchCrossTurnRecordOwnership` — turn N's goroutine outliving its
    turn must not close turn N+1's record or channel, and turn N's waiter is
    released. Mutant: `TurnBegin` nils `prefDone` without closing, or a
    store closes a record whose gen differs.
  - `TestPrefetchCtxDoneDoesNotOverlap` — the waiter's ctx ends before the
    store; no second read while the goroutine runs. Mutant: `waitPrefetch`
    returns `false` on `ctx.Done()` and the caller reads anyway.
  - `TestPrefetchPanicRecover` — a panicking `Events`/`Remind` read is logged
    `"panicked"` and stores nothing. Mutants: the `recover()` in either
    prefetch goroutine (C1/C2) — neither is covered today
    (`grep "panicked\|recover" runtime_test.go` is empty).
  - `TestPrefetchDeleteEventInvalidates` — `delete_event` at commit
    invalidates (A4).
  - `TestPrefetchTurnBeginBumpsGeneration` — `TurnBegin` must bump `prefGen`
    (A6): without it a late store from the last turn lands in the new one.
  - `TestPrefetchNilCtxGuard` — `storePrefetchGen` with a nil ctx stores
    nothing and does not panic (C3); it is currently dead code in production.
  - **Prefetch tests must call `TurnBegin()` before `Prefetch`** (rev 16):
    production does this on every turn (`respond.go:50-52`), so `prefGen ≥ 1`.
    Without it the head-take (`takePrefetch`'s ungenned read) is never
    exercised, and the mutant "make the head-take gen-checked" survives — it
    would be a second read in production. Verified: adding `TurnBegin` kills
    that mutant.
  - **`TestRespondCallsTurnBeginBeforeRunAck` must be deterministic (F4).**
    It currently records `"post"` from `runAck`'s goroutine, so the ordering
    passes by luck; the mutation (call `TurnBegin` *after* `go s.runAck`)
    survives. A `Decide`-time sample is **not** enough either: the mutant
    still runs `TurnBegin` before `Decide`, so `seenAtDecide` is 1. The test
    must make the ack POST observable *inside* the `TurnBegin` hook: the ack
    server sends on a `posted` channel, and the hook waits on it briefly —
    correct order means no POST can arrive during the hook (record
    `"turnbegin"` after a short timeout); the mutant lets the goroutine post
    and the hook records `"turnbegin-after-post"`, which fails.

Setup/opendotcfg:
- `TestAckSwitchesRoundTrip` (opendotcfg) — the three keys save, load, and
  reach `AsTurn`; **all three defaults are `false`** (`Defaults().AckPrefetch
  == false`, and `AsTurn` carries false for a fresh file).
- `TestSettingsAckSwitchesSave` (setup) — checked and unchecked both round
  trip through `postSettings`; `changedFields` names them.

## 7. Phases

1. Extra labels (`memory`, `confirm`): `ackSpecs` and its three derivations,
   parser + union sum rule, clip labels, `labels.json` + `EnsureLabels` on
   **all three** `EnsureAck` exits (3.1), plus `decisionModelWorks` gating the
   decision POST. No settings, no change for a turn that picks
   `task`/`lookup`/`none`.
2. Settings: the three switches, the page checkboxes, `changedFields`.
3. Prefetch (3.3), with `TurnBegin` and the nil-checked hook. Ship only if a
   device turn with `lookup` drops by ≥ 150 ms; otherwise record the measurement
   and drop the phase. The switch defaults `false` (§4), so a phase that is
   dropped leaves no enabled setting behind; a phase that ships can flip the
   default to `true` once the measurement is in.
4. Side-talk skip (3.4), including the `decisionModelWorks` gate.
5. Fast path (3.2) plus the `playCtx`/`ToolBusy`/turbo-gate work and the
   `respond` cancel-order fix.

Each phase is a separate commit. Phase 5 changes the turn's control flow, so
it lands last and only after 1–4 are green.

## 8. Edge cases

| case | expected |
|---|---|
| `thanks` at 0.95 but the clip file is missing | no claim, no clip, the tool model answers normally |
| `thanks` at 0.95, `Decide` already returned | no claim; the answer is spoken |
| `thanks` at 0.95 on a non-turbo model | no fast path; the ordinary ack clip path applies |
| a tool call already started this turn | not claimable (`ToolBusy`); the ack clip and the answer play |
| a tool starts and commits during the claim race | the guarantee is "no call that had not started can start once the claim lands"; the committed side effect stands — accepted, documented in 3.2 |
| `thanks` claimed, clip fails to play | silent turn, logged; the next turn is normal |
| a claim lands while the tool model's `Hear` is in flight | `Decide` normalises the cancel to `context.Canceled`; the claimed branch does **not** log it, no red ring |
| a real `Hear` failure arrives **before** the claim | the `err` branch sees a live ctx (`ctx.Err() == nil`) and returns the llm error unchanged; the claimed branch **does** log it, no red ring |
| a real `Hear` failure arrives **after** the claim | `decideCtx` is already cancelled, so `Decide` returns `context.Canceled` and the failure is **not** logged — at that point a cancel and a failure are indistinguishable |
| `bye` claimed and played | `respond` returns true, session closes with `ReasonExit` |
| `for_me` is a `refusal`, or missing | no skip; `Decide` runs |
| the decision model is not on `decisionModelWorks` | no decision POST at all; one log line naming the inert switch; no clip, `Decide` runs |
| `buildAck` fails while rebuilding | `removeAck()` and `removeLabels()` both run; no label clips are left with the new identity |
| `for_me` < 0.10 on a real request | silent turn, follow-up stays open — accepted cost of the switch |
| `AckFastPath` off | `thanks`/`bye` are not offered; labels are `task,lookup,memory,confirm` |
| the device has the bake identity | `EnsureLabels` still writes `memory`/`confirm`/`thanks`/`bye` |
| the device has a **non-bake** identity (custom voice) | `removeAck` runs; the four label clips and `labels.json` survive, because `removeAck` never touches them |
| `AckSideTalk` on with a model not on `decisionModelWorks` | no POST, one log line names the inert switch, no skip |
| calendar or reminders not configured | `Prefetch` skips that read; the tool call reports the existing error. The calendar check is `cfg.CalReady()` (rev 17) — `rt.Events` is wired unconditionally |
| `list_events` with an explicit non-today range | cache miss; the normal call runs |
| an explicit TODAY range spelled in UTC (rev 17) | the prefetch key is UTC-normalised, so the same instant in any offset is the same key and hits |
| `list_events` prefetched before local midnight and executed after | cache miss (the key embeds the date); the normal call runs — accepted, one turn per day at worst |
| a same-turn write before the list (rev 14) | the write invalidates the prefetch cache, so the list re-reads and the write's confirmation is spoken, not the stale `"No reminders."` |
| the prefetch is still in flight when `exec` runs (rev 14) | `exec` does not start a second read: it waits for the in-flight one (bounded by `ctx`) and consumes its outcome; only when that read stored nothing does `exec` read once itself — never two overlapping reads |
| a prefetch started before a same-turn write stores after it (rev 14) | the invalidation discards that store too; the list re-reads the post-write state |
| the reminder ticker fires while a prefetch is stored (rev 14) | `fireReminders` invalidates after its `Cancel`/`Add`, so the list re-reads and does not speak a reminder just fired |
| a prefetch goroutine outlives its turn (rev 15) | it closes only its own generation's record; turn N+1's in-flight record and channel are untouched, and turn N's waiter is released |
| an invalidation lands between `Prefetch`'s gen capture and `beginPrefetch` (rev 16) | the record is stamped with the CAPTURED gen, so the goroutine closes it; no orphan, no deadlock |
| a waiter outlives its own generation (rev 16) | it consumes only an outcome of its own gen; a later turn's stored outcome is not returned |
| the calendar hangs past `prefetchWaitBound` (rev 16) | the ctx-done wait expires after 30 s while the goroutine still runs, and `exec` reads itself — an overlap. The DAV resolve chain is 3 propfinds + 1 REPORT, each capped at 15 s (dav.go:73), so the budget can exceed the bound. Accepted: this needs a hung calendar AND a ctx that already ended; the `ctx.Done()` branch is the only bounded path (the normal branch has no timeout) |
| the waiter's ctx ends before the prefetch stores (rev 15) | the waiter does not start a second read while the prefetch goroutine still runs |
| prefetch still running when the answer is ready | `cancelDecision()` stops it; nothing is stored |
| `labels.json` from an older model/voice | clips fail the identity check and rebuild on the next `EnsureLabels` |
| `memory.json` | unchanged: no clip text and no label is stored |

## 9. Files NOT changed

- `device/internal/turn/ack_embed.go` and `ackclip/*.pcm` — the embedded three
  clips, `bakeAck()`, `manifest.json`, `clipIdentity` are untouched.
- `device/internal/v2/llm/client.go` `Hear` — request body unchanged.
- `device/internal/v2/mem/*` — transcript, `SpeechText`, `Search` unchanged.
- `device/internal/turn/provider.go` — the speech POST is unchanged.
- `device/internal/turn/player.go` — `Play` is unchanged; a fast clip is a
  `playPCM` call on the existing path.
- `decisionURLDefault` (`/api/alpha/decisions`) — unchanged. The v1 guide states
  the alpha body and answers are the same, so the added `for_me` question is
  portable; the URL is not part of this change.
- There is no `ARCHITECTURE.md` in this tree; nothing to update.
