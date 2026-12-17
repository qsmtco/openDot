# PHASE 1 FIX ROUND 7 — audit round 8 findings (BUG #1, #2)

Read `docs/specs/SPEC-memory-speech.md` §3.1 rev 6 first. Update the spec text
only where this file says to.

## Files
1. `device/internal/v2/mem/transcript.go` — `bareOrTrim` (case fold), `noteLine`
   (escape the marker in user text), doc comment trade-off.
2. `device/internal/v2/mem/mem_test.go` — new cases.
3. `docs/specs/SPEC-memory-speech.md` — trade-off bullets.

## BUG #1 (MEDIUM) — uppercase protocol label is spoken

`SpeechText("Answer: ANSWER:")` → `"ANSWER:"`. Same for `"Answer: HEARD:"`.
The bare-label rule is exact case only, so an uppercase label survives.

Fix: in `bareOrTrim`, compare case-insensitively:
`if strings.EqualFold(s, "Answer:") || strings.EqualFold(s, "Heard:") { return "" }`
(check the trimmed s). Update the doc comment: a bare label in any case
returns "".

Tests: `"Answer: ANSWER:"` → `""`; `"Answer: HEARD:"` → `""`;
`"ANSWER:"` → `""`; and keep `"answer: lower"` → `"answer: lower"` (content,
not a bare label — must be unchanged).

## BUG #2 (MEDIUM) — user text spoken when the 500-rune trim destroys the real marker

Mechanism (verified): `TurnNote` writes `Heard: <user>. Answer: <assistant>`
and trims to 500 runes. If the user's own utterance contains `". Answer: "`
and is long enough (len(user) >= 485) that the real marker is trimmed away,
`LastIndex(". Answer:")` finds the USER's marker and `SpeechText` speaks the
user's text instead of the answer.

Fix at the WRITE side: in `noteLine` (used by `TurnNote` for both user and
assistant), neutralise the marker substring so a stored week-note line can
only contain the scaffold's own marker. Replace `". Answer:"` with
`".  Answer:"` (two spaces — keeps the words, breaks the exact needle).
Apply AFTER the existing replacements. Also neutralise a leading `"Answer: "`
at the very start of a user segment? NO — out of scope, only the marker
substring.

Then `SpeechText` needs no change: with the user's marker neutralised, the
only remaining `". Answer:"` in a TurnNote line is the real one.

Add a test: `TurnNote(user, "Your name is Jason.")` where user contains
`". Answer: "` and is long enough to force the trim; assert
`SpeechText(note)` is NOT the user's text (either the answer or "").

## Also
Add a spec trade-off bullet: user and assistant text is stored with
`". Answer:"` written as `".  Answer:"` (marker neutralised at write time).

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
