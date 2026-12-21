# SPEC: Time and date tools for the Dot (`get_time`, `get_date`)

**Date:** 2026-12-21
**Author:** Supervisor (steel-framed spec)
**Status:** Draft — for implementation
**Implements:** PM request 2026-12-21 ("make a time tool and a date tool for the dot")
**Depends on:** none (additive; uses existing `cfg.Zone()` and `rt.now()`)
**Target branch:** main (base observed 2026-12-21: `debfa76`, working tree dirty — branch before implementing)
**Revision:** 4 (2026-12-21) — closes Debugger audit round 3 findings (0 HIGH, 1 MEDIUM, 2 LOW, card `6b5b15d4`); see Revision history.

> **Revision history:** rev 3 (audit round 3, card `6b5b15d4`): NOT READY — 0 HIGH, 1 MEDIUM, 2 LOW. Rev 4 closes: BUG #1 R-8's registered mutation replaced with the return-side variant (collection-side join is inert: `:491-493` discards `texts` regardless, and the sibling's `text == exact`); BUG #2 import list gains `llm`; BUG #3 R-7 claim reworded from "every configuration" to the four tested configs (test comment at §2.2 updated to match).
>
> Rev 2 (audit round 2, card `f09d560c`): NOT READY — 0 HIGH, 2 MEDIUM, 4 LOW, all documentation/registration; rev 2's delta verified correct. Rev 3 closes: BUG #1 §10 item 2 panic sentence + §2.1c impossible `now() is nil` aside; BUG #2 R-8 gains a real characterisation node (`TestSiblingExactDiscardsTimeText`) and the mutation that kills it; BUG #3 §2.2 block made genuinely gofmt-clean (two one-liner hunks expanded, verified with `gofmt -d`); BUG #4 CI note widened (10 of 11 v2 packages ungated); BUG #5 R-7 node gains a `MemorySearch=false`-only config; BUG #6 §8 midnight row cites R-5 and R-5b.
>
> Rev 1 (audit round 1): NOT READY — 1 HIGH, 2 MEDIUM, 3 LOW (Debugger card `51bdb38f`; BUG #3 in that card was withdrawn by correction card `9f2f111d`). Rev 2 closes: #1 panic claim corrected; #2 R-5 widened to `get_date` (`TestGetDateCapturesNowOnce`); #4 sibling-`exact` loss scoped honestly in §0/§8 (row R-8); #5 R-7 node hardened (counted duplicates, SMS/VoIP-ready configs); #6 §5 sweep excludes `testdata/`; #7 gofmt instruction + CI-scope note. Also fixes the §8 "Local" mechanism (wholesale `V2` replace, `file.go:221-223`).

> Architecture compliance: there is no `ARCHITECTURE.md` in this repo (searched
> 2026-12-21). This spec follows the ownership in force in code: the v2 tool
> registry, dispatch, and spoken-result shaping live in
> `device/internal/v2/runtime/runtime.go`; the timezone setting and `Zone()`
> live in `device/internal/opendotcfg/v2.go`. No new module, no new wiring.

**Mantra:** "A spec is a contract. If it has a bug, the implementer will ship that bug. Verify everything."

---

## 0. DISCOVERY (Steel-Framed Spec Writer Rule 1)

- Read `device/internal/v2/runtime/runtime.go` (line refs as of `debfa76`):
  - `Runtime.Now func() time.Time` field (:49); `now()` (:88-93) returns
    `rt.Now()` when non-nil, else `time.Now()`. Production wiring at
    `device/cmd/server.go:303-324` does **not** set `Now`, so production reads
    the device clock via `time.Now()`. Tests inject `Now` (pattern throughout
    `runtime_test.go`, e.g. :431).
  - `cfg()` (:95-100): `Defaults()` when `ConfigPath==""`, else
    `opendotcfg.Read(rt.ConfigPath)`. Some handlers re-read via `rt.cfg()`
    (`sendSMS` :1705, `updateSettings` apply :948); read-only handlers receive
    the turn's `cfg` — `exec(ctx, cfg, call)` (:675) and the `list_events`
    case (:716-729) are the precedent this spec copies.
  - `outcome` struct (:667-673): `{text, exact, log string; ok, end bool}`.
  - `exec` (:675-750): panic-recovering switch on `call.Name`; unknown name →
    `fmt.Errorf("unknown tool %s", call.Name)` (:748). No-arg precedents:
    `list_reminders` (:736-740, consults prefetch then `rt.listReminders()`),
    `undo_settings` → `rt.undo()` (:976), `self_update` (:907).
  - `visible(cfg)` (:752-790): unconditional base list, then conditional
    appends (`memory_search` gated on `cfg.MemoryOn && cfg.V2.MemorySearch`,
    `memory_write` on `cfg.MemoryOn`, `send_sms` on `cfg.SMSReady()`,
    `make_call` on `cfg.VoIPReady()`). `toolParams(props, required)` (:792-810):
    every property is `{"type":"string"}`, `additionalProperties:false`,
    `required` omitted when empty; `toolParams(nil, nil)` is the no-arg form
    (`self_update`, `undo_settings`, `list_reminders`).
  - **Spoken-result rule — the trap this spec is shaped around:** `speakCalls`
    (:453-495): a non-empty `exact` wins and the call's `text` is dropped
    (`continue`, :480-483); the *last* non-empty `exact` is the only thing
    spoken. Text-only outcomes are joined with `"\n"` (:484-494). On exec
    error, `speakCalls` logs the redacted error and returns it immediately,
    discarding already-collected texts (:467-470). Multi-line text-only
    precedents: `listReminders` (`outcome{text:…, log:"list", ok:true}`, :1689)
    and `listEvents` (:1583). Conclusion: **time/date outcomes must be
    text-only (`exact:""`)**, or a combined "what's the time and date?" turn
    (two calls) would speak only the second answer. **Limitation, stated
    honestly (audit #4, pinned by R-8):** text-only protects these two tools from *each
    other*, not from sibling tools — any *other* call in the same turn that
    sets a non-empty `exact` (e.g. `list_reminders` on an empty book,
    `exact:"No reminders."`, :1683) makes `speakCalls` return that `exact`
    and discard *all* collected text, including a `get_time` answer already
    gathered. Fixing that is the house `speakCalls` contract and out of
    scope for this spec; row R-8 pins the known behavior so no future
    reader mistakes it for a regression or a guarantee.
  - `listReminders()` (:1674-1690): no-ctx handler shape
    `(outcome, error)`; `log` vocabulary is short lowercase (`"list"`,
    `"none"`, `"cancel"`). `cancelReminder` error shape (:1698): outcome with
    `log:"failed", ok:false` plus a returned error.
  - `arg(raw, key)` (:1828-1846): tolerates malformed JSON (returns `""`),
    non-string scalars stringified. `list_reminders` never calls it — args
    are simply ignored. This spec does the same.
  - `logTool` writes one JSON line per call to `tool.log`:
    `{"at":…,"tool":…,"ok":…,"summary":…,"ms":…}` (:1812). Called by
    `speakCalls` with `out.log`/`out.ok` (:472) — so `log:"time"`/`"date"`
    land in `summary`.
  - `hearingSystem` (:812-840): static instruction (:818) + assistant name +
    CORE + interrupted + pending readback. **No clock is injected today.**
  - `Prefetch` (:150-195) starts only `list_reminders` and today's
    `list_events`, keyed per generation; `exec` consults it via
    `waitPrefetch`. Time/date are O(1) synchronous reads — prefetching them
    would cache a stale tick. Not used (see §2 NOT changed).
  - Existing zone-fallback pattern: `Prefetch` (:152-155) and `list_events`
    (:718-721) fall back to `time.Local` when `cfg.Zone()` errors. **This
    spec deliberately deviates** (§2, error row): for a tool whose entire
    output is "the time *in your zone*", a silently wrong zone is worse than
    an honest failure. `list_events` degrades usefully in Local; the clock
    does not.
- Read `device/internal/opendotcfg/v2.go`:
  - `V2.Timezone string` (:26), default `"Local"` in `defaultV2()` (:91).
  - `Zone()` (:127-133): trimmed `""` or case-insensitive `"Local"` →
    `time.Local, nil`; otherwise `time.LoadLocation(z)` and the error
    propagates (message contains the zone name, e.g. `unknown time zone X`).
  - Setup form validates at save (`device/internal/setup/v2form.go:60-67`
    refuses an unrecognised zone), but the config file is hand-editable, so
    `Zone()` can still error at runtime. `page.html:635` exposes the field.
- Read `device/internal/v2/dav/dav.go:18`: blank-imports `_ "time/tzdata"`.
  `runtime.go:20` imports `dav` (for `dav.Event`/`dav.Person` in the `Runtime`
  func fields, :41-45), so the production binary embeds tzdata and
  `LoadLocation("Europe/Berlin")` etc. work on-device. Guarded by
  `TestTZDataImportPresent` (`dav_test.go:1388`) which scans dav's non-test
  sources under the device build context (GOOS=android/GOARCH=arm, tag
  `server`). **No new tzdata import is needed or added** (§2 NOT changed).
- Read `device/cmd/server.go:279` and `:303-324`: `clock.RunBootSync` is
  started at boot (clock sync is outside this spec); `Runtime` literal sets
  `ConfigPath`, `Mem`, `Updates`, `Remind`, `AlertsPath`, `LogPath`,
  `History`, `Volume` — no `Now`. `device/cmd/v2wire.go:19-31` (`wireTools`)
  wires mail/contacts/events/phone callbacks — nothing time-related to wire.
- Read `runtime_test.go` patterns: `TestToolList` (:379-420) scans
  `rt.visible(cfg)`; exec tests build `&Runtime{Now: func() time.Time {…}}`
  and call `rt.exec(ctx, cfg, llm.Call{Name:…, Args:`{}`})` (:2415, :2432);
  `speakCalls` dual-call test at :884-898. Weekday facts used below were
  computed, not assumed: 2026-12-21 is a Monday, 2026-12-22 a Tuesday.
- **Architecture owner:** `runtime` package owns tools/spoken shaping;
  `opendotcfg` owns `Zone()`. **Existing patterns to copy:** `list_reminders`
  (no-arg, text-only, `log` word), `list_events` exec case (`cfg.Zone()`
  call site), `toolParams(nil, nil)`.

---

## 1. Overview

- **Problem:** the hearing model has no authoritative device-clock tool. Asked
  "what time is it?" it must guess from training data / stale history, or burn
  a web search. There is no `get_time`/`get_date` in `exec` or `visible`
  (verified by search 2026-12-21).
- **Solution:** add two always-visible, no-argument, read-only tools:
  - `get_time` → speaks the current clock time in the configured zone,
    e.g. `It's 2:05 PM.`
  - `get_date` → speaks today's date in the configured zone,
    e.g. `Today is Monday, December 21, 2026.`
- **Scope:**

  | In scope | Out of scope |
  |---|---|
  | `get_time`/`get_date` handlers + `spokenClock` helper in `runtime.go` | Injecting the clock into `hearingSystem` (system prompt) |
  | `exec` cases + `visible()` entries | Prefetch/caching of time or date |
  | Tests in `runtime_test.go` | New settings, setup page, or config keys |
  | | Timezone *setting* UI (already exists, `page.html:635`) |
  | | Clock synchronisation (`clock.RunBootSync` already runs) |
  | | Controller-side (Python) changes — tools are device-side v2 |

- **Architecture principles that apply:** handlers are pure functions of
  `(cfg, rt.now())` — no I/O, no files, no network, no staging/confirm (read-
  only, like `list_reminders`; nothing to confirm). Each call captures
  `rt.now()` **exactly once** and derives every field from that capture.
  Outcomes are text-only so combined calls both speak (§0 trap).

---

## 2. Changes by File

### 2.1 `device/internal/v2/runtime/runtime.go`

**(a) `exec` cases** — insert after the `list_reminders` case (:736-740),
before `cancel_reminder` (:741):

```go
	case "get_time":
		return rt.getTime(cfg)
	case "get_date":
		return rt.getDate(cfg)
```

Trace: `speakCalls` (:465) → `exec` switch → handler. `ctx` is unused by the
handlers (O(1), no I/O) — same as `listReminders()`/`undo()` taking no ctx.
A cancelled turn never starts the call (loop-top `ctx.Err()` check, :458).

**(b) `visible()` entries** — append to the unconditional base list after
`list_reminders` (:772), before the conditional blocks (:775+):

```go
		{Name: "get_time", Description: "Tell the current time. Use this when the person asks what time it is or asks for the clock time.", Parameters: toolParams(nil, nil)},
		{Name: "get_date", Description: "Tell today's date. Use this when the person asks what day or date it is, or what today is.", Parameters: toolParams(nil, nil)},
```

Placement in the unconditional list is the decision: there is no feature
gate for knowing the time (contrast memory/SMS/VoIP gates :777-788). The
`Description` is the routing contract — it mirrors `web_search`'s
"use this when…" phrasing (:759).

**(c) Handlers + helper** — add near `listReminders` (after :1690). No new
imports: `errors`, `fmt`, `time` are already imported (:8, :9, :15).

```go
func (rt *Runtime) getTime(cfg opendotcfg.File) (outcome, error) {
	loc, err := cfg.Zone()
	if err != nil {
		return outcome{log: "failed", ok: false}, errors.New("I don't know the time right now.")
	}
	now := rt.now().In(loc)
	return outcome{text: "It's " + spokenClock(now) + ".", log: "time", ok: true}, nil
}

func (rt *Runtime) getDate(cfg opendotcfg.File) (outcome, error) {
	loc, err := cfg.Zone()
	if err != nil {
		return outcome{log: "failed", ok: false}, errors.New("I don't know the date right now.")
	}
	now := rt.now().In(loc)
	return outcome{text: fmt.Sprintf("Today is %s, %s %d, %d.", now.Weekday(), now.Month(), now.Day(), now.Year()), log: "date", ok: true}, nil
}

// spokenClock renders t as "2:05 PM" (minutes omitted at :00, e.g. "2 PM").
// Seconds are never spoken.
func spokenClock(t time.Time) string {
	suffix := "AM"
	if t.Hour() >= 12 {
		suffix = "PM"
	}
	h := t.Hour() % 12
	if h == 0 {
		h = 12
	}
	if t.Minute() == 0 {
		return fmt.Sprintf("%d %s", h, suffix)
	}
	return fmt.Sprintf("%d:%02d %s", h, t.Minute(), suffix)
}
```

Trace notes (Rule 2/3/4/6):
- `cfg.Zone()` returns `(*time.Location, error)` (`v2.go:127`) — both returns
  handled. On error the returned `error` is a **fixed sentence**: `speakCalls`
  (:468) redacts and *speaks* `err.Error()`, and logs it, so the raw
  `LoadLocation` error (echoes the configured zone string) must not leak into
  it. Outcome `text` is `""` on error — matching `cancelReminder`'s shape
  minus the text, since here `speakCalls` speaks the error, not the text.
- `rt.now()` is called **once** per handler; `Weekday()`/`Month()` `String()`
  give full English names ("Monday", "December") from that single capture.
  No ordinal suffix ("December 21", not "21st") — TTS reads it cleanly.
- Success outcome: `exact` intentionally `""` (see §0 `speakCalls` trap);
  `text` is the exact spoken sentence; `log` is `"time"`/`"date"` for
  `tool.log`'s `summary` field (:1812, :472).
- Return values are never ignored. **Panic caveat (rev 1's claim corrected,
  audit #1):** `exec`'s `recover` (:676-682) calls `rt.logTool`, which itself
  calls `rt.now()` (:1812). So if the `Now` *function* panics, the deferred
  recovery re-panics and the goroutine dies — with
  `LogPath` set in production (`server.go:309`) the spoken fallback
  `tool get_time failed` never happens. This is a **pre-existing house
  defect**, identical for every tool, not introduced here; fixing the
  recover/logTool order (log with a raw `time.Now()`, or guard the deferred
  call) is out of scope. The guarantee the handlers themselves provide is
  narrower and true: they never panic on any *inputs* — `Zone()` errors are
  returned as values above, and `In()`/`Sprintf` on a valid `time.Time`
  cannot panic. No test in §2.2 relies on panic recovery.
- **Deviation from house pattern, stated:** `Zone()` error → fail closed
  instead of the `time.Local` fallback used by `Prefetch`/`list_events`.
  Rationale in §0. If the PM prefers house consistency over correctness here,
  this is a one-line change per handler — flagged, not hidden.

**(d) Line estimate:** +3 (exec) +2 (visible) +38 (handlers/helper incl.
blanks) ≈ 45 lines. Risk: low (additive, read-only).

### 2.2 `device/internal/v2/runtime/runtime_test.go`

Append these tests. The block below is gofmt-clean (verified with
`gofmt -d` against the extracted block, audit round 2 #3); confirm with
`gofmt -l device/internal/v2/runtime/runtime_test.go` printing nothing.
**Determinism rule:** never rely on host `time.Local` —
always set `cfg.V2.Timezone` explicitly (`Defaults()` gives `"Local"`,
`v2.go:91`, whose offset depends on the test host).

```go
func TestGetTimeUsesInjectedNowInZone(t *testing.T) {
	// 14:05:09Z is 15:05 in Berlin (CET, UTC+1, in December).
	fixed := time.Date(2026, 12, 21, 14, 5, 9, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Europe/Berlin"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
	if err != nil || out.text != "It's 3:05 PM." || out.exact != "" || out.log != "time" || !out.ok {
		t.Fatalf("get_time: %+v %v", out, err)
	}
	// Args are ignored entirely, malformed or not.
	out, err = rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{"zone":"Pacific/Kiritimati"}`})
	if err != nil || out.text != "It's 3:05 PM." {
		t.Fatalf("get_time must ignore args: %+v %v", out, err)
	}
}

func TestGetTimeMidnightNoonAndHour(t *testing.T) {
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	cases := []struct {
		hour, min int
		want      string
	}{
		{0, 0, "It's 12 AM."},
		{0, 30, "It's 12:30 AM."},
		{9, 0, "It's 9 AM."},
		{12, 0, "It's 12 PM."},
		{12, 30, "It's 12:30 PM."},
		{23, 59, "It's 11:59 PM."},
	}
	for _, tc := range cases {
		fixed := time.Date(2026, 12, 21, tc.hour, tc.min, 0, 0, time.UTC)
		rt := &Runtime{Now: func() time.Time { return fixed }}
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
		if err != nil || out.text != tc.want {
			t.Fatalf("%02d:%02d: %+v %v want %q", tc.hour, tc.min, out, err, tc.want)
		}
	}
}

func TestGetDateSpeaksDayInZone(t *testing.T) {
	// 23:30Z on Dec 21 is already Dec 22 in Berlin (CET).
	fixed := time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Europe/Berlin"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_date", Args: `{}`})
	if err != nil || out.text != "Today is Tuesday, December 22, 2026." || out.exact != "" || out.log != "date" || !out.ok {
		t.Fatalf("get_date: %+v %v", out, err)
	}
}

