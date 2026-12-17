# PHASE 4 FIX ROUND 7 — inner anchor/separator !? asymmetry

Read `docs/specs/SPEC-memory-speech.md` §3.4 first.

## The bug (supervisor-reproduced)

The inner strip anchor class contains `!` and `?`, but the inner separator
class is `[:.,;\-]` — so an internal label followed by `?`/`!` matches an
anchor but never completes, leaving the label spoken:

    "Answer: q. Heard? what is my name? Answer? Your name is Jason."
      -> "q. Heard? what is my name? Answer? Your name is Jason."   (labels spoken)

And the mirror: "Answer: Yes! answer: no" -> "Yes! no" deletes a real word
("answer:" after "!") that the spec does not document as a trade-off.

## Fix (supervisor-pinned): symmetric classes

    salvageScaffold    = (?im)^[ \t]*(heard|answer)\s*[:.,;!?\-]
    salvageLabel       = (?im)(^[ \t]*)(heard|answer)\s*[:.,;!?\-]\s*
    salvageLabelInner  = (?im)([.!?:;,\-]\s*)(heard|answer)\s*[:.,;!?\-]\s*

i.e. the inner separator class becomes `[:.,;!?\-]`, matching the start
branch and the gate. Keep `$1`, the rune-count loop, break-when-unchanged,
and `salvageLabelOnly`.

## Consequence to accept and document

`!`/`?` are separators on BOTH branches now (this SUPERSEDES the round-6
"line-start only" rule). A scaffold reply containing "Answer? yes." loses
that label word:

    "Answer: You asked. Answer? yes."   -> "You asked. yes."   (was unchanged)

Document it in the comment and spec §3.4 exactly like the `;` trade-off.

## Cases that MUST be green after the change

    "Answer: q. Heard? what is my name? Answer? Your name is Jason."
        -> "q. what is my name? Your name is Jason."
    "Answer: You asked. Answer? yes."  -> "You asked. yes."   (CHANGED)
    "Answer: Yes! answer: no"          -> "Yes! no"
    "Answer! Got it."  -> "Got it."
    "Answer? Got it."  -> "Got it."
    "Answer. Got it."  -> "Got it."
    "Answer: The answer. It is nine."  -> "The answer. It is nine."
    "Answer: unanswer. The rest."      -> "unanswer. The rest."
    "Answer: I asked (heard: a car)"   -> "I asked (heard: a car)"
    "Answer: see [heard: x]"           -> "see [heard: x]"
    "He said, answer: nine."           -> "He said, answer: nine."
    "The answer, according to the map, is nine."  -> unchanged
    "Answer: yes; Answer: no"          -> "yes; no"
    "Answer; answer; Got it."          -> "Got it."
    "Answer: one - answer: two"        -> "one - two"
    indented transcript                -> "what is your name? Your name is Jason."
    "Answer:"                          -> ""

## Also
- Update the existing "Answer: You asked. Answer? yes." assertion to the new
  value and its comment.
- Add the debris case above plus the "Yes! answer: no" case.
- Spec §3.4: delete the "line-start only !?" paragraph; state the symmetric
  `[:.,;!?\-]` separator class and the "Answer?" prose trade-off.

## Verify and report
Attempt and paste real output, or state explicitly Go is refused:
`cd device && gofmt -l internal/v2/runtime && go vet ./internal/v2/runtime/... && go test ./internal/v2/runtime/... ./internal/v2/mem/... ./internal/turn/... -count=1`

Do not commit. COMPLETENESS checklist + mutation mapping mandatory.

please write
