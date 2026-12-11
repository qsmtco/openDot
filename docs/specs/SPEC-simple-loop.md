# SPEC: One audio model calls tools, one speech model speaks

**Date:** 2026-12-10
**Author:** Spec writer, under `.crabcakes/prompts/steelFramedSpecWriter.md`
**Status:** Draft — for implementation
**Implements:** the loop in this file. It replaces section 02 of the Version 2 tools brief where they disagree.
**Depends on:** `docs/v2-tools.md` is not in this repo. The copy that wins for confirmation, secrets, web search, and memory is the store file named in Discovery. The new loop wins over that brief's three-model section.
**Target branch:** main

> There is no `ARCHITECTURE.md` in this tree (searched). The voice loop owner is `device/internal/turn`. The tool owner is `device/internal/v2/runtime`. Settings HTML is `device/internal/setup/page.html`, posted by `App.postSettings` and `applyV2`. This spec does not move those owners.

Starting Spec Discovery — reading all referenced source files before writing any spec content.

DISCOVERY:
- Read `device/internal/turn/turn.go`: `DefaultModel = "openai/gpt-audio"`, `DefaultEndpoint = "https://openrouter.ai/api/v1/chat/completions"`. `Config` has `Endpoint`, `Model`, `Token`, `Voice`, `System`, `Temperature`, `WakeModel`, `WakeThr`, `MemoryOn`. It has no text-model field. `applyDefaults` fills an empty `Model` with `DefaultModel`. `Sink` is `OnReplyStarted(audioWAV []byte, replyTranscript string)` and `OnReplyFinished(replyTranscript string, hadAudio bool)`.
- Read `device/internal/turn/provider.go`: `exchange(ctx, cfg, cx, wav)` posts `modalities: ["text","audio"]`, `audio.format: pcm16`, and `messages(cx, wav)`. `exchangeSay(ctx, cfg, text)` posts the same audio-output shape with system "Say the user message exactly. Add nothing." and one user string. Both return `*decoder`. `decoder.Next() ([]byte, string, error)` yields pcm16. A 200 with no audio is `errNoAudio`. `errNoToken` and `errBadToken` are the token failures. `postJSON` sets `Authorization: Bearer ` + `cfg.Token` and does not log that header.
- Read `device/internal/turn/messages.go`: the user part is `{"type":"text","text":"Reply in speech."}` plus `{"type":"input_audio","input_audio":{"data": base64,"format":"wav"}}`.
- Read `device/internal/turn/respond.go`: `respond` starts `exchange` in a goroutine and, in parallel, calls `Decide`. On `Decide` error it sets `d = Decision{}` and then plays the voice audio. A non-empty `Decision.Say` cancels that audio and calls `playText` → `exchangeSay`. `playText` passes a nil WAV into `Play`.
- Read `device/internal/v2/runtime/runtime.go`: `Decide(ctx, wav) (turn.Decision, error)` calls `memory.Transcribe`, then `visible`, `messages`, and `client.Chat(ctx, cfg.V2.TextModel, msgs, tools)`. No tool calls means `spoken = msg.Content`. `exec` dispatches by `call.Name`. `web` returns `outcome{text, log:"search"}` with `exact` empty, and only runs `Client.Web` after a `web_search` call. `stage` returns `exact: readback`. `cfg() opendotcfg.File` reads `ConfigPath`. `History` is injected by `cmd/server.go` as the last 32 messages (16 exchanges).
- Read `device/internal/v2/llm/client.go`: `Message` is `Role`, `Content string`, `Calls`, `ToolID`, `Name`. `Chat` rejects a model slug that contains `:online`, sends `tools` through `encodeTools`, and parses `choices[0].message.tool_calls`. It cannot send `input_audio` because `Content` is a string. `Web(ctx, model, query, engine, max)` posts `plugins: [{id:"web", max_results}]` and does not append `:online`. HTTP failures are `llm: http %d`, `llm: bad token`, `llm: no token`, `llm: no model`.
- Read `device/internal/v2/runtime/runtime.go` `visible`: every tool's `Description` is the tool name, and every tool gets the same parameter object.
- Read `device/internal/memory/sink.go`: `OnReplyStarted` returns immediately when memory is off (`MemoryOn` false). Otherwise it copies `audioWAV` and calls `Transcribe`. `playText` passes a nil WAV, and that empty clip is the HTTP 400. `OnReplyFinished` stores `assistant` from the playback transcript.
- Read `device/internal/memory/transcribe.go`: `Transcribe(ctx, wav, endpoint, model, token) (string, error)`. 400 and 401 are not retried.
- Read `device/internal/opendotcfg/v2.go`: `DefaultTextModel = "google/gemini-2.5-flash"`. `defaultV2` sets `WebSearchEnabled: true`, `WebSearchEngine: "auto"`, `WebSearchMaxResults: 5`. `Secrets()` returns token, mail, card, cal, and Twilio secrets of length at least 6. `NoteModel` appends a new name to `AllowedModels`.
- Read `device/internal/opendotcfg/file.go`: `Current()` is `Load(Path).AsTurn()`. `AsTurn` copies `File.Model` into `turn.Config.Model`. `Save` writes mode `0600`. A missing `v2` object keeps `defaultV2` because `apply` only copies `o.V2` when the pointer is non-nil.
- Read `device/internal/setup/page.html` lines 505–591: the Provider card posts `name="model"`. The Version 2 card posts `name="textModel"` labeled "Text model", plus the web-search and memory controls.
- Read `device/internal/setup/http.go` `postSettings`: `next.Model = f.Get("model")`. A blank token keeps `prev.Token`. `v2=1` calls `applyV2` then `testTwilio`. `applyV2` writes `textModel` into `V2.TextModel` only when the field is non-empty.
- Read `device/internal/setup/v2form.go`: `applyV2(next *opendotcfg.File, form url.Values) error`. Engine must be `auto`, `native`, or `exa`. Blank secret fields are not copied. `errString` is the validation error type.
- OpenRouter page for `google/gemini-3.7-flash`, fetched 2026-12-10: audio in, text out, and `tools` / `tool_choice` accepted. It does not return audio. `google/gemini-2.5-flash` is the slug the live Dot already saw removed (HTTP 404). Do not use it.
- `meta/muse-ember-1.1:free` is not in this tree. It is the second trial slug for the audio tool model. This spec does not claim that slug's modalities.
- Architecture owner: `runtime.Decide` owns tool choice. `turn.exchangeSay` owns speaking a finished string. `setup/page.html` owns the two model fields.
- Existing pattern to copy: `Client.Chat` for a non-streaming tool round, `exchangeSay` for speech, `Runtime.exec` / `stage` / `web` for the daemon side of a call.

