# PHASE 4 FIX ROUND 2 — audit findings (BUG #1 MEDIUM, #2 MEDIUM, #3/#4 LOW)

Read `docs/specs/SPEC-memory-speech.md` §3.4 first.

## Files
1. `device/internal/v2/runtime/runtime.go` — `salvageScaffold` (gate),
   `salvageLabel` (strip), the strip loop, doc comments.
2. `device/internal/v2/runtime/runtime_test.go` — new cases.
3. `docs/specs/SPEC-memory-speech.md` §3.4 — class text + trade-off.

## BUG #1 (MEDIUM) — gate/strip class mismatch: dot-form debris speaks its label

Gate `salvageScaffold` is `[:,-]` but strip `salvageLabel` is `[:.,-]`. A reply
whose first label uses a dot never enters the scaffold branch:

    "Answer. Got it."  -> spoken verbatim ("Answer. Got it.")
    "Heard. Got it."   -> spoken verbatim

Fix (supervisor-pinned): make the gate and the strip use the SAME class
`[:.,-]`:

```go
salvageScaffold = regexp.MustCompile(`(?im)^\s*(heard|answer)\s*[:.,-]`)
```

Trade-off to document (comment + spec): a plain-prose reply that BEGINS with
"Answer." loses that word — accepted, because speaking a protocol label is the
fault this function exists to prevent.

## BUG #2 (MEDIUM) — the strip anchor misses ';', ':', '-', '(' 

Anchor `(^|[.!?]\s+|,\s+)` leaves labels after `;`, `:`, `-`, `(`:

    "Answer: yes; Answer: no"        -> "yes; Answer: no"
    "Answer: one - answer: two"      -> "one - answer: two"

Fix: widen the anchor to
`(?im)(^|[.!?;:,()\[\]\-]\s*)(heard|answer)\s*[:.,-]\s*` and replace with `$1`.
Verify against the prose cases — all must stay intact:
`"Answer: The answer. It is nine."` → `"The answer. It is nine."`;
`"Answer: I heard. That was the door."` → unchanged;
`"Answer: The answer, according to the map, is nine."` → unchanged;
`"Answer: unanswer. The rest."` → unchanged;
`"The answer, according to the map, is nine."` → unchanged.

## BUG #3 (LOW) — fixed 8-pass budget

Repeat the anchored replace until the line stops changing, bounded by
`utf8.RuneCountInString(line) + 1` passes (each pass strips ≥7 runes).

## BUG #4 (LOW) — test gaps (add all)

- `"Answer. Got it."` → `"Got it."`; `"Heard. Got it."` → `"Got it."`
- `"Answer: yes; Answer: no"` → `"yes; no"`; `"Answer: one - answer: two"` → `"one - two"`
- `"Answer, " × 9 + "payload."` → `"payload."` (pins the bound beyond 2 passes)
- a 40-word input stays 40 words (pins the `> 40` threshold)
- broken JSON with an escape: `{"answer":"caf\u00e9",}` → `café` (pins
  json.Unmarshal on the regex-decode path, not strconv.Unquote)
- prose that keeps its code fence: `"Use this:\n```\ngo test ./...\n```"` → the
  fences survive (pins shape-only fence strip)
- a Decide case whose content salvages to `""` (e.g. `"Answer:"`) → Say is the
  sorry line (pins the empty-salvage path)
- strip must keep the captured `$1`: assert `"Answer, answer. Got it."` →
  `"Got it."` (already covered) and that a deleted `$1` mutant would glue words.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
