# SPEC: Memory correctness, privacy, and single store (Phases 0–1)

**Status:** proposed. No code changed.
**Scope:** Phase 0 (correctness, privacy, data-loss) and Phase 1 (one store) of
`docs/memory-overhaul-plan.md`. Phases 2–4 (durable write path, recall quality,
transparency) are deliberately out of scope and get their own spec after this lands.
**PM decisions (2026-12-13):** 1A hard kill switch · 2C gate only inferred facts ·
3A one store · 4A supersede · 5A one-year retention · 6A offline eval in CI ·
7B this spec covers Phases 0–1 · 8B Phase 4 reduced to the backup fix.

---

## 1. Overview

### Problem

The Dot's memory is two subsystems that were never reconciled. `internal/memory` (v1,
JSON) holds the last 16 exchanges; `internal/v2/mem` (v2, Markdown) holds `CORE.md`,
weekly logs, and a search index. They share a turn but not a contract. The result is
that the "Keep local conversation memory" switch does not turn memory off, three
settings on the page do nothing, the page's backup and reset buttons do not touch what
the assistant actually remembers, and a corrupt v1 file silently halves memory.

Separately, the durable layer has **no production write path for user-said facts** —
`Store.Promote` is called only by a test (store.go:567, mem_test.go:45); CORE is
written only by consolidation's Sunday model rewrite and by delete/replace. That is
the root cause of "memory is not working quite right" and is fixed in **Phase 2**,
not here. This spec fixes everything that is wrong *around* it, so Phase 2 lands on
a sound base. The one-store migration (§4.5) also removes a failure mode: two stores
that can disagree about whether memory is on.

### Solution

Make every switch mean what its label says, make every setting either work or
disappear, point the page's memory controls at the store the assistant really uses,
and collapse the two stores into one. No new architecture; the Markdown substrate,
atomic writes, capped CORE, and spoken confirmation before destructive edits all stay.

### What stays

- Plain Markdown on disk, human-readable, atomically written.
- `CORE.md` capped and injected into every turn.
- The 16-exchange recall window and its semantics.
- `memory_search` (BM25 + Titan vectors + recency decay) and `memory_write`
  (append/replace/delete, delete and replace behind a spoken yes).
- The Sunday rollover and the optional model rewrite of CORE.
- Migration from v1 files, once, with a marker.

### Scope

In: the settings gate matrix, dead settings, the page's memory view, consolidation
catch-up, line-format correctness, one-store migration, dead v1 code removal, an
offline recall eval wired into CI.

Out (Phase 2+): a durable write path, supersede-not-delete, usefulness scoring,
abstention floor, time-aware query expansion, retention enforcement, provenance.

---

## 2. Findings this spec fixes

Every row is verified by reading the file named. "Evidence" is `file:line`.

### 2.1 The memory switch is not a switch (P0, privacy)

`memoryOn` gates some paths and misses others.

| Path | Reads | Writes | Gated by `memoryOn` today |
|---|---|---|---|
| `v2asm.Assemble` → `contextFor` | CORE | — | **yes** (turn.go:110) |
| v1 `Sink` (transcript) | — | the 16-exchange window; `st.Append` at sink.go:261 is its **only** production caller | **yes** (sink.go:65, 228) |
| v1 `Sink.OnLeave` → week note | — | one `memory/*.md` line per window exit | inherits the Sink gate |
| `Runtime.hearingSystem` | CORE | — | **no** (runtime.go:346 checks `rt.Mem != nil` only) |
| `Runtime.memoryWrite` | — | week lines, CORE on replace | **no** (runtime.go:533 checks `rt.Mem != nil` only) |
| `Runtime.Decide` → `rt.History()` | the 16 exchanges | — | **no** (runtime.go:104, no check at all) |

The v1 `Sink` row is not vacuous, and this matters for §4.6: transcription inside
the Sink is dead (§2.9), but its **recording path is live** — `NoteHeard` /
`NoteAnswer` / `OnReplyFinished` → `st.Append` is the sole writer of the 16-exchange
window, and its `OnLeave` hook is the only bridge from the window to the week files.
Any plan to delete `internal/memory` must specify what replaces those two behaviours
(§4.5 does).

With the box unticked, the assistant still reads `CORE.md`, still injects the last 16
exchanges, and still writes new notes. The 16 exchanges are never cleared either, so
they persist indefinitely while the user believes memory is off.

**Evidence:** `device/internal/turn/turn.go:110`, `device/internal/memory/sink.go:228`,
`device/internal/v2/runtime/runtime.go:104,346,533`.

### 2.2 `memory_search` is advertised while disabled (P1)

`visible()` always lists `memory_search` (runtime.go:287). `memorySearch` is only
checked at execution (runtime.go:513), which returns an error the model must then
relay. A disabled feature should not be offered.

**Evidence:** `device/internal/v2/runtime/runtime.go:287` vs `:513`.

### 2.3 Three settings do nothing (P1)

| Setting | Saved | Read | Effect |
|---|---|---|---|
| `CoreMaxTokens` | v2form.go:48 | never | Store built bare at server.go:313; `MaxTok` is always 0 → 2000 |
| `RecentTurns` | http.go:542-549 | server.go:241 (v1 `Assembler`) | That assembler's Summary/Facts are discarded by `v2asm`; the tool loop hard-codes `memory.RecallTurns` (server.go:349) |
| `SummaryEvery` | http.go:551-558 | never | v1 summariser is dead behind `Streamlined: true` (sink.go:274) |

`EmbeddingModel` **is** live (v2wire.go:209) but has no page field, so it cannot be
changed from the UI.

**Evidence:** `device/internal/setup/v2form.go:48`, `device/internal/setup/http.go:541-558`,
`device/cmd/server.go:241,313,349`, `device/internal/memory/sink.go:274`.

### 2.4 The page cannot see, back up, or erase v2 memory (P0, data loss)

`setup.Bind(s.SetVolume, st)` is handed the **v1** store (server.go:253). Therefore
`/memory/export`, `/memory/import`, `/memory/clear`, the stats line, and
`/reset` (factory reset) operate on `memory.json` only. `CORE.md`, every
`memory/*.md` week file, and `index.bm25.json` are invisible, cannot be exported, and
**survive a factory reset**.

The page also shows `{{.MemBytes}} bytes · {{.MemTurns}} turns stored`
(page.html:611) — figures for the file the user cannot see.

**Evidence:** `device/cmd/server.go:253`, `device/internal/setup/http.go:644-745`,
`device/internal/setup/ap.go:72-76`, `device/internal/setup/page.html:611`.

### 2.5 A corrupt v1 file silently degrades memory (P1)

On `Open` failure the file is renamed to `memory.json.bad` and reopened
(server.go:224-235). The common path leaves the Dot running on a **new empty
store**: the old exchanges are silently lost (the `.bad` file is never mentioned
again) and `History` goes quiet with no user-visible signal. Only if the rename or
the reopen also fails is `st` nil, which additionally disables the Sink, `History`,
and `OnLeave` — while CORE injection and `memory_write` keep working. Both paths are
logged on the daemon log but never surfaced to the user.

**Evidence:** `device/cmd/server.go:224-256,315-324`.

### 2.6 Consolidation can silently skip a week (P1)

`Consolidate` reads only `weekPath(now - 1 day)` (store.go:623) and the done-marker is
`WeekFile(now) + ".consolidated"` (start.go:106). Boot on any day but Sunday and it
reads the *current*, nearly empty week; the previous week is never revisited. A model
failure is recorded only as `model skipped` / `model rejected` in an audit line the
user never hears.

`memoryConsolidation` defaults **on** (v2.go:87), so the fragile path is the default.

**Evidence:** `device/internal/v2/mem/store.go:612-641`, `device/internal/v2/runtime/start.go:98-114`.

### 2.7 Text containing ` | ` is silently truncated (P0, data loss — new)

`format` writes `date | text` and `parseLine` splits on `" | "` with `SplitN(line, " | ", 3)`
(store.go:429), then treats `parts[1]` as the text unless it starts with `until:`.
Any entry whose **text** contains `" | "` reads back truncated, and because the ID is
`sha256(file|date|text)` (store.go:370), the ID changes too — so the entry can no
longer be found, replaced, or deleted by the ID it was given.

Verified by running the real `format`/`parseLine`/`idOf` against a Go harness:

| Entry text | Written line | Read back | ID stable |
|---|---|---|---|
| `gate code is 44` | `2026-12-13 \| gate code is 44` | `gate code is 44` | yes |
| `gate code is 44 \| also the shed key` | `2026-12-13 \| gate code is 44 \| also the shed key` | `gate code is 44` | **no** |
| same, with `until:` | `2026-12-13 \| until: … \| gate code is 44 \| also the shed key` | full text | yes |
| `audit: 2026-12-13 \| settings \| volume \| 40 → 50` | `2026-12-13 \| audit: … \| settings \| …` | `audit: 2026-12-13` | **no** |

The audit line is not hypothetical: `settings.Audit` (apply.go:197) already prepends a
date, and `AuditLine` prepends `"audit: "` and `Append` prepends another date
(store.go:482), so every settings change writes a line that reads back truncated.

There is a second silent-loss path in the same parser, and a third that is
worse: a note whose *text* begins with `until: ` and contains no pipe parses as an
expiry segment, fails the date parse, and the **entry is dropped entirely**
(`parseLine` returns false, store.go:437-443); and a text like
`until: 2027-01-02 | the vet is closed` with no expiry of its own is
**indistinguishable from a genuine expiry line** — it reads back with `Until` set
and `Expire` deletes it on that date. All fixes are specified in §4.5.

