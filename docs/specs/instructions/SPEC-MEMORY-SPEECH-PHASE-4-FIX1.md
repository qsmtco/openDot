# PHASE 4 FIX ROUND — audit findings (HIGH BUG #1, MEDIUM #2, LOW #3/#4)

Read `docs/specs/SPEC-memory-speech.md` §3.4 first.

## Files
1. `device/internal/v2/runtime/runtime.go` — `salvageLabel`, `salvageAnswer`.
2. `device/internal/v2/runtime/runtime_test.go` — new cases.
3. `docs/specs/SPEC-memory-speech.md` — §3.4 step 3 class text (supervisor will
   also verify).

## BUG #1 (HIGH, supervisor-introduced) — widened strip deletes real words

`salvageLabel = \b(heard|answer)\s*[:.,-]\s*` matches mid-sentence, so:
- `"Answer: The answer. It is nine."` → `"The It is nine."`
- `"Answer: I heard. That was the door."` → `"I That was the door."`

Fix: anchor the strip to a SEGMENT START and keep the captured prefix:

```go
salvageLabel = regexp.MustCompile(`(?i)(^|[.!?]\s+|,\s+)(heard|answer)\s*[:.,-]\s*`)
```

with `(?m)` for line starts, and replace with `$1`. Apply it repeatedly
(max 8 passes, break when unchanged) because one pass leaves a second debris
label: the live debris `"Answer, answer. Got it. …"` needs two passes.
Verified: debris → `"Got it. what is my name? your name is Jason. what is my
name?"`; `"The answer. It is nine."`, `"I heard. That was the door."`,
`"The answer, according to the map, is nine."` all unchanged.

Keep `salvageScaffold` at `[:,-]` (prose starting `"Answer."` stays plain
prose) — and note that in a comment.

## BUG #2 (MEDIUM) — test gaps (add these)

1. VALID JSON `{"answer":"Your name is Jason."}` → the answer (pins the struct
   path; today only broken JSON is exercised).
2. Valid JSON with escapes: `{"answer":"caf\u00e9 \/ ok"}` → `café / ok`
   (pins json.Unmarshal over strconv.Unquote).
3. 41-word input → exactly 40 words (pins the `> 40` threshold; today only
   60→40 which pins the slice, not the threshold).
4. `"Answer: unanswer. The rest."` → keeps `unanswer.` (pins the `\b` word
   boundary).
5. Empty salvage: `"Answer:"` → `""` at helper level (pins the sorry line
   path).
6. Valid JSON **with** a tool call → the tool path is taken (pins the
   `len(msg.Calls)==0` guard) — Decide level.
7. `heard` assert: make the Decide-level test prove heard is cleared only on
   the fallback (today `Heard != ""` is vacuous since splitHeardAnswer only
   sets it for valid JSON) — assert `d.Heard == ""` on the fallback AND
   `d.Heard == "what is my name?"` on the valid-JSON path.

## BUG #3 (LOW) — fence strip is unconditional

Move the fence strip into JSON-shape detection only (compute a `shape`
string), or update the comment to say the fence is stripped on every path.
Prefer the shape-only version so prose keeps its fences.

## BUG #4 (LOW) — spec text

Update §3.4 step 3 to the shipped anchored class and note the `answer.` case.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
