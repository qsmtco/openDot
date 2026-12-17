# PHASE 1 FIX ROUND 5 — mem.SpeechText (audit round 5: BUG #1/#2/#4/#5)

Read `docs/specs/SPEC-memory-speech.md` section 3.1 **rev 6** first.

## Files to change
1. `device/internal/v2/mem/transcript.go` — `SpeechText` + doc comment.
2. `device/internal/v2/mem/mem_test.go` — extend `TestSpeechText`.

Nothing else. `store.go` is OUT of this phase (see follow-up note at the end).

## Production change (rev 6: linear + correct prose)

Replace the whole-string per-pass scan with ONE upfront marker cut and a
prefix-only loop:

1. `t := strings.TrimLeftFunc(line, unicode.IsSpace)`.
   If `t` does not start with `"Answer: "` or `"Heard: "` →
   `return strings.TrimSpace(line)` (plain lines untouched).
2. One marker cut: `if i := strings.LastIndex(t, ". Answer:"); i >= 0 { s = strings.TrimSpace(t[i+len(". Answer:"):]) } else { s = t }`.
   (One O(n) scan; the remainder contains no further marker, so the rest is
   prefix-only. This removes the O(n²) that audit BUG #2 measured: a 60 KB
   note took 273 ms.)
3. Prefix loop, bounded by `utf8.RuneCountInString(s)/7 + 2` turns (each turn
   strips >= 7 runes), each turn O(1) + leading-space trim:
   - `s = strings.TrimLeftFunc(s, unicode.IsSpace)`
   - `"Answer: "` prefix → `s = strings.TrimSpace(s[8:])`, continue
   - `"Heard: "` prefix → if `utf8.RuneCountInString(s) >= 499` return `""`;
     else `s = strings.TrimSpace(s[7:])`, continue
   - otherwise break
4. Bare label (`s == "Answer:" || s == "Heard:"`, exact case) → `""`.
   Empty → `""`. Return `strings.TrimSpace(s)`.

Doc comment corrections (audit BUG #1/#5):
- The ≥499 rule fires for ANY `Heard: `-prefixed remainder at any depth
  (including after an `Answer: ` strip) — it is NOT scoped to the first
  branch. Delete the false "branch-scoped" claim.
- State that the strip is LINEAR: one marker scan, then O(1) prefix turns.
- Keep the 499 derivation (needle at 7+len(user), destroyed at >=485,
  shortest markerless 499).

## Tests to add (exact-value asserts, name the mutant each kills)

35. `"Answer: Heard: " + strings.Repeat("x", 492)` → `""`
    (pins that >=499 fires after an Answer strip — audit BUG #1)
36. `"answer:"` → `"answer:"` and `"heard:"` → `"heard:"`
    (bare-label rule is exact-case; kills BAR2/BAR3)
37. `"Answer: Heard: " + strings.Repeat("x", 490) + "  "` → the 490 x's
    (kills BR6: per-turn TrimSpace on the remainder)
38. `"Answer: "×9 + "x"` → `"x"` (already case 29 — keep)
39. idempotence: extend the corpus with `"Answer: Heard: " + 492x` and a
    20-deep mixed nesting.

Keep all existing cases and expectations (rev 6 must be behaviour-identical
to rev 5 on every existing case — verify by hand-tracing each).

## Follow-up (NOT this phase)
Audit BUG #3: `readFileEntries` uses `bufio.NewScanner` with the 64 KiB
default, so a >=64 KiB note makes every `mem.Search` fail with
`token too long`. Pre-existing, out of Phase 1 scope — record it in your
report as a related issue, do not fix it here.

## Verify and report

Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
