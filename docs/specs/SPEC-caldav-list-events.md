# SPEC: CalDAV list_events — make the calendar query return the person's events

**Date:** 2026-12-20
**Author:** Supervisor
**Status:** Draft — for implementation (rev 10, audit rounds 1-9 folded in)
**Depends on:** `docs/specs/SPEC-caldav-collection-resolve.md` (shipped, v0.1.10)
**Target branch:** main

---

## DISCOVERY

- Read `device/internal/v2/dav/dav.go`:
  - `ListEvents(ctx, start, end)` :228-251 — sends ONE `REPORT` to `c.Base`
    with the **plain** body (no `<c:filter>`, no time-range) via
    `c.do(ctx, "REPORT", c.Base, body)` :236. `do()` :906 **never sets a Depth
    header** (only `propfind` :329 sets `Depth`; and it is `Discover` :134 and
    `propfind` :338 — `do()` has none).
  - `ListEvents` also filters client-side :242-248:
    `if e.Start.Before(end) && e.End.After(start)`.
  - `parseEvents(s)` :966-1007 — splits on `BEGIN:VEVENT`; `unfold(b)`;
    `splitProp(ln)` returns the key with params cut (`DTSTART;TZID=X:…` →
    key `DTSTART`, value `20261219T230000` — the TZID is **discarded**);
    `case "DTSTART": e.Start, _ = parseICSTime(v)` :993; keeps the event only
    when `e.Title != "" && !e.Start.IsZero()` :1004.
  - `parseICSTime(v)` :1059-1065 — accepts ONLY `20060102T150405Z` and
    `20060102`; a floating `20261219T230000` errors and is zero.
  - `unfold(s)` :1011-1031 — decodes `&#13;`, unfolds, splits `\n`. It does
    NOT stop at `END:VEVENT`.
  - `splitProp(ln)` :1033-1055 — cuts the key at the first `;` (params lost).
  - `Event` :40-50 has a `TZ string` field, set only by `PutEvent` :262.
  - No `time/tzdata` import anywhere in `device/`; `opendotcfg.File.Zone()`
    (v2.go:127) is the configured zone. The Dot has **no zoneinfo**: `/data/misc/zoneinfo`
    is empty and `/usr/share/zoneinfo` absent; `date` → GMT, no `TZ`.
- **Live evidence (the Dot's own account, 2026-12-20, the event made on the
  iPhone at 06:51 UTC):**
  - Plain body, no Depth → 207, 67 bytes `<multistatus xmlns='DAV:'/>` —
    **0 events**. That is what the Dot sends today (`tool.log`
    `list_events ok:true summary:none ms:1158`).
  - Plain body + `Depth: 1` → **500**.
  - `<c:filter>` with a VEVENT `<c:time-range>` + **`Depth: 1`** → **207,
    3892 bytes, 1 VEVENT**.
  - Same filter, no Depth or Depth 0 → 207 67 bytes 0; Depth 1 with no
    filter → 500.
  - **The server matches the true instant.** `time-range
    20261220T000000Z..20261221T000000Z` → 1 event; `20261219T220000Z..
    20261219T235959Z` (the shifted/floating window) → **0 events**.
  - The event: `DTSTART;TZID=America/Los_Angeles:20261219T230000`,
    `DTEND;TZID=America/Los_Angeles:20261220T000000`,
    `SUMMARY:Tattoo butterfly ` (trailing space), `UID:…`. Its true instant
    is **2026-12-20T07:00:00Z**.
  - The response is CDATA-wrapped, CRLF lines, and contains a `BEGIN:VTIMEZONE`
    block with **17 more `DTSTART` lines** after `END:VEVENT`.
  - Artifacts: `/tmp/raw_response.xml`, `/tmp/live_caldata.txt`.
- **Architecture owner:** `dav` owns the ICS parse and the REPORT;
  `runtime.listEvents` :1577 formats `ev.Start.In(loc)` where `loc` is
  `cfg.Zone()` (GMT on the Dot).

---

## 1. Overview

**Problem.** `list_events` returns `ok:true` and `"Nothing on then."` on a
calendar that has an event. Three independent causes, all verified live:

1. **The query asks for nothing.** `ListEvents` sends a calendar-query with
   no filter and no `Depth`; iCloud answers an empty multistatus.
2. **The parser drops the event.** `parseICSTime` rejects a floating
   (`TZID=`) time, so `e.Start` is zero and the event is filtered out.
3. **The parse loses the zone.** Even with a floating parse, reading
   `20261219T230000` as UTC gives **23:00Z** instead of the true **07:00Z** —
   outside the client's range check :246 and outside the server's own
   time-range match (measured). **The event is still dropped.**

**Solution (rev 2).** Parse the TZID properly, not as UTC:

1. `ListEvents` sends a `<c:filter>` time-range from `start`/`end` (UTC) and
   `Depth: 1`.
2. `splitProp` also returns the parameters; `parseEvents` reads the `TZID`
   param and `parseICSTime` uses `time.ParseInLocation` with that zone.
3. Import `time/tzdata` into the `dav` package so the zone names resolve on
   the device (no zoneinfo there). ~400 KB.
4. `parseEvents` stops at `END:VEVENT`.

| In scope | Out of scope |
|---|---|
| `ListEvents` filter + `Depth: 1` | `PutEvent`/`DeleteEvent` |
| TZID-aware time parse + `time/tzdata` | the CardDAV `REPORT` path |
| `parseEvents` stop at `END:VEVENT` | the VTIMEZONE block parse |
| tests for the four | a timezone database on disk |

---

## 2. Changes by File

### 2.1 `device/internal/v2/dav/dav.go`

**a. Imports — embed the zone database.**

```go
import (
	...
	"time"
	_ "time/tzdata"
)
```

**b. `ListEvents` :228-251 — filter + `Depth: 1`.**

```go
	q := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="` +
		start.UTC().Format("20060102T150405Z") + `" end="` + end.UTC().Format("20060102T150405Z") + `"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	raw, err := c.doDepth(ctx, "REPORT", c.Base, []byte(q), "1")
```

**c. `doDepth` — a Depth-carrying twin of `do` :906.**

`do` is shared with the CardDAV REPORT :188 and PUT/DELETE :223/:278/:290;
do not give it a blanket Depth. Add:

```go
func (c *Client) do(ctx context.Context, method, urlStr string, body []byte) ([]byte, error) {
	return c.doDepth(ctx, method, urlStr, body, "")
}

func (c *Client) doDepth(ctx context.Context, method, urlStr string, body []byte, depth string) ([]byte, error) {
	// ...the existing do() body, plus:
	if depth != "" {
		req.Header.Set("Depth", depth)
	}
}
```

**d. `splitProp` :1033 — return the params too.**

