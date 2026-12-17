# SPEC: Memory speech correctness (v2)

Date: 2026-12-16. Author: Supervisor. Status: Draft for implementation.
Branch: fix-memory-speech-v2 (from origin/main 9d16eed).
Supersedes the rejected attempt on branch fix-memory-speech (commit 84f33df).

## 1. Problem

Live fault: asking "what is my name" made the Dot speak repeated
"Heard:/Answer:" protocol debris aloud.

Two root causes:

1. `mem.TurnNote` (device/internal/v2/mem/transcript.go:313) writes week-file
   lines as `Heard: <user>. Answer: <assistant>`. Those lines are searchable.
   Speaking a hit verbatim speaks the scaffold.
2. `Decide` (runtime.go:126) falls back to `answer = strings.TrimSpace(msg.Content)`
   when the model returns non-JSON with no tool calls, so protocol debris is
   spoken as-is.

A first fix attempt added `exact` to `memorySearch`, which made `speakCalls`
(runtime.go:162) return early — **dropping every later tool call in the same
turn** (verified: `memory_search` + `memory_write` wrote 0 entries after the
change, 1 before). That attempt is rejected. This spec defines the corrected
design.

## 2. Scope

In: `device/internal/v2/mem/transcript.go` (one new exported helper),
`device/internal/v2/runtime/runtime.go` (`speakCalls`, `memorySearch`,
`salvageAnswer` replacement), and their tests.

Out: prompts, `mem.Store`, search ranking, contacts/web/turn packages, any
change to which tools exist.

## 3. Design

### 3.1 `mem.SpeechText` — strip the week-note scaffold

New exported function in `device/internal/v2/mem/transcript.go`:

```go
// SpeechText returns the part of a week-file line that should be spoken.
// TurnNote writes "Heard: <user>. Answer: <assistant>"; the answer part is
// the assistant's own words. A line without the scaffold is returned as-is.
func SpeechText(line string) string
```

Rules (rev 6, after adversarial audit rounds 1–5):
LINEAR in the input length, and IDEMPOTENT:
SpeechText(SpeechText(x)) == SpeechText(x).

Algorithm:
1. `t = strings.TrimLeftFunc(line, unicode.IsSpace)`. If `t` does NOT start
   with `Answer: ` or `Heard: ` → return `bareOrTrim(strings.TrimSpace(line))`
   — a plain line is never touched, even if it contains `. Answer:`, but a
   bare label (`Answer:` / `Heard:`, any case) still returns `""`.
2. One single marker cut (O(n), done ONCE): if
   `i := strings.LastIndex(t, ". Answer:")` is ≥ 0, set
   `s = strings.TrimSpace(t[i+len(". Answer:"):])`, else `s = t`.
   This takes the text after the LAST marker, requires no trailing space
   (Store.TrimSpace and TurnNote's 500-rune trim remove it), and guarantees
   the remainder contains no further `. Answer:` marker — so all later work
   is prefix-only and cheap.
3. Prefix loop, O(1) per turn (no further marker search):
   - `s = strings.TrimLeftFunc(s, unicode.IsSpace)`
   - `Answer: ` prefix → `s = strings.TrimSpace(s[8:])`, continue
   - `Heard: ` prefix → if `utf8.RuneCountInString(s) >= 499` return `""`
     (trim-damaged scaffold; derivation: the 9-rune needle starts at index
     `7 + len(user)`, destroyed once `len(user) >= 485`; the shortest
     markerless line is 499 runes — the user's `Heard:` text is never
     spoken); else `s = strings.TrimSpace(s[7:])`, continue
   - otherwise stop.
4. If `s` is a bare label (`Answer:` or `Heard:`, any case — strings.EqualFold) → `""`.
   Empty → `""`.
5. Return `strings.TrimSpace(s)`.

The ≥499 rule fires for ANY `Heard: `-prefixed remainder at any depth (also
after an `Answer: ` strip has exposed it) — NOT scoped to the first branch.
Document this in the comment.

Termination: step 2 removes a suffix (no loop), step 3 strips ≥7 runes per
turn, so the loop can run at most `RuneCount/7 + 2` times and each turn costs
O(1) plus the leading-space trim. Total work is O(n). (The tight always-
sufficient turn count is `floor(RuneCount/7) + 1` — k strips plus one
`default` turn; the code carries one extra turn of slack, `+2`, matching the
implementation.)

Accepted trade-offs (documented in the function comment, not fixed):
- A plain model-written note that begins with `Answer: ` loses that prefix.
- An assistant answer that itself contains `. Answer: ` is cut at the last
  marker (also defends against a user-spoofed marker).
- `Answer:` without a following space is not a scaffold (no false strip);
  a bare label left after stripping returns `""`.
- A model-written note of ≥499 runes that begins with `Heard: ` and has no
  `. Answer:` marker is treated as a damaged scaffold and returns `""`.
- The `Heard: ` label is stripped from markerless short notes (content kept).
- A plain line containing `. Answer:` but not starting with `Answer: ` or
  `Heard: ` is returned untouched.
- USER text is stored with `. Answer:` written as `.<ZWSP>Answer:` (U+200B,
  length-preserving: the >=499 guard depends on the rune count). ASSISTANT
  text is NOT neutralised — an answer containing `. Answer:` is still cut at
  the last marker. `noteLine` keeps v1 oneLine parity.
- An assistant answer truncated by TurnNote's 500-rune cut (user segment longer
  than 464 runes) is spoken as the surviving fragment; the answer stays whole
  while `17 + len(user) + len(assistant) <= 500`. Pre-existing.
