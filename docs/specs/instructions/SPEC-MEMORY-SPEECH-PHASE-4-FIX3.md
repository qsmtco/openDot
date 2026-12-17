# PHASE 4 FIX ROUND 3 — audit findings (BUG #1 HIGH, BUG #2 MEDIUM)

Read `docs/specs/SPEC-memory-speech.md` §3.4 first.

## Files
1. `device/internal/v2/runtime/runtime.go` — `salvageScaffold`, `salvageLabel`,
   comments.
2. `device/internal/v2/runtime/runtime_test.go` — new cases.
3. `docs/specs/SPEC-memory-speech.md` §3.4 — regex text + trade-off.

## BUG #1 (HIGH) — indented labels escape the strip

The gate allows leading whitespace (`^\s*(heard|answer)…`), the strip does not
(`^` branch has no `\s*`). Only the first line's indent is removed by the
whole-string TrimSpace, so a multi-line indented transcript leaks the label:

    "\tHeard: what is your name?\n\tAnswer: Your name is Jason."
      -> spoken "what is your name? Answer: Your name is Jason."

Fix: the strip's `^` branch gets the same tolerance as the gate:
`^[ \t]*`.

## BUG #2 (MEDIUM) — anchor class and separator class are different sets

Anchor `[.!?;:,()\[\]\-]` is wider than the separator `[:.,-]`, so a label
followed by `;`, `(`, `)` matches an anchor but never completes the token:

    "Answer; answer; Got it."  -> "Answer; answer; Got it."
    "Answer( answer( Got it."  -> spoken verbatim
    "Answer) answer) Got it."  -> spoken verbatim

Fix: make the separator class cover every punctuation the anchor accepts, and
keep the anchor class as it is.

## Pinned regexes (validated by supervisor against all 17 cases)

```go
salvageScaffold = regexp.MustCompile(`(?im)^\s*(heard|answer)\s*[:.,;\-()]`)
salvageLabel    = regexp.MustCompile(`(?im)(^[ \t]*|[.!?;:,()\[\]\-]\s*)(heard|answer)\s*[:.,;\-()]\s*`)
```

Replacement stays `$1`; the loop stays bounded by the rune count with
break-when-unchanged.

## Regression cases that MUST stay green (exact values)

    "Answer. Got it."                        -> "Got it."
    "Heard. Got it."                         -> "Got it."
    "Answer: yes; Answer: no"                -> "yes; no"
    "Answer: one - answer: two"              -> "one - two"
    "Answer: " x9 + "payload."               -> "payload."
    "Answer: The answer. It is nine."        -> "The answer. It is nine."
    "Answer: I heard. That was the door."    -> "I heard. That was the door."
    "Answer: The answer, according to the map, is nine."  -> unchanged
    "Answer: unanswer. The rest."            -> "unanswer. The rest."
    "The answer, according to the map, is nine."          -> unchanged
    "He said, answer: nine."                 -> unchanged  (gate: plain prose)
    "Answer," x9 + "payload."                -> "payload."
    live debris                              -> "Got it. what is my name? your name is Jason. what is my name?"
    "Answer:"                                -> ""

## New tests
- the indented two-line transcript -> `"what is your name? Your name is Jason."`
- `"Answer; answer; Got it."` -> `"Got it."`
- `"Answer( answer( Got it."` -> `"Got it."`
- `"Answer) answer) Got it."` -> `"Got it."`

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
