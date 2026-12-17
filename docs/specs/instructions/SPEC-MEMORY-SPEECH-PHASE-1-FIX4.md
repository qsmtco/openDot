# PHASE 1 FIX ROUND 4 — mem.SpeechText (audit round 4: BUG #1–#5)

Read `docs/specs/SPEC-memory-speech.md` section 3.1 **rev 5** first.

## Files to change
1. `device/internal/v2/mem/transcript.go` — `SpeechText` + doc comment.
2. `device/internal/v2/mem/mem_test.go` — extend `TestSpeechText`.

Nothing else. Do not touch `TurnNote`, `noteLine`, `trimRunes`, `runtime.go`.

## Production changes (rev 5)

1. **Run to a fixed point, not a fixed budget.** Replace `for range 8` with a
   loop bounded by `utf8.RuneCountInString(line)+1` passes (every branch
   strictly shortens `s`, so it terminates). Break when a pass makes no change.
   This makes `SpeechText(SpeechText(x)) == SpeechText(x)` true at ANY nesting
   depth (audit BUG #1: depth ≥9 currently leaves `"Answer: x"` and a second
   call strips more).
2. **Bare label after the loop returns `""`.** After the loop, if the trimmed
   result is exactly `Answer:` or `Heard:` (exact case), return `""` (audit
   BUG #2: `"Answer: Answer:"` currently speaks `"Answer:"`).
3. **Doc comment: correct the 499 derivation** (audit BUG #3). State: the
   9-rune needle starts at index `7 + len(user)`; the 500-rune cut destroys it
   once `len(user) >= 485`; the shortest resulting markerless line is 499
   runes. Do NOT write `500 - 9`.
4. **Doc comment: state the branch scope** (audit BUG #4): the ≥499 rule
   applies to the `Heard: ` branch only; an Answer-only remainder is never
   length-checked.
5. **Doc comment: trade-off list is exhaustive** (audit BUG #5) — add the
   bare-label → `""` rule and drop any claim that labels can never be spoken
   at depth, since the loop is now unbounded-in-depth.

## Tests to add to TestSpeechText (exact-value asserts)

29. depth 9: `"Answer: "`×9 + `"x"` → `"x"`             (kills loop-cap mutants 2/3/4/16/64)
30. depth 9 mixed: `"Heard: "`+`"Answer: "`×8+`"y"` → `"y"`
31. idempotence at depth 9: `SpeechText(SpeechText(x)) == SpeechText(x)` for case 29
32. `"Answer: Answer:"` → `""`                          (kills "bare label spoken")
33. `"Answer: Heard:"` → `""`
34. `"Answer:  x"` (two spaces after prefix) → `"x"`    (kills missing TrimSpace on remainder — mutant B6)

Keep all existing cases; only expected values mandated by rev 5 may change
(none should change except any that asserted a bare label was kept).

## Verify and report

Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
