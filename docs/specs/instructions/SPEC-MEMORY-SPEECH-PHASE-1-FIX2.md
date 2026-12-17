# PHASE 1 FIX ROUND 2 — mem.SpeechText (audit round 2: BUG #1/#2/#3/#4/#5)

Read `docs/specs/SPEC-memory-speech.md` section 3.1 **rev 3** first.

## Files to change
1. `device/internal/v2/mem/transcript.go` — `SpeechText` + doc comment (import `unicode`).
2. `device/internal/v2/mem/mem_test.go` — extend `TestSpeechText`.

Nothing else. Do not touch `TurnNote`, `noteLine`, `trimRunes`, `runtime.go`.

## Production changes (rev 3)

1. Leading trim: `s := strings.TrimLeftFunc(line, unicode.IsSpace)` — the full
   Unicode whitespace set, not the ASCII cutset `" \t\n\v\f\r"` (audit BUG #3).
   Trailing space must still survive for the `Answer: ` prefix check.

2. `Answer: ` branch now applies the LAST-marker rule to its remainder
   (audit BUG #2 — the original live fault):
   remainder := TrimSpace(s[len("Answer: "):]); if it contains ". Answer:",
   take the text after the LAST one, trimmed. Do NOT re-check for prefixes on
   the remainder — just the marker.

3. `Heard: ` branch, marker absent: if `utf8.RuneCountInString(s) >= 495`
   return `""` (trim-damaged scaffold); otherwise return the trimmed line
   unchanged (model-written note that merely begins `Heard: `) — audit BUG #1.
   Note `unicode/utf8` is already imported in this file.

4. Doc comment must match: LAST-marker rule applies in BOTH branches; unicode
   trim; the ≥495 rule and why; trade-off list (plain `Answer: ` note loses
   prefix, answer containing `. Answer: ` is cut, `Answer:` no-space is not a
   scaffold, Heard-prefixed ≥495-rune note with no marker → `""`).

## Tests to add to TestSpeechText (exact-value asserts)

Existing cases stay, EXCEPT case 6 ("Heard: a question with no answer marker")
which was `""` and becomes the unchanged line (short note, preserved).

New cases (each must fail if its fix is reverted — say which):
14. `"\tAnswer: hello"` → `"hello"`                        (kills ASCII-cutset trim)
15. `"Heard: a loud bang from the kitchen at 3am"` → unchanged  (BUG #1 note kept)
16. `TurnNote("u"*484, "Your name is Jason.")` → `""`      (trim-damaged scaffold, ≥495 rule)
17. `"Answer: Heard: q. Answer: a"` → `"a"`               (BUG #2 nested scaffold)
18. `"Answer: Step 1. Answer: yes"` → `"yes"`             (last-marker in answer-only)
19. `TurnNote("q", "Step 1. Answer:yes")` → `"yes"`       (no-space needle pinned)
20. `"Heard: q Answer: a"` → unchanged (short, no `. Answer:` marker) — pins the leading dot
21. `"Answer:"` → `"Answer:"`                             (no space, not a scaffold)

## Verify and report

Attempt and paste real output, or state explicitly that Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. Include the COMPLETENESS checklist and the mutation mapping.

please write
