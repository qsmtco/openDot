# Post-mortem — memory speech (Phases 1-4)

Date: 2026-12-16. Supervisor. Branch fix-memory-speech-v2, commits dec7d59,
2c9e308, a09901e. Spec: docs/specs/SPEC-memory-speech.md.

## 1. Code quality grade

**B.** The shipped code is correct, linear, idempotent, and pinned by tests
that survive mutation. The grade is held back by the number of rounds it took
to get there — most defects were introduced by the fix itself, not by the
original code.

## 2. What's good

- `mem.SpeechText` is linear (one upfront `LastIndex` cut + O(1) per-turn
  prefix loop; a 60 KB note went from 273 ms to 160 us), idempotent at any
  nesting depth, and never speaks a user's `Heard:` text.
- `speakCalls` now executes every tool call (it no longer drops a
  `memory_write` that follows a `memory_search`), keeps a terminal
  `end_session` goodbye sticky, and keeps the end flag on an exec error.
- `salvageAnswer` never speaks raw model content: JSON-shaped replies yield
  only their `answer` value, scaffold-shaped replies have labels stripped at
  segment anchors, plain prose is untouched.
- The week-note scaffold is neutralised at WRITE time with a length-preserving
  ZWSP so the 499-rune guard still works.
- Every behaviour is pinned by a table test; mutation matrices killed 22-24
  mutants per round after the final fixes.

## 3. What's bad

- The write-side neutralisation was introduced, broke the guard's rune-count
  arithmetic (498 < 499) and spoke user text, then was replaced twice before
  the ZWSP form stuck.
- Splitting the work into 4 phases meant Phase 2 shipped a live regression
  (`exact` on `memorySearch` while `speakCalls` still returned early) that the
  audit caught; the phases should have been landed together.
- The strip character classes took five rounds to settle (parens, semicolons,
  bangs). Each round fixed one leak and opened one deletion.
- Two blind Coder edits broke the build (a stray `}`, a missing `strconv`
  import); the supervisor found both.

## 4. Bugs found during the audits

Adversarial (Debugger) rounds: 1-3 (SPEC §3.1), 4-10 (SpeechText),
2-3 (memorySearch/speakCalls), 4-9 (salvageAnswer).

- HIGH: 498-rune leak speaking user text (round 9, supervisor-introduced);
  widened strip deleted real prose words (round 4 of Phase 4, supervisor).
- MEDIUM: user note lost on markerless note; nested scaffold spoken in the
  answer-only form; quadratic SpeechText; `exact` dropping later tool calls;
  goodbye lost; end flag dropped on error; gate/strip class mismatch; indent
  escaping the strip.
- LOW: unbounded/undersized bounds, dead fields, doc drift, test gaps.

Every supervisor-side defect was found by the auditor, not by me.

## 5. Successes and failures

Successes: the round loop (builder -> auditor -> route bug -> re-audit) caught
every regression; the spec was amended to rev 7 with the trade-offs documented
instead of hidden.

Failures: too many rounds because I specified regex character classes ad hoc;
verification of my own proposals (a prototype) should have been mandatory
BEFORE dispatching, not after the audit.

## 6. Lessons

- Prototype the fix before dispatching it; do not put an untested regex in a
  delegate message.
- Land phases that interact in the same commit (Phase 2 + Phase 3).
- A length-preserving transformation is the only safe kind when a threshold
  depends on the length.
- A test that asserts `contains` is not a test; assert counts and exact values.