func TestTimeToolsBadZoneFailsClosed(t *testing.T) {
	rt := &Runtime{Now: func() time.Time { return time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC) }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "Nowhere/Special"
	for name, want := range map[string]string{
		"get_time": "I don't know the time right now.",
		"get_date": "I don't know the date right now.",
	} {
		out, err := rt.exec(context.Background(), cfg, llm.Call{Name: name, Args: `{}`})
		if err == nil || err.Error() != want || out.ok || out.log != "failed" || out.text != "" || out.exact != "" {
			t.Fatalf("%s: %+v %v want err %q", name, out, err, want)
		}
	}
}

func TestGetTimeCapturesNowOnce(t *testing.T) {
	// First read wins; every field derives from the single capture.
	vals := []time.Time{
		time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 9, 9, 0, 0, time.UTC),
	}
	i := 0
	rt := &Runtime{Now: func() time.Time {
		v := vals[i]
		if i < len(vals)-1 {
			i++
		}
		return v
	}}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_time", Args: `{}`})
	if err != nil || out.text != "It's 2:05 PM." {
		t.Fatalf("capture-once: %+v %v", out, err)
	}
}

func TestGetDateCapturesNowOnce(t *testing.T) {
	// Same capture-once guarantee as get_time, for get_date: a per-field
	// re-read must not be able to speak a mixed day/month/weekday.
	vals := []time.Time{
		time.Date(2026, 12, 21, 23, 59, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 0, 1, 0, 0, time.UTC),
	}
	i := 0
	rt := &Runtime{Now: func() time.Time {
		v := vals[i]
		if i < len(vals)-1 {
			i++
		}
		return v
	}}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	out, err := rt.exec(context.Background(), cfg, llm.Call{Name: "get_date", Args: `{}`})
	if err != nil || out.text != "Today is Monday, December 21, 2026." {
		t.Fatalf("get_date capture-once: %+v %v", out, err)
	}
}