- The round-7 rule "user and assistant text stored with `.  Answer:`" is
  SUPERSEDED: it added a rune and dropped the 498-rune guard below 499, and it
  killed the answer-side cut. Do not reintroduce it.

Placed next to `TurnNote` so the format and its inverse live together.

### 3.2 `memorySearch` — deterministic single hit

`memorySearch` returns:
`outcome{text: line, exact: line, log: "hits", ok: true}` where
`line = truncate240(SpeechText(hits[0].Text))`.

- FIRST hit only. `mem.Search` ranks by score desc, date tie-break
  (search.go:206-213) — comment this dependency in code.
- `truncate240`: if more than 240 runes, scan back from rune index 240 to the
  preceding space, cut there, `TrimSpace`; if no space exists, hard cut at 240.
  No ellipsis (text is spoken).
- Off / no-memory / zero-hit paths: unchanged, already `exact`.

### 3.3 `speakCalls` — never drop a tool call

Current bug: `if out.exact != "" { return out.exact, out.end }` aborts the
loop, so a later call never executes.

New rule (rev 2, after Phase-3 audit):
- Execute EVERY call in order. Never return early on `exact`.
- `anyEnd` = true if any call returned `end`.
- `endExact` = the `exact` of a call that returned `end` — a terminal utterance
  is terminal and must not be replaced by a later call's answer. If several
  calls return `end`, the LAST such exact wins (`end_session` with an empty
  line speaks "Anytime.").
- Collect: `lastExact` (last non-empty `exact` of a non-end call), `texts`
  (non-empty `text` of calls that had no `exact`).
- After the loop: if `endExact != ""` → return `endExact, true`; else if
  `lastExact != ""` → return `lastExact, anyEnd`; else →
  `strings.Join(texts, "\n"), anyEnd`.
- An `exec` error still stops the list and returns its redacted text, but it
  keeps `anyEnd`: `return safe, anyEnd` (a session already asked to end still
  ends).

Effect: `memory_search` + `memory_write` in one turn now writes the entry AND
speaks the search answer (or the write readback if that came last).

### 3.4 `salvageAnswer` — conservative, anchored

Replaces the rejected version. Contract, in order:

1. Strip code fences for shape detection only.
2. **JSON-shaped** (trimmed content starts with `{`):
   - `json.Unmarshal` into `struct{ Answer string `json:"answer"` }`.
   - On failure, regex-extract `"answer"\s*:\s*"((?:[^"\\]|\\.)*)"` and
     decode with `json.Unmarshal([]byte(`"`+captured+`"`), &s)` (JSON
     unescaping — NOT `strconv.Unquote`).
   - If neither yields text → return `""` (caller speaks the sorry line).
   - Never fall through to prose.
