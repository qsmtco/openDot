# PHASE 4 of 4 — salvageAnswer rewrite (conservative, anchored)

Read `docs/specs/SPEC-memory-speech.md` §3.4 first. Phases 1-3 are committed
(dec7d59, 2c9e308).

## Files
1. `device/internal/v2/runtime/runtime.go` — new `salvageAnswer` + the Decide
   fallback wiring (the rejected version was never merged, so check whether
   `salvageAnswer` exists at all in this branch — it does not; write it fresh).
2. `device/internal/v2/runtime/runtime_test.go` — `TestSalvageAnswer` +
   a Decide-level garbled-output test.

## Production change

In `Decide`, the non-JSON / no-tool-call path currently does:

    answer = strings.TrimSpace(msg.Content)      // speaks raw protocol debris

Replace with:

    answer = salvageAnswer(msg.Content)
    if answer == "" { answer = "Sorry, I didn't get that." }
    heard = ""

Applies ONLY when `!ok && len(msg.Calls) == 0` — valid-JSON and tool-call
paths untouched.

`salvageAnswer(content string) string`, in order:

1. Strip code fences for shape detection only (`\`\`\`json`, `\`\`\``).
2. JSON-shaped (trimmed content starts with `{`):
   - `json.Unmarshal` into a struct with `Answer string \`json:"answer"\``.
   - On failure, regex-extract `"answer"\s*:\s*"((?:[^"\\]|\\.)*)"` and decode
     with `json.Unmarshal([]byte(`"`+captured+`"`), &s)` — JSON unescaping,
     NOT `strconv.Unquote`.
   - If neither yields non-empty text → return `""`.
   - Never fall through to prose.
3. Scaffold-shaped (regex `(?im)^\s*(heard|answer)\s*[:,-]` matches): strip
   label tokens `(?i)\b(heard|answer)\s*[:,-]\s*`, drop lines that are only a
   label, join with spaces.
4. Otherwise (plain prose): keep as-is.
5. All paths: collapse whitespace, cap at 40 words.
6. Empty → `""` (caller substitutes the sorry line).

Add the comment: why raw model content is never spoken.

## Tests

`TestSalvageAnswer` table:
- broken JSON (trailing comma) with a valid "answer" string → the answer.
- truncated JSON with no answer → `""`.
- garbled transcript line (`Answer, answer. Got it. Heard, what is my name?
  Answer, your name is Jason. Heard: what is my name?`) → non-empty, no
  `Heard`/`Answer:` label tokens, <=40 words.
- plain prose (e.g. `The answer, according to the map, is nine.`) → unchanged
  (no stripping, no extraction).
- prose quoting the key (`he said "answer": "yes"`) → unchanged, NOT extracted.
- JSON-escaped quotes / \n in the answer → decoded correctly.
- 60-word input → exactly 40 words.

`TestDecideGarbledNoRawSpeech` (fake Hear server returning non-JSON content
with zero tool calls, mirroring TestWebSearchSpeechOmitsURL's pattern):
- garbled content → `Say` is the salvaged text (or the sorry line), never the
  raw content.
- `Heard` is empty on the fallback path.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
