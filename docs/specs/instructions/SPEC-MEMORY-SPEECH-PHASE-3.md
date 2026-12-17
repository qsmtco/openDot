# PHASE 3 of 4 (+ Phase 2 fix round) — speakCalls executes every call

Read `docs/specs/SPEC-memory-speech.md` §3.3 first. Phase 2 is uncommitted in
the working tree (memorySearch + truncate240).

**Phase 3 must land NOW**: Phase 2 set `exact` on `memorySearch`, and
`speakCalls` still returns early on `exact`, so `memory_search` + `memory_write`
in one turn drops the write (audit BUG #1 HIGH — the exact regression that got
the 81f/84f attempt rejected).

## Files
1. `device/internal/v2/runtime/runtime.go` — `speakCalls` (§3.3) only.
2. `device/internal/v2/runtime/runtime_test.go` — truncate240 test fixes + new
   speakCalls tests.

Nothing else. Do not touch memorySearch, salvageAnswer (Phase 4), or mem.

## Production change — speakCalls (§3.3)

Currently: `if out.exact != "" { return out.exact, out.end }` aborts the loop.

New rule:
- Execute EVERY call in order. Never return early on `exact`.
- An `exec` error still stops the list and returns its redacted text (unchanged).
- Track: `anyEnd` (true if any call returned end), `lastExact` (the LAST
  non-empty exact), and `texts` (non-empty text of calls with no exact).
- After the loop: if `lastExact != ""` → `return lastExact, anyEnd`;
  else → `return strings.Join(texts, "\n"), anyEnd`.

Update the function's doc comment: "runs every tool call in order; the LAST
non-empty exact wins the spoken text; a call with end ends the session."

## Test fixes from the Phase 2 audit

- BUG #2: the truncation expected string was computed with a copy of
  production truncate240 (circular). Replace with independent assertions:
  `runes <= 240`, `strings.HasSuffix(out, "zebra")` (whole word), no ellipsis,
  and a multibyte fixture: `strings.Repeat("é", 300)` → 240 runes.
- BUG #3: length assertion was `n > 241` (one looser than the 240 cap).
  Change to `n > 240`.

## New tests
- `TestSpeakCallsExecutesEveryCall`: two calls `memory_search` then
  `memory_write` (real temp store) → the write lands AND the search answer is
  spoken; also reverse order.
- `TestSpeakCallsLastExactWins`: two calls both with exact → the last one is
  spoken.
- `TestSpeakCallsEndFlag`: a call with end ends the session (end true).

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