3. **Scaffold-shaped** (regex `(?im)^[ \t]*(heard|answer)\s*[:.,;!?\-]` matches;
   gate and the line-start strip share the `[:.,;!?\-]` separator class, so
   dot/bang/question-form debris ("Answer. Got it.", "Answer! Got it.",
   "Answer? Got it.") and semicolon-form labels enter the branch):
   remove label tokens anchored to a segment start — line-start branch
   `(?im)(^[ \t]*)(heard|answer)\s*[:.,;!?\-]\s*`, internal branch
   `(?im)([.!?:;,\-]\s*)(heard|answer)\s*[:.,;!?\-]\s*` — each replaced with
   `$1`, repeated until unchanged, bounded by
   `utf8.RuneCountInString(line)+1` passes — drop lines that are only a
   label, join with spaces. Both gate and strip allow leading spaces/tabs
   (`^[ \t]*`) on any line, so indented later lines strip too (the
   whole-string TrimSpace only de-indents the first line). The separator
   class is symmetric — `[:.,;!?\-]` — on the gate, the line-start branch
   and the internal branch (round 7, superseding round 6's line-start-only
   `!?` rule): an internal label followed by `?`/`!` must complete
   ("Answer: q. Heard? what is my name? Answer? Your name is Jason." strips
   both labels) instead of matching the anchor class and leaving the label
   spoken. The cost, accepted exactly like the `;` trade-off below, is that
   a label-shaped word after `!`/`?` in an already-scaffold reply goes too
   ("Answer: You asked. Answer? yes." → "You asked. yes.") — the gate
   already saw a protocol label in that reply.
   Parentheses and brackets are deliberately NOT anchors or separators
   (round 4): in prose they are grouping, and "(heard:" after a paren is a
   real word, not a label — the wider anchor deleted real words ("Answer: I
   asked (heard: a car)" lost "heard"). `;` IS an anchor and a separator
   (round 3): debris like "Answer; answer; Got it." must strip. The cost is
   that in an already-scaffold reply a label-shaped word after `;` goes too
   ("Answer: yes; answer: no" → "yes; no") — accepted. The anchor is
   load-bearing: an unanchored `\b(heard|answer)\s*[:.,-]` deletes real
   mid-sentence words ("Answer: The answer. It is nine." → "The It is
   nine."). Trade-off: a plain-prose reply beginning "Answer.", "Answer!"
   or "Answer?" loses that word — accepted, because speaking a protocol
   label is the fault this function prevents. "Answer:" (a colon with
   nothing after it) IS a scaffold here — the colon is a separator — so
   the label is dropped and the reply salvages to "" (the caller speaks
   the sorry line). "Answer" with no punctuation at all stays prose.
4. **Otherwise** (plain prose): keep as-is.
5. All paths: collapse whitespace, cap at 40 words.

Never extract `"answer"` from non-JSON prose (kills "The answer, according to…"
damage).

## 4. Verification

- `cd device && gofmt -l internal/v2/runtime internal/v2/mem`
- `cd device && go vet ./internal/v2/...`
- `cd device && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/v2/llm/... ./internal/turn/... ./internal/v2/session/... ./internal/v2/dav/... ./internal/setup/... -count=1`

## 5. Test requirements

| Test | Pins |
|---|---|
| `mem.TestSpeechText` | Heard/Answer strip, Answer-only, plain line unchanged, empty |
| `runtime.TestMemorySearchSpeaksAnswerOnly` | week-note hit speaks without `Heard:`/`Answer:`; `exact==text`; one line; top hit only |
| `runtime.TestMemorySearchTruncates` | >240 runes cut at word boundary, no partial word, no ellipsis |
| `runtime.TestSpeakCallsExecutesAll` | `memory_search` + `memory_write` in one turn: write happens AND answer is spoken |
| `runtime.TestSalvageAnswer` | broken JSON → answer; JSON-shaped garbage → ""; scaffold debris scrubbed; plain prose untouched; prose quoting `"answer":` not extracted; 40-word cap |
| `runtime.TestDecideGarbledNoRawSpeech` | non-JSON, no calls → salvaged or sorry line, never raw |

## 6. Phases

1. `mem.SpeechText` + tests (transcript.go, mem_test.go).
2. `memorySearch` deterministic exact using SpeechText + tests (runtime.go).
3. `speakCalls` executes every call + tests (runtime.go).
4. `salvageAnswer` rewrite + tests (runtime.go).
