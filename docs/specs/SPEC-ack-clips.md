# SPEC: Acknowledgement clips

**Date:** 2026-12-12
**Author:** Spec writer
**Status:** Draft, for implementation
**Implements:** openDot Decision-Model Acknowledgement. Source page: https://muse.ai/s/opendot-decision-model-35eafb97-nxo7b0dhxqgxc9/S084cf_UhifTfkeXXBP4zIdar2imF84dhpoIMFoi8SU
**Depends on:** the tool loop in `device/internal/turn/respond.go` and the speech poster in `device/internal/turn/provider.go`
**Target branch:** main

> There is no `ARCHITECTURE.md` in this tree. The voice loop in `device/internal/turn` owns playback. `device/internal/opendotcfg` owns the settings file. `device/internal/memory` owns `memory.json`. This spec does not move that ownership.

DISCOVERY:
- Read `device/internal/turn/respond.go`: `respond` calls `Decide` when `hooks.Decide` is set, then `noteHeard`, then `noteAnswer(d.Say)`, then `playText`. `playText` stores a new cancel in `playCancel` and calls `exchangeSay` then `Play`. `barge` cancels `playCancel`, calls `OnBarge`, and sets `endReq`. After `Decide`, `respond` checks `endReq` before it treats `err` as a tool failure.
- Read `device/internal/turn/listen.go`: `speak` paints yellow `(180, 120, 0)`, calls `respond(cfg, WAV(utt))`, then `holdEar`. `errorLED` paints red `(180, 0, 0)` for `errorLEDHold` (2 seconds).
- Read `device/internal/turn/wav.go`: `WAV` builds a 16 kHz mono S16LE wav. The tool request and the decision request must use that same byte slice.
- Read `device/internal/turn/provider.go`: `exchangeSay` posts `speechRequest` (`input`, `model`, `voice`) to `cfg.SpeechEndpoint`. `speechRateHz` returns 44100 for a model id that contains `heygen/`, else `pcm16RateHz` (24000). `Play` resamples 24000 Hz pcm16 to 48000 Hz.
- Read `device/internal/turn/player.go`: `Play` ignores a nil sink. A nil sink does not call `OnReplyStarted` or `OnReplyFinished`.
- Read `device/internal/turn/turn.go`: `DefaultModel` is `openai/gpt-audio`. `DefaultVoice` is `alloy`. `NoteAnswer` is the tool-model answer stored in `memory.json`.
- Read `device/internal/v2/llm/client.go`: `Hear` sends the user audio as `input_audio` with `format` `wav`.
- Read `device/internal/setup/page.html` Voice tab and `device/internal/setup/http.go` `postSettings`: the Voice tab already has speech model, speech address, token, voice, and temperature. `postSettings` writes `model` and `voice`.
- Read OpenRouter Decisions guide (`POST /api/alpha/decisions`): `state` can hold an `input_audio` part. A `choice` answer has `choice` and `probabilities`. The guide also returns a `confidence` field. This spec does not use that field.
- The Muse page is not the contract where this spec differs. The differences are in section 1.4.

---

## 1. Overview

### 1.1 Problem

The tool loop takes 5 to 10 seconds. The Dot is silent for that time. A fixed acknowledgement on every turn is wrong. A greeting, a later question, or a short question with no tool must stay silent.

### 1.2 Solution

Send the same user wav to the tool model and to a decision model at the same time. The decision model picks one of three labels. When the pick is clear, play one cached clip. Then play the tool-model answer. When the pick is not clear, play only the answer.

### 1.3 Scope

| In | Out |
|---|---|
| One decision POST per tool turn | A fourth clip, including a wait clip |
| Two cached clips | A clip for the label `none` |
| Settings text for the two phrases and the decision model id | A drop-down list of decision models |
| Silent clip rebuild on Save | Playback of a clip during Save |
| | A change to `memory.json` fields |
| | A red ring for a failed decision |

### 1.4 Overrides

These rules replace the Muse page where they differ.

- The labels are `task`, `lookup`, and `none`. There is no wait label.
- `task` plays "I'm on it." The person asked for an action or a tool.
- `lookup` plays "Let me check." The person asked for a search or a check.
- `none` plays nothing. The turn is a greeting, a later question in the same talk, or a short question the tool model can answer with no tool.
- The same wav goes to the tool model and to the decision model.
- The default decision model id is `heygen/heygen-decision-1-turbo`.
- The same API also accepts `google/gemini-decision-1`, `heygen/heygen-decision-1`, and `cloudflare/clef-omni`.
- One OpenRouter key is the existing token.
- The POST URL is `https://openrouter.ai/api/alpha/decisions`. It is not the tool address and it is not the speech address.

