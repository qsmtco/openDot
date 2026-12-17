# PHASE 1 FIX ROUND 6 — item 2 (bound pinning), test-only

Item 1 (CUT4 case) is DONE and verified by the supervisor.

## File
`device/internal/v2/mem/mem_test.go` ONLY — no production change.

## Task
Audit round 6 BUG #3: the loop bound form is unpinned. Seven bound mutants
(`/7`, `/8`, `/7+1`, `/7+3`, byte-length, pre-cut count, fixed cap 64) all
survive because the deepest test input is depth 19 while the true turn
requirement is reached only near depth ~R/7.

Add ONE table case that pins the bound at the real requirement:

    deep := strings.Repeat("Heard: ", 70) + "z"

Expected: `"z"`.

## Hand-trace to include in your report
- `R = utf8.RuneCountInString(deep)` = 70*7 + 1 = 491.
- Bound `R/7 + 2` = 72 turns.
- Each turn strips exactly one `"Heard: "` prefix (7 runes) and the ≥499 check
  passes at every turn because R < 499 throughout.
- Turns needed: 70 strips + 1 turn that hits `default` and returns = 71 ≤ 72.
- State what a mutant bound of `/7` (i.e. `R/7 + 0` = 70) would return and
  confirm the case fails under it.

Also confirm the case does not depend on the bound's slack: state the exact
turn count needed versus each surviving bound (`/7`, `/8`, `/7+1`, `/7+3`).

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
