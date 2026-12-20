# SPEC: CalDAV list_events — make the calendar query return the person's events

**Date:** 2026-12-20
**Author:** Supervisor
**Status:** Draft — for implementation (rev 4, audit rounds 1-3 folded in)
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

```go
	for _, ln := range unfold(b) {
		if strings.HasPrefix(ln, "END:VEVENT") {
			break
		}
		...existing BEGIN:VALARM / END:VALARM lines...
		k, params, v, ok := splitProp(ln)
		...
		case "DTSTART":
			e.Start, _ = parseICSTime(v, zoneOf(params))
		case "DTEND":
			e.End, _ = parseICSTime(v, zoneOf(params))
		...
```

No caller changes: `parseEvents(string(raw))` :240 stays as it is.

**g. `Event.TZ`.**

Set `e.TZ = params["TZID"]` when the DTSTART carries one. It has no reader
today; it makes the JSON cache self-describing.

### 2.2 `device/internal/v2/dav/dav_test.go`

New test block only; existing tests untouched.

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
5. Tests — including `TestTZDataImportPresent` (R-5, the source scan).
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
| R-5 | the zone database is embedded in the binary | a **source scan** of `dav`'s non-test `.go` files for the `_ "time/tzdata"` import (`…::TestTZDataImportPresent`) | remove the import from the source | 2026-12-20 |

---

## 8. Edge Cases

| Case | Expected |
|---|---|
| `DTSTART;TZID=America/Los_Angeles:20261219T230000` | 2026-12-20T07:00:00Z (TZID resolved via tzdata) |
| `DTSTART:…Z` | UTC, absolute |
| `DTSTART;VALUE=DATE:20261219` | all-day, midnight in `loc` |
| unknown TZID | fall back to UTC, no error (parse still succeeds) |
| no TZID, floating | UTC |
| VTIMEZONE after `END:VEVENT` | ignored (break) |
| VALARM inside the VEVENT | parsed (trigger before the break) |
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

**Design note (rev 2).** The TZID must be honoured: reading the floating time
as UTC gives 23:00Z instead of 07:00Z, and the server's own time-range match
proves it filters on the true instant — so a UTC read is **dropped**, not
merely mis-displayed. `time/tzdata` is imported into `dav` so
`time.LoadLocation` works on the Dot (no zoneinfo on disk).

---

## 9. ARCHITECTURE.md Updates Required

There is no `ARCHITECTURE.md` in this tree; nothing to update.