**Evidence:** `device/internal/v2/mem/store.go:362-373,428-453,477-484`,
`device/internal/v2/settings/apply.go:196-198`.

### 2.8 Smaller correctness defects (P2)

- `removeID` rewrites **every** file on any single delete (store.go:234-259).
- Two identical lines on the same day share an ID; `Delete` removes both (store.go:370).
- `fit` evicts strictly oldest-first to meet the cap (store.go:346) — right for a log,
  wrong for CORE. Phase 2 replaces the policy; here it is only documented.
- `SessionNote` (store.go:273) has no production caller.
- Every `memory_search` embeds the query over the network before ranking
  (search.go:159-163) — a latency and cost fact to record, not fix here.

### 2.9 Dead v1 machinery still shipped (P2)

**What is dead:** the transcription path. v2's reply path passes a **nil** WAV
(respond.go:93), so `OnReplyStarted` takes the empty branch (sink.go:127-139). The
non-empty branch is reachable only from respond.go:32, which requires
`s.hooks.Decide == nil` — never true, because `server.go:364` always sets it. Behind
`Streamlined: true`, `Clean`, `MatchFact`, `Summarize`, `SummaryDue`, `PutSummary`,
and the summary worker never execute, yet `TranscribeURL`, `TranscribeModel`,
`CleanupURL`, `CleanupModel`, `CleanupOn` are read from config on every turn
(server.go:244-250).

**What is alive:** the Sink's recording path (§2.1) — `NoteHeard`/`NoteAnswer`/
`OnReplyFinished` → `st.Append`, plus the `OnLeave` week-note bridge. §4.5's Sink
adapter replaces exactly those behaviours; nothing else in the Sink is needed.

**Evidence:** `device/internal/turn/respond.go:23-32,93`, `device/internal/memory/sink.go:64-119,127-139,176,223-247,274`,
`device/cmd/server.go:243-251,363-364`.

---

## 3. Settings model after this spec

The PM asked specifically how the two existing switches are affected. Answer:

**"Keep local conversation memory" (Device & Memory, `memoryOn`) — becomes a true
kill switch. It is not a new setting; it is the existing one, made to mean what its
label says.** Unchecked, the Dot does not read `CORE.md`, does not inject the 16
exchanges, does not advertise or run `memory_search` / `memory_write`, and writes
nothing. Ticking it again restores everything, because nothing was deleted.

**"Memory search" (Tools, `memorySearch`) — kept, and made honest.** It becomes a
sub-feature *under* `memoryOn`: it only has effect when memory is on, and when it is
off the `memory_search` tool is not advertised at all, so the model never calls a tool
that refuses.

**"Sunday memory consolidation" (Tools, `memoryConsolidation`) — kept, and made
complete.** It gates only the model rewrite. `Expire` and week creation always run
when memory is on.

The page must say this plainly. Proposed copy, Device & Memory:

> **Keep local conversation memory** — when off, the Dot forgets nothing it already
> stored, but reads nothing, saves nothing, and cannot search memory. Turn it off
> before handing the Dot to someone else.

Tools tab, under Memory search:

> Only applies when conversation memory is on.

### New setting: none

No new key is added. The PM asked for "a new setting for memory off"; the correct
answer is that `memoryOn` already is that setting and is wired wrong — adding a
second one would create exactly the disagreement this spec removes. If a distinct
"erase everything now" control is wanted, that is the existing **Clear memory** button
plus **Factory reset**, both of which this spec points at the v2 store (§4.4).

### Truth table (acceptance target)

`M` = `memoryOn`, `S` = `memorySearch`, `C` = `memoryConsolidation`.

| M | S | C | CORE injected | History injected | `memory_search` advertised | `memory_write` advertised | Writes | Expire runs | Model rewrite |
|---|---|---|---|---|---|---|---|---|---|
| off | any | any | no | no | no | no | no | no | no |
| on | off | any | yes | yes | **no** | yes | yes | yes | per C |
| on | on | off | yes | yes | yes | yes | yes | yes | no |
| on | on | on | yes | yes | yes | yes | yes | yes | yes |

`memoryOn` off must not delete anything. It is a read/write gate, not an erase.

*Footnote (step 6):* the boot-time index `Rebuild` is exempt from the
gate — the index is a derived cache rebuilt from the Markdown at boot
regardless of `memoryOn`. While memory is off nothing from it is read
into a turn, nothing is written, and no tool is advertised; turning
memory back on restores CORE and history exactly.

---

## 4. Changes by file

### 4.1 `device/internal/opendotcfg/file.go`

- Keep `MemoryOn`. Remove `TranscribeURL`, `TranscribeModel`, `CleanupURL`,
  `CleanupModel`, `CleanupOn`, `SummaryEvery` from all **four** sites that carry a
  key: `File`, `Defaults`, `overlay`, **and `apply`** (file.go:154) — omitting
  `apply` leaves a dangling copy path.
- Keep `RecentTurns` (see §4.3 — it becomes live).
- **Migration:** an existing `config.json` with the removed keys must still load.
  `overlay` decoding ignores unknown JSON keys (no `DisallowUnknownFields`), so
  removing the fields is safe. `Read` silently returns `Defaults()` on any unmarshal
  error (file.go:117,122), so the test must assert more than "it loads": every
  surviving key round-trips. Add `TestLegacyConfigKeysIgnored` doing exactly that
  (R-14).

### 4.2 `device/internal/v2/runtime/runtime.go`

- `hearingSystem`: add `if !cfg.MemoryOn { skip CORE }` around the `rt.Mem` block
  (currently runtime.go:346-351).
- `Decide`: gate history — only call `rt.History()` when `cfg.MemoryOn`
  (runtime.go:103-110).
- `visible`: build the tool list per config. Omit `memory_search` when
  `!cfg.MemoryOn || !cfg.V2.MemorySearch`; omit `memory_write` when `!cfg.MemoryOn`.
  Tool descriptions are unchanged **except `memory_write`**, which gains an
  `ordinal` parameter (see §4.5 "ordinal carrier").
- `memorySearch`: when `!cfg.MemoryOn` return a plain refusal outcome, not an error
  (`"Memory is off."`). Keep the `memorySearch`-off refusal as an outcome too, so a
  stale model call cannot crash a turn.
- `memoryWrite`: add `if !cfg.MemoryOn { return refusal }` before any store call.
- **`ordinal` parameter contract.** `memory_write`'s `toolParams` gains `ordinal`
  as an optional parameter. Parsed at the tool layer with
  `strconv.Atoi(arg(call.Args, "ordinal"))` (JSON numbers arrive via `arg`'s
  `%g` formatting): absent → 0; **unparseable, fractional, negative, or `null`
  while matches > 1 → tool error, never a silent default to 0** — defaulting
  would delete the first entry when the model intended something else.
  `TestToolList` must assert `"ordinal"` is present in `memory_write`'s
  parameters, so the carrier cannot be silently dropped while its consumer
  survives (R-19 covers the parse failures).
- **Staged executions must re-check the flag.** The `run` closures that `stage()`
  stores for replace/delete (and any other deferred write) execute on a later turn.
  Each must re-read config **at execution time** and refuse if `!cfg.MemoryOn` (or
  if the store was cleared since staging) — not only when staged (§9).
- `memoryWrite` `until` parse error stays an error (it is a model bug, not a state
  problem).

### 4.3 `device/cmd/server.go`

- Build the store with a live config reader so `CoreMaxTokens` works, but **not**
  per-`fit()` under the store lock: a `MaxTokFn func() int` that calls
  `opendotcfg.Read` (full file I/O + JSON parse) inside `fit` would hold the lock on
  a hot path, and `Read` silently defaults to 2000 on any read error
  (file.go:117,122) — a transient failure mid-write must not silently change the
  cap. Design: the runtime reads `CoreMaxTokens` once per turn at `Decide`/rollover
  entry and passes it in, or the store caches it with a generation number; on read
  error keep the last good value. R-4's test exercises the runtime path, not a
  constructor restart.
- Replace the v1 `Assembler`/`Sink`/`Open` block (server.go:223-256) with the v2
  store only (§4.5). `History` becomes a v2 store method.
- Point `setup.Bind` at the **v2** store (server.go:253).
- `RecentTurns` becomes the live window size for `History`, replacing the hard-coded
  `memory.RecallTurns` (server.go:349). Default 16, page range 10–20.
- Delete the `OnLeave` hook in its v1 form (server.go:315-324); the week-note
  bridge moves into the v2 Sink adapter (§4.5).

### 4.4 `device/internal/setup/` — page, http.go, ap.go

- `ap.go`: widen the `Memory` interface to the v2 store's shape —
  `Stats() (bytes int, entries int)`, `Export() ([]byte, error)`,
  `Import([]byte) error`, `Clear() error`. The four routes and `/reset` keep their
  URLs and confirmations.
- `http.go`: `postReset` must clear v2 memory too, and remove `CORE.md` and the week
  directory, not just `memory.json` (http.go:726-745).
- `http.go`: **delete the transcribe-host warning** (http.go:82, 193-195, 811-826 —
  `transcribeWarn`, `hostsDiffer`, `view.TranscribeWarn`). It renders a warning about
  a transcription endpoint that is dead after this spec. Same for its template hook
  in `page.html` if one renders `{{.TranscribeWarn}}`.
- `http.go`: **view struct** — add `MemEntries int` and `MemCoreTokens int`,
  delete `MemTurns`. Populate `MemEntries` from the widened `Stats()` and
  `MemCoreTokens` from a new store method `CoreTokens() int` computing
  `Tokens(join(CORE entries))`. Without this the template references fields that
  do not exist and `html/template` fails at render time, not build time.
