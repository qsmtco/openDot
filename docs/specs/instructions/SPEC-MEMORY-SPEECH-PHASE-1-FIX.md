# PHASE 1 FIX ROUND — mem.SpeechText (adversarial audit BUG #1/#4/#5)

Read `docs/specs/SPEC-memory-speech.md` section 3.1 (rev 2 rules) first.

## Files to change

1. `device/internal/v2/mem/transcript.go` — fix `SpeechText` + its doc comment.
2. `device/internal/v2/mem/mem_test.go` — extend `TestSpeechText`.

Nothing else. Do not touch `runtime.go`, `TurnNote`, `noteLine`, `trimRunes`.

## Production change (spec 3.1 rev 2)

Marker match must NOT require a trailing space. TurnNote trims to 500 runes
and Store.Append TrimSpaces the line, so `. Answer:` arrives with no trailing
space whenever the user side is long.

```
if trimmed line starts with "Answer: " -> remainder, trimmed
else if starts with "Heard: ":
    i := strings.LastIndex(line, ". Answer:")      // no trailing space in the needle
    if i < 0 { return "" }                          // scaffold, answer truncated away
    return strings.TrimSpace(line[i+len(". Answer:"):])
else -> trimmed line unchanged
```

Keep exact-case prefix matching (`Answer: `, `Heard: `) — lowercase is not a
scaffold. Keep the leading `TrimSpace`.

Doc comment must state: the LAST-marker rule; empty result rule; that an
answer containing `. Answer: ` is cut at the last marker; that a plain note
beginning `Answer: ` loses that prefix.

## Tests to add to TestSpeechText (all exact-value asserts)

7. `TurnNote("u"*483, "Your name is Jason.")` → `""`   (trim lands inside marker; BUG #1)
8. `"Heard: q. Answer:"` → `""`                        (marker, no space, empty answer)
9. `"Heard: q. Answer: "` → `""`                       (trailing space form)
10. `"Heard: a question with no answer marker"` → unchanged (already case 6)
11. plain line containing `. Answer: ` but NOT starting with `Heard: ` → unchanged
12. `"answer: lower"` and `"ANSWER: upper"` → unchanged (case-sensitive)
13. `"Answer: "` → `""`

Rule 4 check: every new case must fail if the fix is reverted. Say which case
kills which mutation.

## Verify and report

Run and paste real output, or state explicitly that Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. Include COMPLETENESS checklist.

please write