func TestTimeAndDateTogetherSpeakBoth(t *testing.T) {
	fixed := time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC)
	rt := &Runtime{Now: func() time.Time { return fixed }}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	say, end := rt.speakCalls(context.Background(), cfg, []llm.Call{
		{Name: "get_time", Args: `{}`},
		{Name: "get_date", Args: `{}`},
	}, nil)
	want := "It's 2:05 PM.\nToday is Monday, December 21, 2026."
	if say != want || end {
		t.Fatalf("dual call: %q end=%v want %q", say, end, want)
	}
}

func TestTimeToolsVisibleUnconditionally(t *testing.T) {
	rt := &Runtime{}
	// Default cfg, memory-off, both optional integrations ready, and
	// memory-search off — the tools must appear exactly once in each of
	// these four configurations.
	ready := opendotcfg.Defaults()
	ready.V2.SMSEnabled, ready.V2.SMSTested = true, true
	ready.V2.SMSProvider, ready.V2.SMSAccount = "twilio", "AC123456"
	ready.V2.SMSToken, ready.V2.SMSFrom = "secret-token-value", "+15551212"
	ready.V2.VoIPEnabled, ready.V2.VoIPTested = true, true
	ready.V2.VoIPProvider, ready.V2.VoIPAccount = "twilio", "AC123456"
	ready.V2.VoIPToken, ready.V2.VoIPFrom = "secret-token-value", "+15551212"
	// Baseline memory-search axis (audit round 2 #5): Defaults() enables
	// MemorySearch, so gate a config on it alone.
	noSearch := opendotcfg.Defaults()
	noSearch.V2.MemorySearch = false
	configs := []opendotcfg.File{opendotcfg.Defaults(), func() opendotcfg.File {
		c := opendotcfg.Defaults()
		c.MemoryOn = false
		return c
	}(), ready, noSearch}
	for _, cfg := range configs {
		counts := map[string]int{}
		for _, tool := range rt.visible(cfg) {
			counts[tool.Name]++
			if tool.Name == "get_time" || tool.Name == "get_date" {
				if strings.Contains(string(tool.Parameters), `"required"`) {
					t.Fatalf("%s must be no-arg: %s", tool.Name, tool.Parameters)
				}
			}
		}
		if counts["get_time"] != 1 || counts["get_date"] != 1 {
			t.Fatalf("time tools count != 1: %v", counts)
		}
	}
}