> A spec is a contract. If it has a bug, the implementer will ship that bug. Verify everything.

---

## 1. Overview

### Problem

The live loop starts `openai/gpt-audio` on the WAV and, beside it, Whisper plus a text model. `Decide` speaks the text model's prose when that model returns no tool call. `web_search` never runs. The speech path then stores a blank user turn because `playText` transcribes a nil WAV.

### Solution

One model hears the WAV and calls tools. The default is `google/gemini-3.7-flash`. Muse Ember is a settings value the operator can type, not the default. Whisper is not on this path. The daemon runs the tool. The speech model (`File.Model`, default `openai/gpt-audio`) speaks the tool result through `exchangeSay`. When no tool is called, it speaks the `answer` field, not the `heard` field. The parallel `exchange` in the tool branch goes away. The nil-`Decide` path still calls `exchange` once.

### What stays

From the Version 2 brief, these stay even though the three-model section does not:

- Confirmation. `stage` still returns `exact` read-back. `confirm` still refuses `confirm_action` on the same turn (`thisTurn`). `CancelPending` still drops an unanswered yes.
- Secrets. `File.Secrets` and `redact.Apply` still run before a line is spoken or written to `tool.log`. No token in a log line.
- Web search. `Client.Web` still adds `plugins: [{id:"web"}]` only after a `web_search` call. No `:online` on the hearing request. Engine and max results stay the settings that exist.
- Memory. Context is still `CORE.md` plus the last 16 stored exchanges. `memory_write` and `memory_search` stay. The Sunday consolidation job stays. The user line is no longer a Whisper transcript.