Change the signature to `splitProp(line string) (key string, params map[string]string, value string, ok bool)`:
cut `line` at the first `:` (unchanged), then split the left part on `;`,
take the first token as the key and each `NAME=VALUE` after it into
`params`. **Upper-case the key and the param NAMES only; keep the param
VALUES verbatim.** The existing `strings.ToUpper(line[:i])` :1042 upper-cases
the whole left part — do not reuse it on `;TZID=America/Los_Angeles`
(`LoadLocation` is case-sensitive and `AMERICA/LOS_ANGELES` fails, falling
back to UTC and re-opening the CRITICAL). The dot-strip on the key stays.
Update both call sites (`parseCards` :944 and `parseEvents` :981).

**e. `parseICSTime` :1059 — take a location.**

```go
func parseICSTime(v string, loc *time.Location) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("20060102T150405Z", v); err == nil {
		return t, nil // absolute: the Z form
	}
	if loc == nil {
		loc = time.UTC // required: ParseInLocation panics on a nil *Location
	}
	if t, err := time.ParseInLocation("20060102T150405", v, loc); err == nil {
		return t, nil // floating with TZID (or UTC when no TZID)
	}
	return time.ParseInLocation("20060102", v, loc)
}
```

**f. `parseEvents` :966 — break at `END:VEVENT`, pass the TZID zone.**

`parseEvents(s string)` keeps its signature. A package helper resolves the
zone from the params:

```go
func zoneOf(params map[string]string) *time.Location {
	if tz := params["TZID"]; tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}
```

**Two passes over the VEVENT's lines (rev 5; rev 6 fixes pass 1 + the alarm mask).**
A `DTEND` with no TZID of its
own is a *floating* time, and RFC 5545 §3.6.1 requires the event's
`DTEND` to be "specified as a date with local time if and only if the
`DTSTART` property is also specified as a date with local time" — i.e. a
floating `DTEND` is in the **event's** zone (the DTSTART zone), NOT UTC. And
a single pass cannot honor that: iCloud lists `DTEND` **before** `DTSTART`
(alphabetical, verified in `/tmp/raw_response.xml`), so the DTSTART zone is
not yet known when the DTEND line is read.

So `parseEvents` makes **two passes** over the unfold()ed lines of one
VEVENT block:

- Pass 1: find the **event's** `DTSTART` and resolve its zone
  (`loc = zoneOf(dtstartParams)`). Record the DTSTART value + params; do not
  parse DTEND yet.
  **Pass 1 must SKIP an alarm's lines and KEEP SCANNING — it must not stop at
  `BEGIN:VALARM` (rev 6).** RFC 5545 does not order properties: a VALARM may
  precede the event's DTSTART. Breaking at `BEGIN:VALARM` there leaves
  `evTZID == ""` (→ `evLoc = UTC`), and pass 2 then parses the DTSTART with
  UTC, **ignoring the DTSTART's own TZID** — an 8-hour error for
  America/Los_Angeles that drops the event from its own time range. This was
  a regression introduced in rev 5; rev 6 restores round 2's correct output.
- Pass 2: parse `DTSTART` with `loc`, then parse `DTEND` with
  **`dtendParams["TZID"]` if present, else `loc`** — never UTC for a
  floating DTEND inside a zoned event.

**Alarm state is a pre-pass mask, not a boolean (rev 6).** A boolean
`inAlarm` never clears on an **unterminated** `VALARM` (a truncated body or a
producer bug), so every event-level field after it is silently dropped — the
event's own `DTEND` is swallowed and `ListEvents` then fabricates
`Start+1h`. A **depth counter alone does not fix this** (the depth stays
> 0 after an unclosed alarm — verified in a sandbox, P11 still fails). Instead
classify the lines once, before both passes, with a nesting-aware pairing of
`BEGIN:VALARM` / `END:VALARM`:

- `anyAlarm[i]` — line `i` is inside *any* VALARM, matched or not (so
  `TRIGGER` is still read from inside an alarm, terminated or not).
- `alarmGate[i]` — line `i` is inside a **terminated** VALARM (a
  `BEGIN:VALARM` with a matching `END:VALARM` before `END:VEVENT`).
  **Rev 7: `alarmGate` blocks ONLY `DTEND`.** Every other event-level field
  is blocked on `anyAlarm` (see (h)). Rev 6 used `alarmGate` as the whole
  event-level gate, which left an **unterminated** alarm's own
  `SUMMARY`/`LOCATION`/`DTSTART` leaking into the event (BUG #4, round 6) —
  §8 line 504 forbids that without qualification, and rev 5's boolean did
  block it. An unterminated VALARM still does not set `alarmGate`, so it
  cannot swallow the event's `DTEND` (R-10). **Rev 7 correction:** the
  nested-VALARM no-leak (R-11) is done by `anyAlarm`, NOT by the
  nesting-aware pairing — after the rev-7 split every event-level field
  except `DTEND` is gated on `anyAlarm`, so the pairing is observable
  **only** through a `DTEND` that lands inside a terminated alarm. On a
  well-formed nested alarm (2 BEGIN, 2 END) LIFO (shipped) and FIFO pairing
  produce the *same* gate set (the whole block), so those two are NOT
  distinguishable there; they differ only on a malformed (unpaired) alarm.
  **Rev 9:** first-`END` and last-`END` pairing ARE distinguishable on a
  well-formed nested alarm — first-`END` by R-13, last-`END` by R-14 (the S1
  `DTEND` between the two `BEGIN:VALARM`s). See §8 "gate pairing".

```go
	lines := unfold(b)
	anyAlarm, alarmGate := alarmMask(lines)

	// Pass 1: resolve the EVENT zone from the event's own DTSTART
	// (never from an alarm's DTSTART). A DTSTART inside a VALARM is
	// skipped, but the scan CONTINUES: the event may put its DTSTART
	// after the VALARM (rev 6).
	// Rev 7: pass 1 keeps `alarmGate` ONLY — do NOT add `anyAlarm` here
	// (a known gap, recorded in §8).
	var evTZID string
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "END:VEVENT") {
			break
		}
		if alarmGate[i] {
			continue
		}
		k, params, _, ok := splitProp(ln)
		if ok && k == "DTSTART" {
			evTZID = params["TZID"]
			break
		}
	}
	evLoc := zoneOf(map[string]string{"TZID": evTZID}) // UTC when evTZID == ""

	// Pass 2: read the fields. A DTEND with no TZID inherits evLoc.
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "END:VEVENT") {
			break
		}
		if strings.HasPrefix(ln, "BEGIN:VALARM") || strings.HasPrefix(ln, "END:VALARM") {
			continue
		}
		k, params, v, ok := splitProp(ln)
		if !ok {
			continue
		}
		if k == "TRIGGER" {
			if anyAlarm[i] {
				e.Alarm = parseTrigger(v)
			}
			continue
		}
		if alarmGate[i] {
			continue // a TERMINATED alarm's SUMMARY/DTSTART/... must not touch the event
		}
		if anyAlarm[i] && k != "DTEND" {
			continue // an UNTERMINATED alarm is contaminated: only the event's DTEND escapes (rev 7)
		}
		switch k {
		case "DTSTART":
			e.Start, _ = parseICSTime(v, evLoc)
			e.TZ = evTZID
		case "DTEND":
			tz := params["TZID"]
			if tz == "" {
				tz = evTZID // floating DTEND -> the event's zone (RFC 5545 3.6.1)
			}
			e.End, _ = parseICSTime(v, zoneOf(map[string]string{"TZID": tz}))
		...
		}
	}
```

```go
// alarmMask classifies each unfolded line of one VEVENT block.
// any[i] is true inside any VALARM (matched or not); gate[i] is true only
// inside a VALARM properly closed by an END:VALARM. An unterminated VALARM
// does not set gate, so it cannot swallow the event's own DTEND (rev 6).
func alarmMask(lines []string) (any, gate []bool) {
	any = make([]bool, len(lines))
	gate = make([]bool, len(lines))
	var open []int
	limit := len(lines)
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "END:VEVENT") {
			limit = i
			break
		}
		if strings.HasPrefix(ln, "BEGIN:VALARM") {
			open = append(open, i)
			any[i] = true
			continue
		}
		if strings.HasPrefix(ln, "END:VALARM") {
			any[i] = true
			if len(open) > 0 {
				bi := open[len(open)-1]
				open = open[:len(open)-1]
				for j := bi; j <= i; j++ {
					gate[j] = true
					any[j] = true
				}
			}
			continue
		}
		if len(open) > 0 {
			any[i] = true
		}
	}
	for _, bi := range open {
		for j := bi; j < limit; j++ {
			any[j] = true
		}
	}
	return any, gate
}
```

`zoneOf` keeps its current signature and its UTC fallback for an empty or
unknown TZID. A DTEND with its own `TZID` still wins; only a floating one
inherits `evTZID`.

Because a well-formed `DTEND` is now the true instant, the `End<=Start` clear
in `ListEvents` becomes a **true invariant repair, not a fabrication**: it
should only fire for a malformed event. It stays as an invariant guard (see
(i) below).

No caller changes: `parseEvents(string(raw))` :240 stays as it is.

**g. `Event.TZ`.**

Set `e.TZ` from the **event's** DTSTART `TZID` (not from a VALARM's), inside
pass 2's `case "DTSTART"` and only when both alarm gates are false — i.e. the
line is reached only past `if alarmGate[i]` and `if anyAlarm[i] && k !=
"DTEND"` (rev 7). It has no reader today; it makes the JSON cache
self-describing.

