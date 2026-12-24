# SPEC: Turn responsiveness — bounded reasoning, streamed speech, a non-blocking listen loop

**Date:** 2026-12-23
**Author:** Supervisor
**Status:** Draft — for implementation (rev 6, audit-clean)
**Audit:** round 1 (card 95b7d052) NOT READY — 3C/3H/2M/1L. Round 2 (card
5b10dd96) STILL NOT READY — 2C/3H/2M/2L. Round 3 (card d43aeec9) STILL NOT
READY — 1C/2H/1M/2L. Round 4 (card 6209a3e2) ALMOST READY — 0C/1H/2M/2L.
Round 5 (card 632da30c) READY TO IMPLEMENT — 0C/0H/1M/2L, all five round-4
fixes verified genuine (the write-0 assertion consistent with §2.2, the
superseded block gone, R-10's two-node registration proven to kill its mutant
through both nodes, and a DO-only mutant shown to need exactly the slow-body
node). Rev 6 addresses the three round-5 findings: the stale
`hearMaxTokens` validation bullet rewritten — blank keeps the previous value,
no conditional write, a user-set 256 cannot regress to 0 because `lo=1`
rejects an explicit 0 (was M); `errString`'s home corrected to `http.go:831`
(was LOW); `setIntV2Optional` added to §4's scope row (was LOW).
**Implements:** `scratch/RESPONSIVENESS_REPORT.md` findings A, B, C
(finding E investigated and measured to need no change — §2.5)
**Depends on:** `SPEC-decision-extensions.md` (rev 17, shipped — `ackGate`,
`runAck`, `Prefetch`, `ToolBusy`, `TurnBegin`), `SPEC-ack-clips.md` (shipped)
**Target branch:** `feature/turn-responsiveness` from `main`

> Architecture compliance: the voice loop stays in `device/internal/turn`, the
> tool loop stays in `device/internal/v2/runtime`, the provider clients stay in
> `device/internal/v2/llm`, and configuration stays in
> `device/internal/opendotcfg`. No controller code and no new package is
> introduced. Every change below is inside an existing file that already owns
> the behaviour being changed.

---

## DISCOVERY

- **Read `device/internal/v2/llm/client.go` (whole file, 428 lines).**
  `Client{Endpoint, Token, HTTP}`; `http()` returns `c.HTTP` or
  `http.DefaultClient`. `Chat`, `Hear`, `Embed`, `Web` all funnel through
  `post(ctx, url, payload, dest)` (line 323). `post` marshals, builds the
  request with `http.NewRequestWithContext`, sets `Content-Type` and
  `Authorization`, calls `c.http().Do(req)`, reads `io.LimitReader(resp.Body,
  2<<20)`, and on a non-2xx returns `errors.New("llm: bad token")` (401/403) or
  `fmt.Errorf("llm: http %d: %s", …)`. **There is no timeout anywhere in this
  file** — no `context.WithTimeout`, no `http.Client{Timeout}`. `Hear` (line 139)
  builds `msgs` = optional system + `encode(history)` + one user message whose
  `content` is `[{type:text}, {type:input_audio, input_audio:{data:base64,
  format:"wav"}}]`, and a payload of **only** `{"model", "messages"}` plus
  `"tools"` when `len(tools) > 0`. **No `reasoning`, no `max_tokens`, no
  `temperature` is ever sent.** `Hear`'s error path is
  `errors.New("llm: " + redact.Apply(err.Error(), …))`, which **flattens** the
  cause — `errors.Is(err, context.Canceled)` is false for a cancelled request.
  `contentString(v any)` handles `string`, `nil`, and falls back to
  `json.Marshal`.
- **Read `device/internal/v2/llm/client_test.go` (whole file).** Every test
  stands up an `httptest.NewServer` and constructs
  `&Client{Endpoint: srv.URL, Token: "t"}`. `TestHearSendsAudioAndTools` (line
  129) decodes the request body and asserts on `messages` / `tools`. Adding
  fields to the payload must not break these assertions — they inspect keys,
  they do not compare whole maps.
- **Read `device/internal/turn/provider.go` (whole file, ~460 lines).**
  `firstByteTimeout = 25s`, `streamDeadline = 70s` (lines 22-23).
  `httpClient` is a package-level `&http.Client{CheckRedirect: …}` with **no
  `Transport` and no `Timeout`** (lines 36-40) — so it uses
  `http.DefaultTransport` and does keep-alive, but the **per-call** deadlines
  come only from `streamCtx`. `exchange` / `postJSON` (line 107) and
  `exchangeSay` / `postSpeech` (line 167) both build
  `streamCtx, cancel := context.WithTimeout(ctx, streamDeadline)` and a
  goroutine with a `firstByteTimeout` timer that cancels if headers do not
  arrive. `postSpeech` returns a `decoder` with `kind: kindPCM` and
  `pcmRate: speechRateHz(payload.Model)`. `speechRateHz` returns **44100** for
  any model slug containing `heygen/`, else `pcm16RateHz` (24000). `decoder`
  fields: `body, cancel, br, kind, pcmRate, ctype, prefetch, done, sawAudio,
  audioN, badN, closed`. `Next()` dispatches on `kind`; `readPCM` (line 324)
  reads a `32*1024` buffer per call **when `pcmRate == pcm16RateHz`**, and
  otherwise delegates to `readResampled` (line 341), which sets `d.done = true`,
  scales `maxDecodedPCM()` by `pcmRate/pcm16RateHz`, does
  `io.ReadAll(io.LimitReader(d.br, limit))`, then one `resampleLE16(raw,
  d.pcmRate, pcm16RateHz)` and returns the whole thing. `resampleLE16` (line 368)
  is a linear interpolator over `[]byte` LE pcm16, `from`→`to`, returning `pcm`
  unchanged when `from == to` or `len(pcm) < 2`; `clampI16` rounds and clamps.
  `redact(s, token)` replaces the token with `***`.
- **Read `device/internal/turn/player.go` (whole file, ~380 lines).**
  `pcm16RateHz = 24000`, `periodBytes = 4096` (48 kHz mono S16 period),
  `replyMaxSeconds = 60`, `replyMaxBytes = 8<<20`, `maxDecodedPCM()` =
  `min(24000*2*60, 8MiB)` = 2,880,000. `replyDeaf = 700ms` (line 38).
  `Play(spk, sink, ring, playing, wav, src)` loops `src.Next()`, appends
  `rs.push(pcm, false)` into `pending`, pumps every full `periodBytes`, and
  breaks on `io.EOF` or `capped`. **It already handles a `Next()` that returns
  small chunks** — `resampler` is documented as stateful across `push` calls
  ("the filter history, one held sample and a stray odd byte all survive a
  chunk boundary, so Play may cut the stream anywhere"). `replyClock.wait`
  sleeps `queued/2/48000 - elapsed` after the loop. `errorLEDHold = 2s`
  (line 353). `resampler.phase` reads `r.hist`, `upsampleTaps = 48`.
- **Read `device/internal/turn/listen.go` (whole file, 531 lines).**
  `runLoop` creates `s := &session{…}`, `ch := mic.Subscribe()`, a **50 ms
  ticker**, and a `select` over `ctx.Done()`, `ch`, and `tick.C`. `onBatch`
  (line 198) is the mic handler; `poll` (line 249) the ticker handler.
  **Both run on the same goroutine.** `onBatch` calls `applyDefaults(s.cfg())`
  **every batch** (line 209), `s.ensureWake(cfg)`, `config.Get()` (line 211) for
  `MicGainDb`, then `s.bf.Process`, `s.feedScore`, and then either
  `s.feedCapture` (capturing), `s.feedFollow` (follow-up), `s.barge` (playing),
  or `s.begin`. `begin` (line 359) → `feedCapture` (line 396) → on endpoint
  `s.speak(utt)` (line 420) → `s.respond(cfg, WAV(utt))` (line 437) — **all
  synchronous on the loop goroutine**, then `s.holdEar()` and `s.afterSpeak`.
  `holdEar` sets `deafUntil = now + replyDeaf` and clears `followBuf`/`gate`.
  `speak` is only reachable from `feedCapture`; `respond` only from `speak`.
  `barge(mono)` (respond.go:198) cancels `playCancel`, calls `OnBarge`,
  `sm.BargeIn()`, clears `playing`, opens a capture. **Its only caller is
  `onBatch` line 232**, guarded by `s.playing.Load()` — which can only be true
  after `respond` has already returned and `Play` has already finished. There is
  no goroutine in this file.
- **Read `device/internal/turn/respond.go` (whole file, 267 lines).**
  `respond` (line 13) clears `noteHeard`/`noteAnswer`, plays `Announce`, and
  when `Decide != nil` builds `turnCtx` (stored in `s.playCancel`),
  `decisionCtx`, `decideCtx`, calls `TurnBegin`, makes `gate := newAckGate()`,
  `go s.runAck(decisionCtx, turnCtx, cfg, wav, gate, cancelDecide)`, then
  blocks on `s.hooks.Decide.Decide(decideCtx, wav)`. On return it calls
  `gate.answerReturned()`, handles a claim, then for a non-empty `d.Say` calls
  `exchangeSay(turnCtx, cfg, d.Say)` and `Play(...)`. `feedFollow` (line 176)
  accumulates `followBuf` (capped 64000 bytes), gates on `s.gate.Push`, calls
  `s.sm.Heard()`, and opens a capture seeded with the buffer.
  `afterSpeak`/`closeButton`/`finishClose` (lines 228-267) close the session and
  call `OnClose`.
- **Read `device/internal/turn/ack.go` (lines 466-670).** `ackGate` =
  `mu, skip, started, done, answered, kind, end, claimMade`;
  `answerReturned`, `claimed`, `claimKind`, `claimEnd`, `claim(kind, end,
  busy)`, `beginClip`, `skipAndWait(ctx)`, `finishClip`. `runAck` (line 585)
  posts the decision, optionally `Prefetch`, may `claim(claimClip/claimSkip)`,
  else `beginClip` + `playPCM`. `playPCM` (line 658) wraps the bytes in a
  `decoder{kind: kindPCM, pcmRate: pcm16RateHz}` and calls `Play(s.spk, nil,
  s.ring, &s.playing, nil, src)` — **note it passes the same `&s.playing`
  atomic**, so a clip and a reply both set it.
- **Read `device/internal/turn/hooks.go` (whole file).** `Decision{Say, Heard,
  End, After}`, `Decider`, `FollowCfg{Enabled, Timeout, MaxAge, MaxTurns, Say,
  Live}`, `Hooks{Decide, Follow, Announce, OnClose, OnBarge, Prefetch, TurnBegin,
  ToolBusy}`. Every hook is nil-checked at its call site.
- **Read `device/internal/turn/turn.go`, `endpoint.go`, `vad.go`.**
  `Config` has `ToolEndpoint, SpeechEndpoint, Model, Token, Voice,
  DecisionModel, AckTask, AckLookup, System, Temperature, WakeModel, WakeThr,
  MemoryOn, AckPrefetch, AckSideTalk, AckFastPath`; `applyDefaults` fills only
  the address/model/wake/system fields. `machine.push` (endpoint.go:43) ends an
  utterance after `silenceMax` quiet batches (`600ms` worth) or `utterCap` 20 s,
  or `noSpeechTimeout` 5 s with nothing opened. `defaultNewVAD` caches one
  `*ort.VAD` behind `vadMu`.
- **Read `device/internal/v2/session/session.go` and `gate.go` (whole files).**
  `Machine` states `Idle, Listening, Processing, Speaking, FollowUp`;
  `OpenFollow`, `Wake`, `UtteranceEnded`, `AnswerReady`, `BargeIn`,
  `PlaybackDone(exit)`, `Heard`, `Tick`, `Button`, `idle`. **Every transition
  returns an error when the state is wrong and is called with `_ =` / ignored
  in `turn`** — so a state mismatch is silent today. `Gate.Push(rms, angle, dt)`
  needs `gateNeed = 300ms` above `max(3*Noise, 0.02)` with a `±25°` stable
  angle; `Reset` clears the run but keeps the noise estimate.
- **Read `device/internal/v2/runtime/runtime.go` (lines 32-200, 360-500,
  660-900).** `Runtime` fields include `LLM func(opendotcfg.File) *llm.Client`
  (**unset in `cmd/server.go` — `rt.client` falls through to
  `&llm.Client{Token, Endpoint}`**), `mu`, `toolBusy`, `prefetch`, `prefGen`,
  `prefDone`. `rt.client(cfg)` (line 886) returns `rt.LLM(cfg)` when set, else
  a **fresh** `&llm.Client{}` per call. `Decide` (line 370) reads config, builds
  `hist` from `rt.History()`, calls `client.Hear(ctx, model,
  rt.hearingSystem(cfg, interrupted), hist, wav, rt.visible(cfg))`, and
  normalises a cancel by checking `ctx.Err()`. `visible(cfg)` returns **24 tool
  schemas** (+ `memory_search`/`memory_write` when memory is on, + SMS/VoIP when
  ready). `speakCalls` runs every call **serially**. `Prefetch` / `TurnBegin` /
  `ToolBusy` / `waitPrefetch` are as described in `SPEC-decision-extensions`.
- **Read `device/internal/opendotcfg/file.go` (1-260) and `v2.go` (1-150).**
  `File` and `overlay` use `*T` pointers; `apply(f, o)` copies non-nil fields;
  **`if o.V2 != nil { f.V2 = *o.V2 }` replaces the whole V2 block** — so a new
  `V2` field needs a `defaultV2()` entry to survive a file that has a `v2` block
  without the key. `Defaults()` sets `V2: defaultV2()`.
  `DefaultTextModel = "google/gemini-3.7-flash"` (v2.go:71) — **not** the model
  on the device, whose config names `meta/muse-ember-1.1`.
  `AsTurn()` maps the voice-loop subset.
- **Read `device/internal/setup/http.go` (470-600) and `page.html` (587-595).**
  `postSettings` reads `prev := opendotcfg.Read(...)`, copies into `next`,
  applies each form field, calls `applyV2(&next, f)` when `f.Get("v2") == "1"`,
  `opendotcfg.Save`, then `changedFields(prev, next)`. `RebuildAck` fires on
  `ackIdentityChanged`. The three ack switches are
  `f.Get("ackPrefetch") == "1"` etc., and `page.html` has one
  `<form action="/settings">` spanning all tabs.
- **Read `device/cmd/server.go` (274-352, 1388-1491) and `cmd/v2wire.go`.**
  `v2mem := &mem.Store{Dir: "/data/opendot/memory", CorePath:
  "/data/opendot/CORE.md"}`; `rt := &v2runtime.Runtime{…}` with **`LLM` left
  nil**; `wireTools(rt)`; `go turn.EnsureAck(opendotcfg.Current())`;
  `go turn.RunHooks(ctx, microphone, pcmSpeaker, s, opendotcfg.Current, asm,
  sink, turn.Hooks{Decide: rt, Prefetch: rt.Prefetch, TurnBegin: rt.TurnBegin,
  ToolBusy: rt.ToolBusy, Follow: …, Announce: …, OnClose: …, OnBarge: …})`.
  `hpsCoreFloor = 2` (line 1436) with a long comment explaining why it is not 3.
- **Read `device/internal/v2/mem/search.go` (whole file) and
  `device/internal/v2/mem/store.go` (44-135, 150-300, 536-600).**
  `Store{mu, gen, Dir, CorePath, Index, MaxTok, HalfLife, Now, Loc, Embed}`.
  `Search` calls `s.load()` (re-reads CORE + every week file) **and**
  `s.readIndex()` (full `json.Unmarshal` of `index.bm25.json`) on **every**
  call, rebuilds `ix.Chunks`, re-tokenises every chunk to build `df`, then calls
  `Embed`. It writes the index back under `if s.gen == gen`.
  `s.gen++` is bumped by `Append`, `ReplaceAt`, `DeleteAt`, `Promote`,
  `Expire`, `ConsolidateBatch`, `applyModelCore`, and four `archive.go` paths.
  `Rebuild` is called once, from `runtime/start.go:33`, at boot.
- **Read `device/internal/bindings/mic/pcm_microphone.go` (286-405) and
  `device/internal/bindings/speaker/pcm_speaker.go` (50-70, 810-975).**
  `readLoop` reads batches from a 16-deep `stream` channel and fans them out to
  subscribers with a **non-blocking** `select { case ch <- buf: default:
  subDrops++ }`; `Subscribe()` returns `make(chan []byte, 32)`.
  `PcmSpeaker` has `PumpPeriod`, `EndStream`, `Flush`, `VoiceAudible`,
  `VoiceArriving`, `VoiceSoundingUntil`; `audioChanDepth = 128`,
  `primePeriods = 24` (documented as "≈0.5s added start latency").
- **Architecture owner:** `device/internal/turn` owns the voice loop and the
  speech/tool POSTs; `device/internal/v2/runtime` owns tool dispatch;
  `device/internal/v2/llm` owns the OpenRouter client; `device/internal/opendotcfg`
  owns the settings file; `device/internal/setup` owns the settings page.
- **Existing patterns to copy:** `SPEC-decision-extensions.md` §3.1 (one table as
  the single source of truth), its §7 mutation-row registration, the
  `httptest.NewServer` + `&Client{Endpoint: srv.URL}` shape in
  `llm/client_test.go`, and the `mutation .diff` header format in
  `device/internal/v2/runtime/testdata/mutations/R-1.diff`.

**Measured on the device and against this account (2026-12-23), from
`scratch/RESPONSIVENESS_REPORT.md`:**

| Probe | Result |
|---|---|
| `Hear`, audio only | 5.0 s |
| `Hear`, text + 24 tools + 32 history messages | 33.5 s |
| `Hear`, 24 tools + 32 history messages, default | 8.86 s, **3516 reasoning tokens** |
| same + `reasoning:{"effort":"minimal"}` | 1.09 s, 90 reasoning tokens |
| same + `reasoning:{"effort":"low"}` | 1.99 s, 403 reasoning tokens |
| same + `max_tokens: 80` | 1.02 s, 78 reasoning tokens |
| same + `reasoning:{"enabled":false}` | **HTTP 400** |
| audio + 24 tools, `meta/muse-ember-1.1`, default | 9.6 s, 1328 reasoning tokens |
| audio + 24 tools, `meta/muse-ember-1.1`, `effort:minimal` | 3.97 s, 103 reasoning tokens |
| audio + 24 tools, `google/gemini-3.7-flash`, default | 7.08 s, 454 reasoning tokens |
| audio + 24 tools, `google/gemini-3.7-flash`, `effort:minimal` | 4.6 s, 182 reasoning tokens |
| Decision POST, 3 s WAV | 2.09 s |
| TTS `/audio/speech`, one sentence, 255,740 bytes | 2.09 s |
| 870 KB HTTPS POST from the Dot | 0.26 s |
| `wget https://openrouter.ai/api/v1/models` from the Dot | 0.45–0.86 s |

**Device state read over USB serial (`/dev/ttyACM0`, root):** emOS,
`EchoMuse v0.1.14`, `/sys/devices/system/cpu/online` = `0-1`,
`/tmp/server.log` has **0** `barge` lines across 55 completed voice streams,
`sub_drops=1951`, `tool.log` shows `meta/muse-ember-1.1` as the configured
`textModel`.

**Corrections to `scratch/RESPONSIVENESS_REPORT.md` that this spec applies.**
Three report claims were checked against source and are wrong; the spec does not
implement them. Two further claims were wrong in this spec's own first draft and
are recorded at §2.5 (keep-alive) and §2.2 (the `V2` wholesale replace).

1. Report E says the tool path does not reuse connections. It does.
   `turn.httpClient` is a package-level client with `http.DefaultTransport`, and
   `llm.Client.http()` falls back to `http.DefaultClient` — both keep-alive. A
   first draft of this spec also assumed that `decoder.Close`'s `d.cancel()`
   defeats pooling; that was **measured false** with a `ConnState` probe
   (§2.5, `scratch/keepalive_probe/main.go`). No keep-alive change is made.
2. Report H recommends `hpsCoreFloor = 3`. The constant's comment (server.go
   1414-1436) records a measured decision for 2 and warns that fighting the
   governor "is how you get a setting that appears to work and silently
   stops". Out of scope; the spec records it as a considered non-change.
