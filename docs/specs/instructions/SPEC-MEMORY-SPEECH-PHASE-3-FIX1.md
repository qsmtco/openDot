# PHASE 3 FIX ROUND — audit findings (BUG #1, #2, #3)

Read `docs/specs/SPEC-memory-speech.md` §3.3 first.

## Files
1. `device/internal/v2/runtime/runtime.go` — `speakCalls` only.
2. `device/internal/v2/runtime/runtime_test.go` — new cases.

## BUG #1 (MEDIUM, regression) — end_session's goodbye is overwritten

`[end_session, memory_search]` currently speaks the memory answer and sets
end=true: the farewell is lost. Pre-Phase-3 the first `exact` returned, so the
goodbye survived.

Fix: a terminal utterance is terminal. Track `endExact` separately:
- when `out.end` is true: `anyEnd = true`; if `out.exact != ""` set
  `endExact = out.exact`; `continue` (later calls must not replace it).
- after the loop: if `endExact != ""` → `return endExact, true`;
  else if `lastExact != ""` → `return lastExact, anyEnd`;
  else → `return strings.Join(texts, "\n"), anyEnd`.

## BUG #2 (MEDIUM, regression) — exec error discards anyEnd

`[end_session, memory_write{op:append, text:""}]` returns end=false: the error
path `return safe, false` drops the already-collected end flag.

Fix: on exec error `return safe, anyEnd` (the error text is still spoken, the
list still stops, but a session already asked to end still ends). Document it.

## BUG #3 (LOW) — truncate240 off-by-one boundary unpinned

No fixture puts a space at rune 240, so `cut := r[:241]` survives the suite.
Add one fixture whose 241st rune is a space, e.g.
`strings.Repeat("ab ", 80) + " "`, and assert `runes <= 240`.

## Tests
- `TestSpeakCallsEndSessionGoodbyeWins`: `[end_session{"Goodbye."},
  memory_search]` → say == "Goodbye.", end == true.
- `TestSpeakCallsExecErrorPreservesEnd`: `[end_session{"Goodbye."},
  memory_write{text:""}]` → end == true (say is the redacted error text).
- truncate240 boundary case (BUG #3) asserting `runes <= 240`.
- Keep all existing tests unchanged.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