### Scope

| In | Out |
|---|---|
| Hearing request, speech request, settings labels, tool descriptions, user-line storage | Boot image, slots, Wi-Fi, Twilio protocol, `Client.Web` request shape, follow-up timer math |
| Default audio-tool slug for a file with no `v2` object | Rewriting a Dot's saved `config.json` |

## 2. Changes by file

### `device/internal/opendotcfg/v2.go`

Change the constant. Do not rename the JSON field.

```go
const DefaultTextModel = "google/gemini-3.7-flash"
```

`defaultV2` already puts `DefaultTextModel` in `AllowedModels`. A file that already has `v2.textModel` keeps that string (`file.go` `apply`). Do not migrate `meta/muse-ember-1.1:free` or `google/gemini-2.5-flash` in `Read`.

### `device/internal/setup/page.html`

Provider card. Change the sentence at line 508 so it no longer says one "audio model". Say the speech model speaks finished text, and the audio tool model is in the Version 2 card.

The control that posts `name="model"` (line 512) is the speech model. Change its label to "Speech model". Leave `name="model"`. `postSettings` assigns that value to `File.Model`. `exchangeSay` speaks with `cfg.Model` and the hardcoded system line "Say the user message exactly. Add nothing." It does not read `Config.System`.

Delete the system-prompt textarea (line 519) and the "Reset default prompt" button (line 520). Delete the `{{if .TranscribeWarn}}` paragraph (line 510). In `postSettings`, stop writing `System` from the form. A save must not blank a stored system string just because the field is gone. Nothing in the new loop reads it.

Version 2 card, the control that posts `name="textModel"` (line 564). Change the label to "Audio tool model". Leave `name="textModel"`. Under it, one hint, not a second default: "Default when unset: google/gemini-3.7-flash. Second trial: meta/muse-ember-1.1:free."

Leave the web-search, memory, email, and Twilio controls as they are.

Delete the transcribe URL, transcribe model, cleanup URL, cleanup model, and cleanup checkbox from the advanced `<details>` (lines 541–548). Keep recent turns and summary-every. In `postSettings`, stop assigning `TranscribeURL`, `TranscribeModel`, `CleanupURL`, `CleanupModel`, and `CleanupOn` from a form that no longer has those keys. A save must not wipe the stored strings to empty. The tool loop must not read them. `Decide` must not call `memory.Transcribe` or `memory.Clean`.

### `device/internal/setup/v2form.go`

No new field. `applyV2` already does:

```go
if model := strings.TrimSpace(form.Get("textModel")); model != "" {
    next.NoteModel(model)
    next.V2.TextModel = model
}
```

A blank audio-tool field keeps the saved slug. Do not special-case Muse Ember. Do not reject a slug the daemon has not heard of. `NoteModel` only appends.

### `device/internal/v2/llm/client.go`

`Chat` stays the text round. Add one method that does not exist today:

```go
func (c *Client) Hear(ctx context.Context, model, system string, history []Message, wav []byte, tools []Tool) (Message, error)
```

Behavior, traced against `Chat` and `turn.messages`:

- Empty token returns `errors.New("llm: no token")`. Empty model returns `errors.New("llm: no model")`. A model containing `:online` returns `errors.New("llm: the model slug must not include :online")`. Same three guards as `Chat`.
- Non-streaming POST to `c.endpoint()`, same `post` helper. `post` already redacts the token from HTTP errors and returns `llm: bad token` on 401 and 403.
- Body: `model`, `messages`, and `tools` from `encodeTools` when `len(tools) > 0`. Do not set `modalities` or `audio`. This model returns text. Asking it for pcm16 is the old voice call.
- Messages: one system string, then `history` via the existing `encode`, then one user message whose `content` is an array of two parts. The text part tells the model to return a JSON object and nothing else: `{"heard":"what they said","answer":"what to say when no tool is called"}`. `heard` is not the reply. When a tool is called, `answer` is empty. The second part is `{"type":"input_audio","input_audio":{"data": base64.StdEncoding of wav, "format":"wav"}}`. That audio part shape is what `turn.messages` already sends. The text part is new. Do not tell the model to put only the heard line in `content`, because `content` is one string and the spoken answer is a different job.
- Parse `choices[0].message` the same way `Chat` does, including `tool_calls`. Empty choices is `errors.New("llm: empty completion")`.
- Return value is the `Message`. `Content` is the raw message text. `Calls` are the tool calls. `Decide` splits `Content` into `Heard` and `Say`. `respond` never speaks `Content` itself.