3. Report §4 item 7 also asks for a prompt-cache hint. `prompt_tokens_details.
   cached_tokens` was `0` for the history-only probe and `116` for the
   tools-only probe, so caching is provider-side and not controllable from the
   request body here. Out of scope.

---

## 1. Overview

### 1.1 Problem

One turn currently costs, measured: ~2 s decision POST + an unbounded tool-model
completion (5–33 s) + ~2 s of buffered TTS, all while the mic goroutine is
parked. `grep -ci barge /tmp/server.log` = 0 over 55 replies, and the mic
subscriber dropped 1951 batches. The user experiences a Dot that is slow to
answer and deaf while it is answering.

### 1.2 Solution

Four changes, in priority order:

- **§3.1** Bound the tool model's reasoning with an explicit `reasoning.effort`
  and a per-request timeout, both configurable, both defaulting to **on**.
- **§3.2** Stream the TTS body and resample incrementally instead of
  `io.ReadAll`-ing the whole reply before the first sample plays.
- **§3.3** Move `respond` off the mic goroutine so `barge` and `feedFollow` can
  run while a reply is in flight.
- **§2.5** Keep-alive — investigated and **found to need no change** (the
  report's finding E was measured wrong; see §2.5).

### 1.3 Scope

| In | Out |
|---|---|
| `device/internal/v2/llm/client.go` — `reasoning` + `max_tokens` + timeout | The decision POST (`/api/alpha/decisions`) and `ack.go`'s logic |
| `device/internal/opendotcfg/v2.go` — three new `V2` fields + defaults | `mem` (index caching — report G, separate spec) |
| `device/internal/opendotcfg/file.go` — the `V2` backfill (§2.2) | `hpsCoreFloor` (report H, deliberately not changed) |
| `device/internal/v2/runtime/runtime.go` — `rt.client` populates the fields | Prompt-cache hints (report §4.7, not controllable) |
| `device/internal/turn/provider.go` — streaming resample (§2.4) | Keep-alive (report E, measured to need no change — §2.5) |
| `device/internal/turn/listen.go`, `respond.go` — off-loop turn (§2.6) | Ack clip timings (report D), the greet clip, the follow-up window |
| `device/internal/turn/player.go` — `Play(ctx, …)` (§2.6.7) | The tool registry and `speakCalls` ordering |
| `device/internal/turn/ack.go` — one argument at `playPCM` (§2.6.7) | `device/internal/v2/session` state machine |
| `device/internal/setup/http.go`, `page.html` — the three settings | `device/internal/setup/v2form.go` (deliberately untouched — §2.7) |
| `device/internal/v2/llm/client.go` — `ErrHearTimeout` classification (§2.1) | `device/cmd/server.go` (no change needed — see §2.8) |
| Tests for all of the above | |

### 1.4 Architecture principles that apply

- The listen loop must never block on the network (new, and this spec is what
  establishes it).
- The token is never logged and never in an error string (`llm/client.go` line
  336 already redacts; keep it).
- A failure must be spoken honestly: a cancelled turn says nothing, a real
  failure keeps its message (`runtime.Decide` lines 403-417 already do this;
  keep it).

---

## 2. Changes by File

### 2.1 `device/internal/v2/llm/client.go`

**What changes.** `Client` gains three fields; `Hear` and `Chat` send an
optional `reasoning` block and an optional `max_tokens`; `post` gains a
per-request timeout.

```go
// Client is one OpenRouter key. Endpoint defaults to the chat-completions URL.
type Client struct {
	Endpoint string
	Token    string
	HTTP     *http.Client

	// ReasoningEffort, when non-empty, is sent as reasoning.effort on every
	// Chat and Hear request. Empty sends nothing, which is the provider
	// default (unbounded thinking). Measured on this account: 3516
	// reasoning tokens / 8.86 s default vs 90 / 1.09 s at "minimal".
	ReasoningEffort string

	// MaxTokens, when > 0, is sent as max_tokens on every Chat and Hear
	// request. Zero sends nothing. It is a ceiling on the whole completion
	// (reasoning + answer), so a value that is too low truncates the answer;
	// it is a safety net, not the primary control.
	MaxTokens int

	// Timeout, when > 0, bounds one post. Zero keeps the caller's ctx as
	// the only deadline.
	Timeout time.Duration
}
```

`post` gains the timeout. The current signature is
`func (c *Client) post(ctx context.Context, url string, payload any, dest any) error`
and it is called from `Chat`, `Hear`, `Embed`, `Web`. **Only the body changes**;
the signature does not, so no call site moves.

```go
func (c *Client) post(ctx context.Context, url string, payload any, dest any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	// … unchanged from line 328 …
```

`http.MethodPost` is the existing call's method; the first draft's `method`
placeholder was a typo, caught in audit.

**The timeout's error must be distinguishable from a real failure.** The
timeout ctx is a child created *inside* `post`, so `context.DeadlineExceeded`
lands in the returned error but **not** in the caller's ctx — and
`Runtime.Decide` (runtime.go:403-417) classifies with `ctx.Err()` on **its own**
ctx, which a post-internal timeout never touches. Without the mapping below,
a 25 s timeout is classified as a real failure: `respond` logs
`turn: tools: …` and paints the 2 s red error LED, where §8 promises "logs
nothing and plays nothing".

`post` must therefore return a sentinel the runtime can classify. **It must be
exported** — the round-2 draft declared it unexported in package `llm` and used
it from package `runtime`, which does not compile:

```go
// ErrHearTimeout reports that a post exceeded Client.Timeout. Exported
// because Runtime.Decide, in another package, classifies it distinctly
// from a caller-side cancel.
var ErrHearTimeout = errors.New("llm: request timed out")
```

**The sentinel must cover the whole request lifecycle, not just `Do`.** A
non-streaming completion sends headers fast and its *body* slowly — the
5–33 s model thinking this spec exists to bound is exactly a slow body. A
check wrapped only around `Do` misses the dominant case: the audit probed a
slow-body handler and got `context deadline exceeded` from `ReadAll` with the
sentinel never hit. The derived ctx must be kept and checked at every error
exit:

```go
var postCtx context.Context = ctx // the caller's ctx, or the derived one
if c.Timeout > 0 {
	postCtx, cancel = context.WithTimeout(ctx, c.Timeout)
	defer cancel()
}
req, err := http.NewRequestWithContext(postCtx, …)
…
resp, err := c.http().Do(req)
if err != nil {
	return c.classify(ctx, postCtx, err)
}
defer resp.Body.Close()
body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
if err != nil {
	return c.classify(ctx, postCtx, err) // the slow-body case lands here
}
```

with:

```go
// classify maps a transport error to ErrHearTimeout when the post's own
// deadline fired and the CALLER's ctx is still live — the caller's cancel
// is classified by the caller, not here.
func (c *Client) classify(caller, derived context.Context, err error) error {
	if derived.Err() != nil && caller.Err() == nil {
		return ErrHearTimeout
	}
	return errors.New("llm: " + redact.Apply(err.Error(), []string{c.Token}))
}
```

The `caller.Err() == nil` guard is what keeps a barge-in's cancel on the
normal path: a cancelled caller ctx means the turn was claimed, and
`Runtime.Decide`'s existing `ctx.Err() != nil` check classifies it as before.
`errors` is already imported.

`Runtime.Decide` gains one check, before the `ctx.Err()` check:

```go
	if errors.Is(err, llm.ErrHearTimeout) {
		return turn.Decision{}, llm.ErrHearTimeout
	}
```

and `turn.respond` treats it like a real failure (it is one — the provider is
too slow): `logf("turn: tools: %v", err)` plus the red LED, exactly like an
HTTP 4xx today. **`turn` cannot speak a bespoke line for it** — `internal/turn`
does not import `internal/v2/llm` (verified: no `v2/llm` import in the package),
and adding one is an import cycle risk for a cosmetic line. So the timeout is
heard, not spoken, and the LED is the user signal; the log line is the
diagnostic. No retry, anywhere.

**A cleaner alternative the implementer may choose instead:** derive the
timeout in `Runtime.Decide` (`ctx, cancel := context.WithTimeout(ctx, timeout)`
around the whole `Hear` call). Then the timeout IS the caller's ctx and the
existing `ctx.Err()` classification works unchanged, at the cost of losing
per-`post` granularity for `web` and `consolidate`. Either design passes R-2 as
long as the timeout's error is classified distinctly from the caller's cancel.

`Chat` and `Hear` gain the two optional payload keys. In `Chat` the payload is
built at lines 83-89:

```go
	payload := map[string]any{
		"model":    model,
		"messages": encode(msgs),
	}
	if len(tools) > 0 {
		payload["tools"] = encodeTools(tools)
	}
```

and in `Hear` at lines 170-176 the identical shape. Both become:

```go
	payload := map[string]any{
		"model":    model,
		"messages": encode(msgs),
	}
	if len(tools) > 0 {
		payload["tools"] = encodeTools(tools)
	}
	if e := strings.TrimSpace(c.ReasoningEffort); e != "" {
		payload["reasoning"] = map[string]any{"effort": e}
	}
	if c.MaxTokens > 0 {
		payload["max_tokens"] = c.MaxTokens
	}
```

`strings` is already imported (line 15); `time` is **not** — add it to the
import block for `Timeout`.

**Verified against source:** `Chat` and `Hear` are the only two builders of a
chat-completions payload in this file (`Embed` posts `{"model","input"}` to
`/embeddings`; `Web` posts `{"model","messages","plugins"}`). Adding keys to
`Chat`/`Hear` only is correct and leaves `Embed`/`Web` byte-identical.

**Do not send `reasoning: {"enabled": false}`.** Measured: HTTP 400 on this
account. The only supported shape is `{"effort": <string>}`.

**Imports required:** add `"time"`.

**An existing test forbids `max_tokens` on the speech path, not on this one —
but the same key is asserted absent in `turn`.** `TestExchangeSSEChunks`
(`provider_test.go`) asserts `if _, ok := req["max_tokens"]; ok { t.Fatal(...) }`
on an **`exchange`** request. `exchange` builds its own `requestBody` struct in
`turn/provider.go` and is **not** touched by this spec, so that assertion still
holds. The implementer must not "helpfully" add `max_tokens` to
`turn.requestBody`; doing so breaks that test and is out of scope.

**Line count estimate:** +25 / −2.

### 2.2 `device/internal/opendotcfg/v2.go` and `file.go`

**What changes.** Three new `V2` fields with defaults.

```go
// In V2 (v2.go), alongside TextModel:
// ReasoningEffort bounds the tool model's thinking. "minimal" is the
// measured default (8.86 s -> 1.09 s). "" means "send nothing".
ReasoningEffort string `json:"reasoningEffort"`
// HearTimeoutSeconds bounds one tool-model request. 0 means "no timeout".
HearTimeoutSeconds int `json:"hearTimeoutSeconds"`
// HearMaxTokens caps one tool-model completion (reasoning + answer).
// 0 means "send nothing" — the default, because a wrong ceiling
// truncates the answer and reasoning.effort already does the work.
HearMaxTokens int `json:"hearMaxTokens"`
```

```go
// In defaultV2() (v2.go:76):
ReasoningEffort:    "minimal",
HearTimeoutSeconds: 25,
HearMaxTokens:      0,
```

**`defaultV2()` alone is NOT enough — this is the trap in this section.**
`apply` (file.go:221-223) does `if o.V2 != nil { f.V2 = *o.V2 }`: the whole `V2`
block is **replaced**, not merged field-by-field. A saved file with a `v2` block
and no `reasoningEffort` key decodes that field as `""` **regardless of
`defaultV2()`**, because `ReadOK` builds `f := Defaults()` and then overwrites
`f.V2` wholesale. The device's live `config.json` has exactly that shape — a
`v2` block with no `reasoningEffort` — so this is the shipping case, not a
hypothetical. Without the fix below, every existing device silently keeps
unbounded reasoning and the spec's headline improvement does nothing.

**Required fix in `file.go`.** `apply` must backfill the three new fields when
the overlay's `v2` block leaves them at their zero value, so an absent key means
"default", not "off":

```go
	if o.V2 != nil {
		f.V2 = *o.V2
		// A v2 block written before these keys existed must not read as
		// "explicitly off": apply replaces the whole block, so an absent
		// key arrives here as a zero value. Backfill the defaults.
		if strings.TrimSpace(f.V2.ReasoningEffort) == "" {
			f.V2.ReasoningEffort = defaultV2().ReasoningEffort
		}
		if f.V2.HearTimeoutSeconds == 0 {
			f.V2.HearTimeoutSeconds = defaultV2().HearTimeoutSeconds
		}
		if f.V2.HearMaxTokens == 0 {
			f.V2.HearMaxTokens = defaultV2().HearMaxTokens
		}
	}
```

`strings` is already imported in `file.go` (used by `trimmed`, line 148).

**The cost of this choice, stated plainly:** a user who genuinely wants
`reasoningEffort: ""` (provider default) or `hearTimeoutSeconds: 0` (no
timeout) cannot express it in the file, because the zero value is
indistinguishable from an absent key under a wholesale replace. The settings
page must therefore not offer those two values — §2.7's validation list is
amended to accept only the non-empty efforts and a timeout of 1..120. This is
the same trade `Timezone` already makes (`defaultV2()` sets `"Local"`, and an
absent key reads as `""`, which `Zone()` then treats as local).

**`file.go` therefore DOES change**, contrary to a first reading of
`overlay.V2 *V2` — the pointer carries the block, but only a merge can carry the
defaults. `V2` has no `omitempty` on the three fields, so they round-trip through
`Save` once written.

**New test required** (this is node R-3): a hand-written
`{"model":"m","v2":{"textModel":"x"}}` file must yield
`Read(path).V2.ReasoningEffort == "minimal"`. Note `TestAckSwitchesRoundTrip`
(file_test.go:219) already uses exactly this hand-written-file technique to
reach the overlay's nil-pointer path, because `Save` always writes every key —
the same reason the backfill is only observable from a hand-written file.

### 2.3 `device/internal/v2/runtime/runtime.go`

**What changes.** `rt.client` populates the three new `llm.Client` fields from
config. The current body (lines 886-894) is:

```go
func (rt *Runtime) client(cfg opendotcfg.File) *llm.Client {
	if rt.LLM != nil {
		return rt.LLM(cfg)
	}
	if cfg.Token == "" {
		return nil
	}
	return &llm.Client{Token: cfg.Token, Endpoint: strings.TrimSpace(cfg.ToolEndpoint)}
}
```

It becomes:

```go
func (rt *Runtime) client(cfg opendotcfg.File) *llm.Client {
	if rt.LLM != nil {
		return rt.LLM(cfg)
	}
	if cfg.Token == "" {
		return nil
	}
	return &llm.Client{
		Token:           cfg.Token,
		Endpoint:        strings.TrimSpace(cfg.ToolEndpoint),
		ReasoningEffort: strings.TrimSpace(cfg.V2.ReasoningEffort),
		MaxTokens:       cfg.V2.HearMaxTokens,
		Timeout:         time.Duration(cfg.V2.HearTimeoutSeconds) * time.Second,
	}
}
```

`MaxTokens` reads a third new `V2` field, `HearMaxTokens int json:"hearMaxTokens"`,
default **0** (off). It is the safety net described in §2.1 and must default to
off: a wrong ceiling truncates the answer, and `reasoning.effort` already does
the work.

**`rt.client` has three callers, not one.** Verified:
`grep -n "rt.client(" internal/v2/runtime/*.go` returns `runtime.go:378`
(`Decide`), `runtime.go:1268` (`web`), and `start.go:152` (`consolidate`). All
three get the new fields. That is intended for `Decide`; for `web` and
`consolidate` it is a **side effect worth stating**: `web_search` and memory
consolidation will also send `reasoning.effort` and be bounded by
`HearTimeoutSeconds`. Both are latency-insensitive background/secondary calls,
so bounding them is an improvement, but `HearTimeoutSeconds: 25` must not be so
low that a web search starts failing — the measured web path was not probed, so
the default is deliberately generous (25 s, versus the 70 s `streamDeadline`
`turn` already uses for a whole reply).

**Verified against source:** `time` and `strings` are both already imported in
`runtime.go`. `rt.LLM` is nil in production (`cmd/server.go` never sets it), so
the `rt.LLM != nil` branch is the test seam and must keep its shape — every
existing runtime test injects a fake through it, and those fakes will **not**
have the new fields, so they keep sending no `reasoning` key. That is why
`llm/client.go` must treat an empty `ReasoningEffort` as "send nothing" rather
than defaulting it.

**`TestHearSendsAudioAndTools` (client_test.go:129) constructs
`&Client{Endpoint, Token, HTTP}`** — a zero `ReasoningEffort`, zero `MaxTokens`,
zero `Timeout`. It asserts the body contains no token, no `:online`, no
`modalities`, that `tools` has length 1, and that `messages` carries
`input_audio`/`wav`/`heard`/`answer`. None of those assertions inspect
`reasoning` or `max_tokens`, and with a zero-value `Client` neither key is sent,
so it keeps passing unchanged.

**Line count estimate:** +10 / −1.

### 2.4 `device/internal/turn/provider.go` — streamed resample

**What changes.** `readResampled` stops buffering the whole body. It becomes a
stateful streaming resampler so `Play` can pump the first period before the
reply has finished arriving.

Today (lines 341-364):

```go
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
```

#### 2.4.1 The output must be byte-identical — and a naive chunked resample is not

`resampleLE16` (line 368) maps output sample `i` to input position
`pos = float64(i) * float64(from) / float64(to)`, `j = int(pos)`, and
interpolates between input samples `j` and `j+1`; output count is
`outN = int(int64(n) * int64(to) / int64(from))` (integer arithmetic), and any
`i` whose `j >= n-1` copies the last input sample. **Those are global indices.**
Resampling each chunk independently is therefore wrong, and it was measured:

| chunk size | output samples | equal to batch? |
|---|---|---|
| 512 B | 1086 (want 1088) | **no** |
| 1000 B | 1088 | **no** |
| 2048 B | 1088 | **no** |
| 4096 B | 1088 | yes (only because 2000 samples fit one chunk) |

The equality at 4096 is an artefact of the test input being smaller than one
chunk. The requirement is that the streaming path reproduces the **global**
mapping, which is achievable: output sample `i` needs input samples `j` and
`j+1`, so it can be emitted as soon as `j+1 < consumed`, and the tail
(`j >= n-1`) is emitted once `n` is known at EOF.

#### 2.4.2 Required algorithm

State lives on the decoder, created lazily on the first `readResampled` call:

```go
// resampleStream reproduces resampleLE16's GLOBAL index mapping one read at a
// time. It is not a per-chunk resample: output sample i is a function of
// input samples int(i*from/to) and int(i*from/to)+1 counted from the start of
// the body, so the stream must carry a global output index and a global input
// base. Per-chunk resampling produces different bytes (measured, §2.4.1).
type resampleStream struct {
	from, to int
	base     int64   // global index of in[0]
	in       []int16 // input samples read but not yet consumed by an output
	odd      byte    // a stray byte carried to the next read
	hasOdd   bool
	read     int64   // input BYTES read so far, for the cap
	limit    int64   // input-byte cap, identical to today's arithmetic
	out      int64   // output samples emitted so far (the global i)
	eof      bool
}

func newResampleStream(from, to int) *resampleStream {
	limit := int64(maxDecodedPCM())
	if from > pcm16RateHz && limit > 0 {
		if scaled := int64(limit) * int64(from) / int64(pcm16RateHz); scaled > limit {
			limit = scaled
		}
	}
	return &resampleStream{from: from, to: to, limit: limit}
}
```

The emit rule, which is the whole correctness argument:

```
for i := r.out; ; i++ {
    pos := float64(i) * float64(from) / float64(to)
    j   := int64(pos)
    if !r.eof {
        if j+1 >= r.base+int64(len(r.in)) { break }  // need sample j+1; wait
        emit interpolate(in[j-base], in[j+1-base], pos-float64(j))
        continue
    }
    n := r.base + int64(len(r.in))   // total input samples
    if i >= outN(n) { break }        // outN(n) = int(int64(n)*int64(to)/int64(from)), min 1
    if j >= n-1 { emit in[n-1-base]; continue }   // today's clamp branch
    emit interpolate(in[j-base], in[j+1-base], pos-float64(j))
}
r.out = i
```

with `interpolate` and the `int16` rounding/clamping **factored out of
`resampleLE16` and called by both**, so the arithmetic cannot drift. The
implementation must not re-derive the rounding: `resampleLE16` computes
`v := float64(a) + (float64(b)-float64(a))*frac` and passes it through
`clampI16`, which does `int16(math.Round(v))` after clamping to
`[math.MinInt16, math.MaxInt16]` (provider.go:394-400).

**Empty-body guard comes first.** When `eof` is set and
`r.base+int64(len(r.in)) == 0` and no output was ever emitted, `next` returns
`(nil, errNoAudio)` **without running the emit rule** — the rule's
`in[n-1-base]` indexes `in[-1]` when `n == 0`, and an unrecovered panic on the
turn goroutine kills the process. Likewise any `i` whose `j+1 >= n` must be
skipped, never indexed. Both were caught by audit probes (BUG #3).

`next` reads at most `limit - read` bytes — never `32 KiB` unconditionally, so
the read count can never overshoot the cap (a 32 KiB read against a limit of
5,292,000, which is not divisible by 32,768, overshoots by up to 32,767 bytes —
measured in audit as 200,000 bytes past the cap and a **non-identical** output;
BUG #2). Join a carried odd byte, drop a new trailing odd byte, append to `in`,
set `eof` when `br.Read` returns `io.EOF` **or** when `read == limit` (the cap
truncates at exactly `limit` input bytes, matching `io.LimitReader`). Then run
the emit rule, and drop a final unpaired byte at EOF/cap, matching
`raw = raw[:len(raw)-1]`.

#### 2.4.3 Decoder contract changes

- `d.done` is **no longer** set on the first call. It is set when `next` returns
  `io.EOF`.
- `Next()` keeps dispatching `kindPCM → readPCM → readResampled`; `readPCM`'s
  `d.pcmRate != pcm16RateHz` branch is unchanged.
- `d.sawAudio = true` on the first non-empty output.
- An empty body must still return `errNoAudio`, **not** `io.EOF`: today
  `readResampled` returns `errNoAudio` for `len(raw) == 0`, and a direct
  `Next()` caller depends on it. Return `errNoAudio` at EOF when no output was
  ever produced; otherwise `io.EOF`.
- A non-empty body must **not** return `errNoAudio`.

#### 2.4.4 Two existing tests constrain the shape

- **`TestHeyGenPCMPlaysAtThePlayerRate` (provider_test.go:316) must be updated
  to drain, though it may pass unchanged by arithmetic accident.** It feeds 147
  samples at 44.1 kHz, calls `src.Next()` once, asserts `len(got) == 80*2`, then
  that the second `Next()` returns `io.EOF`. Output sample `i` needs input
  `j+1 < 147` only while `i < 80`: sample 79 is
  `pos = 79*44100/24000 = 145.16`, `j = 145`, `j+1 = 146 < 147` — so the first
  `Next()` can emit all 80 samples **if the whole 294-byte body has been read
  into `in` in one 32 KiB read**, which `httptest` makes likely (audit measured
  exactly 80, not the first draft's claimed 79). The drain rewrite is still
  required, because a chunked body (real network segmentation) legitimately
  splits this, and because the spec's byte-identity guarantee is about the
  concatenation, not any single `Next()`. Rewrite as:
  `for { p, _, err := src.Next(); got = append(got, p...); if err == io.EOF { break } }`,
  then assert `len(got) == 80*2`, the sample range, and `io.EOF` exactly once.
- `TestSpeechPosterPostsOnlyToSpeechAddress` (provider_test.go:246) uses model
  `"m"`, so `speechRateHz` returns 24000 and `readPCM`'s fast path runs. It is
  unaffected — **and must stay so**: do not route the 24 kHz path through
  `resampleStream`.

**Verified against source:** `Play`'s loop (player.go:59-94) already tolerates
any chunk size — `resampler` is documented chunk-boundary safe (player.go:249-256)
and `pending` accumulates until `periodBytes`. So §3.2 needs no `player.go`
change for streaming; `player.go` changes only for §2.6.7.

**Cap behaviour must not regress.** Today `io.LimitReader(d.br, limit)` truncates
at `limit` input bytes and then resamples. The streaming version must stop at the
same input byte count and must not return `errNoAudio` for a non-empty body.

**Imports required:** none new — `bufio`, `io`, `encoding/binary`, `math` are
already imported.

**Line count estimate:** +85 / −22.

### 2.5 Keep-alive — investigated, no change required

**This section is a correction, not a change.** The source report's finding E
claimed the tool path does not reuse connections, and a first draft of this spec
proposed draining in `decoder.Close` on the theory that cancelling `streamCtx`
after a full read tears the connection down. **Both are wrong, and the claim was
measured rather than argued.**

`decoder.Close` (provider.go:294-306) calls `d.cancel()` unconditionally, which
cancels the `streamCtx` from `postSpeech`/`postJSON`. The question is whether
that cancel, issued *after* `Play` has read the body to EOF, prevents the
transport from pooling the connection. Measured with a probe that counts
distinct TCP connections via `httptest`'s `ConnState` (three sequential
POSTs, body read to EOF, `Body.Close()`, then `cancel()`):

```
cancelAfterFullRead=false -> distinct TCP conns for 3 requests: 1 (reused=true)
cancelAfterFullRead=true  -> distinct TCP conns for 3 requests: 1 (reused=true)
```

Both rows show the connection is pooled across three sequential requests. The
probe's `cancelAfterFullRead=false` branch also calls `cancel()` (deferred
differently but still called), so as written the two rows are **not** an
A/B pair — a fair critique from the audit. The conclusion still holds for the
reason the code states: by the time `cancel()` runs, `io.ReadAll` has consumed
the body to EOF and `Body.Close()` has already returned the connection to the
idle pool, so the late cancel cannot affect it. The probe at
`scratch/keepalive_probe/main.go` should be tightened during implementation to
keep the non-cancelling branch genuinely non-cancelling (hold `cancel` in a
defer that outlives the loop iteration) so the A/B is real.

**The premise is also wrong on the other side.** `turn.httpClient`
(provider.go:36) is a package-level `&http.Client{CheckRedirect: …}` with no
`Transport`, so it uses `http.DefaultTransport`, which keeps connections alive;
and `llm.Client.http()` (client.go:57-62) falls back to `http.DefaultClient`,
which does the same. `rt.client()` allocating a fresh `*llm.Client` per turn is
harmless, because the **transport** is what holds the pool, not the client
struct.

**Therefore: no code change for keep-alive.** A barge-in still needs
`d.cancel()` to unblock a mid-body reader, and `Close` keeps it. The probe lives
at `scratch/keepalive_probe/main.go` and is not part of the build.

The one real connection cost that remains is the **first** handshake of each
turn's three calls against different hosts/paths, which is inherent to using
three endpoints. It is not addressed here.

### 2.6 `device/internal/turn/listen.go`, `respond.go`, `player.go` — off-loop turn

**What changes.** `respond` moves to its own goroutine. This is the largest
change in the spec and the one that must be done exactly.

**Current call chain, all on the loop goroutine** (`runLoop`'s `select` over
`ctx.Done()` / `ch` / `tick.C`, listen.go:129-141):

```
onBatch → begin → feedCapture → speak → respond → Play → holdEar → afterSpeak
```

`respond` blocks for the whole turn: `Decide` (network), `speakCalls` (network),
`exchangeSay` (network), `Play` (network + `replyClock.wait` sleep).
`barge` and `feedFollow` are reachable only from `onBatch`, so they cannot run
until the turn is over. Measured: 0 barge events in 55 replies, `sub_drops=1951`.

#### 2.6.1 The locking rule

One new mutex, with one rule that makes the whole design checkable:

> **`s.turnMu` is a leaf lock. It is held only around short state mutations. It
> is never held across a network call, a `Play`, a `sayFixed`, a `playText`, an
> `OnClose` hook, or any other call that can block.**

Fields it guards, verified by grep over `internal/turn/*.go` (non-test):

| Field | Touched by | Guard |
|---|---|---|
| `s.sm` (`v2session.Machine`) | `markSpeaking` (respond.go:141-142), `feedFollow` (190), `barge` (205), `refreshFollow` (218-224), `afterSpeak` (234, 237), `closeButton` (253), `onBatch` (226), `poll` (262-266), `beginWakeGreet` (356), `begin` (388), `speak` (433-434) | `turnMu` |
| `s.followBuf` | `feedFollow` (180-188), `holdEar` (193), `onBatch` (205), `closeButton` (256), `finishClose` (262) | `turnMu` |
| `s.gate` (`v2session.Gate`) | `feedFollow` (184, 189), `holdEar` (194), `onBatch` (206, 231) | `turnMu` |
| `s.deafUntil` | `holdEar` (192), `deaf()` (186) | `turnMu` |
| `s.mach` (`machine`) | `begin`, `feedCapture`, `feedFollow`, `barge` | **none — loop-only.** The turn goroutine never touches it, because `speak` copies `utt` into the WAV before starting the goroutine. |
| `s.playing`, `s.capturing`, `s.inSession`, `s.endReq`, `s.button`, `s.wake` | both goroutines | none — already `atomic` |
| `s.playCancel` | `respond`, `playText`, `beginWakeGreet`, `Action`, `barge`, `closeButton` | none — already `atomic.Pointer` |
| `s.scorer`, `s.score`, `s.failModel`, `s.scorerModel` | `onBatch`, `poll`, `ensureWake` | none — loop-only |
| `s.sink` (`mem.Sink`) | `Play`, `respond` | none — `mem.Sink` has its own `sync.Mutex` (transcript.go:194) |
| `s.ring`, `s.spk` | both | none — `PumpPeriod` and `PaintSolid` are already called from the `runAck` goroutine today |

**Lock ordering.** `ackGate.claim` calls `s.hooks.ToolBusy`, which takes
`rt.mu` while holding the gate mutex (`runtime.go:124`). `turnMu` must therefore
never be held while calling into `runtime` — which is why `finishClose` releases
`turnMu` before invoking `s.hooks.OnClose`. The only orderings in the system are
`gate.mu → rt.mu` and `turnMu` alone.

#### 2.6.2 `session` gains four fields

```go
	turnMu   sync.Mutex      // guards s.sm, s.followBuf, s.gate, s.deafUntil
	turnBusy atomic.Bool     // a reply is in flight
	turnGen  atomic.Uint64   // bumped by barge, closeButton and errorLEDAsync
	errorMu  sync.Mutex      // serialises errorLED paints (§2.6.9)
```

`sync/atomic` is imported in `listen.go` (line 9) but **`sync` is not** — the
round-2 draft claimed it was. The import block (listen.go:3-14) currently has
`context`, `errors`, `math`, `sync/atomic`, `time` and four project packages.
Both `turnMu` and `errorMu` need `"sync"` added.

`turnGen` is what stops a barged turn from tearing down the session that
replaced it. Without it, the old turn's `holdEar` would deafen the new capture
and its `afterSpeak` would call `sm.PlaybackDone` in the wrong state.

#### 2.6.3 `speak` starts the goroutine; `turn` runs it

```go
func (s *session) speak(utt []byte) {
	s.capturing.Store(false)
	cfg := applyDefaults(s.cfg())
	logf("turn: model %s", cfg.Model)
	if cfg.Token == "" {
		logf("turn: no token")
		s.errorLED()
		return
	}
	// UtteranceEnded stays here, on the loop goroutine, before the
	// goroutine starts: respond's markSpeaking() expects Processing.
	// Verified: its only call site is listen.go:434.
	if s.hooks.Follow.Enabled && s.sm.State == v2session.Listening {
		_ = s.sm.UtteranceEnded()
	}
	paint(s.ring, 180, 120, 0)
	s.turnBusy.Store(true)
	go s.turn(cfg, WAV(utt))
}

// turn runs one reply off the loop goroutine. It holds turnMu only for the
// teardown, never across respond.
func (s *session) turn(cfg Config, wav []byte) {
	defer s.turnBusy.Store(false)
	gen := s.turnGen.Load()
	end := s.respond(cfg, wav)
	s.turnMu.Lock()
	stale := s.turnGen.Load() != gen
	s.turnMu.Unlock()
	if stale {
		// A barge-in or a button close already took the session over.
		return
	}
	s.holdEar() // takes turnMu itself
	if !s.hooks.Follow.Enabled {
		s.turnMu.Lock()
		s.idle()
		s.turnMu.Unlock()
		return
	}
	s.afterSpeak(end)
}
```

**`holdEar` takes `turnMu` internally**, because it is called from three
different goroutines. Verified — `grep -n "holdEar()" internal/turn/*.go`
returns six call sites: `listen.go:332`, `:344`, `:353` (all inside
`beginWakeGreet`, loop goroutine), `listen.go:438` (today's `speak`, which
becomes `turn`), and `respond.go:173` (inside `sayFixed`). `sayFixed` is reached
from `turn.Say`, which the **reminder goroutine** calls
(`runtime/start.go:176` and `:189`, plus `runtime.go:964` for a rollback
announcement) — so `holdEar` genuinely runs on three goroutines today. Callers
must therefore **not** already hold `turnMu`. Its four lines
(listen.go:191-196) each become a mutation inside a `Lock`/`Unlock` pair;
nothing in it blocks.

**`markSpeaking` is the only `s.sm` access inside `respond`** — verified:
`grep -n "s\.sm" internal/turn/respond.go` returns only lines 141-142. It is
called from respond.go:72, 78, 84 and 101, so it takes the lock itself:

```go
func (s *session) markSpeaking() {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.hooks.Follow.Enabled && s.sm.State == v2session.Processing {
		_ = s.sm.AnswerReady()
	}
}
```

`respond` calls **no other** `s.sm` method. It must not be given one: every
state transition is the loop's or `markSpeaking`'s.

**`respond`'s two error branches must check `ctx.Err()` before logging or
painting.** Verified: the `Decide` error branch (respond.go:74-80) and the
`exchangeSay` error branch (respond.go:93-103) both log and call `errorLED`
without any cancel check — the `exchangeSay` branch guards only with
`!s.endReq.Load()`, which a **barge** does not set. A barge during `Decide`
returns `context.Canceled` from `Decide`, and a barge during playback cancels
`turnCtx` so `exchangeSay` fails: both hit a user who merely interrupted with
`turn: tools: …` in the log and a 2 s red ring, where §8 promises "no log, no
LED". Both branches gain the same guard `markSpeaking`'s callers already have:

```go
	if err != nil {
		if turnCtx.Err() == nil && !s.endReq.Load() {
			logf("turn: tools: %v", err)
			s.errorLED()
		}
		s.markSpeaking()
		return false
	}
```

and the same pair in the `exchangeSay` branch, replacing `!s.endReq.Load()`
with `turnCtx.Err() == nil && !s.endReq.Load()`. The `Decide == nil` branch at
respond.go:24-36 already runs on the turn goroutine and gains the same guard.

#### 2.6.4 `afterSpeak` must not hold the lock across the cap line

Today (respond.go:228-246) `afterSpeak` calls `s.sayFixed(line)` when
`PlaybackDone` closes the session with `CapLine`, and `sayFixed` → `playText` →
`exchangeSay` is a **TTS round trip**. Holding `turnMu` across it would park the
loop goroutine for seconds and reintroduce the mic drops this spec exists to
remove. So the lock is released before speaking:

```go
func (s *session) afterSpeak(end bool) {
	if s.endReq.Load() {
		s.closeButton()
		return
	}
	s.turnMu.Lock()
	s.refreshFollow()
	if s.sm.State == v2session.Listening {
		s.turnMu.Unlock()
		return
	}
	line, closed, reason := s.sm.PlaybackDone(end)
	s.turnMu.Unlock()
	if !closed {
		paint(s.ring, 0, 80, 180)
		return
	}
	if line != "" {
		s.sayFixed(line) // no lock held
	}
	s.finishClose(string(reason))
}
```

`finishClose` takes `turnMu` around `s.followBuf = nil`, releases it, and only
then calls `s.hooks.OnClose` (which takes `rt.mu`).

#### 2.6.5 `barge` must flush the speaker and invalidate the old turn

Today `barge` (respond.go:198-210) cancels `playCancel`, calls `OnBarge`,
`sm.BargeIn()`, clears `playing` and opens a capture. Three things are missing
once it is reachable:

```go
func (s *session) barge(mono []byte) {
	if p := s.playCancel.Load(); p != nil {
		(*p)()
	}
	if s.hooks.OnBarge != nil {
		s.hooks.OnBarge()
	}
	s.turnGen.Add(1)  // the old turn must not run teardown
	s.spk.Flush()     // kill up to ~5.5s already queued on-device
	s.turnMu.Lock()
	_ = s.sm.BargeIn()
	s.gate.Reset()
	s.followBuf = nil
	s.turnMu.Unlock()
	s.playing.Store(false)
	s.mach = machine{start: time.Now(), utt: append([]byte(nil), mono...), opened: true}
	s.capturing.Store(true)
	paint(s.ring, 0, 80, 180)
}
```

**Order matters: cancel, then flush.** `barge` calls `playCancel()` first, so
the turn goroutine's `Play` is returning while `Flush` drains — and §2.6.7's
unconditional `EndStream` on the cancelled path is what disarms the discard
`Flush` armed. Without both halves the barged-in turn's own reply is silent;
this is one mechanism, not two.

1. **`s.spk.Flush()` is mandatory.** `turn.Speaker` (listen.go:26-29) is
   `PumpPeriod` + `EndStream` only — "Flush and PumpMusic are intentionally not
   part of this interface". `PcmSpeaker.Flush()` exists for exactly this
   ("kills up to ~5.5s already queued on-device", pcm_speaker.go:961) and
   `audioChanDepth = 128` means a barge without it leaves seconds of the old
   reply audible. The interface gains `Flush()`:

   ```go
   type Speaker interface {
   	PumpPeriod(data []byte) error
   	EndStream()
   	Flush() // cuts a playing voice stream immediately; a barge-in must call it
   }
   ```

   Both test doubles already have it — `memSpeaker` (player_test.go:33) and
   `blockingSpeaker` (ack_test.go:1933) — so no test double needs a new method.

2. **`turnGen.Add(1)`** stops the barged turn's `holdEar`/`afterSpeak`.

3. **`s.sm` must move to `Listening` by a legal transition — `BargeIn` is not
   one during `Processing`.** Verified: `BargeIn` (session.go:149-156) returns
   `errState` unless the state is `Speaking` or `FollowUp`, and during `Decide`
   the state **is** `Processing` (set by `UtteranceEnded` in `speak` before the
   goroutine starts). A barge during `Decide` leaves `barge`'s
   `_ = s.sm.BargeIn()` a silent no-op: the state stays `Processing`, the old
   turn's `markSpeaking` then drives `Processing → Speaking → PlaybackDone`,
   and the barged-in turn's own `feedFollow`/`afterSpeak` find a session that
   never returns to `FollowUp` — the audit traced the whole chain. The spec
   requires the transition to go through the machine, by state:

   ```go
   	s.turnMu.Lock()
   	switch s.sm.State {
   	case v2session.Speaking, v2session.FollowUp:
   		_ = s.sm.BargeIn()
   	case v2session.Processing:
   		_ = s.sm.UtteranceEnded() // was already Processing; stay, the new
   		// turn's speak() will call UtteranceEnded again safely — it is
   		// a no-op when already Processing? NO: it errors. See below.
   	}
   	s.turnMu.Unlock()
   ```

   The `UtteranceEnded` call is wrong too — it errors in `Processing`. The
   correct handling is to leave `Processing` alone: the barged-in turn's own
   `feedCapture` → `speak` will call `UtteranceEnded`, which transitions
   `Listening → Processing` — but the state is stuck in `Processing` with no
   utterance in flight. The clean rule, which the spec pins:

   ```go
   	s.turnMu.Lock()
   	if s.sm.State == v2session.Processing {
   		// The turn goroutine's markSpeaking will drive Processing →
   		// Speaking → PlaybackDone on the OLD turn. Suppress that: the
   		// old turn's markSpeaking is the only writer left, and
   		// turnGen already made its afterSpeak stale. Force the state
   		// to Listening so the new turn's speak() transitions normally.
   		s.sm.State = v2session.Listening
   		s.sm.Deadline = time.Time{}
   	} else {
   		_ = s.sm.BargeIn() // legal in Speaking and FollowUp
   	}
   	s.turnMu.Unlock()
   ```

   The direct `s.sm.State` write is deliberate and is the **only** place in the
   spec that writes the field without a `Machine` method: no `Machine` method
   performs `Processing → Listening`, and adding one to
   `internal/v2/session` is out of scope (§1.3 Out). The write is safe because
   `turnMu` is held and the turn goroutine's `markSpeaking` — the only other
   writer — takes the same lock, and `markSpeaking`'s
   `if s.sm.State == v2session.Processing` guard means a stale
   `markSpeaking` after the write is a no-op, which is exactly the
   suppression needed. `PlaybackDone` in the old turn's `afterSpeak` then runs
   in `Listening`, returns `("", false, "")` (verified: session.go:160-163),
   and `afterSpeak` takes the not-closed branch — harmless.

4. **`s.gate.Reset()`** so the barge's own 300 ms of speech does not
   immediately re-trigger a barge on the next batch.

#### 2.6.6 `onBatch` and `poll` route a wake during a turn to `barge`

`onBatch`'s current barge condition (listen.go:230-237) is
`s.playing.Load() && s.gate.Push(...)`. With the turn off-loop, `s.playing` is
set by `Play`'s `pumpOne` on the turn goroutine, so it is visible — but a turn
sitting in `Decide` has not played anything yet, and that is precisely when the
user talks over the Dot. The condition becomes `s.turnBusy.Load()`:

```go
	if s.turnBusy.Load() {
		if len(mono) > 0 && s.gate.Push(batchRMS(mono), angle, audioDuration(mono)) {
			s.barge(mono)
			return
		}
		s.wake.Store(false)
		s.button.Store(false)
		return
	}
```

This replaces the `s.playing.Load()` branch. The follow-up branch above it
(`s.sm.State == v2session.FollowUp`, line 226) is checked first and is
unchanged; `turnBusy` is false in follow-up, so the two never both fire.

The `begin` branch gains the same guard:

```go
	if s.button.Load() || s.wake.Load() {
		if s.turnBusy.Load() {
			s.wake.Store(false) // a wake during a reply is a barge, not a new turn
			s.button.Store(false)
			return
		}
		s.begin(mono, lin)
	}
```

**The `onBatch` body's remaining `s.sm`/`s.followBuf`/`s.gate` accesses are
locked too.** §2.6.1's table lists `onBatch` at lines 226, 231, 205 and 206 —
the follow-up check, the `gate.Push` in the old playing branch, and the `deaf()`
clear. The snippets above only show the new branches; the whole of `onBatch`
from line 203 down must wrap those accesses in `Lock`/`Unlock`, or the spec
fails its own `-race` acceptance criterion (the audit's BUG #8 — the first
draft's §2.6.6 code took no lock at all). Concretely, in the existing body:

- `if s.deaf()` branch (listen.go:203-208): `s.wake.Store(false)` is atomic;
  `s.followBuf = nil` and `s.gate.Reset()` take `turnMu`.
- the follow-up branch (226-229): reads `s.sm.State` — take `turnMu`.
- the `turnBusy` branch (§2.6.6's replacement for the playing branch):
  `s.gate.Push` and, on `barge`, the locked accesses inside `barge` itself.
- the muted/begin branches take no `s.sm` access.

`poll` (listen.go:274) gains the identical guard before `s.begin`, and takes
`turnMu` around its `s.sm` reads at lines 262-266.

`beginWakeGreet` takes `turnMu` around `s.sm.OpenFollow()` (line 356) and
`begin` around `s.sm.Wake(true)` (line 388) — both after their blocking work,
never across the clip.

#### 2.6.7 `replyClock.wait` must be cancellable

`replyClock.wait` (player.go:134-144) sleeps for the queued audio's full
duration, deferred from `Play`. Cancelling `turnCtx` does not interrupt that
`time.Sleep`, so a barged turn's goroutine stays parked for up to 60 s — and
`turnBusy` stays true, which would block the next turn's `begin` for that long.
It takes a context:

```go
func (c replyClock) wait(ctx context.Context, hadAudio *bool) {
	if hadAudio == nil || !*hadAudio || c.first.IsZero() || c.queued <= 0 {
		return
	}
	d := time.Duration(c.queued/2) * time.Second / 48000
	remain := d - time.Since(c.first)
	if remain <= 0 {
		return
	}
	t := time.NewTimer(remain)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}
```

`Play` gains `ctx context.Context` as its first parameter and passes it to
`wait`. **`Play`'s return values do not change** — an early `wait` returns
`(hadAudio, nil)`, because the barge path already knows it barged, and
`playPCM` checks `ctx.Err()` itself (ack.go:666, verified).

**The cancelled path must still `EndStream`.** `PcmSpeaker.Flush()` (called by
`barge`, §2.6.5) does two things: it drains the channel **and arms
`discarding`** until the stream's EOS arrives (stream.go:239-253). Today the EOS
arrives via `EndStream` at player.go:108 — but on a ctx-cancelled return,
`Play`'s error path (player.go:86-93) calls `spk.EndStream()` **only when
`hadAudio` is true**, and an early return during `wait` hits no `EndStream` at
all. A barged reply with audio queued would therefore leave the voice plane
discarding: **the barged-in turn's own reply gets swallowed** — the audit's
BUG #7, and the barge would work only once. The fix is one line, unconditional
in `Play`'s teardown:

```go
	defer func() {
		clock.wait(ctx, &hadAudio)
		if closed == false && ctx.Err() != nil {
			spk.EndStream() // release Flush's discard-until-EOS
		}
	}()
```

tracked with a `closed` flag set at the existing `EndStream` calls
(player.go:108 and the error paths), so the normal completion does not double-
end. `PcmSpeaker.EndStream` is idempotent (`p.voice.endStream()` sets
`eosPending`), so a double call is harmless, but the flag keeps it honest.
Every call site moves — **eight**, verified by grep (the round-2 draft said
"nine"; it counted the five sites in the table below plus the three test rows
and double-counted one):

| Site | Caller |
|---|---|
| `respond.go:32` | `respond`, `Decide == nil` branch |
| `respond.go:111` | `respond`, the `d.Say` branch |
| `respond.go:161` | `playText` (used by `sayFixed` and `Announce`) |
| `ack.go:665` | `playPCM`, which already has a `ctx` |
| `player_test.go:216` | `TestPlayWaitsForQueuedAudio` |
| `player_test.go:246` | `TestPlayPeriodsAre4096` |
| `player_test.go:288` | a sink test |
| `provider_test.go:280` | `TestSpeechPosterPostsOnlyToSpeechAddress` |

`TestPlayWaitsForQueuedAudio` (player_test.go:209) still passes with a live
context and must gain a cancelled-context case.

#### 2.6.8 Existing tests that must keep passing

- `respond_test.go` calls `s.respond(...)` directly on a `&session{}` literal
  (lines 34, 58, 84). A zero `turnMu` is a valid `sync.Mutex`, so `markSpeaking`
  wrapping itself in `Lock`/`Unlock` keeps them working. They must **not** be
  changed to call `speak`, which now returns before the reply is done.
- `TestWakeWhilePlayingIsIgnored` (listen_test.go:89) asserts `onCross` does not
  arm wake while `s.playing` is true. `onCross` (listen.go:175-183) reads
  `s.playing`/`s.capturing` only and is unchanged.
- `TestFollowUpIgnoresTheReplyBacklog` (player_test.go:227) calls `s.holdEar()`
  then `s.onBatch(...)` and asserts no turn starts. `holdEar` now takes
  `turnMu`; the test still passes.
- `TestButtonBeginDoesNotGreet` / `TestWakeAndButtonBeginCapturesWithoutGreet`
  (listen_test.go:366, 399) call `s.begin` directly with `turnBusy` false, so
  the new guard does not fire.
- `TestRespondWaitsForClipBeforeCancellingDecision` (ack_test.go:1936) uses
  `blockingSpeaker`, which already has `Flush`.

**Line count estimate:** listen.go +72 / −12; respond.go +45 / −8;
player.go +30 / −8 (matches §4: cancellable `wait` + `EndStream` + `closed`
flag); `Play` call sites +8 / −8.

#### 2.6.9 `errorLED` must not block the loop goroutine

`errorLED` (listen.go:508-524) sleeps for `errorLEDHold` = **2 s** on the
calling goroutine. Verified call sites: `respond.go:29, 34, 77, 99, 115` (all
inside `respond`, which now runs on the turn goroutine — an improvement), and
two that stay on the **loop** goroutine:

- `listen.go:430` — `speak`'s empty-token path.
- `listen.go:476` — `ensureWake`'s wake-model load failure.

A 2 s block on the loop is ~25 dropped mic batches, which is exactly the
symptom §3.3 exists to remove, and `ensureWake`'s path can fire on a batch
while idle. The spec requires both loop-side calls to be non-blocking:

```go
// errorLEDAsync paints the failure ring without blocking the caller. Two
// calls must not interleave their paints, and a stale call must not black
// out a ring that a newer turn has already repainted — so it serialises on
// errorMu and skips the restore when turnGen moved while it slept.
func (s *session) errorLEDAsync() {
	go func() {
		s.errorMu.Lock()
		defer s.errorMu.Unlock()
		if s.ring == nil {
			return
		}
		gen := s.turnGen.Load()
		_ = s.ring.PaintSolid(180, 0, 0)
		timer := time.NewTimer(errorLEDHold)
		select {
		case <-s.ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if s.turnGen.Load() != gen {
			return // a newer turn repainted during the hold; do not blank it
		}
		if s.ring.IsMuted() {
			s.ring.RestoreMuteRing()
			return
		}
		_ = s.ring.PaintSolid(0, 0, 0)
	}()
}
```

The body inlines `errorLED` (listen.go:508-524) rather than calling it, because
`errorLED`'s unconditional trailing black paint is exactly what must be skipped
when a newer turn repainted during the 2 s hold. Every other line —
the `s.ring == nil` guard, the `IsMuted`/`RestoreMuteRing` pair, the
`ctx.Done()`/`timer.C` select — is copied from `errorLED` unchanged.

**`errorMu` is taken by the synchronous `errorLED` too.** The mutex exists so
two paints never interleave; if only `errorLEDAsync` locks it, a synchronous
`respond`-side `errorLED` (respond.go:29, 34, 77, 99, 115) can interleave with
an async paint exactly as before. `errorLED` gains the same
`s.errorMu.Lock(); defer s.errorMu.Unlock()` pair — the audit's BUG #6. This
also serialises an async paint behind a synchronous one, which is the correct
ordering: the failure that started first paints first.

Both loop-side call sites — `speak`'s empty-token path (listen.go:430) and
`ensureWake`'s load failure (listen.go:476) — use `errorLEDAsync`.
`respond`'s five calls (respond.go:29, 34, 77, 99, 115) keep the synchronous
`errorLED`, which is correct on the turn goroutine and must stay blocking so a
failed turn's red ring is visible before the next turn starts.

`errorLED` gains only the `errorMu` pair — nothing else in it changes, and a 2 s
hold on the turn goroutine still costs nothing.

#### 2.6.10 `speak`'s `s.sm` read takes `turnMu`

`speak` reads `s.sm.State` at listen.go:433 to decide whether to call
`UtteranceEnded`. That read is safe by ordering — `turnBusy` is false, so no
turn is in flight and `markSpeaking` cannot be running concurrently — but the
invariant is subtle and one future edit could break it silently. The spec
requires the read to take `turnMu` anyway, so the rule "every `s.sm` access
holds `turnMu`" has no exceptions to remember.

### 2.7 `device/internal/setup/http.go` and `page.html`

**What changes.** The three new settings appear on the settings page and are
written by `postSettings`.

**The three reads go in `postSettings` (http.go), NOT in `applyV2` — this is a
hard placement rule, not a preference.** `applyV2` lives in
`internal/setup/v2form.go` (verified: `grep -n "func applyV2"` returns
`v2form.go:16`), and its house style **skips empty form values**: `setInt`
returns nil on `""` (v2form.go:167-169), and every string field is guarded
`if v := strings.TrimSpace(form.Get(key)); v != ""` (v2form.go:66, 70, 74).
Following that style would turn an empty `reasoningEffort` post into a silent
no-op instead of the §2.7-mandated 400 — the exact defect the audit found
(BUG #5).

So `postSettings` gains, next to `next.AckPrefetch` (http.go:525-527):

```go
	// Presence-gated: the base form (no v2 fields) keeps 303. The three
	// reads sit inside the f["reasoningEffort"] / f["hear..."] presence
	// checks, NOT behind f.Get("v2")=="1" alone — the page sends v2=1 as a
	// hidden input on every save, so gating on it alone does not gate.
	if raw, ok := f["reasoningEffort"]; ok {
		switch e := strings.TrimSpace(raw[0]); e {
		case "":
			// blank means "keep the current value" — the select always
			// posts one of four values, so a blank is hand-built
		case "minimal", "low", "medium", "high":
			next.V2.ReasoningEffort = e
		default:
			http.Error(w, "bad reasoning effort", http.StatusBadRequest)
			return
		}
	}
	if raw, ok := f["hearTimeoutSeconds"]; ok {
		if err := setIntV2(&next.V2.HearTimeoutSeconds, raw[0], 1, 120, "Hear timeout"); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if raw, ok := f["hearMaxTokens"]; ok {
		if err := setIntV2Optional(&next.V2.HearMaxTokens, raw[0], 1, 4096, "Hear max tokens"); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
```

`f` is `r.Form` (http.go:479), an `url.Values` (`map[string][]string`), so
`f["key"]` returns `([]string, bool)` and `raw[0]` is the posted value — the
two-value index is the presence test; `f.Get("key")` cannot tell absent from
empty.

**The presence check is the load-bearing line.** The page posts
`v2=1` as a **hidden input on every save** (verified: page.html:629), so
gating the three reads on `f.Get("v2") == "1"` gates nothing — the base form
in `TestSettingsAckSwitchesSave` (http_test.go:402) posts no
`reasoningEffort`/`hearTimeoutSeconds`/`hearMaxTokens` keys, and a bare
`f.Get` returns `""`, which a required-field helper turns into a 400. The
audit probed exactly this against the live `setup.App`: the current code saves
the base form with 303, and a required-field read breaks it. `f["key"]`'s
two-value form is the difference between "absent" and "empty".

Two helpers, both new, both in `http.go` — `v2form.go`'s `setInt` is
deliberately NOT reused (its empty policy is the opposite of what these need,
and the two policies must not be confused):

```go
// setIntV2 parses a required integer field for a form that posted the key.
// An empty or non-numeric value is an error: the page always renders a
// value, so an empty post is malformed, not "use the default".
func setIntV2(dst *int, raw string, lo, hi int, label string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errString(label + " is required.")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return errString(label + " is out of range.")
	}
	*dst = n
	return nil
}

// setIntV2Optional parses an optional integer field. Blank keeps the
// previous value (dst untouched): the page renders an empty input when the
// feature is off, and 0 is the struct's "off" that §2.2's backfill reads
// as "absent". A present-but-invalid value is still an error.
func setIntV2Optional(dst *int, raw string, lo, hi int, label string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil // keep previous
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return errString(label + " is out of range.")
	}
	*dst = n
	return nil
}
```

`errString` is already declared in `setup` — in `http.go` (line 831, verified;
`v2form.go` merely uses it at line 31) — so both helpers sit in the same file
as the type they reference. `strconv` is already imported in `http.go` (used
for `recentTurns` at line 531).

**The page never fabricates a value.** `page.html` renders:

```html
<label>Hear timeout (s)<input type="number" name="hearTimeoutSeconds" min="1" max="120" value="{{.Cfg.V2.HearTimeoutSeconds}}"></label>
<label>Hear max tokens<input type="number" name="hearMaxTokens" min="1" max="4096" value="{{if ne .Cfg.V2.HearMaxTokens 0}}{{.Cfg.V2.HearMaxTokens}}{{end}}"></label>
```

`hearTimeoutSeconds` always renders its real value (default 25). For
`hearMaxTokens`, `{{if ne .Cfg.V2.HearMaxTokens 0}}…{{end}}` renders **an
empty input when the cap is off** — never a fabricated `256`. A blank submit
keeps the cap off; typing a number turns it on; clearing the input back to
blank keeps whatever was typed (documented on the page: "blank keeps the
current setting; the default is off"). Turning it off again is not offered —
that is the §2.2 zero-value collision, stated as a cost, not hidden. The
round-3 draft's `value="256"` fabrication was the defect: the first save
would have silently enabled a 256-token cap on every device, and once saved it
could not be turned off. The `ne` template function is Go's standard
`text/template` comparator and needs no registration in a Go `html/template`
page.

**`errString` label text**: `Hear timeout is required.` / `Hear max tokens is
out of range.` — same voice as `v2form.go`'s existing labels.

`changedFields` gains the three `add(...)` lines (after http.go:600).

**A new test is required and is missing from the round-2 draft**:
`TestSettingsHearFieldsSave` in `internal/setup/http_test.go` posting the base
form from `TestSettingsAckSwitchesSave` (http_test.go:402) **plus**
`&reasoningEffort=minimal&hearTimeoutSeconds=25&hearMaxTokens=` — expecting
`StatusSeeOther`, not 400 — and asserting the saved file carries
`"reasoningEffort": "minimal"` and `"hearTimeoutSeconds": 25` and
**`"hearMaxTokens": 0`** — `Save` marshals the whole `V2` struct and the
field has **no `omitempty`** (§2.2), so a blank submit writes an explicit 0,
exactly as the audit proved with the real no-`omitempty` `weeklyHour` field
(written as `0`). Asserting "no write" would be asserting behaviour `Save`
does not have; the honest assertion is the 0, and 0 is the value §2.2's
backfill reads as "absent/cap off", which is the semantic the blank submit
intends. The existing `TestSettingsAckSwitchesSave` must keep passing
unchanged, which is the regression guard for the default config's
saveability.

Validation, because `postSettings` is a form endpoint and an unchecked or
malformed value must not reach the device:

- `reasoningEffort`: the page is a `<select>` with `"minimal"`, `"low"`,
  `"medium"`, `"high"`. An unknown value → 400. An **empty** post means "keep
  the current value" (a no-op, like every other field on this form) — not a 400
  and not a silent reset; the round-2 draft contradicted itself here.
- `hearTimeoutSeconds`: required, `1..120`, out of range or empty → 400. The
  page renders `value="25"` (the default), so an empty post only comes from a
  hand-built request and 400 is right there.
- `hearMaxTokens`: **optional** — `1..4096` when present; **blank keeps the
  previous value**. `setIntV2Optional` leaves `dst` untouched on blank, so
  `next.V2.HearMaxTokens` stays `prev.V2.HearMaxTokens`. `Save` marshals the
  whole `V2` struct with **no `omitempty`** (§2.2), so whatever the value is —
  the default 0 or a user's 256 — it is written; there is no conditional write,
  and the required test asserts the written `"hearMaxTokens": 0` for a blank
  submit on a default config. The equivalence that makes this safe:
  an explicit 0, an absent key, and "cap off" all read the same under §2.2's
  wholesale-replace backfill. A **user-set cap is never silently disabled** by
  a blank submit, because blank keeps the previous value — the only way the
  page could regress a 256 to 0 is by posting `hearMaxTokens=0`, which the
  helper rejects (out of range, `lo=1`). Out of range → 400.

`page.html` gets three inputs next to the existing ack checkboxes (after line
595), inside the same `<form action="/settings">`, each with
`{{if .Cfg.V2.ReasoningEffort}}`-style prefill. An unchecked box is absent from
the form, which is why the three values use text/number inputs, not checkboxes.

**Line count estimate:** http.go +48 / −0; page.html +12 / −0. (Matches §4's row; §2.7's two code blocks total ~60 lines.)

### 2.8 Files NOT changed

- `device/internal/turn/ack.go` — the decision POST and `ackGate` are untouched;
  `runAck` already runs on its own goroutine. The **only** change is one
  argument at `ack.go:665` (`playPCM` passes its existing `ctx` into the new
  `Play` signature, §2.6.7). The report's finding D (ack serialisation) is a
  separate change and is **out of scope** here.
- `device/internal/turn/ack_files.go` — clip building and `manifest.json`
  untouched.
- `device/internal/v2/session/session.go`, `gate.go` — the state machine is
  correct as written; the bug is that `turn` never lets it be driven
  concurrently. No change.
- `device/internal/v2/mem/*` — index caching (report G) is a separate spec.
- `device/cmd/server.go` — `hpsCoreFloor` deliberately stays 2 (§1.3 Out). The
  `Hooks` literal needs no new field: `Hooks` already carries everything §2.6
  needs.
- `device/internal/turn/turn.go` — `Config` is unchanged; the three new
  settings are `V2`-only and reach `llm.Client` through `rt.client`, not
  through `turn.Config`.
- `device/internal/turn/say.go` — `Say` reads only atomics; unchanged.

**Corrected during discovery** — two files first read as "no change" that do
change, both because a first reading of the source was wrong:

- `device/internal/opendotcfg/file.go` — `overlay.V2 *V2` looks like it carries
  new `V2` fields for free. It does not: `apply` replaces the whole block, so
  §2.2's backfill is required.
- `device/internal/turn/player.go` — `Play` tolerates any chunk size, so it
  looked untouched by §3.2. It changes for §2.6.7: `Play` gains a `ctx` and
  `replyClock.wait` becomes cancellable.

---

## 3. Data Flow

### 3.1 Bounded reasoning

```
config.json  v2.reasoningEffort = "minimal"
   → opendotcfg.Read (per turn, in Runtime.Decide → rt.cfg())
   → rt.client(cfg)  builds llm.Client{ReasoningEffort: "minimal", Timeout: 25s}
   → client.Hear(...)  payload gains {"reasoning":{"effort":"minimal"}}
   → post()  wraps ctx in context.WithTimeout(ctx, 25s)
   → OpenRouter  /chat/completions
   → Message{Content, Calls}  (unchanged)
   → Runtime.Decide  splitHeardAnswer / speakCalls  (unchanged)
```

`rt.cfg()` reads the file per turn, so a settings change applies on the next
turn with no restart — the same property `mailAccount()` already relies on
(`cmd/v2wire.go:38`).

`rt.client` has three callers (`Decide`, `web`, `consolidate`), so the effort and
timeout also apply to `web_search` and memory consolidation — intended, and the
25 s default is deliberately generous for them (§2.3).

### 3.2 Streamed speech

```
Runtime.Decide → Decision{Say}
   → respond → exchangeSay(turnCtx, cfg, d.Say)
   → postSpeech → decoder{kind: kindPCM, pcmRate: 44100}
   → Play loop:  src.Next() → readPCM → readResampled → resampleStream.next(br)
                  → one resampled chunk → rs.push → pending → pumpOne → speaker
   (repeats until EOF; the first period plays as soon as 4096 bytes exist)
```

Before: `io.ReadAll` of the whole 255,740-byte body, then one resample, then the
first period. After: the first period is pumped after the first 32 KiB read.

### 3.3 Off-loop turn

```
loop goroutine                         turn goroutine
──────────────                         ──────────────
onBatch(mic)
  capturing → feedCapture
    endpoint → speak(utt)
      capturing=false
      turnBusy=true
      go turn(cfg, wav) ─────────────▶ turnMu.Lock
                                        respond(cfg, wav)
                                          sm.UtteranceEnded (locked)
                                          Decide (unlocked, network)
                                          speakCalls (unlocked, network)
                                          exchangeSay (unlocked, network)
                                          Play (unlocked, speaker)
                                        holdEar (locked)
                                        afterSpeak (locked)
                                        turnMu.Unlock
onBatch(mic)  ← keeps draining
  turnBusy && gate.Push → barge(mono)
    playCancel()   ← cancels turnCtx → Play returns early (§2.6.7)
    turnGen.Add(1) ← the old turn skips holdEar/afterSpeak
    spk.Flush()    ← kills the ~5.5s already queued (§2.6.5)
    turnMu: sm.BargeIn(); gate.Reset(); followBuf = nil
    capturing=true → new capture
```

### 3.4 Keep-alive

No change. Measured: cancelling the request context after the body has been
read to EOF does not prevent connection reuse (§2.5). `decoder.Close` keeps its
`d.cancel()`, which a barge-in needs to unblock a mid-body reader.

---

## 4. File Change Summary

| File | Change | Lines | Risk |
|---|---|---|---|
| `device/internal/v2/llm/client.go` | `ReasoningEffort`, `MaxTokens`, `Timeout`; payload keys; timeout in `post` | +25 / −2 | LOW — additive; existing tests inspect keys, not whole maps |
| `device/internal/opendotcfg/v2.go` | 3 fields + 3 defaults | +12 / −0 | LOW — but a missing default silently disables §3.1 |
| `device/internal/v2/runtime/runtime.go` | `rt.client` populates the 3 fields | +10 / −1 | LOW |
| `device/internal/turn/provider.go` | `resampleStream` (global-index) | +85 / −22 | **HIGH** — audio path; must be byte-identical |
| `device/internal/turn/listen.go` | `speak` → `go turn`; `turnMu`/`turnBusy`/`turnGen`/`errorMu`; `Speaker.Flush`; barge guard in `onBatch`/`poll`; non-blocking `errorLED` on the loop | +72 / −12 | **HIGH** — new concurrency |
| `device/internal/turn/respond.go` | `turn` wrapper; `markSpeaking`/`afterSpeak`/`barge`/`feedFollow`/`closeButton`/`finishClose` locking | +45 / −8 | **HIGH** — new concurrency |
| `device/internal/turn/player.go` | `Play(ctx, …)`; cancellable `replyClock.wait`; unconditional `EndStream` on the cancelled path | +30 / −8 | **HIGH** — signature change at **eight** call sites; a missed `EndStream` swallows the next reply |
| `device/internal/setup/http.go` | 3 presence-gated reads in `postSettings` (NOT `applyV2`), `setIntV2`, `setIntV2Optional`, `changedFields` | +48 / −0 | LOW |
| `device/internal/setup/v2form.go` | **no change** — listed because §2.7's placement rule depends on its empty-value style | 0 | — |
| `device/internal/setup/page.html` | 3 inputs | +12 / −0 | LOW |
| `device/internal/v2/llm/client_test.go` | 3 new tests (payload keys, timeout, slow-body sentinel) | +90 / −0 | — |
| `device/internal/turn/provider_test.go` | update `TestHeyGenPCMPlaysAtThePlayerRate` to drain; stream-vs-batch equality at 4 chunk sizes | +80 / −15 | — |
| `device/internal/turn/listen_test.go` | off-loop + barge tests (incl. barge during `Processing`) | +140 / −0 | — |
| `device/internal/turn/player_test.go` | `Play` ctx arg at 3 call sites; cancelled-ctx case; `EndStream`-on-cancel | +40 / −3 | — |
| `device/internal/setup/http_test.go` | `TestSettingsHearFieldsSave` (§2.7) + keep `TestSettingsAckSwitchesSave` green | +45 / −0 | — |
| `device/internal/v2/runtime/runtime_test.go` | `TestHearTimeoutIsAFailureNotACancel` (R-10) | +30 / −0 | — |
| `device/internal/v2/llm/testdata/mutations/` (new dir) | R-1, R-2 | — | — |
| `device/internal/turn/testdata/mutations/` (new dir) | R-4..R-9 | — | — |
| `device/internal/v2/runtime/testdata/mutations/` | R-10 (dir exists) | — | — |
| `device/internal/opendotcfg/testdata/mutations/` | R-3 (dir exists) | — | — |

---

## 5. Implementation Order

1. **`llm/client.go` + `opendotcfg/v2.go` + `opendotcfg/file.go` (the backfill) +
   `runtime.go`.** Verify with
   `cd device && ~/.local/go/bin/go test ./internal/v2/llm/ ./internal/opendotcfg/ ./internal/v2/runtime/`.
   New tests: payload carries `reasoning.effort` when set and omits it when
   empty; `max_tokens` likewise; `Timeout` cancels a handler that sleeps; a
   hand-written partial `v2` block still yields the defaults (R-3). The backfill
   is **not** optional — without it step 1 ships a no-op (§2.2).
2. **`provider.go` streamed resample.** Verify byte-identity against
   `resampleLE16` over a generated 44.1 kHz buffer at **several chunk sizes**
   (512, 1000, 2048, 4096 bytes — §2.4.1 shows a single chunk size is not
   evidence), including an odd total length and a body longer than the cap.
   Update `TestHeyGenPCMPlaysAtThePlayerRate` to drain (§2.4.4). Then run the
   whole `turn` package.
3. **`player.go` `Play(ctx, …)` + `Speaker.Flush()`, then `listen.go` +
   `respond.go` off-loop turn.** `Play`'s signature change must land before the
   goroutine, because §2.6.7's cancellable `wait` is what makes a barge
   actually stop the turn. Verify with `go test -race ./internal/turn/`. This
   step must not be merged without `-race`: the whole point is a new goroutine
   touching `s.sm`.
4. **`setup/http.go` + `page.html`.** Verify a rejected `reasoningEffort`
   returns 400 and does not save; a valid one round-trips.
5. **Device check.** Deploy, then confirm on the box: `tool.log` shows a
   `send_email`-class turn completing; `/tmp/server.log` gains a `barge` line
   when you talk over a reply; `sub_drops` stops climbing during a reply.

---

## 6. Acceptance Criteria

- [ ] `Hear` and `Chat` send `reasoning.effort` when `Client.ReasoningEffort`
      is non-empty and send **no** `reasoning` key when it is empty.
- [ ] `Hear` and `Chat` send `max_tokens` only when `Client.MaxTokens > 0`.
- [ ] `Embed` and `Web` payloads are byte-identical to before.
- [ ] A `post` with `Timeout > 0` fails a handler that sleeps longer than the
      timeout; with `Timeout == 0` it does not.
- [ ] `defaultV2()` sets `ReasoningEffort: "minimal"`, `HearTimeoutSeconds: 25`,
      `HearMaxTokens: 0`.
- [ ] A hand-written `{"model":"m","v2":{"textModel":"x"}}` file yields
      `Read(path).V2.ReasoningEffort == "minimal"` and
      `HearTimeoutSeconds == 25` — the wholesale-`V2`-replace trap of §2.2.
- [ ] `Save` then `Read` round-trips all three fields.
- [ ] The streamed resample output is **byte-identical** to `resampleLE16` for
      the same input at chunk sizes 512, 1000, 2048 and 4096 bytes, including
      an odd-length body and a body past the cap.
- [ ] `TestHeyGenPCMPlaysAtThePlayerRate` drains the stream and still expects
      exactly 80 output samples from 147 input samples at 44.1 kHz.
- [ ] A reply longer than 32 KiB pumps its first speaker period before the body
      has been fully read.
- [ ] An empty TTS body still returns `errNoAudio`, not `io.EOF`.
- [ ] `Play` with a cancelled ctx returns promptly instead of sleeping for the
      queued audio duration.
- [ ] `barge` calls `s.spk.Flush()`; the `Speaker` interface declares `Flush()`.
- [ ] A barge-in during a reply cancels playback and opens a new capture, and
      `s.sm` shows no data race under `-race`.
- [ ] A barged reply with audio queued still lets the **next** turn's reply
      play: `Play` calls `EndStream` on the cancelled path, releasing `Flush`'s
      discard-until-EOS.
- [ ] A `post` that hits `Client.Timeout` is classified distinctly from a
      caller cancel — it is a real failure, not silence.
- [ ] An empty or 1-byte TTS body returns `errNoAudio`; it never panics.
- [ ] A body longer than the cap stops at exactly `limit` input bytes; the
      output is byte-identical to the batch path's truncated output.
- [ ] A barged turn does not run `holdEar`/`afterSpeak` (`turnGen` guard).
- [ ] `turnMu` is never held across `Decide`, `speakCalls`, `exchangeSay`,
      `Play`, `sayFixed` or `OnClose`.
- [ ] `speak`'s and `ensureWake`'s `errorLED` calls do not block the loop
      goroutine for `errorLEDHold`; a stale async error paint does not black
      out a newer turn's ring.
- [ ] `sub_drops` in `/tmp/server.log` does not climb while a reply is playing.
- [ ] `postSettings` rejects an unknown `reasoningEffort` with 400 and writes
      nothing; an empty post is a no-op, not a 400.
- [ ] `TestSettingsAckSwitchesSave` (http_test.go:373) passes unchanged — the
      default config stays saveable.
- [ ] A barge during `Decide` (state `Processing`) leaves the machine in
      `Listening`, so the barged-in turn's session opens normally.
- [ ] A barge during `Decide` or playback produces no log line and no red LED.
- [ ] A slow **body** (headers fast, body slow) over `Client.Timeout` returns
      `llm.ErrHearTimeout`, not a raw `context deadline exceeded`.
- [ ] `ErrHearTimeout` is exported and compiles from package `runtime`.

## 7. Acceptance rows (SPEC-47)

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | `Hear` sends `reasoning.effort` from `Client.ReasoningEffort` and omits the key when empty | `internal/v2/llm/client_test.go::TestHearSendsReasoningEffort` | `internal/v2/llm/testdata/mutations/R-1.diff` | 2026-12-23 |
| R-2 | `post` bounds one request with `Client.Timeout` | `internal/v2/llm/client_test.go::TestPostTimeout` | `internal/v2/llm/testdata/mutations/R-2.diff` | 2026-12-23 |
| R-3 | A hand-written partial `v2` block still yields the defaults | `internal/opendotcfg/file_test.go::TestDefaultReasoningEffortSurvivesPartialV2` | `internal/opendotcfg/testdata/mutations/R-3.diff` | 2026-12-23 |
| R-4 | The streamed resample is byte-identical to `resampleLE16` | `internal/turn/provider_test.go::TestStreamedResampleMatchesBatch` | `internal/turn/testdata/mutations/R-4.diff` | 2026-12-23 |
| R-5 | `respond` runs off the loop goroutine, so a barge during playback opens a capture | `internal/turn/listen_test.go::TestBargeDuringReplyOpensCapture` | `internal/turn/testdata/mutations/R-5.diff` | 2026-12-23 |
| R-6 | `turnMu` guards `s.sm`, so a barge during `Decide` does not race | `internal/turn/listen_test.go::TestBargeDuringDecideNoRace` | `internal/turn/testdata/mutations/R-6.diff` | 2026-12-23 |
| R-7 | A barged turn does not run its teardown (`turnGen`) | `internal/turn/listen_test.go::TestBargedTurnSkipsTeardown` | `internal/turn/testdata/mutations/R-7.diff` | 2026-12-23 |
| R-8 | `Play` returns promptly on a cancelled ctx | `internal/turn/player_test.go::TestPlayReturnsOnCancelledCtx` | `internal/turn/testdata/mutations/R-8.diff` | 2026-12-23 |
| R-9 | `Play` calls `EndStream` on the cancelled path, so the next reply is not swallowed | `internal/turn/player_test.go::TestCancelledPlayStillEndsStream` | `internal/turn/testdata/mutations/R-9.diff` | 2026-12-23 |
| R-10 | A `Client.Timeout` failure (headers or body) is distinct from a caller cancel | `internal/v2/llm/client_test.go::TestPostTimeoutBodySlowReturnsSentinel` + `internal/v2/runtime/runtime_test.go::TestHearTimeoutIsAFailureNotACancel` (fake reads cfg, not zero-Timeout — see below) | `internal/v2/runtime/testdata/mutations/R-10.diff` | 2026-12-23 |

Mutation files use the format of
`device/internal/v2/runtime/testdata/mutations/R-1.diff`: a prose header naming
the spec section, the claim, the node, the exact mutant, the apply command, and
the expected outcome, followed by a context diff. R-3's mutant deletes the
three backfill `if` blocks from `apply`, which is exactly the "defaultV2() is
enough" mistake §2.2 names — the node must fail. R-4's mutant resets the
stream's global output index and input base at each `next` call (the per-chunk
resample §2.4.1 measured as wrong) — the node must fail at chunk sizes 512, 1000
and 2048. R-5's mutant restores the synchronous `s.speak(utt)` body, removing
the `go s.turn(...)` line. R-6's mutant removes the `turnMu` pair from
`markSpeaking`. R-7's mutant removes `s.turnGen.Add(1)` from `barge`, so a
barged turn runs `holdEar` on the new capture. R-8's mutant replaces
`replyClock.wait`'s `select` with the original `time.Sleep`. R-9's mutant
deletes the cancelled-path `EndStream`. R-10's mutant makes `post` return the
caller-cancel error shape for a timeout, so `Decide` misclassifies it.

**R-10's node must not rely on the existing runtime fakes.** Every one of the
ten `rt.LLM` injections in `runtime_test.go` returns
`&llm.Client{Endpoint, Token, HTTP}` — a **zero `Timeout`** — and `Decide`
returns the fake's client verbatim, so `cfg.V2.HearTimeoutSeconds` never
reaches the request. A node built on those fakes passes with or without the
mutant. `TestHearTimeoutIsAFailureNotACancel` must instead let the test's
`LLM` closure set the fields — the closure receives `cfg opendotcfg.File`, so
it reads `cfg.V2.HearTimeoutSeconds`/`ReasoningEffort` itself and builds
`&llm.Client{Timeout: time.Duration(cfg.V2.HearTimeoutSeconds) * time.Second,
…}` against an `httptest` server that sleeps past it. That exercises the real
`rt.client` mapping and the sentinel end-to-end; the fake-based tests are
unchanged and keep covering what they cover today.

**The node lives in `llm`, not just `runtime`.** Two tests are required for
R-10, registered as one row: `internal/v2/llm/client_test.go::
TestPostTimeoutBodySlowReturnsSentinel` (a handler that sends headers fast and
the body slow, past `Timeout`, asserting `ErrHearTimeout` — the round-2
slow-body case that the `Do`-only guard missed) and the runtime-side
`TestHearTimeoutIsAFailureNotACancel` (asserting `Decide` returns
`llm.ErrHearTimeout`, not `context.Canceled`, and that `turnCtx` is still
live). The `runtime` test without the `llm` test would not pin
`classify`'s body-read branch — the mutant R-10 targets.

## 8. Edge Cases

| Case | Expected |
|---|---|
| `reasoningEffort` decodes as `""` (only via a hand-built `llm.Client`, never via the file — §2.2's backfill replaces `""` with `"minimal"`) | No `reasoning` key is sent; provider default applies; no error |
| Provider rejects `reasoning.effort` (400) | `post` returns `llm: http 400: …`; `Decide` returns it; `respond` calls `errorLED`; turn ends. **No fallback retry** — a retry would double the latency the spec exists to remove |
| `Timeout` fires mid-`Hear` (slow headers **or slow body**) | `post` returns `llm.ErrHearTimeout` via `classify` — the derived ctx is dead, the caller's is live; it is a **real failure**, logged and spoken — not a silent cancel, and not classified by `ctx.Err()` on the caller's ctx, which the post-internal timeout never touches |
| `Timeout` fires but the ctx is the caller's own cancel | `ctx.Err()` is `context.Canceled`, not `DeadlineExceeded`, so `post` does not wrap it; `Decide`'s existing check classifies the cancel |
| Barge cancels `Play` after audio was queued | `Flush` drained the channel and armed discard; `Play`'s unconditional `EndStream` on the cancelled path disarms it, so the next turn's reply is **not** swallowed |
| TTS body is empty (or a single byte) | `next` returns `errNoAudio` **without running the emit rule** — `in[n-1-base]` would index `in[-1]` and panic the turn goroutine |
| TTS body is empty | `readResampled` returns `errNoAudio` at EOF when no output was ever produced — **not** `io.EOF`, which would change a direct `Next()` caller's contract |
| TTS body has an odd byte count | The stray byte is carried and joined to the next chunk; a trailing odd byte at EOF is dropped, matching `raw = raw[:len(raw)-1]` |
| TTS body exceeds the cap | Reads at most `limit - read` bytes per `next` call, so `read` lands on exactly `limit`; output is byte-identical to the batch path; no `errNoAudio`; `Play` reports `capped` |
| TTS body arrives in 512-byte TCP segments | Output is still byte-identical to `resampleLE16` — the global index mapping (§2.4.1) is what makes this true |
| A chunk contains only a stray odd byte | `next` returns an empty slice and no error; `Play`'s loop tolerates `len(pcm) == 0` |
| `pcmRate == pcm16RateHz` (non-HeyGen model) | `readPCM`'s fast path is unchanged; `resampleStream` is never constructed |
| Barge-in while `Decide` is in flight | `playCancel` cancels `decideCtx`; `Decide` returns `context.Canceled`; `respond`'s error branch sees `turnCtx.Err() != nil` and logs nothing, paints nothing; `barge`'s state fix moves `Processing → Listening`; the new capture proceeds and its own `speak` transitions normally |
| Barge-in while `exchangeSay` is in flight | `playCancel` cancels `turnCtx`, so `decoder.Close`'s `d.cancel()` unblocks the mid-body reader; `Play`'s cancelled path calls `EndStream`, disarming `Flush`'s discard; `respond`'s `exchangeSay` error branch sees `turnCtx.Err() != nil` — no log, no red LED |
| Barge-in while an **ack clip** plays | `runAck` plays on `playCtx`, not `decideCtx` — `barge` cancels `playCancel` which is `turnCtx`, so the clip is cut. `gate.finishClip` still runs via defer, so `skipAndWait` cannot hang |
| Button press during a reply | `Action` sets `endReq` and cancels `playCancel`; the turn goroutine's `afterSpeak` sees `endReq` and calls `closeButton` — now from the turn goroutine, so `closeButton` takes `turnMu` and must also `turnGen.Add(1)` |
| Two turns requested at once | `turnBusy` blocks the second; `onBatch` routes it to `barge` |
| A barge lands while `Decide` holds no lock but `runAck` holds the gate | `gate.claim` consults `ToolBusy` under the gate mutex; `turnMu` is not held, so no ordering violation |
| The reminder goroutine calls `turn.Say` during a turn | `Say` reads `s.playing`/`s.capturing` (atomics) and returns false; if it proceeds, `sayFixed` → `holdEar` takes `turnMu` |
| `afterSpeak` closes on `CapLine` | `turnMu` is released **before** `sayFixed`, so the loop keeps draining the mic during the cap line |
| The token is missing and a turn is requested | `speak` calls `errorLEDAsync`, so the loop keeps draining the mic during the 2 s red ring |
| The wake model fails to load | `ensureWake` calls `errorLEDAsync`; the loop does not stall for 2 s on an idle batch |
| An async error paint lands after a new turn started | `turnGen` moved, so the restore paint is skipped and the new turn's ring colour survives |
| `Hooks.Decide` is nil | The `s.hooks.Decide == nil` branch in `respond` is unchanged and runs on the turn goroutine |
| `Hooks.Follow.Enabled` is false | `turn` calls `s.idle()` instead of `afterSpeak`; no follow-up window |
| Config file is missing or corrupt | `opendotcfg.Read` returns `Defaults()`, which sets `ReasoningEffort: "minimal"` — the optimisation stays on |
| Settings page posts `reasoningEffort=minimalx` | 400, nothing saved |
| Settings page posts `reasoningEffort=` (empty) | No-op: the current value is kept. The `<select>` always sends one of four values, so an empty post is a hand-built request |
| Settings page posts `hearTimeoutSeconds=0` or `=-1` | 400, nothing saved — the field is required and bounded |
| Settings page posts `hearMaxTokens=` (blank) | No-op: the previous value is kept; the default (0) means "no cap" |
| Settings page posts the default form unchanged | Saves with `StatusSeeOther`; `TestSettingsAckSwitchesSave` keeps passing |
| A config file written before this spec (no `reasoningEffort`) | Backfilled to `"minimal"`; the optimisation applies on the first turn after deploy |

## 9. ARCHITECTURE.md Updates Required

No `ARCHITECTURE.md` exists at the repo root or under `device/`. The narrative
docs that describe this pipeline and must be updated after implementation:

- `docs/voice-pipeline.md` — the stages now include a streamed TTS body and a
  non-blocking listen loop.
- `docs/listening.md` — the mic is no longer dropped while a reply plays.
- `docs/config-keys.md` — three new `v2` keys.
