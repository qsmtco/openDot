# Memory system overhaul — assessment and plan

Status: proposal, read-only analysis. No code changed.
Scope: `device/internal/v2/mem`, `device/internal/memory`, `device/internal/v2/runtime`
(memory tools), `device/internal/setup` (memory UI), `device/cmd` (wiring).
Governing spec: `docs/specs/SPEC-simple-loop.md` ("Memory. Context is still `CORE.md`
plus the last 16 stored exchanges. `memory_write` and `memory_search` stay. The Sunday
consolidation job stays. The user line is no longer a Whisper transcript.").

---

## 1. What exists today

Two stores run side by side, wired in `device/cmd/server.go`:

| | v1 `internal/memory` | v2 `internal/v2/mem` |
|---|---|---|
| File | `/data/opendot/memory.json` | `CORE.md` + `memory/YYYY-MM-DD.md` + `index.bm25.json` |
| Holds | last 16 exchanges, rolling summary, facts | durable facts (capped), weekly log, search index |
| Written by | `Sink` on every played reply | `memory_write` tool, `TurnNote` on window exit, audit lines |
| Read by | `History` on every LLM call; `Assembler` (summary+facts, then zeroed by `v2asm`) | `CoreText()` in `hearingSystem` + `v2asm`; `memory_search` |

Flow per turn: `Decide` → `hearingSystem` (CORE) + `History` (16 turns) → LLM with
tools → `memory_search` / `memory_write` → `Sink` stores the exchange → every 17th
exchange, `OnLeave` appends a `TurnNote` line to the current week file → Sunday
`Consolidate` expires `until:` lines and lets the text model rewrite CORE.

## 2. Why it does not work as an integrated whole

### A. The durable layer has no write path
`Store.Promote` (store.go:567) is the only non-migration route into `CORE.md`.
Its **only caller is a test** (mem_test.go:45). Production reaches CORE solely through
the weekly model rewrite in `Consolidate` (store.go:612) → `applyModelCore`. So:
consolidation off, model unreachable, or one malformed model reply ("model rejected")
= nothing the user said this week becomes durable. The system remembers into a log that
only decays, and the one thing injected every turn never grows.

### B. Consolidation is fragile and skips weeks
- `Consolidate` reads only `weekPath(now - 1 day)` (store.go:623). Boot on any day
  but Sunday and it reads the *current*, nearly empty week.
- The marker is `WeekFile(now) + ".consolidated"` (start.go:106), so a missed week is
  never revisited.
- Model failure is silent: the audit line says "model skipped"/"model rejected" and
  the user never hears it.
- `memory_consolidation` defaults **on** (v2.go:87), so the default path is the
  fragile one.

### C. Recall quality is unmeasured and partly broken
- `Hits` is incremented and persisted (search.go:208, 219-224) but **never read by the
  scorer**. Useful memories decay exactly like noise.
- `Hits` counts every candidate with score > 0, not the top-n actually returned.
- Decay is anchored to the entry's **date**, so an un-promoted fact goes dark in ~2
  months even if the user asks for it weekly.
- `Search` re-reads all files, rebuilds the index in memory, and rewrites
  `index.bm25.json` on **every query** (search.go:219-223). The index file is not a
  cache in any useful sense.
- `Find` (the delete/replace target resolver) is a case-insensitive substring scan over
  all entries (store.go:456) — different semantics from `Search`. A note the model can
  find by meaning cannot be deleted by meaning.
- No relevance floor: `score <= 0` is the only filter, so a nonsense query returns
  whatever BM25 noise tops the list, and the tool reports it as remembered.

### D. The switches disagree with each other
Three booleans, three different gate sets:

| Flag | Gates | Does NOT gate |
|---|---|---|
| `memoryOn` | v1 sink writes (sink.go:228), `v2asm` CORE (via `contextFor`, turn.go:110) | `hearingSystem` CORE (runtime.go:346 checks only `rt.Mem != nil`), `memory_write` (runtime.go:533), **the 16-turn `History`** (runtime.go:104 — no check at all) |
| `memorySearch` | `memory_search` execution (errors when off) | tool **advertisement** (runtime.go:287) — the model calls a tool that then refuses |
| `memoryConsolidation` | the Sunday model rewrite | `Expire`, week creation, audit lines |

So with "Keep local conversation memory" **off**, three things keep happening:

1. CORE is still injected into the tool model's system prompt.
2. `memory_write` still appends to week files.
3. The previously stored 16 exchanges are still injected as history on every
   turn — indefinitely, because nothing new is written but nothing is cleared.

That is a privacy bug, not a tuning issue. The flag's label ("Keep local
conversation memory") promises a kill switch; the code delivers a partial one.

### E. Settings that do nothing
- `CoreMaxTokens` — saved from the page (v2form.go:48), never read. The store is built
  bare at server.go:313, so `MaxTok` is always 0 → 2000.
- `RecentTurns` — read by the v1 `Assembler` (server.go:241) whose output `v2asm`
  discards; the tool loop's `History` hard-codes `memory.RecallTurns` (server.go:349).
- `SummaryEvery` — the v1 summariser is dead behind `Streamlined: true` (sink.go:274),
  so the field is inert. The page still offers it (page.html:617).
- `embeddingModel` — read at v2wire.go:209 and live, but there is no page field, so it
  cannot be changed without editing config by hand. Also: `Search` embeds the **query**
  on every call (search.go:159-163), so each `memory_search` is a network round trip to
  OpenRouter before any ranking happens.

### F. The settings page cannot see or back up v2 memory
`setup.Bind` is handed the **v1** store (server.go:253). So `/memory/export`,
`/memory/import`, `/memory/clear`, the stats line, and **factory reset** operate on
`memory.json` only. `CORE.md` and every week file are invisible, unbacked-up, and
survive a factory reset. The page's "Memory Backup" section is misleading.

### G. Two stores, one failure mode apart
If `memory.json` fails to open, `st = nil` (server.go:224-234): no sink, no assembler,
no `OnLeave` — so `TurnNote` lines stop reaching week files while CORE injection and
`memory_write` keep working. The halves diverge silently.

### H. Dead v1 machinery that still costs bytes and confusion
The v1 transcription path is unreachable in production but still shipped:

- v2's reply path calls `Play(s.spk, s.sink, …, nil, src)` (respond.go:93) — a **nil**
  WAV — so `OnReplyStarted` takes the empty-WAV branch (sink.go:127-139) and never
  calls `Transcribe`. No Whisper or cleanup call per turn today. (Earlier analysis
  of mine assumed otherwise; it is wrong. Corrected here.)
- The non-empty branch fires only from respond.go:32, the v1 path, which cannot run:
  `s.hooks.Decide` is always set in `server.go`, so the `if s.hooks.Decide == nil`
  branch is dead.
- `Clean`, `MatchFact`, `Summarize`, `SummaryDue`, `PutSummary`, `NoteClean`, and the
  summary worker are all gated behind `Streamlined: true` (sink.go:176, :274) and so
  never execute. `TranscribeURL`, `TranscribeModel`, `CleanupURL`, `CleanupModel`,
  `CleanupOn` are still read from config on every turn (server.go:244-250) for a code
  path that cannot run.
- `memory.json` is still opened and rewritten on **every** played reply (sink.go:261)
  purely to keep the 16-turn window.

So this is not a per-turn cost bug — it is dead weight: code, config keys, and page
fields that look real, cannot fire, and mislead anyone reading the page or the code.
The live cost is one JSON rewrite per turn plus a second store to keep consistent.

### I. Smaller correctness issues
- `removeID` rewrites **every** file on any single delete (store.go:234-259).
- `idOf` hashes file+date+text, so two identical lines in one day collide; `Delete`
  then removes both.
- `fit` drops from the **front** (oldest) to meet the cap — correct for a log, wrong
  for CORE where a 2019 fact may matter more than yesterday's.
- `SessionNote` (store.go:273) has no production caller.
- `AuditLine` writes `settings | key | old → new` via `Append`, which prefixes a date —
  but `settings.Audit` (apply.go:197) already prepends one, so lines read
  `2026-12-13 | audit: 2026-12-13 | settings | …`.

## 3. What the field does (research)

- **Anthropic, "Effective context engineering for AI agents" (Sep 2025).** Context is a
  finite attention budget; "context rot" degrades recall as tokens grow. Principle:
  *the smallest set of high-signal tokens*. Implication: CORE must stay small and
  curated, and retrieval must be selective — which is exactly what a relevance floor
  and a real cap buy. Also: tools must be self-describing and never advertised when
  they cannot run.
- **Letta / MemGPT.** Tiered memory with **agent-editable blocks pinned to the system
  prompt** — the agent rewrites its own core memory through tools, rather than waiting
  for a weekly batch job. This is the direct fix for §2A: give the model a
  `memory_promote` / "core" write path now, not once a week.
- **Generative Agents (Park et al., 2023).** Retrieval score =
  recency × importance × relevance; periodic **reflection** synthesises higher-level
  facts from raw observations. Implication: keep the raw log, score with more than
  time, and let consolidation *add* durable facts rather than only rewrite them.
- **Zep / Graphiti (2025).** Temporal validity: facts have an interval and are
  **invalidated, not deleted**, when superseded. Implication: "the gate code changed"
  should supersede the old code and keep it queryable as history — `until:` is a
  one-shot deletion today.
- **LongMemEval (ICLR 2025).** Five abilities: extraction, multi-session reasoning,
  temporal reasoning, knowledge updates, **abstention**. Commercial assistants drop
  ~30% over sustained interaction. Their fixes: session decomposition, fact-augmented
  keys, **time-aware query expansion**. Implication: we have no eval at all; abstention
  (saying "I don't remember") is a first-class behaviour to test.
- **Xiong et al. (2025), experience-following.** Retrieved memories steer output;
  bad ones compound. Implication: the relevance floor and a quarantine for
  model-written facts matter more than raw recall.

## 4. Target design

Keep the shape that is already good — plain Markdown, atomic writes, capped CORE,
spoken confirmation before destructive edits, human-readable files. Change the
**lifecycle**, not the substrate.

```
                 ┌── CORE.md  (pinned, ≤ cap, agent-editable, supersede-not-delete)
write ──┬────────┤
        │        └── memory/YYYY-MM-DD.md  (raw log, append-only, never rewritten)
        │
        └── index (BM25 + vectors + hits + validity) — a real cache, rebuilt on change
```

Principles:
1. **One store.** v2 `mem` owns everything. `memory.json` is reduced to a short
   rolling transcript (or removed) with a one-time import. One failure domain.
2. **Every write path is reachable.** Durable facts can be written at the moment the
   user says them (tool), with a spoken confirmation, and also promoted automatically.
3. **Every switch gates everything it names.** One `memoryOn` master; the others are
   sub-features and are not advertised when off.
4. **Every setting is read.** Delete or wire each one.
5. **Consolidation is idempotent and catch-up capable.** Process every unprocessed
   week, in order, and never silently drop one.
6. **Recall is measured.** A floor, a real `Hits` signal in the score, and an offline
   eval harness so regressions are visible.
7. **The user can see, export, and erase all of it.**

## 5. Phased plan

Each phase is independently shippable and testable. Effort is a rough size, not a
promise.

### Phase 0 — Stop the bleeding (small, do first)
Goal: no silent data loss, no lying UI.
1. Wire `CoreMaxTokens` into the store (`MaxTok`), read at call time.
2. Make `memoryOn` a real kill switch: gate `hearingSystem` CORE injection,
   `memory_write`, and the `History` injection in `Decide`. When off, nothing is
   read, nothing is written, and nothing is advertised.
3. Stop advertising `memory_search` when `memorySearch` is off (and return a
   tool-visible "memory search is off" rather than an error the model must relay).
4. Give the settings page the **v2** store: export/import/clear/stats/factory-reset
   must cover `CORE.md` + week files + index. Add a "what the Dot remembers" view.
5. Fix `settings.Audit` double-dating; make `removeID` touch only affected files.
6. Make consolidation catch-up: iterate unprocessed week files oldest-first, marker
   per week, and log a real line when the model is skipped or rejected.

Tests: table-driven gate matrix (every flag × every path), a settings round-trip that
proves each saved value changes behaviour, and a rollover test that boots on a
Wednesday after a missed Sunday.

### Phase 1 — One store (medium)
1. Move the 16-turn transcript into v2 `mem` (a `turns` section, same atomic writes).
   Keep `History` semantics identical.
2. Delete the dead v1 transcription/cleanup/summary code and its config keys
   (`TranscribeURL`, `TranscribeModel`, `CleanupURL`, `CleanupModel`, `CleanupOn`).
   `NoteHeard`/`NoteAnswer` are already the only source of turn text.
   Removes §2H dead weight and the misleading page fields.
3. Migrate `memory.json` once (reuse `Migrate`), then stop opening it. `st == nil` can
   no longer half-disable memory.
4. Retire `RecentTurns`/`SummaryEvery` from the page, or wire `RecentTurns` to the
   real window.

Tests: migration fidelity (old file → new store → identical context), no-network turn
test proving zero transcription calls, and a corrupt-store test proving the whole
memory system degrades together and says so.

### Phase 2 — A real durable path (medium, highest value)
1. Add `memory_promote` (or `op: "core"`) to `memory_write`, staged behind a spoken
   confirmation like delete/replace. The model can now make a fact durable at the
   moment it is said.
2. Change CORE semantics to **supersede**: a new fact with the same subject marks the
   old one `until: today` and writes the new one; history stays queryable.
3. Make `fit` evict by a score (age × hits × core-ness), not strictly oldest.
4. Add a background promoter: after a session closes, ask the text model for durable
   facts from that session and stage them. Weekly consolidation becomes a *safety
   net*, not the only path.
5. Keep the cap honest: `Tokens` estimate stays, but add a per-entry length bound so
   one long line cannot eat the budget.

Tests: promote → appears in `hearingSystem`; supersede → old fact searchable with
validity, new fact pinned; cap eviction keeps the high-hit entry; a model that returns
garbage is rejected without touching CORE.

### Phase 3 — Recall that works (medium)
1. Score = BM25 (normalised) + vector, × recency decay, × a **usefulness** term built
   from `Hits` (fix the counter to count returned top-n only), with a floor.
2. Add abstention: below the floor, `memory_search` says it does not remember — a
   behaviour LongMemEval treats as core.
3. Make `Find` (delete/replace targeting) use the same ranking as `Search`, so the
   model can act on what it can find.
4. Make the index a cache: rebuild on `gen` change or on boot, not on every query;
   keep vectors keyed by content hash so unchanged text is never re-embedded.
5. Time-aware query expansion: when the user says "last week" / "in March", bias the
   date window (LongMemEval's finding).

Tests: an offline eval — a fixture of ~200 entries and ~40 questions covering the five
LongMemEval abilities, asserting recall@k, precision, and abstention. Run it in CI.

### Phase 4 — Transparency and lifecycle (small–medium)
1. "What do you remember about me?" — a spoken + page view of CORE, with per-entry
   delete.
2. Retention: a configurable window (default 1 year) after which raw week files are
   archived to a single `archive/YYYY.md` and dropped from the index.
3. Per-entry provenance (`user` vs `model`) so a wrong model-written fact is
   identifiable; quarantine model-written entries until confirmed once.
4. Support bundle: include memory stats (sizes, entry counts, last consolidation) —
   no content.

## 6. Recommendations and opinions

- **Do Phase 0 and Phase 2 before anything clever.** The system is not failing at
  retrieval; it is failing to *retain*. Nothing in §5 Phase 3 matters if CORE never
  learns anything.
- **Do not adopt a graph database or an external memory service.** On an Echo Dot 2
  with a few hundred entries, Markdown + BM25 + one embedding model is the right
  scale. Zep's lesson is *temporal validity*, which is a data-model change
  (supersede, don't delete), not a database change.
- **Keep the model out of the critical path.** Every durable write should succeed
  without an LLM call; the model should improve quality, never gate it. Today the
  model gates it, which is the root cause of §2A/§2B.
- **Prefer explicit over implicit for durable facts.** A spoken "remember that…" with
  a read-back and a yes is more reliable, more private, and more debuggable than
  hoping a weekly rewrite notices. Use the model to *suggest*, the user to *confirm*.
- **The relevance floor is a product decision, not a tuning knob.** A voice assistant
  that confidently recites a wrong memory is worse than one that says "I don't
  remember." Default to abstention.
- **Privacy posture:** `memoryOn` must be a true kill switch — no injection, no tools,
  no writes, no transcription — and the page should say plainly what is stored and
  where. Today it is none of those.
- **Cost:** there is no per-turn Whisper/cleanup spend to reclaim (§2H) — the v1
  transcription path is already dead. The real cost is one `memory.json` rewrite per
  turn plus a second store to keep consistent; Phase 1 removes both.

## 7. Open questions for the PM

1. Is the 16-turn transcript window a product requirement, or an implementation
   detail we can fold into v2 and drop?
2. Should a durable fact require spoken confirmation, or only deletion?
3. Retention default for raw week files: 1 year, 90 days, or forever-with-archive?
4. Is `memoryOn` meant to be a privacy kill switch (my assumption) or a quality knob?
5. Do we want the offline eval harness in CI (Phase 3) — it adds a fixture corpus to
   maintain but makes recall regressions visible.

## 8. Appendix — evidence index

| Claim | Location |
|---|---|
| `Promote` has no production caller | `device/internal/v2/mem/store.go:567`; only `mem_test.go:45` |
| Consolidation reads one week, marker per current week | `store.go:623`, `runtime/start.go:106` |
| `Hits` written, never scored | `search.go:208`, `search.go:219-224` |
| Index rewritten on every search | `search.go:219-223` |
| `Find` is substring, `Search` is ranked | `store.go:456` vs `search.go:100` |
| `memoryOn` does not gate tool CORE or writes | `runtime/runtime.go:346`, `:533` |
| `memory_search` advertised while off | `runtime/runtime.go:287` vs `:513` |
| `CoreMaxTokens` never read | `opendotcfg/v2.go:25`, `v2form.go:48` vs `cmd/server.go:313` |
| `RecentTurns` / `SummaryEvery` inert | `cmd/server.go:241`, `:349`; `memory/sink.go:274` |
| Page backup/clear/reset touch v1 only | `cmd/server.go:253`; `setup/http.go:644-745` |
| v1 transcription path is dead in v2 (nil WAV) | `turn/respond.go:93` → `memory/sink.go:127`; live branch `respond.go:32` unreachable |
| `memory.json` rewritten every turn for the window | `memory/sink.go:261` |
| `st == nil` halves memory silently | `cmd/server.go:224-256`, `:315` |
| Double-dated audit lines | `v2/settings/apply.go:197` + `mem/store.go:482` |
| Identical lines collide by id | `store.go:370` |