- `Export` must produce a single archive of **all** memory: `CORE.md`, every
  `memory/*.md`, and `memory/turns.json`. `index.bm25.json` is **excluded** (it is
  rebuildable from the Markdown). The consequence, stated plainly so no test is
  written against the wrong expectation: after export → clear → import, the index
  does not exist and is rebuilt on the next `Rebuild`/first search; **byte-identical
  restore applies to the three exported artefacts only, not the index**. "Clear"
  still removes the index (all four stores). A zip is the obvious container;
  `Import` must reject a file that is not a valid archive, and must not partially
  apply.
- `page.html`:
  - Replace the stats line with v2 figures: `{{.MemBytes}} bytes · {{.MemEntries}}
    entries · {{.MemCoreTokens}} / {{.Cfg.V2.CoreMaxTokens}} CORE tokens`.
  - Add the `memoryOn` explanatory copy from §3.
  - Delete the **Summary every** field (page.html:617) and its save block.
  - Delete the transcribe/cleanup fields if any remain in the advanced `<details>`.
  - Add a note under Memory search that it requires memory on.
  - Under the backup section, state that export covers everything the Dot remembers.
- **Dead-surface sweep.** After the changes, grep the tree for each removed symbol
  and require zero hits: `SummaryEvery`, `summaryEvery`, `CleanupOn`, `cleanupOn`,
  `CleanupURL`, `cleanupUrl`, `CleanupModel`, `cleanupModel`, `TranscribeURL`,
  `transcribeUrl`, `TranscribeModel`, `transcribeModel`, `TranscribeWarn`,
  `transcribeWarn`, `hostsDiffer`, `memory.Sink`, `memory.Assembler`,
  `memory.Open`, `MatchFact`, `putFact`, `Summarize`, `PutSummary`, `SummaryDue`,
  `NoteClean`, `(*memory.Store).LeftRecall`, `(*memory.Store).Turns`,
  `(*memory.Store).Assemble`, `(*memory.Store).Since`, `factLines`,
  `newestFacts`, `assembledLen`, `memory.TurnNote`, `Quality`, `QualityClean`,
  `QualityRaw`, `QualityMissing`, `Streamlined`. Note the bare words `Sink` and
  `LeftRecall` are **not** on the list — `turn.Sink` is retained (§4.7) and
  `LeftRecall` exists legitimately on the new v2 transcript type (§4.5); the v1
  methods are matched qualified, and `TurnNote`'s move to `mem.TurnNote` is
  covered by the qualified `memory.TurnNote` plus R-9b(b)'s import-graph check.
  Permitted
  survivors: fixtures and tests for migration (`migrate_legacy.go`), which may read
  legacy `Exchange`/`File` JSON shapes, and the Go standard library.
- **R-9b enforcement.** A bare grep from `device/cmd` cannot prove absence across
  the module, so R-9b is enforced in two parts: (a) a test in `device/` walks the
  module's production sources (`go list -deps` or a directory walk excluding
  `*_test.go` and `testify` fixtures) and fails on any removed symbol; (b)
  `go list -f '{{.Imports}}' ./cmd/...` asserts `internal/memory` is **not** in the
  import graph. Both run in CI. The sweep is the acceptance test for the PM's
  dead-code directive, so it is specified as a test, not a manual step.

### 4.5 `device/internal/v2/mem/` — store and search

