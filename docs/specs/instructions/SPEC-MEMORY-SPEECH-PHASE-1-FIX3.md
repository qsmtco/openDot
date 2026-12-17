# PHASE 1 FIX ROUND 3 — mem.SpeechText (audit round 3: BUG #1–#5)

Read `docs/specs/SPEC-memory-speech.md` section 3.1 **rev 4** first.

## Files to change
1. `device/internal/v2/mem/transcript.go` — `SpeechText` + doc comment.
2. `device/internal/v2/mem/mem_test.go` — extend `TestSpeechText`.

Nothing else. Do not touch `TurnNote`, `noteLine`, `trimRunes`, `runtime.go`.

## Production changes (rev 4)

1. Threshold constant becomes **499** (the measured minimum markerless
   `Heard: ` line), not 495. Fix the doc comment arithmetic to match.
2. Markerless short `Heard: ` note returns the note with the `Heard: ` label
   stripped: `TrimSpace(s[len("Heard: "):])` instead of the whole line — the
   label must not be spoken.
3. Idempotence: run the strip loop at most 8 times, restarting after each
   strip (`Answer: ` prefix → remainder; `. Answer:` marker → remainder) until
   the string stops changing or is empty. `SpeechText(SpeechText(x))` must
   equal `SpeechText(x)` for all inputs.
4. Doc comment: state the 499 constant with the correct arithmetic, the
   label strip, idempotence, and all five trade-offs from the spec.

## Tests to add to TestSpeechText (exact-value asserts)

Existing cases stay except where rev 4 changes the answer:
- short `Heard: ` model note now returns the text WITHOUT the label:
  `"Heard: a loud bang from the kitchen at 3am"` → `"a loud bang from the kitchen at 3am"`
- `"Heard: a question with no answer marker"` → `"a question with no answer marker"`
- `"Heard: q Answer: a"` → `"q Answer: a"` (marker needs the leading dot)

New cases (name the mutant each kills):
22. `TurnNote("u"*490, "Your name is Jason.")` → `""`        (kills threshold-removed)
23. `"Heard: " + strings.Repeat("x", 488)` (495 runes) → unchanged minus label  (kills threshold 494)
24. `"Heard: " + strings.Repeat("x", 487)` (494 runes) → unchanged minus label  (kills threshold 499)
25. multi-byte: `"Heard: " + strings.Repeat("é", 250)` (~257 runes / ~507 bytes) → kept, label stripped  (kills byte-count)
26. space-padded note (~487 runes after padding) → kept  (kills raw-vs-trimmed count)
27. idempotence: for a handful of inputs assert `SpeechText(SpeechText(x)) == SpeechText(x)` incl. `"Answer: Answer: x"`, `"Answer: Heard: q. Answer: a"`.
28. `"Answer: Heard: q"` → `"q"` (label stripped after nested strip)

## Verify and report

Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/mem && go vet ./internal/v2/mem/... && go test ./internal/v2/mem/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