Do not log `wav`, the token, or `Authorization`.

### `device/internal/v2/runtime/runtime.go`

`Decide` keeps the signature `(ctx context.Context, wav []byte) (turn.Decision, error)`.

Delete the `memory.Transcribe` and `memory.Clean` calls from `Decide`. A transcribe error must not become `(no transcript)`.

Hearing call:

```go
msg, err := client.Hear(ctx, cfg.V2.TextModel, system, history, wav, rt.visible(cfg))
```

Do not call `messages` for this request. That function appends a user turn of `(no transcript)` and its system text says "If none is needed, reply with no tool." Those two sentences fight the `heard` / `answer` split. `history` is `rt.History()` filtered to `user` and `assistant`, capped at 32 messages by the closure in `cmd/server.go`. `TextModel` empty: use `opendotcfg.DefaultTextModel` before calling `Hear`. Do not use `turn.Config.Model` here. That field is the speech model.

`system` is a new string. It tells the model that the user content is a JSON object with `heard` and `answer`, that `heard` is not the reply, that `answer` is spoken only when no tool is called, that a tool is called when the person asks for that action, that confirmations are a later turn, that `end_session` ends the session, and that `answer` must not contain URLs. After that sentence, copy only the CORE block, the interrupted-reply sentence, and the pending yes/no sentence from the tail of `messages`. Do not copy its opening "reply with no tool" sentence.

`visible` must stop setting `Description: n`. Each tool gets one sentence and only the properties `exec` reads for that name. `additionalProperties` stays false. Do not ship the three-row table below as the whole schema. `encodeTools` already sends `description` and `parameters`.

| Name | Properties `exec` reads | Required |
|---|---|---|
| `confirm_action` | `yes` | `yes` |
| `end_session` | `line` | none |
| `self_update` | none | none |
| `update_settings` | `key`, `value` | both |
| `undo_settings` | none | none |
| `memory_search` | `query` | `query` |
| `memory_write` | `op`, `text`, `target`, `until` | `op`, `text`. `target` stays. Replace and delete name the note with it. `until` stays for a time-bound note. |
| `web_search` | `query` | `query` |
| `read_email`, `search_email` | `query` | `query` |
| `send_email` | `to`, `subject`, `body` | all three |
| `search_contacts`, `get_contact` | `name` | `name` |
| `add_contact`, `update_contact` | `name`, `email`, `phone` | `name` |
| `list_events` | `start`, `end` | none |
| `create_event`, `update_event` | `title`, `start`, `end`, `alarm_minutes` | `title` |
| `delete_event` | `uid`, `title` | none |
| `set_reminder` | `text`, `when` | both |
| `list_reminders` | none | none |
| `cancel_reminder` | `text` | `text` |
| `send_sms` | `to`, `body` | both |
| `make_call` | `to` | `to` |

`web_search` description: "Look up a current fact on the web. Use this when the person asks to search, look up, or check today's information." `memory_write` description names `op` as append, replace, or delete and says `target` is the existing note.

