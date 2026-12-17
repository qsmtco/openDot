# PHASE 2 of 4 — memorySearch deterministic speech

Read `docs/specs/SPEC-memory-speech.md` §3.2 first. Phase 1 (`mem.SpeechText`)
is committed at dec7d59.

## Files to change
1. `device/internal/v2/runtime/runtime.go` — `memorySearch` (~line 543).
2. `device/internal/v2/runtime/runtime_test.go` — extend
   `TestMemorySearchOutputIsTextOnly` + new truncation/empty cases.

Nothing else. Do not touch `memoryWrite`, `speakCalls`, `salvageAnswer`
(Phase 3/4), or `mem` (Phase 1 done).

## Production change (§3.2)

`memorySearch` currently builds one line per hit into `text` only (no `exact`),
so `speakCalls` hands the raw multi-hit text to the audio model for paraphrase
— which is how protocol debris got spoken.

New behaviour:

    line := strings.TrimSpace(mem.SpeechText(hits[0].Text))
    line = truncate240(line)
    return outcome{text: line, exact: line, log: "hits", ok: true}, nil

- FIRST hit only. `mem.Search` ranks by score desc with a date tie-break
  (mem/search.go:206-213) — comment that dependency.
- `truncate240(s string) string`: if `utf8.RuneCountInString(s) > 240`, scan
  back from rune index 240 to the preceding space, cut there, `TrimSpace`; if
  no space exists, hard cut at 240 runes. No ellipsis (spoken).
- If the cleaned line is EMPTY (SpeechText returned ""): return
  `outcome{text: "I don't have anything remembered about that.", exact: same, log: "none", ok: true}, nil`
  (mirror the zero-hits path; never speak an empty string).
- Off / no-memory / zero-hit / error paths: unchanged.
- `runtime.go` needs `unicode/utf8` — check whether it is already imported;
  add if not.

## Tests

Extend `TestMemorySearchOutputIsTextOnly` (it currently asserts one line per
hit — that must become the single top hit) and add:

1. Week-note hit: seed a real `TurnNote`-shaped entry via `st.Append` /
   `st.Rebuild`, search, assert `out.text == out.exact`, one line, equals the
   answer part (no "Heard:"/"Answer:" in the spoken text).
2. Top hit only: two matching entries → spoken text is the top-ranked one only.
3. Truncation: a hit longer than 240 runes → cut at a word boundary, ≤241
   runes, no partial word, no ellipsis. Compute the expected string in the
   test.
4. Empty cleaned text (SpeechText returns "") → the "nothing remembered" line.

Keep date/file-name absence asserts. Do not weaken any existing assertion.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