---

## 2. Changes by file

### 2.1 Decision request

Add the call beside `Decide` in `respond`. Run it only when `hooks.Decide` is not nil. The v1 path (`Decide == nil`) does not call it.

Build one context, `turnCtx`, at the start of that path. Store its cancel function in `playCancel`. `barge` already calls that function. Pass `turnCtx` to `Decide`, to the decision POST, to the clip `Play`, and to `playText`. `playText` must not replace `playCancel` with a new cancel. If it does, `barge` no longer cancels `Decide`.

`clock.EnsureSynced` runs for this https URL the same way `postJSON` does. A sync error is logged. The POST still runs.

The request body is only this shape. `data` is the standard base64 of the same wav bytes `Decide` receives. `format` is `wav`, because `WAV` in `wav.go` builds a wav and `Hear` already uses `format` `wav`.

```json
{
  "model": "heygen/heygen-decision-1-turbo",
  "state": [
    {
      "type": "input_audio",
      "input_audio": {
        "data": "<base64 of the same wav>",
        "format": "wav"
      }
    }
  ],
  "questions": {
    "ack": {
      "type": "choice",
      "instructions": "Pick one label for this utterance.",
      "criteria": {
        "task": "The person asks for an action or a tool.",
        "lookup": "The person asks for a search or a check.",
        "none": "A greeting, a later question, or a short question that needs no tool."
      }
    }
  }
}
```

The header `Authorization` is `Bearer` plus the existing token. The header `Content-Type` is `application/json`. Do not log the token. Use the same redaction as `postJSON`.

`model` in the body is the saved decision model id. When the saved id is empty, use `heygen/heygen-decision-1-turbo`.

### 2.2 Decision response

This is the only accepted shape for `answers.ack`. Other top-level fields, such as `id` or `usage`, are ignored. A different `answers.ack` shape is a failed decision. The answer still plays. Do not call `errorLED` for a failed decision.

```json
{
  "answers": {
    "ack": {
      "type": "choice",
      "choice": "task",
      "probabilities": {
        "task": 0.7,
        "lookup": 0.2,
        "none": 0.1
      }
    }
  }
}
```

Accept the object only when all of these are true:

- HTTP status is 200 to 299.
- `answers.ack.type` is `choice`.
- `answers.ack.choice` is `task`, `lookup`, or `none`.
- `answers.ack.probabilities` has the number keys `task`, `lookup`, and `none`.
- The three numbers sum to a value from 0.99 to 1.01.
- `choice` is the one key with the highest number.

A tie for the highest number is not a failed decision. Say nothing.

Ignore `answers.ack.confidence` when the server sends it. Confidence is not the chance that the label is correct. Extra keys inside `probabilities` are ignored. The sum uses only `task`, `lookup`, and `none`.

Do not compute a confidence number. Do not use 0.5 or 2/3 as a gate.

Play the cached clip when the winner is `task` or `lookup`, that label is the unique highest of the three probabilities, and the model id is exactly `heygen/heygen-decision-1-turbo`. Winner `none`, a tie for the highest number, a failed decision, or any other model id says nothing.

Log the choice and the three probabilities on every parsed decision, including silence. Do not log the token, the audio, or the API key.

A failed decision is any of these: the POST errors, the status is outside 200 to 299, or the body is not the shape above. Log the failure. Do not include the token. Do not call `errorLED`.

Cancel of the POST is not a failed decision when the answer audio is ready first, or when `barge` cancels `turnCtx`. Do not log that cancel as a decision failure.

A tool-model error is unchanged. `respond` still calls `errorLED` when `Decide` fails and `endReq` is false. Check `endReq` before that `errorLED`, as the code does now. A barge cancel is not a red ring.

### 2.3 When to play

Start the decision POST and `Decide` together. Do not start the clip before the decision returns.

When `exchangeSay` returns a decoder, the answer audio is ready.

- If the clip has not started, do not start it. Cancel the decision POST. Play the answer.
- If the clip `Play` has started, let that `Play` return. Then play the answer. The two `Play` calls must not run at the same time. The speaker is one device.
- If the label says nothing, play the answer.
- If the decision failed, play the answer.
- If clip `Play` returns an error, do not call `errorLED`. Play the answer.