**h. the alarm gate must guard every event-level field (rev 5; mask in rev 6).**

`inAlarm` today guards only `TRIGGER`. But a `VALARM` is a sub-component of
the VEVENT in the same `unfold` stream, and its properties land on the event
struct:

- RFC 5545 §3.6.6 makes an EMAIL alarm carry `SUMMARY` (the message subject).
  An alarm's `SUMMARY` currently **overwrites the event's `Title`**
  (confirmed: event `SUMMARY:Dentist` + alarm `SUMMARY:Alarm subject line`
  → `Title = "Alarm subject line"`). This is a real, legal shape.
- A `DTSTART` inside a VALARM (some producers emit one) overwrites the
  event's `Start` and its `TZ` (the new `e.TZ` assignment). Confirmed:
  Start becomes the alarm time.

Fix: in pass 2, `if alarmGate[i] { continue }` before the field `switch`
(keep the `TRIGGER` handling inside the alarm, gated on `anyAlarm[i]`). Only
`UID`, `SUMMARY`, `LOCATION`, `DTSTART`, `DTEND`, `X-OPENDOT-ORIGIN` are
event-level; an event must not read them from inside a VALARM.
`Event.Alarm` (from `TRIGGER`) still comes from the alarm.

Rev 6: `inAlarm` becomes the per-line mask from `alarmMask` (see (f)). A
boolean `inAlarm` stays true after an unterminated `VALARM` and drops the
event's own `DTEND`; a nested `VALARM` clears it early and leaks the inner
`SUMMARY`. The mask's `alarmGate[i]` (inside a TERMINATED VALARM) is the
event-level gate; `anyAlarm[i]` (inside any VALARM) allows `TRIGGER`.