Split `Content` before choosing `Say`. Parse a JSON object `{"heard":"...","answer":"..."}`. Strip a surrounding ``` fence if the model added one.

- `Heard` is `heard` from that object. It is stored as the user turn. It is never spoken.
- Tool calls: `Say` comes only from `exec`, never from `answer` and never from the raw `Content`.
- No tool calls: `Say` is `answer` from that object. If the object did not parse, `Say` is the trimmed `Content` and `Heard` is empty. Do not also store that string as the user line.
- `Hear` error: return the error. Do not return an empty `Decision`. An empty `Decision` is what makes today's `respond` play a guess.

Tool round, one rule, no second model call:

- Run each call through `exec`. Do not call `Chat` or `Hear` again to paraphrase.
- If `exec` returns an error, `Say` is `redact.Apply(err.Error(), cfg.Secrets())` and the remaining calls stop. `web` returns `errors.New("web search is off")` when search is disabled, so that sentence is what is spoken. Do not call `Client.Web` in that case.
- If `outcome.exact != ""`, `Say` is `exact` and the remaining calls stop. That is the confirmation read-back and the fixed failure lines such as "I could not reach the mailbox."
- Else append `outcome.text`. If `outcome.end` is set, stop after that text.
- After the list, `redact.Apply` the chosen `Say`, then drop any whitespace-delimited token that starts with `http://` or `https://`. `web` appends `Source: title url`. The title may stay. `Client.Web` itself stays unchanged.
- `Decision.End` is `outcome.end` from the call that stopped the list. `Decision.After` is `rt.after`.
- `logTool` stays. A successful `web_search` still logs summary `"search"`.

Add `Heard` to `turn.Decision` in `device/internal/turn/hooks.go`. Rewrite the comment on `Decision`. It must not say that an empty `Say` plays the voice model's own reply. An empty `Say` plays nothing. Rewrite the `Decider` comment. It must not say the voice model does not call tools. The audio tool model calls tools. The speech model only speaks `Say`.

### `device/internal/turn/respond.go`

Keep the `Announce` block at the top of `respond` (`playText` of `TakeAnnounce`). Keep the `Decide == nil` branch that calls `exchange` once and plays that audio. That is the V1 path. Do not delete it.

Inside the `Decide != nil` branch, delete only the goroutine that calls `exchange` and the branch that plays `vr.src`. The replacement is this, and nothing around it:

```go
d, err := s.hooks.Decide.Decide(s.ctx, wav)
if s.endReq.Load() {
    return true
}
if err != nil {
    logf("turn: tools: %v", err)
    s.errorLED()
    s.markSpeaking()
    return false
}
if d.Heard != "" {
    s.noteHeard(d.Heard)
}
s.markSpeaking()
if s.endReq.Load() {
    return true
}
spoke := false
if d.Say != "" {
    if err := s.playText(cfg, d.Say); err != nil && !s.endReq.Load() {
        logf("turn: say: %v", err)
        s.errorLED()
    } else if err == nil {
        spoke = true
    }
}
if d.After != nil && spoke && !s.endReq.Load() {
    d.After()
}
return d.End
```

`speak` already calls `UtteranceEnded` before `respond`, which moves follow-up from Listening to Processing, and calls `afterSpeak` after `respond` returns. `PlaybackDone` does nothing unless the state is Speaking. `markSpeaking` is what moves Processing to Speaking, including when `Hear` fails or `Say` is empty, so `afterSpeak(false)` can open follow-up instead of leaving Processing. When `endReq` is set, `respond` returns true without `NoteHeard` or `playText`. `afterSpeak` already sees `endReq` and calls `closeButton`, which idles the session from any state. Do not clear `endReq` inside this sample.

`cfg` here is `applyDefaults(s.cfg())`. `Model` is the speech model. `playText` calls `exchangeSay`. `holdEar` stays in `speak` and in `sayFixed`. Do not add a second `holdEar` inside this sample.

`noteHeard` calls the sink. The `turn.Sink` interface gains `NoteHeard(text string)`. Call it only when `Heard` is non-empty, and only before `playText`.

`playText` still passes a nil WAV. `OnReplyStarted` transcribes only when memory is on and `len(audioWAV) > 0`. A nil or empty WAV does not call `Transcribe`. `OnReplyFinished` writes the `NoteHeard` text as `User` and the playback transcript as `Assistant`. If `NoteHeard` was not called, `User` is `""` and `UserQ` is the existing missing quality.

`blockSink` in `player_test.go` must grow `NoteHeard`. The only production `OnReplyStarted` is `memory.Sink`.

### `device/cmd/server.go`

The `History` closure stays. It already caps at 32 messages. No new model wiring. `turn.RunHooks` still passes `Decide: rt`. `opendotcfg.Current` still supplies the speech model.

