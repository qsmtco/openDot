# PHASE 1 of 4 — mem.SpeechText

Read `docs/specs/SPEC-memory-speech.md` first. This phase is section 3.1 only.

## Files to change

1. `device/internal/v2/mem/transcript.go` — add exported `SpeechText(line string) string`
   directly after `TurnNote` (~line 324).
2. `device/internal/v2/mem/mem_test.go` — add `TestSpeechText`.

## Rules

- Use the `steelFramedCodeWriter` prompt at `.crabcakes/prompts/steelFramedCodeWriter.md`.
  Follow it: read both files fully before editing, output the DISCOVERY block.
- Do NOT touch `device/internal/v2/runtime/runtime.go` in this phase.
- Do NOT change `TurnNote` or its format.
- Do NOT commit.
- Run and paste the real output of:
  `cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`
  If your sandbox refuses Go, say so explicitly and do not claim tests passed.

## Behaviour (from spec 3.1)

- trimmed line starts with `Answer: ` → return the remainder, trimmed.
- trimmed line starts with `Heard: ` and contains `. Answer: ` → return the text
  after the LAST `. Answer: `, trimmed.
- otherwise → return the trimmed line unchanged.
- empty result → `""`.

## Tests to add (table, `TestSpeechText`)

1. `TurnNote("what is my name", "Your name is Jason.")` → `"Your name is Jason."`
2. `"Answer: only an answer"` → `"only an answer"`
3. `"2026-12-16 | a plain memory entry"` → unchanged (no scaffold)
4. `"Heard: first. Answer: one. Answer: two"` → `"two"` (last marker wins)
5. `""` → `""`
6. `"Heard: a question with no answer marker"` → unchanged (no `Answer:` part)

## Report back

COMPLETENESS:
- [ ] Edit 1: SpeechText added — quote the final function
- [ ] Edit 2: TestSpeechText added — quote the test names/cases
- [ ] gofmt/vet/test output pasted, or explicit refusal note
- [ ] Files NOT changed confirmed with `git status --porcelain`

please write
