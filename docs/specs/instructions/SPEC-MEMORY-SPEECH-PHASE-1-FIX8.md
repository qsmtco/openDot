# PHASE 1 FIX ROUND 8 — audit round 9 (BUG #1 HIGH, #2 MEDIUM, #3 LOW)

Read `docs/specs/SPEC-memory-speech.md` §3.1 rev 7 first.

## Root problem introduced in round 7

`noteLine` replaced `". Answer:"` with `".  Answer:"` on BOTH user and
assistant text. Two defects:
- HIGH: the replacement adds 1 rune. When TurnNote's 500-rune trim lands
  inside the neutralised marker, the stored line ends in spaces; Store.Append
  TrimSpaces it → 498 runes, ONE BELOW the 499 guard. Verified: user
  `u×490 + ". Answer:"` → stored 498 → SpeechText speaks 491 runes of the
  USER's text.
- MEDIUM: the assistant side is neutralised too, so an assistant answer
  containing ". Answer:" is no longer cut and the protocol word is spoken.

## Files
1. `device/internal/v2/mem/transcript.go` — `noteLine` split, `TurnNote`,
   doc comments.
2. `device/internal/v2/mem/mem_test.go` — regression cases.
3. `docs/specs/SPEC-memory-speech.md` — trade-off bullets.

## Changes

1. `noteLine` keeps its old behaviour (v1 oneLine parity) with NO marker
   replacement. Add a separate user-side neutraliser applied only to the user
   segment, LENGTH-PRESERVING:

   ```go
   // neutraliseMarker breaks the ". Answer:" needle without changing the
   // rune count (the >=499 trim-damaged-scaffold guard depends on it).
   // ZWSP (U+200B) is not whitespace for strings.Fields, so it survives the
   // join and TTS ignores it.
   func neutraliseMarker(s string) string {
       return strings.ReplaceAll(s, ". Answer:", ".\u200bAnswer:")
   }
   ```
   In `TurnNote`: `user = neutraliseMarker(noteLine(user))`,
   `assistant = noteLine(assistant)` (assistant NOT neutralised — restores
   the last-marker cut for answers, closing BUG #2).

2. Regression tests:
   - `strings.TrimSpace(TurnNote(strings.Repeat("u",490)+". Answer:", "Your name is Jason."))`
     → rune count is 500 (not 498) and `SpeechText` returns `""` (never the
     user's 491 runes).
   - `TurnNote("what is my name", "Step 1. Answer: yes")` → `SpeechText` ==
     `"yes"` (the answer-side cut is restored).
   - short user marker note still speaks the answer.
   - rune-count invariant: `TurnNote(user, a)` and the neutralised form have
     the same rune count as before neutralisation.

3. Doc comments (BUG #3):
   - `noteLine`: restore the v1-parity description (no replacement inside).
   - `TurnNote`: state the stored format, the user-side neutralisation, that
     it is length-preserving, and the 499 dependency.
   - `neutraliseMarker`: the comment above.

4. Spec §3.1 trade-off bullets: replace the round-7 bullet with
   "user text has `. Answer:` written as `.<ZWSP>Answer:` (length-preserving)
   at write time; assistant text is not neutralised".

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