`Play` for the clip takes a nil sink. `player.go` does not call `OnReplyStarted` or `OnReplyFinished` when the sink is nil. The clip text must not reach `NoteAnswer` or `memory.json`.

Call `noteAnswer(d.Say)` only for the tool-model answer, and only before the answer `playText`. That is the existing memory rule. The assistant field stays the `Say` string.

`holdEar` stays where `speak` calls it, after `respond` returns. Do not call `holdEar` when the clip ends.

If `exchangeSay` or answer `Play` fails, cancel `turnCtx` so a clip stops, then use the existing `errorLED` path.

### 2.4 Barge-in

`barge` already cancels `playCancel`. That cancel is `turnCtx`. It stops the clip, the decision POST, `Decide`, and the answer `Play`.

Do not start a clip after `endReq` is true. Do not start the answer after `endReq` is true.

### 2.5 Clip files

Store two files and one manifest:

- `/data/opendot/ack/task.pcm`
- `/data/opendot/ack/lookup.pcm`
- `/data/opendot/ack/manifest.json`

The pcm is mono S16LE at 24000 Hz. That is `pcm16RateHz`. `Play` already resamples that rate to 48000 Hz.

Build each clip with `exchangeSay` and the saved speech model, speech address, voice, and phrase. If `speechRateHz` is not 24000, resample to 24000 with `resampleLE16` before the write. If the response `Content-Type` contains `mpeg` or `mp3`, the clip failed. Delete both pcm files and the manifest.

`manifest.json` stores the speech model id, the voice, both phrases, and the rate 24000. It does not store the token. It is not `memory.json`.

A clip is corrupt when the file is missing, the byte count is odd, the manifest does not match the saved speech model, voice, and phrases, or the rate is not 24000. A corrupt or missing clip means say nothing for that label. The answer still plays.

The binary ships two default clips. Their identity is speech model `openai/gpt-audio`, voice `alloy`, task phrase `I'm on it.`, lookup phrase `Let me check.`, rate 24000. On boot, if the disk clips are missing and the saved identity equals that identity, copy the shipped clips to disk. If the saved identity is different, do not copy them.

On Save, if the speech model, the voice, the task phrase, or the lookup phrase changed, delete both pcm files and the manifest first. Then build the clips again. Do not play them. A blank phrase does not call `exchangeSay`. That label has no file. The other label is still built. If one build fails, delete both pcm files and the manifest. Later turns say nothing until a later build succeeds.

A change to the decision model id does not delete clips.

Do not write the phrase text into `memory.json`.

### 2.6 Settings page

Edit `device/internal/setup/page.html` on the Voice tab only. Do not remove a tab or a control.

Add three text inputs:

- Decision model, `name="decisionModel"`. Hint text lists `heygen/heygen-decision-1-turbo`, `google/gemini-decision-1`, `heygen/heygen-decision-1`, and `cloudflare/clef-omni`. Do not use a `select`.
- Task phrase, `name="ackTask"`, beside Voice.
- Lookup phrase, `name="ackLookup"`, beside Voice.

`postSettings` stores the trimmed values on `opendotcfg.File`:

- `DecisionModel` with json `decisionModel`
- `AckTask` with json `ackTask`
- `AckLookup` with json `ackLookup`

A missing key uses the default. A saved empty phrase stays empty.

`Defaults()` sets:

- `DecisionModel` = `heygen/heygen-decision-1-turbo`
- `AckTask` = `I'm on it.`
- `AckLookup` = `Let me check.`

There is no settings field for the confidence number.

### 2.7 Files not changed

- `device/internal/memory/sink.go` `NoteAnswer`: still stores the tool-model `Say` string only.
- `device/internal/v2/llm/client.go` `Hear`: the tool POST is unchanged.
- `device/internal/turn/provider.go` `speechRequest`: the speech POST body is unchanged.
- `CORE.md`, the week file, and `memory_search`: unchanged.
- `errorLED` for a failed `Decide`: unchanged.

---

## 3. Data flow

1. `speak` builds `WAV(utt)` and calls `respond`.
2. `respond` starts `turnCtx` and the decision POST with that wav.
3. `respond` calls `Decide(turnCtx, wav)`.
4. On success, `noteHeard` stores the heard line. `noteAnswer` stores `d.Say` only when the answer `playText` is about to start.
5. `exchangeSay` requests the answer audio.
6. The lock in section 2.3 picks clip-then-answer, or answer only.
7. Clip `Play` uses a nil sink. Answer `Play` uses the real sink.
8. `speak` calls `holdEar`.
9. `barge` cancels `turnCtx` at any step.