### Files NOT changed

- `device/internal/v2/llm/client.go` `Web` — plugin id `web`, engine, max results. Already correct.
- `device/internal/v2/runtime/runtime.go` `stage`, `confirm`, `CancelPending`, `Secrets` callers — confirmation and redaction stay.
- `device/internal/v2/mem` and `CORE.md` layout — the brief's memory files stay.
- `device/internal/turn/provider.go` `exchangeSay` — speech of a finished string. Still correct. `exchange` stays. `respond` calls it only when `Decide` is nil.
- `device/internal/memory/transcribe.go` — still used only if some other caller passes a real WAV. The tool path must not be that caller.
- Follow-up `session.Machine`, slot update, speaker `SIGTERM` path, Wi-Fi.

## 3. Data flow

1. The mic closes an utterance. `session.speak` calls `UtteranceEnded` when follow-up is Listening, then `respond` with `WAV(utt)`.
2. If `Announce` returns a line, `playText` speaks it first.
3. If `Decide` is nil, `exchange` runs once and that audio plays. Stop.
4. Otherwise `Decide` calls `Hear`. No `exchange` in this branch. No Whisper.
5. `Hear` posts the WAV and `visible()` tools to `File.V2.TextModel`.
6. `Decide` parses `heard` and `answer`. `Heard` is `heard`. Tool calls set `Say` from `exec` (exact, text, or the redacted error). No tool calls set `Say` to `answer` only.
7. `respond` returns immediately when `endReq` is set. Otherwise it stores `Heard`, calls `markSpeaking`, and `playText` speaks `Say` through `exchangeSay` on `File.Model`.
8. `afterSpeak` then leaves Speaking. A failed `Hear` has already called `markSpeaking`, so follow-up opens instead of staying in Processing. A button press hits `closeButton` and the session goes Idle.
9. `OnReplyFinished` stores the heard line and the spoken transcript. The next `Hear` sees them as the last 16 exchanges.

A `Hear` or `exchangeSay` error lights the error LED and does not play the other model.

## 4. File change summary

| File | Change | Risk |
|---|---|---|
| `opendotcfg/v2.go` | Default slug | Low. Saved files keep their slug. |
| `setup/page.html`, `setup/http.go` | Speech and audio-tool labels. Remove system prompt and Whisper controls. Do not blank saved fields. | Medium. |
| `llm/client.go` | `Hear` | High. New request shape. |
| `runtime/runtime.go` | `Decide`, `visible` descriptions | High. |
| `turn/hooks.go` | `Heard`, and comments that no longer say an empty Say plays the voice model | Low. |
| `turn/turn.go` | `Sink.NoteHeard` | Medium. Interface. |
| `turn/respond.go` | Drop the parallel `exchange` in the Decide branch only. Keep Announce and nil Decide. | High. |
| `memory/sink.go` | Transcribe only when memory is on and the WAV is non-empty | Medium. |
| `turn/player_test.go` | `blockSink.NoteHeard` | Low. |

## 5. Implementation order

1. `Hear` plus a unit test with `httptest` that asserts the posted JSON has `input_audio.format = wav`, a `web_search` tool, no `modalities`, and no `:online`. Assert a 401 body does not echo the bearer token.
2. `visible` descriptions. Table-test that `web_search` parameters have `query` and do not have `imap` fields.
3. `Decide` without `Transcribe`. Test: a fixture `Hear` that returns one `web_search` call, a fake `Web` that returns a URL, and `Say` that has the title and no `https://`.
4. `Decision.Heard`, `NoteHeard`, sink skips empty WAV. Test: `OnReplyStarted(nil)` does not call the network and the stored user line is the heard string.
5. `respond` keeps Announce and the nil-Decide `exchange`. The Decide branch does not call `exchange`. Test: a `Decide` error does not call the speaker, and `markSpeaking` has run so follow-up is not left in Processing. Test: `endReq` set before `playText` skips `playText`.
6. HTML. The page shows "Audio tool model" and "Speech model". It does not show a system prompt or a transcribe model. A settings POST still round-trips `textModel` and `model` and does not blank a stored transcribe URL.

## 6. Acceptance criteria