- **Line format (§2.7).** Make text round-trip exactly, with the encoding fully
  specified (an escape that is not an identity on `%` corrupts percent-shaped
  text, and the `until:` prefix collision is a separate hole):
  1. Escape `%` → `%25` **first**, then the separator sequence `" | "` →
     `%7C` (in that order; decode reverses it). Round-trip is then identity for
     every text, including text that already contains `%7C` or `%25`.
  2. **`until:` collision — both directions.** `parseLine` treats a `parts[1]`
     beginning with `until:` as an expiry (store.go:437). Two silent-loss paths:
     - A note whose *text* is `until: 2027-01-02 some note` (no pipe) fails the
       date parse and the **entry is dropped entirely**.
     - The mirror: text `until: 2027-01-02 | the vet is closed` (no expiry of
       its own) is **indistinguishable from a genuine expiry line** — it reads
       back with `Until` set, and `Expire` deletes it on that date.
     Fix, in `format()` — the single choke point **all five writers** share
     (`Append`, `Replace`, `writeCore`, `Migrate`, `applyModelCore`; four of
     them bypass `Append`'s validation today, so a guard on `Append` alone is
     not a guard on the format): the rejection lives in **`format(e) (string,
     error)`** — `format` today returns only `string` (store.go:362-369), so it
     must gain an error return, and `writeCore`/`rewriteWeek` must propagate it
     to the `Append`/`Replace`/`applyModelCore` callers, which surface it as a
     tool error or a model rejection. The guard is **unconditional on the new
     entry**: an entry whose text begins `until: ` with no expiry of its own is
     refused by every writer, including a `Replace` whose matched entry was
     expiry-bearing (fail closed; to fix a bad legacy line the user deletes it
     rather than replaces it). **Quarantine for pre-existing bad lines.** Once
     the guard lives in `format()`, a legacy `until:`-prefixed line already on
     disk poisons every rewrite of its file — including the `Delete` meant to
     remove it, and `Migrate`, which would abort mid-way, before the marker,
     and fail identically on every boot. So `rewriteWeek`/`writeCore` treat a
     `format` failure on a line that is **not** the entry being written as
     skip-and-report: drop that line, count it, and **return the count to the
     caller** (`Delete`/`Replace`/`Migrate` include it in the tool outcome /
     migration log — "removed, and dropped 1 unreadable line"). An audit-line-only
     count is silent data loss, since nobody reads audit lines (§2.5). The entry
     being written still hard-fails. A legacy fact that fails `format` during
     `Migrate` is skipped and counted, never fatal. **`Replace` validates its new
     entry through `format` _before_ `removeID` runs**, so a hard-fail there
     leaves the store untouched — `Replace` is a two-phase write (remove old,
     write new; core path formats the new entry last, store.go:197), and without
     pre-validation a bad new entry strands the store mid-operation: old entry
     gone, new entry absent, error returned. R-5 includes a legacy
     `until:`-prefixed line on disk (week **and** CORE) and asserts the file
     remains deletable and the count is returned. On the parse side, `parseLine`
     treats `until:` as an expiry only when a third segment exists **and**
     segment 2 parses as a date (today's lucky behaviour, now guaranteed).
  3. **Model output is unencoded input.** `applyModelCore` parses model lines
     with `parseLine` (store.go:647-656) and rejects the whole rewrite when any
     line fails. A model line whose text holds a raw `" | "` parses truncated
     today; under the new encoding `writeCore` would re-encode that truncation
     and **ratify** it into CORE. Byte equality with the input is **not** the
     test: `format` encodes and `parseLine` trims (store.go:447), so even a
     perfectly well-formed model line never re-emits byte-identical — that test
     rejects every rewrite. The operational check, run on the **raw segment
     before decoding**: reject a line if its raw text segment contains `" | "`,
     or if re-encoding the parsed entry and re-parsing does not reproduce the
     same `Text`/`Until` (a decode-stability check). This preserves the
     "model rejected" behaviour §7's consolidation row requires. R-20's
     fixture must include both a raw-pipe line (reject) and a clean multi-line
     rewrite (accept), so it cannot pass by rejecting everything.
  4. R-5's fuzz cases must include: text containing `" | "`; text containing
     `%7C` and `%25` literally; text beginning with `until: ` (the dropped
     variant and the valid-date mirror variant); each with and without an
     expiry.
  Existing files with unencoded pipes read back truncated today and cannot be
  recovered — a one-time re-read is not attempted; document it as accepted loss
  (§10).
- **IDs and duplicate lines.** A persisted nonce ID is rejected: the line grammar
  has no field for it (adding one breaks every existing file's parse), and a
  `gen`-seeded counter collides across restarts and store instances. Instead:
  - IDs stay the **content hash** `sha256(file | date | text)` — unchanged and
    stable. Because `idOf` includes `File` (store.go:370), **collisions are
    same-file only**: identical text in CORE and in a week file has different
    IDs. That fact is load-bearing for the positional delete below.
  - **Mechanism, not just policy.** `Delete`/`Replace` gain an ordinal:
    `Delete(id string, nth int)` and `Replace(id, text string, nth int)`, and
    both `removeID` (store.go:234-259) and `filterID` (store.go:261-268) drop
    **only the nth match** via a "removed one" guard — today both filter by
    `e.ID == id` and remove *every* match. (`Replace`'s first-match scan at
    store.go:174-180 must also become nth-aware, or it will pick one entry's
    `Core`/`File` and a different copy's text.) Two invariants the
    implementation must not break: (a) `filterID` counts matches within its
    core-only subsequence — core-subsequence nth equals global nth **only**
    because collisions are same-file (above), so do not reuse `filterID` for
    week entries; (b) `Replace` appends the replacement at the **end** of CORE
    (`append(filterID(...), e)`) — that position change is load-bearing for
    the tuple staleness check below. Do not "tidy" `Replace` to preserve
    position.
  - **Ordinal carrier — a tool parameter, not the confirmation path.** There is
    no existing channel for an ordinal: `confirm_action` accepts only yes/no
    (runtime.go:391-399, `yesNo`), and the multi-candidate "ask" is a stateless
    outcome that stages nothing (runtime.go:561-572) — so a spoken "the second
    one" cannot reach a closure. Parsing ordinals out of user speech in the
    runtime would duplicate what the model already does. Instead: **`memory_write`
    gains an `ordinal` parameter** (0-based integer, default 0 when absent,
    replace/delete only; §4.2). The model maps the user's answer to an ordinal
    and passes it in its own tool call; `memoryWrite` threads it into
    `Delete(id, ordinal)` / `Replace(id, text, ordinal)`, and the staged closure
    captures it too. For a multi-candidate delete the readback enumerates by
    text when texts differ and by ordinal only when they are identical (§4.5),
    so that mapping is possible. `confirm_action` stays yes/no — do not widen it.
  - **Staleness is bound to the match list, not the store generation.**
    `gen` advances on *every* mutation (all six existing mutators, store.go:156,
    202, 230, 578, 606, 665) — including unrelated appends that do not renumber
    matches, so a `gen` binding refuses an ordinary two-turn delete whenever
    anything was appended in between (confirmations are always a later turn).
    Conversely it must not be vacuous. Design: the staged closure captures the
    **matched entries' identity tuples `(ID, Until)`** (in `Find` order) plus the
    ordinal; at execution it re-runs `Find` and compares the tuples. **Unchanged →
    proceed**, even if `gen` advanced (an audit line or a new week line must not
    invalidate a pending ordinal). **Changed → refuse and re-ask** (re-stage with
    a fresh `Find`; do not delete by a stale ordinal). Tuples, not IDs alone:
    `idOf` (store.go:370) hashes `file | date | text` and **excludes `Until`**, so
    two entries can share an ID while differing in expiry — and a same-day,
    same-file replace of identical text (the common case) preserves the ID while
    dropping `Until` (`Replace` never sets it, store.go:190). An ID-only check
    would call that "unchanged" and delete an entry whose identity silently
    changed. `Find` already returns whole `Entry` values, so capturing tuples
    costs nothing. R-19: a same-day replace of the staged target with identical
    text but a different `Until` refuses. Separately, `Clear` and `Import`
    (§4.4) **must** advance the store generation and be enumerated with the six
    existing mutators in `gen` coverage — `gen` guards only the search index
    (search.go:219: an in-flight `Search` must not persist a stale index over a
    cleared/imported store), and the two new mutators were previously
    unspecified. Ordinal staleness is **solely** the tuple comparison above;
    `gen` plays no part in it. `nth` out of range at execution is an error, never
    a clamp to the first match.
  - **`Find` returns entries with their position**, so the tool layer can
    disambiguate. The runtime's multi-candidate readback (runtime.go:562-572)
    is **conditionally** right: when the candidate texts **differ**, today's
    text readback ("Which one? the vet, or the gate code?") is the informative
    one and `ordinal` defaults to the index of the named text — do not regress
    it to bare ordinals. When the texts are **identical**, the readback must say
    so and enumerate by ordinal: "you have two notes that say gate code is 44 —
    the first one, or the second one?" Otherwise (§4.5 previous bullet) a
    duplicated fact is undeletable by voice while R-7 passes in the store test.
  - **The confirmation echoes the ordinal.** When the staged target is one of
    duplicates, the readback names it: "Forget the **second** one that says gate
    code is 44?" — so the user can catch a wrong-copy deletion before saying
    yes. (Today the readback is built from `found[0].Text`, runtime.go:574, and
    never mentions which copy.)
  - **R-19:** model calls `memory_write(op=delete, target="gate code", ordinal=1)`
    → exactly the second identical entry is removed; `ordinal=0` (or absent)
    removes the first; a stale match-list (IDs changed since staging) refuses
    rather than deleting the wrong entry, while an **unrelated append**
    between staging and confirmation does not refuse.
  - `Rebuild` and `load` are unaffected — no persisted ID exists to recompute.
- **`removeID`:** thread the deleted entry's `File` through, and rewrite **only that
  file** (and CORE only when the deleted entry was a core entry). A before/after
  byte comparison is not enough — the point is to skip the write and the format pass
  for untouched files.
- **`Consolidate` catch-up (§2.6):** iterate week files oldest-first, skip those with
  a `.consolidated` marker, cap the batch (e.g. 8 weeks) so a long outage does not
  fire one model call per week in one boot. Marker per week file.
- **`Consolidate` reporting:** return a structured result, and have the runtime log
  it at `log.Printf` level with the reason a model rewrite was skipped.
- **Transcript + Sink adapter (Phase 1).** The v1 `Sink` is **not** dead: its
  `NoteHeard`/`NoteAnswer`/`OnReplyFinished` path is the sole production writer of
  the 16-exchange window, and its `OnLeave` hook is the only bridge from the window
  to the week files (§2.1). Deleting `internal/memory` (§4.6) therefore requires a
  replacement that implements the full `turn.Sink` interface, not just a data
  structure. Add to `internal/v2/mem` (or a thin adapter in `cmd`):
  - `transcript.go`: a `Turns` section persisted atomically in
    `memory/turns.json` (own file, so Markdown stays clean) with v1's actual
    invariants, transcribed from `sink.go:249-277` and `store.go:159-175`:
    (1) at most one write per turn (`written` flag, reset in
    `OnReplyStarted`); (2) the write predicate is the **`OnReplyFinished`
    parameter** `hadAudio`, not the `s.hadAudio` field — the empty-WAV branch
    clears the field to false, and transcribing the predicate as a field check
    would disable all recording; (3) user side not ready → no write; (4) prune
    while `len(marshal(turns.json)) > 1.5MB` and exchanges remain, dropping
    the oldest — the **turn stage only** of v1 `store.prune` (store.go:288-305);
    the Facts/Summary stages do not transfer, so this admits *more* exchanges
    than v1's shared budget (accepted and stated); (5) the week-note bridge
    emits on **crossing**, not on length arithmetic: `turns.json` carries a
    persisted `emittedUpTo` watermark (count of exchanges already emitted as
    week notes), and after an append the bridge emits every exchange beyond
    the watermark that now sits outside the `RecentTurns` window, advancing
    it. This replaces v1's `len-1-RecallTurns` index (store.go:279-286),
    which assumes the transcript grew one exchange at a time from empty, and
    it survives the window size changing (raising `RecentTurns` must not
    re-emit; lowering it must not skip). **Prune and the watermark advance
    together**: prune drops from the front under the same lock as the bridge,
    so dropping `k` exchanges decrements `emittedUpTo` by `k` (floored at 0) in
    the same acquisition — a bare count otherwise drifts one per drop (the
    bridge stalls, then double-emits once the window climbs back past the
    stale count; verified by simulation). R-11/R-16 include a prune-forcing
    append (small test cap) and assert each crossing exchange is emitted
    exactly once. Methods: `Append(ex)`, `Recent(n int) []Exchange` — returning
    the store's **own** type; the conversion to `[]turn.Turn` stays in
    `cmd/server.go`'s `History` closure (server.go:342-354) exactly as today, so
    `v2/mem` gains **no import** of `internal/turn` (§4.3's "v2 store method" is
    this `Recent`). There is deliberately **no `LeftRecall` method**: the bridge
    is internal to `Append`, emits a *range* on crossing, and keeping v1's
    method name would invite reimplementing the deleted index arithmetic.
  - A **Sink adapter** implementing `OnReplyStarted` / `OnReplyFinished` /
    `NoteHeard` / `NoteAnswer` with v1's semantics (sink.go:64-119, 223-247),
    stated as the actual predicate rather than the field names:
    `OnReplyFinished` writes iff `MemoryOn && !writtenThisTurn &&
    hadAudio(parameter) && userReady`. `NoteHeard` sets the user text and marks
    it ready; `NoteAnswer` holds the tool model's answer; the empty-WAV branch
    must **not** clear a line `NoteHeard` just stored; a nil WAV never triggers
    transcription (there is no transcription). The `s.hadAudio` field may be
    dropped entirely once the predicate is expressed from the parameter.
  - **`memoryOn` gate on every entry point.** `NoteHeard`, `NoteAnswer`,
    `OnReplyFinished`, and `turns.Append` each check `cfg().MemoryOn` and write
    nothing when off. This is the gate that makes the truth table's "Writes: no"
    row true for the transcript; §4.2's gates only cover the tool paths. A test
    asserts a full turn with memory off writes neither a week line nor a transcript
    entry.
  - **Week-note bridge, inside the gate.** The `LeftRecall` evaluation and the
    `TurnNote` write happen **inside the same gated `Append` call, under the same
    `cfg().MemoryOn` check** — never from a separate path. If `Append` refuses,
    no week note is written, including when the exchange leaving the window was
    recorded while memory was **on** earlier. v1 behaviour, but from one store.
    The `turn.Sink` interface itself is unchanged (§4.7).
- `History` in `cmd/server.go` reads `Recent(RecentTurns)` from the same store,
  converting to `[]turn.Turn` in the existing closure (§4.5 transcript bullet).
- **Transcript migration (step 5).** `Migrate` today never touches the legacy
  `turns` array — its anonymous struct (store.go:496-504) declares only
  `Summary` and `Facts` — so after step 5 the recall window would be **empty**
  while §7 claims byte-identical context. The migration must gain a new job:
  import the legacy turns into `turns.json` (with the new `Exchange`, quality
  dropped — below), before the `migrated` marker is written, so a crash
  mid-migration re-runs rather than stranding the window. R-11's fixture must
  contain exchanges and assert `Recent(16)` is unchanged.
  **Import only the last `RecentTurns` exchanges** (the window `History` would
  post today). Legacy `memory.json` may hold thousands of exchanges under its
  1.5 MB budget; importing them all would make the first post-migration appends
  re-emit week notes for long-departed exchanges (the bridge's v1 trigger
  assumes one-at-a-time growth). Older exchanges are dropped — they are already
  covered by the week files they emitted when they left, or were never emitted,
  and either way must not be re-emitted. Set `emittedUpTo` to the imported
  count. R-11 must assert that importing 40 legacy exchanges yields the last-16
  history **and emits no week lines**.
- **Quality is dropped.** The new transcript's `Exchange` has no `UserQ`/`AssistQ`:
  nothing reads them once the summariser is gone (`History` reads only
  `User`/`Assistant`, runtime.go:104-109). Legacy migration discards the stored
  `userQuality` values. This resolves the §4.4 sweep, which bans `Quality`, with
  §4.6's keep of `Exchange`.
- **`SessionNote`: delete** (no production caller), and **split its test**:
  `TestMigrateAndSessionNote` (mem_test.go:173, calls `SessionNote` at line 196)
  must be divided — keep the `Migrate` half (it becomes R-11's fixture) and drop
  the `SessionNote` half. Do not delete the whole test or lose the migration
  coverage.
- **`Promote`:** leave in place; Phase 2 gives it a caller.

### 4.6 `device/internal/memory/` — delete

Remove the package's dead surface — **after** §4.5's replacement exists and is wired
in `server.go`, because the Sink's recording path is live (§2.1, §4.5). Enumerated
by **declaration**, not by file, so nothing dead survives on a kept type:

- **Keep, moved to `internal/v2/mem/migrate_legacy.go`** — two groups, stated
  separately because their derivations differ:
  - *For `Migrate`/`foldFile`* (their identifiers, store.go:488-560): `File`,
    `Exchange` **with the `UserQ`/`AssistQ` fields removed** (§4.5 quality drop),
    and **sink's `oneLine`, renamed `noteLine`** (below).
  - *For the moved `TurnNote` bridge only*: `trimRunes` (sink.go:97). `Migrate`
    never calls it.
  The rename matters: the v2 store already has a *different* `oneLine`
  (store.go:558, 400-rune truncation, no pipe handling), while sink's
  (sink.go:99-105) strips `" | "` → `" / "` and is what `TurnNote` needs.
  Merging them would write unencoded pipes through the week-note bridge and
  reintroduce §2.7.
- **Drop from the keep-list:** `clone` (never called by `Migrate` — only by
  v1 `Append`/`Import`/`Clear`, all deleted) and `OpenLegacy` (`Migrate` reads
  the legacy file with `os.ReadFile` + `json.Unmarshal` directly, store.go:494-504;
  no read-only `Open` is needed).
- **Delete, by declaration:** `Store.Assemble`, `assembledLen`, `factLines`,
  `newestFacts`, `Store.Append`, `Store.NoteClean`, `Store.Since`,
  `Store.SummaryDue`, `Store.PutSummary`, `Store.Stats`, `Store.Export`,
  `Store.Import`, `Store.Clear`, `Store.Turns`, `Store.LeftRecall`, `prune`,
  `write`, and the `Assembler` type (which lives in `assemble.go`, but its
  `Store`-method half `Assemble` is in `store.go` — both go).
- **Delete whole files:** `transcribe.go`, `cleanup.go`, `summary.go`,
  `facts.go`, `os.go`, `sink.go`, `assemble.go`.
- `memory.TurnNote` moves to `internal/v2/mem` (§4.5's bridge needs it).
- Add `Assemble`, `Since`, `NoteClean`, `factLines`, `newestFacts`,
  `assembledLen` to the §4.4 sweep list.

`internal/memory` is then deleted and `server.go`'s import removed. If the PM prefers
a smaller first step, §4.6 may land as its own commit after §4.5 is green.

### 4.7 `device/internal/turn/` — no functional change

`contextFor` already honours `MemoryOn` (turn.go:110). The dead `s.hooks.Decide == nil`
branch (respond.go:23-37) is left alone in this spec; deleting it is Phase 1 cleanup
with no behavioural effect. The `turn.Sink` **interface** stays; the v2 Sink adapter
(§4.5) is its new implementation, and the dead non-empty-WAV transcription branch it
replaces does not exist in the new adapter at all.

### 4.8 `docs/specs/` and `docs/configuration.md`

Update the memory section of `docs/configuration.md` to the §3 truth table. Add a
`SPEC-memory-correctness.md` self-audit section in the house style (see
`SPEC-simple-loop.md` §7 for the acceptance-row format).

---

## 5. Data flow after this spec

```
turn
 ├─ Runtime.Decide
 │    ├─ cfg.MemoryOn? ──no──> no CORE, no history, no memory tools
 │    │       yes
 │    ├─ hearingSystem  += CORE.md
 │    ├─ History        += last N exchanges (v2 store, N = RecentTurns)
 │    └─ visible()       includes memory_search / memory_write per truth table
 ├─ tool call memory_write (append) ──> v2 store ──> memory/YYYY-MM-DD.md  (atomic)
 ├─ tool call memory_write (replace/delete) ──> stage() ──> (later turn) confirm_action=yes
 │        └─ re-check MemoryOn at execution ──> v2 store
 ├─ tool call memory_search ─> index (cache) ──> ranked hits
 └─ playback ──> v2 Sink adapter ──> memory/turns.json (atomic) ──> week note on window exit

Sunday rollover (memoryOn on)
 ├─ EnsureWeek
 ├─ Expire until:-dated lines
 └─ Consolidate: unprocessed weeks oldest-first ─> model rewrite (if C) ─> audit line
```

One store. One failure domain. If it cannot be opened, memory is off *and says so*.

---

## 6. Implementation order

Each step is independently green.

1. **Gate matrix** (§4.2, §4.3 `MaxTokFn`) — `memoryOn` as a kill switch, tool
   advertisement, `CoreMaxTokens` live. Highest value, smallest diff.
2. **Line format + IDs** (§4.5) — fixes silent truncation; must land before any
   migration so nothing new is written in the broken format.
3. **Page and backup** (§4.4) — export/import/clear/reset cover v2. Shippable alone.
4. **Consolidation catch-up** (§4.5) — independent.
5. **One store** (§4.5 transcript, §4.3 wiring, §4.6 deletion) — the largest step;
   lands last so the earlier fixes are already in place when v1 goes away.
6. **Eval harness** (§7) — can land any time after step 2; put it before step 5 so
   the migration is measured.

---

## 7. Acceptance criteria

### Gate matrix (must be a table-driven test)

- With `memoryOn` off: no CORE in the posted system prompt, no history messages, no
  `memory_search` or `memory_write` in the posted tool list, and a tool call for
  either returns a refusal outcome with `ok: false` and no store write.
- With `memoryOn` off, nothing on disk changes — **neither the store files nor
  `turns.json`**: a full turn (heard line, answered, played) writes no week line and
  no transcript entry. Turning memory back on restores the previous CORE and
  history exactly.
- With `memoryOn` on and `memorySearch` off: `memory_search` absent from the tool
  list; CORE and history still injected; `memory_write` still works.
- `CoreMaxTokens` 1500 vs 2000 changes the cap `writeCore` enforces.
- A staged replace/delete that was queued while memory was on, then confirmed after
  memory was switched off, is refused at execution time.

### Settings honesty

- Saving each remaining memory setting changes observable behaviour, or the setting
  no longer exists on the page. A test asserts that the `name=` attributes in the
  **memory section** of `page.html` equal exactly the set of memory keys the save
  path (`http.go` + `v2form.go`) reads — not the whole page, which carries Wi-Fi,
  PIN, and provider fields served by other handlers (R-18).
- A legacy `config.json` containing the removed keys loads **and every surviving key
  round-trips** (a silent `Defaults()` fallback on unmarshal error must be detected,
  not masked); a save does not reintroduce the removed keys.

### Data preservation

- Text containing `" | "`, text containing `%7C` or `%25` literally, text beginning
  with `until: ` — each with and without `until:` — round-trips byte-identical
  through `Append` → file → `load`, with a stable ID.
- The `settings.Audit` line round-trips.
- Deleting the first of two identical same-day entries leaves the second
  byte-identical and in place. Identical lines share an ID by design (§4.5);
  resolution is positional, not ID-based.
- Export → clear → import restores **the three exported artefacts** — CORE, every
  week file, `turns.json` — byte-identical. The index is not exported; after import
  it is rebuilt on the next `Rebuild`/search (§4.4). "Clear memory" clears all four:
  CORE, week files, index, transcript.
- `/reset` leaves no `CORE.md`, no week files, no index, no `turns.json`, no
  `memory.json`.
- Import rejects a non-archive and a corrupt archive without partial application.

### One store

- After migration, the context posted to the model is byte-identical to the
  pre-migration context for the same stored exchanges (CORE + last N turns) —
  **only if the legacy `turns` are imported** (§4.5 transcript migration). R-11's
  fixture must contain exchanges, or the criterion passes vacuously on an empty
  window.
- A corrupt v1 `memory.json` no longer disables half of memory; the v2 store is
  unaffected.
- With the v1 package deleted, `go build ./...` and `go vet ./...` pass.

### Consolidation

- A Dot that was off across a Sunday and boots Wednesday consolidates the missed
  week, not the current one.
- A week already marked `.consolidated` is not re-consolidated.
- A model rewrite that returns non-dated lines or exceeds the cap is rejected, CORE is
  unchanged, and the skip reason is logged.

### Recall eval (offline, CI)

- A fixture corpus of ~200 entries and ~40 questions covering the five LongMemEval
  abilities (extraction, multi-session reasoning, temporal reasoning, knowledge
  updates, abstention), scored with a **stub embedder and no network** so it cannot
  flake.
- **Asserts recall@5 and precision@5 per ability, at or above the recorded baseline.**
- **Abstention is measured, not asserted.** `Search`'s only filter is
  `score <= 0` (search.go:203), so an unanswerable question routinely returns hits
  today; the relevance floor that fixes that is Phase 2 (§1 out-of-scope). The eval
  therefore *reports* the abstention ability's failure rate as a number in every CI
  run — visible, tracked, and expected to be red until Phase 2 — but does not fail
  the build on it. The moment the floor lands, the assertion flips on with the
  baseline already recorded.
- Runs in CI on every change to `internal/v2/mem`. A regression on the asserted
  abilities fails the build.
- The thresholds are recorded, not guessed: capture the current baseline on the
  fixture first, then require no regression, then raise.

### Build and tests

- `go build ./...`, `go vet ./...`, and `go test ./...` pass on the device module.
- No new dependency. `zip` comes from `archive/zip` in the standard library.
- **Dead code is gone, provably.** A dedicated test greps the module for every
  removed symbol (R-9b). The docs are updated too: `docs/configuration.md` no longer
  documents removed keys, and no comment in the tree still describes the v1
  transcription path as live.

---

## 8. Acceptance rows

| # | Criterion | Test | Exists? | Date |
|---|---|---|---|---|
| R-1 | `memoryOn` off posts no CORE, no history, no memory tools | `device/internal/v2/runtime/runtime_test.go::TestMemoryOffIsAKillSwitch` | new | — |
| R-2 | `memoryOn` off writes nothing and restores exactly | `.../runtime_test.go::TestMemoryOffPreservesFiles` | new | — |
| R-3 | `memorySearch` off hides the tool | `.../runtime_test.go::TestMemorySearchOffHidesTool` | new | — |
| R-4 | `CoreMaxTokens` is enforced | `device/internal/v2/mem/mem_test.go::TestCoreMaxTokensFromConfig` | new | — |
| R-5 | Text with `" \| "`, `%7C`, `%25`, and `until:`-prefixed text round-trips | `.../mem_test.go::TestPipeInTextRoundTrips` | new | — |
| R-6 | Audit line round-trips | `.../mem_test.go::TestAuditLineRoundTrips` | new | — |
| R-7 | Deleting the first of two identical same-day entries leaves the second intact | `.../mem_test.go::TestDuplicateTextDeleteFirstOnly` | new | — |
| R-8 | Export/clear/import is byte-identical; clear empties all four stores | `device/internal/setup/http_test.go::TestMemoryExportRoundTrip` | new | — |
| R-9 | Factory reset leaves no memory file (incl. `turns.json`) | `.../http_test.go::TestResetClearsV2Memory` | new | — |
| R-9b | No v1 memory symbol survives in production code | `device/cmd/dead_code_test.go::TestNoV1MemorySymbolsRemain` | new | — |
| R-10 | Missed Sunday is consolidated | `device/internal/v2/runtime/start_test.go::TestRolloverCatchesUpMissedWeek` | new | — |
| R-11 | Migration preserves the posted context | `device/internal/v2/mem/mem_test.go::TestMigratePreservesContext` | new | — |
| R-12 | Corrupt v1 file does not halve memory | `.../mem_test.go::TestCorruptLegacyDoesNotDisableMemory` | new | — |
| R-13 | Recall eval does not regress on asserted abilities; abstention measured not asserted | `device/internal/v2/mem/eval_test.go::TestRecallEvalBaseline` | new | — |
| R-14 | Legacy config loads, surviving keys round-trip, removed keys not re-saved | `device/internal/opendotcfg/file_test.go::TestLegacyConfigKeysIgnored` | new | — |
| R-16 | Memory off: a full turn writes no week line and no transcript entry; an old exchange leaving the window while off writes no week line either | `device/internal/turn/sink_test.go::TestMemoryOffFullTurnWritesNothing` (new harness: `session` with stub `Speaker` + the v2 Sink adapter on a temp store) | new | — |
| R-15 | Existing delete-needs-a-yes still holds | `device/internal/v2/runtime/runtime_test.go::TestMemoryDeleteNeedsAYes` | yes | 2026-12-10 |
| R-17 | Staged delete/replace queued on, confirmed after memory off, is refused at run | `.../runtime_test.go::TestStagedWriteRefusedWhenMemoryOff` | new | — |
| R-18 | The memory section of `page.html` has exactly the field set the save path reads for memory | `device/internal/setup/http_test.go::TestMemoryPageFieldSetMatchesSavePath` | new | — |
| R-19 | Two identical entries: model passes `ordinal`; exactly the named one is removed; an unrelated append does not refuse, a changed match-list does, and a same-day replace with identical text but different `Until` refuses | `device/internal/v2/runtime/runtime_test.go::TestDuplicateEntriesDeletableByOrdinal` | new | — |
| R-20 | A model rewrite containing a raw `" \| "` is rejected, but a clean rewrite is accepted (not rejected wholesale) | `device/internal/v2/mem/mem_test.go::TestModelCoreWithRawPipeIsRejected` | new | — |

---

## 9. Edge cases

- **`memoryOn` turned off mid-session.** The next `Decide` reads config fresh, so the
  gate applies from the next turn. A staged confirmation already pending must be
  cancelled by `CancelPending` — no write may complete after the switch flips.
- **`memoryOn` off with a pending delete.** The staged `run` must re-read config and
  refuse rather than delete — this is now specified as a build requirement in §4.2
  ("staged executions must re-check the flag"), not only an edge case, because the
  gate is at execution time, not staging time.
- **`memorySearch` flipped while a search is in flight.** The in-flight search
  finishes; the next turn reflects the new value.
- **Export while a turn is writing.** `Export` takes the store lock and writes
  atomically; a concurrent `Append` either lands fully or not at all.
- **Import over a live store.** Reject with 409 rather than swapping files under a
  running turn. Require no session in progress, or take the lock for the swap.
- **Clear with a pending staged delete.** §9's earlier wording asked `Clear` to
  "call `CancelPending` semantics" — but `setup/http.go` has no handle on the
  runtime's pending closure, so that layer cannot own it. The load-bearing
  mechanism is at the store: `Clear`/`Import` advance `gen` (§4.5) and the
  staged ordinal re-validates its match-list identity tuples `(ID, Until)` at
  execution (§4.5), so a clear-then-import between staging and confirmation
  refuses instead of
  deleting a renumbered entry. `CancelPending` remains belt-and-braces where
  the runtime *can* reach it; it is not the guard.
- **Clear mid-turn.** The store lock serialises; a turn that already read CORE is
  unaffected, the next turn sees nothing. No partial state is possible because every
  file is removed and rewritten atomically.
- **Core cap lowered below current size.** `writeCore` evicts on the next write; the
  page must not present the cap as an immediate trim. Document the lag.
- **A week file with no `until:` lines.** `Expire` returns 0; consolidation still runs.
- **Clock skew / timezone change.** Week boundaries use the configured zone
  (`Store.Loc`). Changing the zone mid-week can move a file boundary; `EnsureWeek`
  and catch-up must tolerate a week file that is missing or empty.
- **Disk full during `Append`.** `atomicfile` fails; `Append` returns the error and
  the tool reports it. Memory must not partially write.
- **A note longer than the CORE cap.** Rejected by the cap, not truncated silently.
- **`RecentTurns` raised above stored exchanges.** Returns everything available.
- **A note whose text begins with `until: `.** `format()` must reject it — the
  guard lives in the formatter (§4.5), not in `Append`, so all five writers
  (`Append`, `Replace`, `writeCore`, `Migrate`, `applyModelCore`) are covered.
  Writing it would produce a line the parser drops entirely, or reads back as a
  false expiry that `Expire` later deletes.

---

## 10. Risk and rollback

- **Step 1 (gates)** is behaviour-changing for anyone who unticked memory and is
  relying on the leak. That is the point, but it is a visible change: the Dot will
  stop recalling things it was recalling. Call it out in the changelog.
- **Step 2 (line format)** changes on-disk bytes. An old daemon reading a new
  file sees percent-encoded text. That is **lossy, not harmless**, in the
  downgrade direction: the old daemon has no decoder, so it reads `%7C` as
  literal text and any subsequent rewrite (an append, or a `writeCore` from a
  delete) re-writes that text raw — a downgrade-then-upgrade degrades encoded
  sequences monotonically. Rollback must therefore target a binary ≥ step 2, or
  accept the degradation explicitly. The update is otherwise one-way. **Legacy
  decode loss (accepted, recorded with the implementation audit):** decode-on-read
  cannot distinguish encoded lines from legacy lines `format()` never encoded, so
  pre-step-2 user text containing the literal substrings `%7C` or `%25` decodes to
  ` | ` / `%` on first read and is then re-encoded on the next rewrite (permanent).
  Bare `%` (not followed by `7C`/`25`) is unaffected. `%7C`/`%25` in spoken notes
  is rare; the alternative — gating decode on a round-trip check — reintroduces
  the reject-everything trap for model input. Accepted and documented here so it
  is a known, signed-off loss rather than a silent one.
- **Step 5 (one store)** deletes `internal/memory`. `memory.json` must be left in
  place for one release as a rollback path, and the migration must be re-runnable.
  Rollback = revert the binary; the v2 files are untouched by a v1 daemon.
- **Export/import format** is new. The first release ships export but must warn that
  import requires the same version.

## 11. Open items

All three were resolved by the PM on 2026-12-13:

1. The `memoryOn` explanatory copy in §3 is good as written.
2. "Clear memory" clears **everything**: `CORE.md`, every week file, the index, and
   the 16-exchange transcript. A user who clears memory expects a blank slate. The
   acceptance criterion is folded into R-8 and §4.4.
3. The eval baseline capture is a task for whoever implements step 6; the numbers
   must be recorded in this spec when they exist.

---

## Self-audit

- Every finding in §2 cites a file and line read during this analysis, not memory.
- §2.7 was verified by executing the real `format`/`parseLine`/`idOf` logic in a Go
  harness, not by reading alone. The audit-line row reproduces a defect that the
  code path actually produces (`settings.Audit` + `AuditLine` + `Append`).
- An earlier claim that Whisper runs on every turn was **wrong** and is corrected in
  §2.9: the v2 reply path passes a nil WAV, so the transcription path is dead. No
  acceptance criterion depends on removing a per-turn transcription cost.
- `EmbeddingModel` was initially listed as a dead setting. It is live
  (v2wire.go:209); only the page field is missing. Corrected in §2.3.
- No acceptance criterion requires a network call. The eval uses a stub embedder.
- Phase 2's root-cause fix (a production write path into CORE) is **out of scope** and
  stated as such in §1, so this spec cannot be mistaken for the whole memory fix.

### Audit round 1 (2026-12-13, Debugger)

Adversarial audit per `.crabcakes/prompts/adversarialDebugger.md`. 13 findings
(1 CRITICAL, 4 HIGH, 5 MEDIUM, 3 LOW); the diagnosis sections survived verification
unchanged. All 13 folded back into this spec:

- **BUG 1 (CRITICAL)** — the v1 `Sink` was wrongly classed as dead. Its
  `NoteHeard`/`NoteAnswer`/`OnReplyFinished` → `st.Append` path is the sole
  production writer of the 16-exchange window, and `OnLeave` is the only
  week-file bridge. §2.1, §2.9, §4.5, §4.6, and §4.7 now specify a full
  `turn.Sink` adapter with the recording and bridge behaviours; deleting
  `internal/memory` without it would have broken the transcript.
- **BUG 2 (HIGH)** — R-13 asserted abstention, which needs the Phase 2 relevance
  floor. §7 and R-13 now measure abstention, not assert it, with the rationale
  (search.go:203's `score <= 0` filter).
- **BUG 3 (HIGH)** — the truth table's "Writes: no" row was not secured anywhere:
  §4.2 gated only the tool paths. §4.5 now requires `memoryOn` on every Sink
  entry point; R-16 tests a full turn writes nothing.
- **BUG 5 (HIGH)** — §4.4 excluded the index from export while §7/R-8 claimed
  byte-identical restore of all four. Byte-identical now applies to the three
  exported artefacts only; the index is cleared and rebuilt.
- **BUG 6 (MEDIUM)** — §4.1 listed three of the four sites carrying a config key
  (`apply` was missing); R-14 strengthened to round-trip surviving keys.
- **BUG 7 (MEDIUM)** — `MaxTokFn` per `fit()` would do file I/O under the store
  lock and silently default on read error. §4.3 now specifies a cached or
  per-turn-read design.
- **BUG 8 (MEDIUM)** — ordinal IDs are unstable, content-hash IDs collide. §4.5
  now specifies a persisted, nonce-based ID computed at write time.
- **BUG 9 (MEDIUM)** — `removeID`'s fix was a goal, not a mechanism. Now: thread
  the deleted entry's file through; rewrite only that file.
- **BUG 10 (MEDIUM)** — staged deletes were gated at staging time, not execution
  time. §4.2 now requires the `run` closures to re-check `memoryOn`; R-17 tests it.
- **BUG 11 (LOW)** — a `cmd`-scoped grep cannot prove absence, and bare `Sink`
  was on the zero-list while `turn.Sink` is retained. R-9b is now two checks
  (module-walk grep + import-graph assertion); `Sink` qualified.
- **BUG 12 (LOW)** — §2.5 overstated ("nothing logs") and misdescribed the
  path (rename-to-`.bad`-and-reopen-empty is the common case). Rewritten.
- **BUG 13 (LOW)** — §1's "no production write path" now says "for user-said
  facts".
- **BUG 4** was reported as a possible issue and verified clean on re-check
  (the `Decide`/`History` row and §4.3's `RecentTurns` change are correct).

### Audit round 2 (2026-12-13, Debugger)

Second adversarial pass on the revised spec. 10 findings (1 CRITICAL, 3 HIGH,
4 MEDIUM, 2 LOW); round-1 fixes for BUG 2/5/6/7/10/12/13 verified clean. All 10
folded back:

- **BUG 1 (CRITICAL)** — the round-1 nonce-ID design was unimplementable: the
  line grammar has no field for a persisted ID, and `gen`-seeded nonces collide
  across restarts and store instances (Migrate builds its own `Store`). §4.5 now
  keeps the content hash and makes `Delete`/`Replace` **positional first-match**
  for duplicates; R-7 rewritten accordingly. This also removes the format change
  the nonce design would have forced.
- **BUG 2 (HIGH)** — the week-note bridge was not bound to the `memoryOn` gate,
  so an old exchange leaving the window while memory was off could still write a
  week line. §4.5 now requires the `LeftRecall` evaluation and `TurnNote` write
  inside the same gated `Append`; R-16 extended to test exactly that phase.
- **BUG 3 (HIGH)** — "the same silent-skip rules for missing-quality exchanges"
  described a rule that does not exist. §4.5 now transcribes the real v1
  invariants: one write per turn (`written` flag), `hadAudio`, `userReady`,
  byte-budget prune over `turns.json` alone.
- **BUG 4 (HIGH)** — percent-encoding alone left two holes: literal `%` text
  corrupts (no `%`→`%25` escape), and text beginning with `until:` with no pipe
  is **dropped entirely** by the parser. Both fixed in §4.5 (full escape order,
  plus an `until:`-prefix parse rule and an `Append` rejection); second loss
  path added to §2.7 and fuzz cases to R-5.
- **BUG 5 (MEDIUM)** — §4.6's keep-list was by file, leaving `Store.Assemble`/
  `Since` etc. unaccounted on the kept type. Now enumerated by declaration;
  new read-only `OpenLegacy`; sweep list extended.
- **BUG 6 (MEDIUM)** — §5's diagram omitted the staged confirm path that §4.2/
  R-17 depend on. Added.
- **BUG 7 (MEDIUM)** — R-16 was filed in `runtime_test.go`, but the behaviour
  lives in `turn`/`cmd` and no full-turn harness exists. R-16 relocated to
  `device/internal/turn/sink_test.go` with the harness named.
- **BUG 8 (MEDIUM)** — §4.4 required `{{.MemEntries}}`/`{{.MemCoreTokens}}` in
  the template without a view-struct change (render-time failure, not build
  time). View-struct bullet and `CoreTokens()` method now specified.
- **BUG 9 (LOW)** — bare `LeftRecall` in the sweep would match the new v2
  method and fail spuriously. Qualified as `(*memory.Store).LeftRecall`.
- **BUG 10 (LOW)** — the page-field-set criterion had no row and unscoped
  "page". Scoped to the memory section; R-18 added.

### Audit round 3 (2026-12-13, Debugger)

Third adversarial pass. 9 findings (4 HIGH, 4 MEDIUM, 1 LOW); round-2 fixes for
BUG 1/2/4/6/7/8/9/10 verified clean, and Debugger **executed** the escape design
over 56 round-trips (literal `%7C`/`%25`/`%7c`/`%%7C`, bare `%`, `until:`-prefixed
variants, multi-byte UTF-8, emoji, tabs) — identity confirmed, with leading/
trailing whitespace as the only pre-existing `TrimSpace` difference. All 9 folded
back:

- **BUG 1 (HIGH)** — the `until:` guard sat on `Append`, but `Replace`,
  `writeCore`, `Migrate`, and `applyModelCore` all write through `format()`
  unguarded. §4.5 now puts the guard in `format()` (the shared choke point) and
  adds the `applyModelCore` interaction: model output is unencoded input, so a
  raw `" | "` must be **rejected**, not silently truncated into CORE — preserving
  the "model rejected" behaviour §7's consolidation row depends on (R-20).
- **BUG 2 (HIGH)** — positional delete was policy without mechanism. §4.5 now
  names the signature change (`Delete(id, nth)` / `Replace(id, text, nth)`), the
  "removed one" guard in both `removeID` and `filterID`, the threading of the
  ordinal into the staged closures, and the load-bearing fact that collisions
  are **same-file only** (`idOf` includes `File`).
- **BUG 3 (HIGH)** — the "which one?" readback prints identical texts for
  duplicates and parses no ordinal back, making a duplicated fact undeletable by
  voice while R-7 passes in the store test. §4.5 now specifies the full round
  trip (ordinal readback → parsed answer → captured ordinal); R-19 tests it.
- **BUG 4 (HIGH)** — the keep-list included `clone` and `OpenLegacy`, which
  `Migrate` never calls, and omitted sink's `oneLine`, whose semantics differ
  from v2's same-named `oneLine`. §4.6 now enumerates `Migrate`'s actual
  identifiers and renames sink's to `noteLine` to prevent a silent merge.
- **BUG 5 (MEDIUM)** — §10's "harmless" downgrade claim was wrong: an old daemon
  reads encoded text literally and rewrites it raw, degrading it monotonically.
  §10 now says rollback must target a binary ≥ step 2 or accept the loss.
- **BUG 6 (MEDIUM)** — the prune transcription dropped v1's shared-budget
  cascade without stating the behaviour change, and `Recent`/`History` naming
  was inconsistent. Both now explicit, with the "admits more exchanges" change
  accepted and stated, and `Recent(n) []turn.Turn` typed to avoid conversion.
- **BUG 7 (MEDIUM)** — invariant (2) "`hadAudio` false → no write" conflated the
  field with the parameter; transcribed literally it would disable all
  recording. §4.5 now states the predicate from the parameter.
- **BUG 8 (MEDIUM)** — the mirror `until:` loss (valid-date text becoming a real
  expiry, then deleted by `Expire`) was missing. Added to §2.7, §4.5 rule 2,
  and R-5's fuzz cases.
- **BUG 9 (LOW)** — `memory.TurnNote` added to the sweep list.
- **BUG 10** — checked clean (the `M=on,S=off` row is consistent).

A fifth audit round was requested on the revised spec.

### Audit round 4 (2026-12-13, Debugger)

Fourth adversarial pass. 10 findings (1 CRITICAL, 3 HIGH, 4 MEDIUM, 2 LOW);
round-3 fixes for `format()`-level guard, `noteLine` rename, rollback lossiness,
prune transcription, predicate-from-parameter, mirror `until:` loss, and the
sweep were verified clean. Two of the new defects are substantial. All 10 folded
back:

- **BUG 1 (CRITICAL)** — the ordinal round trip had **no carrier**:
  `confirm_action` accepts only yes/no (runtime.go:391-399), the multi-candidate
  "ask" is a stateless outcome that stages nothing (runtime.go:561-572), and
  `memory_write` had no ordinal parameter. §4.5's "parsed from the user's
  answer" described a channel that does not exist. Now: **`memory_write` gains
  an `ordinal` parameter** (§4.2 amended accordingly — the one tool whose
  description changes), the model maps the user's answer onto it, the staged
  closure captures it. `confirm_action` stays yes/no; no runtime-side speech
  parsing is added.
- **BUG 2 (HIGH)** — the legacy 16-exchange window was **never migrated**:
  `Migrate`'s struct (store.go:496-504) declares only `Summary`/`Facts`, so
  step 5 would have silently emptied the recall window while §7 claimed
  byte-identical context. §4.5 now specifies the transcript import (before the
  marker), §7 states the condition, and R-11's fixture must contain exchanges.
- **BUG 3 (HIGH)** — `format()` returns only `string`; "rejects" had no error
  channel. §4.5 specifies `format(e) (string, error)` with propagation through
  `writeCore`/`rewriteWeek`, unconditional on the new entry.
- **BUG 4 (HIGH)** — the literal round-trip-equality test for model rewrites
  rejects *every* rewrite (encoding + trimming mean no well-formed line
  re-emits byte-identical). §4.5 now specifies the raw-segment pipe check plus
  a decode-stability check; R-20's fixture includes an accept case.
- **BUG 5 (MEDIUM)** — the ordinal raced the store: `Find` in turn N, execution
  in N+1, with deletions/clears/rewrites renumbering matches in between. §4.5
  now binds the ordinal to the generation counter (stale → refuse), names
  `Replace`'s first-match scan as a third nth-aware site, and makes
  out-of-range `nth` an error.
- **BUG 6 (MEDIUM)** — §4.6's keep-list derivation was misstated for
  `trimRunes` (kept for the bridge, not for `Migrate`). Now stated in two
  groups with separate derivations.
- **BUG 7 (MEDIUM)** — §4.6 kept `Exchange`, which embeds `Quality`, while
  §4.4's sweep bans `Quality` — both cannot hold. §4.5 now drops quality
  explicitly (nothing reads it once the summariser is gone) and legacy
  migration discards stored values.
- **BUG 8 (MEDIUM)** — §9 still said "`Append` must reject", reintroducing
  round-3 BUG 1 for a §9-led implementer. §9 now names `format()`.
- **BUG 9 (LOW)** — deleting `SessionNote` would break
  `TestMigrateAndSessionNote` (mem_test.go:196) with no instruction. §4.5 now
  requires splitting it and keeping the `Migrate` half.
- **BUG 10 (LOW)** — `Recent(n) []turn.Turn` would put an `internal/turn`
  import in `v2/mem`. §4.5 now returns `[]Exchange` and keeps the conversion
  in `cmd/server.go`'s existing closure.

### Audit round 5 (2026-12-13, Debugger)

Fifth adversarial pass. 8 findings (2 HIGH, 4 MEDIUM, 2 LOW); the ordinal carrier
and the `format()` error channel were verified as now-correct mechanisms, and the
remaining defects were localised to the generation binding, the migration's
window assumptions, and one poisoning path. All 8 folded back — none reopens a PM
decision (1A/2C/3A/4A/5A/6A/7B/8B):

- **BUG 1 (HIGH)** — `Clear`/`Import` (new §4.4 methods) never bumped `gen`, so
  the staleness refusal did not fire for the two mutations that most renumber
  matches; §9's `CancelPending` route cannot reach them from `setup`. §4.5 now
  enumerates `gen` coverage for all eight mutators, and §9 names `gen` +
  match-list revalidation as the load-bearing mechanism, `CancelPending` as
  belt-and-braces.
- **BUG 2 (HIGH)** — `gen` also fires on *unrelated* appends, so the ordinary
  two-turn delete would refuse whenever anything was appended in between
  (confirmations are always a later turn). §4.5 now binds the ordinal to the
  **matched entries' ID sequence**, re-checked at execution: unchanged →
  proceed even if `gen` advanced; changed → refuse and re-ask. `gen` remains
  the index-cache version only. R-19 asserts both directions.
- **BUG 3 (MEDIUM)** — bulk-importing legacy turns seeds the transcript past
  the window, so the first post-migration appends would re-emit week notes for
  long-departed exchanges. §4.5 now imports only the last `RecentTurns`
  exchanges and sets the watermark; R-11 asserts no week lines are emitted.
- **BUG 4 (MEDIUM)** — the bridge's `LeftRecall` transcription still used the
  deleted constant `RecallTurns`, and a window-size change would re-emit or
  skip. §4.5 replaces length arithmetic with a persisted `emittedUpTo`
  watermark, emitting on crossing.
- **BUG 5 (MEDIUM)** — the `ordinal` schema/parse contract was specified at the
  store layer but not the tool layer: negative, fractional, or `null` values,
  and no test that the parameter is advertised. §4.2 now specifies the parse
  rule (absent → 0; unparseable/negative/null-with-matches → tool error, never
  a silent default) and requires `TestToolList` to assert `"ordinal"`.
- **BUG 6 (MEDIUM)** — the `format()` guard **poisoned its file**: a legacy
  `until:`-prefixed line would make every rewrite of that file fail — including
  the delete meant to remove it — and would abort `Migrate` mid-way every boot.
  §4.5 now specifies quarantine: a failing line that is not the entry being
  written is dropped, counted, and surfaced; a failing legacy fact in
  `Migrate` is skipped, never fatal. R-5 includes a legacy bad line on disk.
- **BUG 7 (LOW)** — ordinal readback was mandated for all multi-candidate cases,
  regressing the different-texts common case. §4.5 now enumerates by text when
  texts differ, and by ordinal only when they are identical (and says so).
- **BUG 8 (LOW)** — the confirmation readback never echoed the ordinal, so a
  wrong-copy deletion could not be caught at the yes. §4.5 now requires
  "Forget the **second** one that says …?".

### Audit round 6 (2026-12-13, Debugger)

Sixth adversarial pass. 6 findings (1 HIGH, 3 MEDIUM, 2 LOW); the ordinal carrier,
gen coverage, migration window rule, and `format()` error channel all verified
clean. Debugger judged the remaining defects precision-level — no design
decision required — and approved implementation after these edits without another
full round. All 6 folded back:

- **BUG 1 (HIGH)** — the ID-sequence staleness check could not detect a swap
  between ID-identical entries differing only in `Until`, because `idOf`
  (store.go:370) excludes `Until` and a same-day identical-text replace
  preserves the ID while dropping it. §4.5 now compares **identity tuples
  `(ID, Until)`**; R-19 gains the same-day-replace-refuses case. (§9's wording
  updated to match.)
- **BUG 2 (MEDIUM)** — the count-based `emittedUpTo` watermark drifts under
  front-prune (verified by simulation: the bridge stalls, then risks
  double-emit). §4.5 now requires prune and bridge to advance the watermark
  **together in the same lock acquisition**; R-11/R-16 include a prune-forcing
  case.
- **BUG 3 (MEDIUM)** — quarantine did not cover `Replace`'s two-phase write
  (remove succeeds, new-entry `format` fails → partial state), and its only
  reporting channel was an audit line §2.5 established nobody reads. §4.5 now
  requires `Replace` to validate the new entry through `format` **before**
  `removeID` runs, and the quarantine count is **returned to the caller** and
  included in the tool outcome / migration log. R-5 covers a legacy bad line
  in CORE as well as week files.
- **BUG 4 (MEDIUM)** — `filterID` nth-counting is correct only via the
  same-file-collision invariant, and `Replace`'s append-to-end position change
  is load-bearing for staleness. §4.5 now states both invariants explicitly
  and forbids "tidying" `Replace` to preserve position.
- **BUG 5 (LOW)** — `LeftRecall()` was still listed as a method although its
  semantics were replaced by crossing-emission, inviting reimplementation of
  the deleted index arithmetic. §4.5 drops it from the method list; the bridge
  is internal to `Append`.
- **BUG 6 (LOW)** — `gen`'s role was misstated (it guards the search index,
  search.go:219, not match renumbering), with the causal arrow pointing the
  wrong way. §4.5 now splits the two mechanisms explicitly: `gen` for the
  index, tuple comparison solely for ordinals.

Debugger's closing assessment: implementable without further rounds after
these edits; the load-bearing decisions (tool-parameter ordinal carrier,
match-list tuple staleness, watermark crossing-emission, window-only
migration, `format()`-level guard with quarantine) are made and sound. A
final targeted check of the edited paragraphs was recommended rather than a
full seventh round.