func TestSiblingExactDiscardsTimeText(t *testing.T) {
	// Characterisation (R-8): documents the house speakCalls contract —
	// a sibling call's non-empty exact discards collected text. Pins the
	// limitation so it is never mistaken for a regression or a guarantee.
	fixed := time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC)
	book := &remind.Book{
		Path: filepath.Join(t.TempDir(), "reminders.json"),
		Now:  func() time.Time { return fixed },
	}
	rt := &Runtime{Now: func() time.Time { return fixed }, Remind: book}
	cfg := opendotcfg.Defaults()
	cfg.V2.Timezone = "UTC"
	say, end := rt.speakCalls(context.Background(), cfg, []llm.Call{
		{Name: "get_time", Args: `{}`},
		{Name: "list_reminders", Args: `{}`},
	}, nil)
	if say != "No reminders." || end {
		t.Fatalf("sibling exact: %q end=%v want %q (time text discarded)", say, end, "No reminders.")
	}
}
```

Imports already present in `runtime_test.go` for these (`context`,
`filepath`, `strings`, `time`, `opendotcfg`, `llm`, `remind` — verified in
the import block :3-25 and existing tests :379-420, :2415). **Line estimate:**
≈175 lines (9 test funcs). Risk: low.
**CI note (audit #7, widened round 2 #4):**
`.github/workflows/emos-checks.yml:127` runs `go test` only for the listed
packages — of the 11 `device/internal/v2/*` packages, only `mem` and `dav`
are gated; `runtime`, `llm`, `mail`, `phone`, `redact`, `remind`,
`session`, `settings` and `update` are not. These tests therefore gate
locally and in any manual package run, but not in that workflow, until
someone extends the list. Extending the workflow is out of scope here; the
claim to carry forward is "run locally", not "CI gates it".

### Files NOT changed (Rule 8)

- `device/internal/opendotcfg/v2.go` — `Zone()` (:127) and `Timezone`
  default already exist; reused as-is.
- `device/internal/v2/dav/dav.go` — `_ "time/tzdata"` (:18) already embeds
  the zone database into any binary linking `dav`, and `runtime.go:20`
  imports `dav`. No new import in `runtime.go` (would be a duplicate).
- `device/cmd/server.go`, `device/cmd/v2wire.go` — no new wiring: handlers
  need only `cfg` (already threaded through `exec`) and `rt.now()`
  (production `Now` unset → `time.Now()`, :303-324).
- `runtime.go` `hearingSystem` (:812), `Prefetch` (:150) — deliberately
  untouched: no system-prompt clock, no prefetching of a ticking clock.
- `device/internal/setup/page.html`, `v2form.go` — timezone already
  settable/validated; no new setting.
- `controller/` (Python) — v2 tools are device-side only.

---

## 3. Data Flow

1. Person asks "what time is it?" → device captures audio → turn pipeline →
   `Runtime.Decide` (`runtime.go`, hearing model call with `rt.visible(cfg)`
   tools).
2. Model emits `llm.Call{Name:"get_time", Args:"{}"}` (args ignored).
3. `speakCalls` (:465) → `rt.exec(ctx, cfg, call)` (:675) → `getTime(cfg)`.
4. `cfg.Zone()` (`v2.go:127`) resolves the configured zone (bad zone → fixed
   spoken error, §2.1c). `rt.now()` (:88) = injected `Now` in tests,
   `time.Now()` in production.
5. Outcome `text:"It's 3:05 PM.", exact:"", log:"time", ok:true` returns.
6. `speakCalls` appends `text` (:484-486); `logTool` writes
   `{"tool":"get_time","ok":true,"summary":"time",…}` to `tool.log` (:1812).
7. `Decide` passes the joined text through `speakable` (redact + URL strip,
   :437) into `turn.Decision.Say` (:441) → spoken. `get_date` is identical
   with `log:"date"`.

Key structures (Rule 5): `llm.Call{Name, Args}`; `outcome{text, exact, log,
ok, end}` (:667); `llm.Tool{Name, Description, Parameters json.RawMessage}`
via `toolParams` (:792). No dict/tuple keys are introduced.

---

## 4. File Change Summary

| File | Change | Lines | Risk |
|---|---|---|---|
| `device/internal/v2/runtime/runtime.go` | exec cases, visible entries, 2 handlers + `spokenClock` | ≈ +45 | Low — additive, read-only |
| `device/internal/v2/runtime/runtime_test.go` | 9 new test funcs | ≈ +175 | Low |

---

## 5. Implementation Order

1. Add handlers + `spokenClock` (§2.1c). Verify: `go vet ./internal/v2/runtime/`
   clean (from `device/`).
2. Add `exec` cases (§2.1a) and `visible()` entries (§2.1b). Verify: build.
3. Add tests (§2.2). Run from `device/`:
   `go test ./internal/v2/runtime/ -run 'TestGetTime|TestGetDate|TestTimeTools|TestTimeAndDate|TestSiblingExact' -v`
   — paste full output (Rule 10), then the full package
   `go test ./internal/v2/runtime/`.
4. Pattern sweep (audit #6): `grep -rn "get_time\|get_date"
   device/internal/v2/runtime/ --exclude-dir=testdata` — expect hits only
   in `runtime.go` and `runtime_test.go`. (The `testdata/mutations/*.diff`
   deliverables from §7 also mention the tool names by design.)
5. Confirm the pre-existing guard still passes:
   `go test ./internal/v2/dav/ -run TestTZDataImportPresent -v`.

---

## 6. Acceptance Criteria

- [ ] `get_time` at fixed injected `2026-12-21T14:05:09Z`, zone
      `Europe/Berlin` → text `It's 3:05 PM.`, `exact==""`, `log=="time"`,
      `ok==true`, `err==nil`.
- [ ] Midnight/noon/`:00` table (`12 AM`, `12:30 AM`, `9 AM`, `12 PM`,
      `12:30 PM`, `11:59 PM`) passes in zone UTC.
- [ ] `get_date` at `2026-12-21T23:30Z`, zone `Europe/Berlin` → text
      `Today is Tuesday, December 22, 2026.`
- [ ] Zone `Nowhere/Special` → both tools return non-nil error with the
      fixed sentences of §2.1c, `ok==false`, `log=="failed"`, empty text;
      the zone name never appears in the error.
- [ ] Capture-once, both tools: a `Now` that changes per call still yields
      `get_time` and `get_date` output derived solely from the first value.
- [ ] Dual call `[get_time, get_date]` through `speakCalls` → spoken string
      is both sentences joined by `\n`; `end==false`.
- [ ] Both tools present exactly once in `visible()` for default cfg,
      `MemoryOn=false`, SMS/VoIP-ready cfg, and `V2.MemorySearch=false`
      cfg; parameters contain no `required`.
- [ ] Extra/malformed args (`{"zone":…}`) do not change the answer.
- [ ] Full `runtime` package tests pass; `TestTZDataImportPresent` passes.

---

## 7. Acceptance rows (SPEC-47)

Registered 2026-12-21. Mutation diffs to be committed under
`device/internal/v2/runtime/testdata/mutations/` at implementation time.

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | `get_time` speaks the injected now converted into the configured zone | `runtime_test.go::TestGetTimeUsesInjectedNowInZone` | `testdata/mutations/R-1.diff` — handler uses `time.Now()`/`UTC` instead of `rt.now().In(loc)` | 2026-12-21 |
| R-2 | Midnight/noon are 12, `:00` omits minutes | `runtime_test.go::TestGetTimeMidnightNoonAndHour` | `testdata/mutations/R-2.diff` — drop the `h==0→12` fix (or the `:00` branch) | 2026-12-21 |
| R-3 | `get_date` speaks full weekday/month names for the zoned date | `runtime_test.go::TestGetDateSpeaksDayInZone` | `testdata/mutations/R-3.diff` — format `2006-01-02` instead of weekday/month names | 2026-12-21 |
| R-4 | Bad zone fails closed with a fixed, secret-free sentence | `runtime_test.go::TestTimeToolsBadZoneFailsClosed` | `testdata/mutations/R-4.diff` — fall back to `time.Local` on `Zone()` error | 2026-12-21 |
| R-5 | Each handler captures `rt.now()` exactly once (get_time half) | `runtime_test.go::TestGetTimeCapturesNowOnce` | `testdata/mutations/R-5.diff` — re-read `rt.now()` per field in `get_time` | 2026-12-21 |
| R-5b | `get_date` captures `rt.now()` exactly once (audit #2) | `runtime_test.go::TestGetDateCapturesNowOnce` | `testdata/mutations/R-5b.diff` — re-read `rt.now()` per field in `get_date` (rev 1's mutation survived all rev-1 tests, speaking e.g. "Monday, December 22, 2026") | 2026-12-21 |
| R-6 | A combined time+date turn speaks both answers | `runtime_test.go::TestTimeAndDateTogetherSpeakBoth` | `testdata/mutations/R-6.diff` — set `exact` on `get_time` outcome | 2026-12-21 |
| R-7 | Both tools are always visible exactly once, no required params, in each of the four tested configurations (default, `MemoryOn=false`, SMS/VoIP-ready, `V2.MemorySearch=false`) | `runtime_test.go::TestTimeToolsVisibleUnconditionally` | `testdata/mutations/R-7.diff` — gate entries behind `cfg.MemoryOn` (also: gate behind `cfg.V2.MemorySearch` alone — the noSearch config kills it; duplicate one entry — counted assertion kills it) | 2026-12-21 |
| R-8 | Known limitation pinned, not fixed: a sibling tool's `exact` in the same turn discards the time/date text (audit #4). R-8 is NOT a mutation of the implementation under test: `testdata/mutations/R-8.diff` is the hypothetical fix (the house `speakCalls` contract repaired), and the registered mutation is "apply it and observe `TestSiblingExactDiscardsTimeText` FAIL" — the node characterises the limitation, it does not guarantee it | `runtime_test.go::TestSiblingExactDiscardsTimeText` (characterisation: asserts the house behavior, §0) | `testdata/mutations/R-8.diff` — return-side fix: rewrite the `:491-493` return in `speakCalls` to prefer `strings.Join(texts, "\n")` joined with `lastExact`. Only the return-side mutation is live: a collection-side join (appending `exact` to `texts` at `:480-483`) is inert because `:491-493` discards `texts` whenever `lastExact != ""`, and the empty-book sibling's `text == exact` (`"No reminders."`, :1683) makes the appended value identical — audit round 3 #1. The registered mutation must FAIL this characterisation node | 2026-12-21 |

---

## 8. Edge Cases

| Case | Expected behavior |
|---|---|
| Midnight `00:00` / noon `12:00` | `12 AM` / `12 PM` (R-2) |
| Minutes are `:00` | Minutes omitted (`9 AM.`); seconds never spoken (R-2) |
| Date line just after midnight in zone | Zoned date used (`In(loc)`), e.g. 23:30Z → next day in Berlin (R-3) |
| DST spring-forward (2:00→3:00 skipped) | Converting an *instant* to local is always well-defined; e.g. `2026-03-08T10:30Z` in `America/Los_Angeles` is 3:30 AM PDT → `It's 3:30 AM.` No ambiguous local time can arise because we never construct a local time. |
| Configured zone unknown (`Zone()` errors) | Fail closed, fixed spoken sentence, `log:"failed"` (R-4) — deliberate deviation from `list_events` fallback (§0) |
| Model passes junk/missing args | Args never read; answer unchanged (§6) |
| Model calls both tools in one turn | Both sentences spoken, joined `\n` — requires text-only outcomes (R-6) |
| A *sibling* tool (e.g. `list_reminders` on an empty book) sets `exact` in the same turn | House `speakCalls` behavior: that `exact` wins and collected time/date text is discarded (§0, R-8). Accepted limitation, not fixed here |
| Two calls straddle local midnight | Each tool reads its own `now()`, so `get_time` may say 11:59 PM (day 1) while `get_date` says day 2. Window is the milliseconds between two `exec` calls in `speakCalls`; each answer is true at its own read instant. **Accepted.** (Single-capture per call is still guaranteed, R-5 and R-5b.) |
| Error after a successful call in same turn | `speakCalls` returns the error immediately, discarding earlier texts (:467-470) — inherent house behavior, not changed here |
| Turn cancelled (barge-in) before the call | `speakCalls` loop-top break (:458) — tool never runs |
| `Now` nil (production) | `time.Now()` device clock (:92); device clock sync is `clock.RunBootSync`'s job (§0), out of scope |
| Model answers without calling the tool | Possible — routing is by `Description` wording (§2.1b), not deterministic. Mitigation accepted; **no** system-prompt clock in this spec (out of scope, §1). Follow-up if the PM wants belt-and-braces. |
| Legacy config with no `timezone` key | Outcome is `time.Local` either way (`v2.go:129`), but the mechanism differs: a file with **no `v2` block** keeps `Defaults()`' `"Local"` (`v2.go:91`); a file **with a `v2` block lacking `timezone`** has `V2` replaced wholesale (`file.go:221-223`) so `Timezone == ""`. Both route to `time.Local` in `Zone()` — same answers, different path |

---

## 9. ARCHITECTURE.md Updates Required

None. No `ARCHITECTURE.md` exists in the repo (searched 2026-12-21), and no
architecture boundary moves: `runtime` still owns tools, `opendotcfg` still
owns `Zone()`. If a tool catalogue is later documented, add `get_time` /
`get_date` there — not in this change.

## 10. Self-Audit (Steel-Framed Spec Writer Rule 9)

1. Every code sample traced against source? Yes — `exec`/`visible` insertion
   points, `outcome` fields, `speakCalls` exact/text rule, `Zone()`
   signature, and `toolParams(nil, nil)` form all read at the cited lines;
   weekday names computed, not assumed.
2. All exception types handled? The only error source is `cfg.Zone()` →
   `LoadLocation`; handled with a fixed sentence (never interpolated).
   Panics do **not** reliably funnel through `exec`'s recover (:676-682):
   the recover calls `logTool`, which calls `rt.now()` (:1812), so a
   panicking `Now` re-panics inside the deferred call (§2.1c — pre-existing
   house defect, identical for every tool; no §2.2 test relies on it). No
   other throws exist in the sampled code (`fmt.Sprintf`, `In` do not fail).
3. Key structures verified, not assumed? `llm.Call`, `outcome`,
   `llm.Tool.Parameters` shapes read at :667, :675, :752, :792.
4. Data flow traced end-to-end? §3, function names and line refs included.
5. Would an implementer following this exactly produce working code? Yes —
   samples are complete functions with placement anchors; the two
   judgment calls (fail-closed zone, text-only outcomes) are stated with
   reasons and pinned by tests R-4/R-6.
Rev 2 additionally: every rev-1 finding re-checked against source before
editing (panic path `exec:676` → `logTool:1812` → `now()`; wholesale `V2`
replace at `file.go:221-223`; CI list at `emos-checks.yml:127`).
Rev 3 additionally: every rev-2 finding re-checked (`gofmt -d` on the
extracted §2.2 block — two one-liner hunks; 11 `v2/*` package dirs vs the
`:127` list; empty-book `exact` at `runtime.go:1683` via `remindList`
:1672; `V2.MemorySearch` default `true` at `v2.go:88`).
Rev 4 additionally: the inert-mutation mechanism re-traced — `speakCalls`
collection (`:480-486`) vs return (`:488-494`), sibling `text == exact` at
`:1683`, and the `llm` import at `runtime_test.go:22`.