- A request to search the web produces one `web_search` tool call and one `Client.Web` plugin request. The spoken audio is the speech model's reading of the result text, with no URL.
- The hearing request is not Whisper and is not `openai/gpt-audio`.
- Default audio tool model for a new config is `google/gemini-3.7-flash`. Muse Ember is not written unless the user saved it.
- The settings page shows "Audio tool model" and "Speech model".
- A confirmation still speaks the read-back and does not run the action on that turn.
- A secret value in a tool result is not in the spoken string and not in `tool.log`.
- `CORE.md` is still in the hearing system text. The last 16 exchanges are still the history. The user line is `Heard`. The assistant line is what was spoken. They are not the same string.
- `exchange` is called from `respond` only when `Decide` is nil.

## 7. Acceptance rows

No mutation harness exists in this repo (no `tests/mutations/`). Rows name the tests to add. They are not registered as diffs.

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | Hearing POST has audio and tools, no `:online` | `device/internal/v2/llm/client_test.go::TestHearSendsAudioAndTools` | none in tree | 2026-12-10 |
| R-2 | `web_search` result speech has no URL | `device/internal/v2/runtime/runtime_test.go::TestWebSearchSpeechOmitsURL` | none in tree | 2026-12-10 |
| R-3 | Decide error does not play audio | `device/internal/turn/respond_test.go::TestToolErrorDoesNotPlayVoice` | none in tree | 2026-12-10 |
| R-4 | Empty WAV does not call Whisper | `device/internal/memory/memory_test.go::TestSinkSkipsTranscribeWithoutAudio` | none in tree | 2026-12-10 |

## 8. Edge cases

| Case | Behavior |
|---|---|
| Saved `textModel` is `meta/muse-ember-1.1:free` | Keep it. The user set the trial. Do not overwrite on boot. |
| Saved `textModel` is `google/gemini-2.5-flash` | Keep it until the user saves the form. The hearing call will fail with the provider error. Show that error on the LED. Do not fall through to `gpt-audio`. |
| `Hear` returns calls and no parseable `heard` | `Heard` is empty. Store a blank user line. `Say` is still the tool text or the redacted exec error. |
| `Hear` returns `{"heard":"look up the shop","answer":""}` and a `web_search` call | `Heard` is "look up the shop". `Say` is the tool text. `answer` is not spoken. |
| `Hear` returns `{"heard":"what time is it","answer":"It is four."}` and no calls | `Heard` is "what time is it". `Say` is "It is four." The speech model says the answer, not the heard line. |
| JSON does not parse and there are no calls | `Heard` is empty. `Say` is the trimmed content. That string is not also stored as the user line. |
| `web_search` while `WebSearchEnabled` is false | `exec` returns the error "web search is off". `Say` is that string after redact. Do not call `Client.Web`. Do not ask the model again. |
| Tool needs confirmation | `exact` read-back is `Say`. The action waits for the next turn's `confirm_action`. |
| Speech model returns no audio | `exchangeSay` / `Play` already return `errNoAudio`. LED, no second model. `markSpeaking` has already run. |
| Button during `Hear` | After `Decide` returns, `endReq` skips `NoteHeard` and `playText` and returns true. `afterSpeak` closes the session. |
| Memory off | `OnReplyStarted` returns before `Transcribe`, as it does today. |

## 9. ARCHITECTURE.md

No `ARCHITECTURE.md` to update.

## Self-audit

- `Content` is split into `heard` and `answer`. `Say` is the tool result or `answer`, never `heard`. `messages` is not the hearing request.
- The `respond` sample keeps `Announce` and the nil-`Decide` `exchange`. The button check is before `NoteHeard` and `playText`. `markSpeaking` runs on a `Hear` error and on an empty `Say`, so follow-up does not stay in Processing.
- `exec` error text is `Say`. `memory_write` still has `target` and `until`.
- The settings page loses the system prompt and the Whisper controls. `hooks.go` comments match the new `Decision`.
- `OnReplyStarted` calls `Transcribe` only when memory is on and the WAV is non-empty.
- No daemon code was changed by this spec edit. The tests in section 7 are the implementer's.
