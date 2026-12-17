# PHASE 4 FIX ROUND 6 — bang/question separator class gap

Read `docs/specs/SPEC-memory-speech.md` §3.4 first.

## The bug (supervisor-reproduced)

The strip ANCHOR class contains `!` and `?`, but the SEPARATOR class does not:
`[:.,;\-]`. So a label followed by `!` or `?` matches nothing and is spoken:

    "Answer! Got it."  -> "Answer! Got it."   (label spoken)
    "Answer? Got it."  -> "Answer? Got it."
    "Heard! Got it."   -> "Heard! Got it."

Also inside a scaffold reply: `"Answer: You asked, answer! yes."` keeps `answer!`.

## Fix: give the separator class the anchor's punctuation

```go
salvageScaffold = regexp.MustCompile(`(?im)^[ \t]*(heard|answer)\s*[:.,;!?\-]`)
salvageLabel    = regexp.MustCompile(`(?im)(^[ \t]*|[.!?:;,\-]\s*)(heard|answer)\s*[:.,;!?\-]\s*`)
```

(Keep `$1`, keep the rune-count loop, keep `salvageLabelOnly`.)

Trade-off to document in the comment and spec §3.4: a plain-prose reply that
BEGINS `"Answer!"` or `"Answer?"` now loses that word — the same accepted cost
as `"Answer."` (speaking a protocol label is the fault this function prevents).

## Cases that MUST stay green (supervisor-verified, 22 total)

    "Answer! Got it."                 -> "Got it."
    "Answer? Got it."                 -> "Got it."
    "Heard! Got it."                  -> "Got it."
    "Answer: Hello! How are you?"     -> "Hello! How are you?"
    "Answer: You asked. Answer? yes." -> "You asked. Answer? yes."   (anchor !? but no separator: unchanged)
plus all previous: "Answer. Got it." -> "Got it."; "Answer: yes; Answer: no" -> "yes; no";
"Answer; answer; Got it." -> "Got it."; indented transcript;
"Answer: The answer. It is nine."; "Answer: I heard..."; "Answer: unanswer. The rest.";
"Answer: I asked (heard: a car)"; "Answer: see [heard: x]"; "Answer) the door is open";
"Answer (the door is open)"; "Answer: (the door) is open"; "Answer - the garden gate";
"heard: answer, the door is open"; "He said, answer: nine."; depth-9; "Answer:" -> "".

## New tests
- "Answer! Got it." -> "Got it."
- "Answer? Got it." -> "Got it."
- "Heard! Got it." -> "Got it."
- "Answer: You asked. Answer? yes." -> unchanged ("You asked. Answer? yes.")

## Also
Update spec §3.4: separator class `[:.,;!?\-]`, and add the `"Answer!"` /
`"Answer?"` trade-off line.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