---

## 4. File change summary

| File | Change | Risk |
|---|---|---|
| `device/internal/turn/respond.go` | Start the decision, order the clip and the answer, share `turnCtx` | High |
| `device/internal/turn/ack.go` | New. POST, parse, unique winner, clip files | High |
| `device/internal/turn/provider.go` | No body change. Clip build calls `exchangeSay` and `resampleLE16` | Low |
| `device/internal/opendotcfg/file.go` | Three fields and defaults | Low |
| `device/internal/setup/page.html` | Three text inputs on the Voice tab | Low |
| `device/internal/setup/http.go` | `postSettings` reads the three fields and starts a silent rebuild | Medium |
| Shipped pcm | Two default clips | Low |

---

## 5. Implementation order

1. Add the config fields and the Voice inputs. Save and reload them.
2. Add the decision POST and the parser. A bad body does not call `errorLED`.
3. Add the lock and `turnCtx`. Confirm barge cancels the clip and the answer.
4. Add clip files, the manifest, the shipped defaults, and the silent rebuild.
5. Confirm `memory.json` assistant text is still `d.Say` and never a phrase.

---

## 6. Acceptance criteria

- A tool turn sends one decision POST with the same wav bytes as `Decide`.
- The request body matches section 2.1. No other question key is sent.
- Winner `task`, when it is the unique highest probability, plays `task.pcm`, then the answer, for `heygen/heygen-decision-1-turbo` only. The winner may be below 2/3.
- Winner `lookup` does the same with `lookup.pcm`.
- Winner `none`, a tie, a failed decision, or any other model id plays no clip.
- If the answer decoder returns before the clip starts, no clip plays.
- If the clip has started, it finishes, then the answer plays.
- Barge-in stops the clip and the answer. There is no red ring.
- A decision HTTP or parse failure does not call `errorLED`. The answer still plays.
- A failed `Decide` still calls `errorLED` when `endReq` is false.
- Save of a new voice deletes both clips, rebuilds them, and does not play them.
- A failed rebuild leaves no pcm and no manifest. Later turns say nothing.
- `memory.json` does not contain `I'm on it.` or `Let me check.` from the clip player.
- The Voice tab still has the speech model, the speech address, the token, the voice, and the temperature.

---

## 7. Acceptance rows

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | The decision body is the pinned shape and uses the same wav. | `device/internal/turn/ack_test.go::TestDecisionBodyUsesTheSameWav` | `tests/mutations/R-1.diff` | 2026-12-12 |
| R-2 | A unique highest `task` or `lookup` plays a turbo clip even below 2/3. `none`, a tie, and another model id do not. | `device/internal/turn/ack_test.go::TestUniqueWinnerPlaysTurboClip` | `tests/mutations/R-2.diff` | 2026-12-12 |
| R-3 | Answer-ready-first skips the clip. Clip-started-first finishes, then the answer plays. | `device/internal/turn/ack_test.go::TestClipWaitsForAnswerOnlyAfterStart` | `tests/mutations/R-3.diff` | 2026-12-12 |
| R-4 | A failed decision does not call `errorLED`. | `device/internal/turn/ack_test.go::TestDecisionFailureStillPlaysAnswer` | `tests/mutations/R-4.diff` | 2026-12-12 |
| R-5 | Clip `Play` uses a nil sink, so `memory.json` keeps `Say` only. | `device/internal/turn/ack_test.go::TestClipTextIsNotStored` | `tests/mutations/R-5.diff` | 2026-12-12 |

---

## 8. Edge cases

| Case | Result |
|---|---|
| `Decide` is nil | No decision POST. No clip. |
| No token | No decision POST. The tool path still reports no token as it does now. |
| Decision slower than the answer | Skip the clip. Play the answer. |
| Clip file missing | Say nothing. Play the answer. |
| Both probabilities 0.5 and the third 0.0 | Tie. Say nothing. |
| Phrase box blank | No file for that label. No speech POST for that phrase. |
| Speech model returns `audio/mpeg` | Rebuild fails. Delete the clips. Say nothing. |
| Barge during `Decide` | `endReq` is true. No `errorLED`. No answer. |
| Announcement `playText` before `Decide` | Unchanged. It is not an ack clip. |

---

## 9. ARCHITECTURE.md updates

No `ARCHITECTURE.md` exists. Do not add one for this spec.