**Rev 7 — the gate is TWO checks, not one.** Rev 6's single `alarmGate`
check lets an **unterminated** VALARM's own event-level properties through
(round-6 BUG #4). Reproduced by the Supervisor (scratch/verify_rev7a.py):

    unterminated VALARM with SUMMARY  -> Title = "Leaked alarm subject"
    unterminated VALARM with LOCATION -> Location = "Leaked alarm loc"
    unterminated VALARM with DTSTART  -> Start = 09:00:00Z (want 10:00:00Z)

An alarm's `SUMMARY`/`DTSTART` landing on the event is exactly the defect (h)
exists to stop, and §8's `VALARM SUMMARY / DTSTART` row states it without
qualification — so rev 6 regressed rev 5's confirmed-correct `inAlarm`
behaviour for the unclosed case. Rev 5 got it right but swallowed the event
`DTEND`; rev 6 fixed the `DTEND` and lost the exclusion. Rev 7 keeps both by
**splitting the gate**:

- `alarmGate[i]` (terminated VALARM) gates **everything** — including `DTEND`.
- `anyAlarm[i] && k != "DTEND"` gates the rest of a **contaminated**
  (unterminated) alarm. Only the event's `DTEND` escapes an unclosed alarm —
  the one property R-10 requires, because a truncated body has no way to tell
  the alarm's own `DTEND` from the event's.

So the switch is: `TRIGGER` (anyAlarm) → `alarmGate` (continue) → `anyAlarm &&
k != "DTEND"` (continue) → field switch. Validated in a sandbox
(scratch/verify_rev7h.py): whole `dav` suite green, R-8/R-9/R-10/R-11 green,
and dropping the new suppression kills R-12 (`TestParseEventsUnterminatedValarmNoLeak`).

**Recorded trade-off (rev 7).** Under this rule an event-level property that
follows an unclosed `VALARM` is dropped (the event may even yield 0 events if
its `SUMMARY`/`DTSTART` come after it — measured: `n=0`). A truncated body
cannot be parsed precisely; picking "the alarm is the intruder, the DTEND is
the event's" is the choice that preserves R-10 and blocks the leak. The
alternative (gate pass 1 on `anyAlarm` too) was tested and is **not
observable**: with pass 1 untouched, an unclosed alarm's `DTSTART;TZID=…`
before the event's own `DTSTART` DID set the event zone
(`TZ="America/Los_Angeles"`, scratch/verify_rev7b.py), but adding `anyAlarm`
to pass 1 changes no test outcome in this package — and it makes the R-9
fixture (DTSTART after a VALARM) depend on the ordering. **Rev 7 leaves pass 1
unchanged** (`alarmGate` only) and records the pass-1 TZID exposure as
a known gap in §8 rather than fixing it blind.

**i. `ListEvents`' `End<=Start` clear (rev 5).**

The clear `if !e.End.IsZero() && !e.End.After(e.Start) { e.End = time.Time{} }`
stays as an **invariant repair** for a malformed event, but it must no longer
be load-bearing: once (f) lands, a well-formed floating DTEND parses to its
true instant and the clear does not fire. Do NOT rely on it to "fix" a zone
mismatch — that was the round-2 fabrication (Start+1h invented for a valid
event). The regression test must use a **2-hour** event so `Start+1h` cannot
pass by accident (see §7 R-7).

### 2.2 `device/internal/v2/dav/dav_test.go`

New test block only; existing tests untouched. **Rev 7 exception:** R-8's
existing `TestParseEventsAlarmDoesNotOverwriteEvent` (:1351) and R-11's
`TestParseEventsNestedValarm` (:1467) are EDITED (strengthened), not merely
kept — see below. No other test in the file changes.

**Rev 7 edits to `dav_test.go`:**

1. `TestParseEventsAlarmDoesNotOverwriteEvent` (:1351) — add
   `DTEND:19700101T010000Z\r\n` inside the VALARM (after its
   `DTSTART:19700101T000000Z`) and assert the event's End survives:

   ```go
   if want := time.Date(2026, 12, 19, 19, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
       t.Fatalf("End = %v, want %v (alarm DTEND must not overwrite)", evs[0].End, want)
   }
   ```

   This is what keeps R-8's registered mutation ("drop the `alarmGate` mask")
   killable once `alarmGate` gates only `DTEND`.

2. `TestParseEventsNestedValarm` (:1467) — three changes:
   a. Fixture: put `X-OPENDOT-ORIGIN:Mid origin\r\n` right after
      `SUMMARY:Mid alarm\r\n` in the mid-alarm region (between the inner
      `END:VALARM` and the outer one).
   b. New assertion (the gate-retention probe):

      ```go
      if evs[0].Origin != "" {
          t.Fatalf("Origin = %q, want %q (the inner END:VALARM must not clear the gate early)", evs[0].Origin, "")
      }
      ```

   c. Re-word the End assertion's message to
      `"(the gate must be RELEASED after the outer END:VALARM)"` — the `DTEND`
      follows the OUTER `END:VALARM`, so the assertion measures release, not
      retention.
   d. Re-word the doc comment (:1461-1466): drop the claim that "a flat depth
      counter ... clears the gate at the inner END and leaks \"Mid alarm\"" —
      it is FALSE (a depth counter stays 1 at the inner END). Name only the
      mutants the test really kills: the rev-5 boolean gate, and the
      pop-all-opens / mismatched-pairing shape.

3. NEW `TestParseEventsUnterminatedValarmNoLeak` (R-12) — the R-10 fixture
   plus the alarm's own event-level properties, asserting they do NOT land on
   the event:

   ```go
   func TestParseEventsUnterminatedValarmNoLeak(t *testing.T) {
       raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Outer\r\n" +
           "DTSTART:20260101T100000Z\r\n" +
           "BEGIN:VALARM\r\nSUMMARY:Leaked alarm subject\r\n" +
           "LOCATION:Leaked alarm loc\r\n" +
           "DTSTART:20260101T090000Z\r\nTRIGGER:-PT15M\r\n" +
           "DTEND:20260101T120000Z\r\nEND:VEVENT\r\n"
       evs := parseEvents(raw)
       if len(evs) != 1 {
           t.Fatalf("events = %+v", evs)
       }
       if evs[0].Title != "Outer" {
           t.Fatalf("Title = %q, want %q (unterminated VALARM SUMMARY must not leak)", evs[0].Title, "Outer")
       }
       if evs[0].Location != "" {
           t.Fatalf("Location = %q, want %q (unterminated VALARM LOCATION must not leak)", evs[0].Location, "")
       }
       if want := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
           t.Fatalf("Start = %v, want %v (unterminated VALARM DTSTART must not leak)", evs[0].Start, want)
       }
       if want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
           t.Fatalf("End = %v, want %v (R-10: DTEND still parses)", evs[0].End, want)
       }
   }
   ```

   Red on rev 6, green with the rev-7 suppression. **Do NOT add a pass-1
   `anyAlarm` probe test** (§8 records that as a known gap).

**Rev 8/9 additions to `dav_test.go`:**

4. NEW `TestParseEventsMidAlarmDTEND` (R-13) — a nested alarm whose `DTEND`
   sits **after the inner `END:VALARM`** and is the block's **last**
   `DTEND`; asserts `End.IsZero()`:

   ```go
   func TestParseEventsMidAlarmDTEND(t *testing.T) {
       raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Outer\r\n" +
           "DTSTART:20260101T100000Z\r\n" +
           "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\n" +
           "BEGIN:VALARM\r\nSUMMARY:Inner\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\n" +
           "DTEND:20260101T235959Z\r\nEND:VALARM\r\n" +
           "END:VEVENT\r\n"
       evs := parseEvents(raw)
       if len(evs) != 1 {
           t.Fatalf("events = %+v", evs)
       }
       if evs[0].Title != "Outer" {
           t.Fatalf("Title = %q, want %q", evs[0].Title, "Outer")
       }
       if !evs[0].End.IsZero() {
           t.Fatalf("End = %v, want zero time (a DTEND inside a terminated VALARM must not become the event End)", evs[0].End)
       }
   }
   ```

5. NEW `TestParseEventsAlarmDTENDBeforeNestedValarm` (R-14, rev 9) — the
   S1 shape: the same nested alarm, but the `DTEND` is **between the two
   `BEGIN:VALARM`s**, asserting `End.IsZero()`. This is the fixture that
   kills the last-`BEGIN`..last-`END` pairing (R-13 does NOT — see §8 "gate
   pairing"):

   ```go
   func TestParseEventsAlarmDTENDBeforeNestedValarm(t *testing.T) {
       raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Outer\r\n" +
           "DTSTART:20260101T100000Z\r\n" +
           "BEGIN:VALARM\r\nACTION:DISPLAY\r\nDTEND:20260101T235959Z\r\n" +
           "BEGIN:VALARM\r\nSUMMARY:Inner\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\n" +
           "END:VALARM\r\nEND:VEVENT\r\n"
       evs := parseEvents(raw)
       if len(evs) != 1 {
           t.Fatalf("events = %+v", evs)
       }
       if evs[0].Title != "Outer" {
           t.Fatalf("Title = %q, want %q", evs[0].Title, "Outer")
       }
       if !evs[0].End.IsZero() {
           t.Fatalf("End = %v, want zero time (a DTEND inside the outer VALARM must not become the event End)", evs[0].End)
       }
   }
   ```

   Green on the shipped LIFO tree; red under a last-`END` pairing. Do NOT
   add a FIFO fixture that asserts `End` — FIFO differs from LIFO only on an
   unpaired alarm, where the shipped tree already fails such an assertion
   (§8 "gate pairing").

### Files NOT changed

- `device/internal/v2/dav/dav.go` `SearchContacts` :179 — uses `do()` with
  no Depth; that is correct for the CardDAV addressbook-query and must not
  change. `Discover` :134 and `propfind` :338 are the only Depth setters.
- `PutEvent` :254, `DeleteEvent` :283 — write paths.
- `device/internal/v2/runtime/runtime.go` — it reads `[]dav.Event`; `Start`
  is still a `time.Time` instant, now the correct one.
- `device/cmd/v2wire.go` `listEvents` :154 — passes `start`/`end` through
  and its cache fallback :173 re-filters `e.Start.Before(end) && e.End.After(start)`
  on the same instants; it becomes correct once the parse returns the true
  instant. No edit.

---

## 3. Data Flow

`list_events` → `v2wire.listEvents` → `calClient` → `CalendarCollection` →
`c.ListEvents(ctx, start, end)`:
1. Filter body with `start`/`end` in UTC; `doDepth(..., "1")` → 207,
   `calendar-data` CDATA/CRLF.
2. `parseEvents(loc)`: split `BEGIN:VEVENT` → `unfold` → `splitProp` (key,
   params, value) → `zoneOf(TZID)` → `parseICSTime(v, loc)` →
   `2026-12-20T07:00:00Z` → break at `END:VEVENT`.
3. Client range check :246 compares the true instant → kept.
4. `writeJSON` cache; `runtime` formats `ev.Start.In(cfg.Zone())` → GMT
   07:00 on the Dot.

---

## 4. File Change Summary

| File | Change | Lines (est.) | Risk |
|---|---|---|---|
| `device/internal/v2/dav/dav.go` | filter+Depth, doDepth, splitProp params, TZID parse, tzdata, END:VEVENT | ~80 | medium |
| `device/internal/v2/dav/dav_test.go` | new tests | ~150 | low |

Binary grows ~400 KB with `time/tzdata` (host build measured: 2,552,922 →
2,967,170 bytes).

---

## 5. Implementation Order

1. `time/tzdata` import.
2. `splitProp` params + both call sites.
3. `parseICSTime(v, loc)` + `zoneOf`; `parseEvents` break at `END:VEVENT`.
4. `doDepth` + the `ListEvents` filter body and `Depth: 1`.
5. Tests — including `TestTZDataImportPresent` (R-5, the source scan via
   `go/build` `MatchFile` with GOOS=android/GOARCH=arm/BuildTags=[server]).
   Rev 6 adds R-9 (`TestParseEventsDtstartAfterValarm`), R-10
   (`TestParseEventsUnterminatedValarm`) and R-11
   (`TestParseEventsNestedValarm`).
   Rev 7 strengthens R-8 (an alarm `DTEND` probe + `End` assertion) and R-11
   (an `X-OPENDOT-ORIGIN:Mid origin` probe in the mid-alarm region, asserting
   `Origin == ""`), and adds R-12
   (`TestParseEventsUnterminatedValarmNoLeak`).
   Rev 8 adds R-13 (`TestParseEventsMidAlarmDTEND`) and rev 9 adds R-14
   (`TestParseEventsAlarmDTENDBeforeNestedValarm`) — the two gate-pairing
   fixtures (§8 "gate pairing").
6. `gofmt`, `go vet`, `go test ./internal/v2/dav/... ./internal/turn/...
   ./internal/v2/runtime/... ./internal/opendotcfg/... ./internal/setup/...`.

---

## 6. Acceptance Criteria

- [ ] The REPORT body carries the VEVENT time-range filter and sends `Depth: 1`.
- [ ] `DTSTART;TZID=America/Los_Angeles:20261219T230000` parses to
      **2026-12-20T07:00:00Z**.
- [ ] A VTIMEZONE `DTSTART` after `END:VEVENT` does not overwrite the event.
- [ ] `DTSTART:…Z` and `DTSTART;VALUE=DATE:20261219` still parse.
- [ ] An unknown TZID falls back to UTC, no error.
- [ ] `ListEvents` keeps the event when the window is the local day.
- [ ] A floating `DTEND` is read in the event's zone (two-pass parse); a
      2-hour event's End is its true instant, never `Start+1h` (rev 5).
- [ ] A VALARM's `SUMMARY`/`DTSTART`/`DTEND` does not overwrite the event — in
      a terminated OR an unterminated alarm (rev 5; rev 7).
- [ ] An event whose `DTSTART` follows its `VALARM` still parses in its own
      TZID (rev 6).
- [ ] An unterminated `VALARM` does not swallow the event's `DTEND` (rev 6).
- [ ] An unterminated `VALARM`'s own `SUMMARY`/`LOCATION`/`DTSTART` does not
      leak into the event (rev 7).
- [ ] A nested `VALARM`'s `SUMMARY` does not leak and its inner `END:VALARM`
      does not clear the gate (rev 6; rev 7 adds the `X-OPENDOT-ORIGIN` probe).
- [ ] A `DTEND` inside a **terminated** `VALARM` never becomes the event's
      `End`, whether it follows the inner `END:VALARM` (R-13, rev 8) or sits
      between the two `BEGIN:VALARM`s (R-14, rev 9).
- [ ] `DURATION` is NOT parsed — recorded as a known gap in §8 (rev 6).
- [ ] `time/tzdata` is imported in `dav` (a **source scan** of the package's
      non-test `.go` files asserts the `_ "time/tzdata"` import is present —
      CI-killable; a `LoadLocation` assertion is NOT, because CI has
      zoneinfo. See R-5 and the §8 note).
- [ ] gofmt clean, vet clean, the five packages pass.

---

## 7. Acceptance rows

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | the query carries the time-range filter and Depth:1 | `dav_test.go::TestListEventsSendsFilterAndDepth` | drop Depth:1, or drop the filter | 2026-12-20 |
| R-2 | a TZID floating DTSTART is read in its zone (07:00Z) | `…::TestParseEventsTZIDInstant` | treat the floating time as UTC | 2026-12-20 |
| R-3 | a VTIMEZONE DTSTART does not overwrite the event | `…::TestParseEventsStopsAtEndVevent` | remove the END:VEVENT break | 2026-12-20 |
| R-4 | an unknown TZID falls back to UTC, no error | `…::TestParseEventsUnknownTZIDFallsBack` | drop the fallback (return zero) | 2026-12-20 |
| R-5 | the zone database is embedded in the binary | a **source scan** of `dav`'s non-test `.go` files for the `_ "time/tzdata"` import (`…::TestTZDataImportPresent`), **build-constraint-aware via `go/build` `MatchFile`** (GOOS=android, GOARCH=arm, BuildTags=[server]) — rev 5 | remove the import from the source, or move it into a build-excluded file | 2026-12-20 |
| R-6 | a floating `DTEND` (no TZID) is read in the **event's** zone, not UTC | `…::TestParseEventsFloatingDTENDInheritsEventZone` | parse the floating DTEND as UTC | 2026-12-20 (rev 5) |
| R-7 | a 2-hour event with a floating DTEND keeps its true End (not `Start+1h`) | `…::TestListEventsEndPrecedesStartFallback` — the **2-hour** case (rev 5) | replace the true End with `Start+1h` | 2026-12-20 (rev 5) |
| R-8 | a VALARM's `SUMMARY`/`DTSTART`/`DTEND` does not overwrite the event (rev 7 adds the `DTEND` probe) | `…::TestParseEventsAlarmDoesNotOverwriteEvent` | drop the `alarmGate` mask (killed by the alarm-`DTEND` assertion — rev 7) | 2026-12-20 (rev 5; rev 7) |
| R-9 | a VEVENT whose `DTSTART` FOLLOWS its `VALARM` still gets its TZID (rev 6) | `…::TestParseEventsDtstartAfterValarm` | break at `BEGIN:VALARM` in pass 1 | 2026-12-20 (rev 6) |
| R-10 | an unterminated `VALARM` does not swallow the event's `DTEND` (rev 6) | `…::TestParseEventsUnterminatedValarm` | gate on `anyAlarm` instead of a terminated-alarm mask | 2026-12-20 (rev 6) |
| R-11 | a nested `VALARM`'s `SUMMARY` does not leak and its inner `END:VALARM` does not clear the gate (rev 6; rev 7 strengthens it with the `X-OPENDOT-ORIGIN` probe) | `…::TestParseEventsNestedValarm` | **pop ALL opens at the first `END:VALARM`** (killed at `:1485`) — rev 7. NOTE: this kills *pop-all*, NOT FIFO pairing — FIFO survives the whole package (see R-13, R-14, and §8 "gate pairing"); a last-`END` pairing is killed by R-14 (rev 9). The flat depth counter does NOT belong here (it SURVIVES this test — see §2.1(f)) | 2026-12-20 (rev 6; rev 7; rev 9) |
| R-12 | an unterminated `VALARM`'s `SUMMARY`/`LOCATION`/`DTSTART` does not leak into the event (rev 7) | `…::TestParseEventsUnterminatedValarmNoLeak` | drop the rev-7 `anyAlarm[i] && k != "DTEND"` suppression in pass 2 | 2026-12-20 (rev 7) |
| R-13 | a `DTEND` inside a **terminated** `VALARM` never becomes the event's `End` — the gate holds until the **outer** `END:VALARM` (rev 8) | `…::TestParseEventsMidAlarmDTEND` — new; `DTEND:20260101T235959Z` placed **after the inner `END:VALARM` and as the block's LAST `DTEND`** (a trailing event `DTEND` would mask a leak by overwriting it), assert `End` is **zero** | **first-`BEGIN`..first-`END` gate mask** (killed by this row only); the existing R-11 fixture does NOT kill it because its event `DTEND` follows the alarm and overwrites the leaked value | 2026-12-20 (rev 8) |
| R-14 | a `DTEND` inside the **outer** `VALARM` (before the inner one) never becomes the event's `End` (rev 9) | `…::TestParseEventsAlarmDTENDBeforeNestedValarm` — new; `DTEND:20260101T235959Z` placed **between the two `BEGIN:VALARM`s** (shape S1; same synthetic class as R-13, RFC 5545 §3.6.6 gives `VALARM` no `DTEND`), assert `End` is **zero** | **last-`BEGIN`..last-`END` gate mask** — survives the whole rev-8 package (including R-13) and is killed by this row only; measured scratch/verify_rev8c.py. Closes the rev-8 §8 claim that only first-`END` pairing is killable | 2026-12-20 (rev 9) |

---

## 8. Edge Cases

| Case | Expected |
|---|---|
| `DTSTART;TZID=America/Los_Angeles:20261219T230000` | 2026-12-20T07:00:00Z (TZID resolved via tzdata) |
| `DTSTART:…Z` | UTC, absolute |
| `DTSTART;VALUE=DATE:20261219` | all-day, midnight in `loc` |
| unknown TZID | fall back to UTC, no error (parse still succeeds) |
| no TZID on DTSTART, floating | UTC |
| `DTEND` floating, `DTSTART` zoned | floating DTEND read in the **event's** (DTSTART) zone — not UTC (rev 5) |
| `DTEND` with its own TZID | its own TZID wins (rev 5) |
| `DTEND` before `DTSTART` in the file | two-pass parse handles it (iCloud's real order) (rev 5) |
| VALARM `SUMMARY` / `DTSTART` / `DTEND` | must not touch the event's Title/Start/TZ/End — in a TERMINATED **or** an UNTERMINATED alarm (rev 7; the unclosed case was a rev-6 regression) |
| VALARM **before** the event's `DTSTART` | pass 1 skips the alarm and keeps scanning; the DTSTART's TZID is honoured (rev 6) |
| unterminated `VALARM` (no `END:VALARM`) | the event's own `DTEND` still parses (alarm mask: only terminated alarms gate, rev 6) **and** the alarm's own `SUMMARY`/`LOCATION`/`DTSTART` must NOT leak into the event (rev 7, R-12) |
| EVENT fields after an unterminated `VALARM` | **KNOWN TRADE-OFF (rev 7): dropped** — the body is truncated, so the alarm's own field cannot be told from the event's; only the `DTEND` escapes. An event whose `SUMMARY`/`DTSTART` follow an unclosed alarm yields 0 events from `parseEvents` |
| unterminated `VALARM`'s own `DTEND` AFTER the event's `DTEND` | **KNOWN GAP (rev 7, PRE-EXISTING): it escapes and overwrites `End`** (last-write-wins; measured `End = 1970-01-01 01:00:00Z` on rev 6 and with the rev-7 fix). The single `k != "DTEND"` exemption cannot tell the alarm's `DTEND` from the event's. Unreachable from the fixtures in hand |
| unterminated `VALARM` whose `DTSTART;TZID=…` precedes the event's `DTSTART` | **KNOWN GAP (rev 7): pass 1 does not consult `anyAlarm`**, so the alarm's TZID sets `evTZID` for the block (confirmed: `TZ="America/Los_Angeles"`). Left unchanged deliberately — gating pass 1 on `anyAlarm` changes no test outcome and would make R-9 ordering-dependent |
| nested `VALARM` | the inner `END:VALARM` does not clear the gate; no `SUMMARY` or `X-OPENDOT-ORIGIN` leak (rev 7) |
| **gate pairing (rev 7; CORRECTED rev 9)** | `alarmGate` is observable **only** via a `DTEND` inside a terminated alarm. Measured matrix (scratch/verify_rev8c.py — each pairing mutated into `alarmGate` with `anyAlarm` left correct): (a) **first-`BEGIN`..first-`END`** — KILLED by R-13/`TestParseEventsMidAlarmDTEND` (`DTEND` after the inner `END:VALARM`, the block's only/last `DTEND`); (b) **last-`BEGIN`..last-`END`** — KILLED by R-14 (rev 9). It survived the whole **rev-8** package (R-13 included), so rev 9 added the fixture that kills it: a `DTEND` placed **between the two `BEGIN:VALARM`s** (shape S1, §7 R-14) fails under it (`End = 23:59:59`) and passes on the shipped tree — rev 9 corrects rev 8's claim that "only first-`END` pairing is killable"; (c) **FIFO** — survives both fixtures and is **not** killable by any well-formed alarm: it differs from LIFO (shipped) only on an **unpaired** alarm (`BEGIN`,`BEGIN`,`END` + a `DTEND` between the two BEGINs: LIFO leaves the outer unclosed so the `DTEND` is read; FIFO closes it). Pinning that shape is a **characterization test of a known gap** (it would assert the shipped tree's LIFO reading), not a bug fix — recorded, not registered as a row. LIFO is the shipped pairing. On S1 measured (rev 10, scratch/verify_rev9a.py): LIFO = zero, FIFO = zero, first-`END` = zero, last-`END` = `End 23:59:59` — so LIFO is **not** the only pairing that leaves `End` zero on S1 (first-`END` and FIFO do too); it is merely the one the tree ships, and it is not an invariant that a `DTEND` inside a `VALARM` never becomes the event's `End` — LIFO itself leaks it on the unpaired shape above |
| unterminated `VALARM`, no contaminating property inside | **KNOWN TRADE-OFF (rev 7):** event-level fields after the alarm are still dropped — a clean unclosed alarm with `SUMMARY` after it yields **0 events** (measured; rev 6 yielded 1, rev 5 yielded 0, so this is rev-5 behaviour restored, not a new defect). The rule keys on position, not content: a `UID`/`LOCATION`/`X-OPENDOT-ORIGIN` after the alarm is dropped too (a Dot-created event loses its `dot` marker) |
| event with no `DTEND`, unterminated alarm carries a `DTEND` | **KNOWN GAP (rev 7, PRE-EXISTING):** the alarm's `DTEND` becomes the event's `End` (measured `End = 23:59:59` for a 2-hour event). Same on rev 6; the `k != "DTEND"` exemption cannot tell the two apart. §8's earlier row documents only the last-write-wins direction |
| lowercase `begin:valarm` / `end:valarm` | **KNOWN GAP (pre-existing):** the mask matches case-sensitively, so a lowercase alarm is not masked at all and its `SUMMARY` leaks (`Title = "Leaked"`, measured on rev 6 and rev 7). RFC 5545 names are case-insensitive; unreachable from the fixtures in hand |
| `DURATION` (no `DTEND`) | **KNOWN GAP (rev 6): not parsed** — End falls back to `Start+1h`. Unreachable from the fixtures in hand; out of scope for this change |
| VTIMEZONE after `END:VEVENT` | ignored (break) |
| VALARM inside the VEVENT | parsed (trigger before the break; nothing else leaks) |
| empty calendar | 207 empty multistatus → 0 events |
| plain body / no Depth | iCloud returns nothing — the reason for the filter |
| Depth:1 with no filter | iCloud 500 — do not send that |

**Design note (rev 4).** The `time/tzdata` import is **load-bearing and NOT
runtime-covered by CI**: CI runs on `ubuntu-24.04`, which has on-disk
zoneinfo, so `LoadLocation` succeeds there with or without the import. Omit
the import and CI stays green while the Dot (no `/usr/share/zoneinfo`, no
`/data/misc/zoneinfo`) silently falls back to UTC and drops the event.
Measured on this host with zoneinfo masked: without the import `unknown time
zone America/Los_Angeles`; with it, 07:00:00Z. Cost ~405 KB and ~9 µs per
call. **Guard (must be implemented):** a source scan of `dav`'s non-test
`.go` files for the `_ "time/tzdata"` import (R-5). Do NOT rely on a
`LoadLocation`-resolves test — it passes with the import absent on any host
that has zoneinfo. Note: `time/tzdata` registration is process-global, so an
import in `main` also works; the scan is stricter than reality and that is
deliberate (this package owns the parse).

**Design note (rev 5) — the R-5 guard must use `go/build`, not `go/parser`.**
`go/parser` parses files but does **not** evaluate build constraints, so an
import in a file that the Dot's build excludes still satisfies the scan while
`time/tzdata` is absent from the binary — the exact failure R-5 exists to
prevent. Confirmed bypasses (each: guard passes, `go list -deps` shows
`time/tzdata` NOT in the build): `//go:build never`, a `dav_windows.go`
GOOS suffix, `dav_js.go`, `dav_plan9.go`, `_tzdata.go`, and
`//go:build server && !nonsense`. Add one more that Debugger's own proposed
fix (GOOS/GOARCH only) does not close: `//go:build !server`, because the Dot
builds `-tags server` (`device/scripts/build-armv7.sh:91`).

Fix: scan with `go/build`'s `Context.MatchFile`, with the **device's real
build context**: `GOOS=android`, `GOARCH=arm`, `BuildTags=[]string{"server"}`
(the Dot's `-tags server`). A file counts only when `MatchFile` returns true;
the scan still skips `_test.go`. `build.Context.MatchFile` was validated to
reject all seven bypasses and accept the real `dav.go`. Keep the dir walk
narrow: match on a `MatchFile` error as a non-match (`err != nil` → skip that
file, do not `t.Fatal`), so a foreign or unparseable file cannot kill the
other tests in the package.

**Design note (rev 6) — Pass 1 must scan past a VALARM; the alarm gate is a
pre-pass mask.** Rev 5's Pass 1 `break` on `BEGIN:VALARM` (reproduced in
§2.1(f)'s code block, now corrected) assumed the event's `DTSTART` always
precedes its `VALARM`. RFC 5545 does not order properties. When the `VALARM`
comes first, Pass 1 finds no `DTSTART`, `evTZID` stays `""`, `evLoc` becomes
UTC, and pass 2 parses the DTSTART with UTC — **discarding the DTSTART's own
TZID** (8 hours wrong for America/Los_Angeles; `ListEvents` then drops the
event from its own window). This was a regression against round 2, which read
it correctly. Pass 1 uses the same `alarmMask` gate (`if alarmGate[i] {
continue }`), and `break`s only on `END:VEVENT`.

Symmetrically, rev 5's `inAlarm` boolean never clears on an **unterminated**
`VALARM`, so the event's own `DTEND` is swallowed and `ListEvents` fabricates
`Start+1h` (also a regression against HEAD/round 2). A plain depth counter
does **not** fix this (the depth stays > 0 after an unclosed alarm; verified
in a sandbox, P11 still fails). The fix is the `alarmMask` pre-pass in (f):
`alarmGate[i]` is true only inside a VALARM closed by `END:VALARM`, so an
unterminated alarm cannot swallow the event's fields, and nesting-aware
pairing keeps a nested VALARM's `SUMMARY` from leaking. Both shapes need a
regression test (R-9, R-10).

**Design note (rev 7) — the row contract, and the gate split.**

*1. §7 R-11 named a mutation its own Node does not kill.* Rev 6's Mutation
cell said "make `alarmMask` a flat depth counter". Applied literally, that
mutant **survives** `TestParseEventsNestedValarm` (Supervisor:
scratch/verify_rev7a.py — R-11 PASSES, only R-10 fails at `dav_test.go:1454`).
Reason: on R-11's fixture a depth counter and the stack mask produce the
IDENTICAL `gate` mask except on the line after the outer `END:VALARM`. A depth
counter still gates `SUMMARY:Mid alarm` (depth is 1), so nothing leaks and
R-11 has nothing to catch. This contradicts the spec's own design note at
line 211 ("A depth counter alone does not fix this"). **The row now names the
mutant its Node actually kills: pop ALL opens at the first `END:VALARM`**
(killed at `dav_test.go:1479`). The row contract holds for R-1..R-10; R-11
was the only break.

*2. R-11's End assertion probed the wrong property.* The fixture puts `DTEND`
AFTER the outer `END:VALARM`, where the gate is correctly OFF. So the
assertion fires when the gate is held too LONG ("never release"), not when it
is cleared too early — the opposite of what its failure message said. Rev 7
re-words the message to "(the gate must be RELEASED after the outer
END:VALARM)" and adds the probe that actually measures gate RETENTION:
`X-OPENDOT-ORIGIN:Mid origin` between the inner `END:VALARM` and the outer
one, asserting `Origin == ""`. `X-OPENDOT-ORIGIN` is chosen because no VALARM
can plausibly carry it, so there is no SUMMARY precedence ambiguity. That
probe kills the compound false-pass (rev-5 boolean + first-SUMMARY-wins;
scratch/verify_rev7g.py: shipped R-11 SURVIVES it, the Origin probe KILLS it).

*3. The gate must be split in two (round-6 BUG #4).* See (h): `alarmGate` now
gates only `DTEND`; `anyAlarm[i] && k != "DTEND"` gates the rest of an
unterminated alarm. The minimal fix is validated in scratch/verify_rev7h.py
(whole `dav` suite green; R-8/R-9/R-10/R-11 green; dropping the suppression
kills R-12).

*4. R-8's row was also stale under the split.* With `alarmGate` gating only
`DTEND`, "drop the `alarmGate` mask" no longer kills R-8 (the other fields are
still blocked by `anyAlarm`). Rev 7 adds a `DTEND` inside R-8's VALARM plus an
`End` assertion: the registered mutation is then killed
(scratch/verify_rev7k.py), the strengthened test is green on today's tree and
under the fix, and the whole package stays green.

**Design note (rev 5) — the DTEND zone rule.** RFC 5545 §3.6.1: the VEVENT's
`DTEND` "MUST be specified as a date with local time if and only if the
`DTSTART` property is also specified as a date with local time". So a
`DTEND` with no `TZID` is a floating time in the **event's** zone — the
DTSTART zone — not UTC. Round 2 parsed it as UTC, the mis-read End landed
before Start, and the `End<=Start` clear then invented `Start+1h`. Worse,
when the mis-read End lands *after* Start it survives silently: one root
cause, two different wrong Ends. A two-pass parse is required because iCloud
emits `DTEND` before `DTSTART`.

**Design note (rev 9) — the rev-8 gate-pairing claim was false; R-14 added.**
Rev 8's §8 row said "Only first-`END` pairing is killable" and that on any
well-formed alarm the pairings are indistinguishable. **False.** Measured
matrix (scratch/verify_rev8c.py, each pairing mutated into `alarmGate` with
`anyAlarm` left correct):

| pairing | shipped + R-13 | + R-14 (S1) |
|---|---|---|
| first-`BEGIN`..first-`END` | FAIL `TestParseEventsMidAlarmDTEND` | R-13 FAIL, **R-14 PASS** (measured rev 10) |
| last-`BEGIN`..last-`END` | PASS | FAIL `TestParseEventsAlarmDTENDBeforeNestedValarm` |
| FIFO | PASS | PASS |
| LIFO (shipped) | PASS | PASS |

The counterexample is shape **S1**: a *well-formed* nested alarm (2 BEGIN, 2
END) whose `DTEND` sits **between the two `BEGIN:VALARM`s**. Under a
last-`END` gate the gate starts at the inner BEGIN, the `DTEND` escapes and
`End = 2026-01-01T23:59:59Z`; on the shipped LIFO tree `End` is zero. S1 is
the same synthetic class as R-13's own fixture (RFC 5545 §3.6.6 gives
`VALARM` no `DTEND`). Rev 9 registers S1 as **R-14**
(`TestParseEventsAlarmDTENDBeforeNestedValarm`, a new test in
`dav_test.go`), so the last-`END` mutant is now killed by the package.

FIFO remains a real gap and is **not** killable by any well-formed alarm: it
differs from LIFO only on an unpaired alarm, where an `End == zero`
assertion would fail on the shipped tree — pinning it is a characterization
test of a known gap, a spec decision, not a bug. It stays recorded, not
registered. On S1, measured (rev 10, scratch/verify_rev9a.py): LIFO = zero,
FIFO = zero, first-`END` = zero, last-`END` = `End 23:59:59`. LIFO is the
shipped pairing, not the only one that leaves `End` zero on S1; and no
pairing makes "a `DTEND` inside a `VALARM` is never the event's `End`" an
invariant — LIFO itself leaks it on the unpaired shape (§8 "gate pairing").
On the unpaired shape measured (scratch/verify_rev9b.py): LIFO `End =`
23:59:59 (leak), FIFO `End =` zero.

**Known, unfiled (rev 5; extended rev 6) — decided, NOT in scope for this change.**
`splitProp` cuts at the first `:` so a quoted param value containing a colon
(`TZID="GMT+05:30"`) mis-splits; the `END:VEVENT`/`BEGIN:VALARM` prefixes are
case-sensitive though RFC 5545 names are not; `parseTrigger` returns a
positive duration for `-PT30M` (sign convention); and (rev 6) `DURATION` is
never parsed — an event that carries `DURATION` instead of `DTEND` (RFC 5545
§3.6.1 allows it) falls back to `Start+1h`. All four are pre-existing, none is
reachable from the fixtures in hand, and each is a separate change. Recorded
here so they are not re-raised as new findings.

**Design note (rev 2).** The TZID must be honoured: reading the floating time
as UTC gives 23:00Z instead of 07:00Z, and the server's own time-range match
proves it filters on the true instant — so a UTC read is **dropped**, not
merely mis-displayed. `time/tzdata` is imported into `dav` so
`time.LoadLocation` works on the Dot (no zoneinfo on disk).

---

## 9. ARCHITECTURE.md Updates Required

There is no `ARCHITECTURE.md` in this tree; nothing to update.
