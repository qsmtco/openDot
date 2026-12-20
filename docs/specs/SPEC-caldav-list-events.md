# SPEC: CalDAV list_events — make the calendar query return the person's events

**Date:** 2026-12-20
**Author:** Supervisor
**Status:** Draft — for implementation
**Depends on:** `docs/specs/SPEC-caldav-collection-resolve.md` (shipped, v0.1.10)
**Target branch:** main

---

## DISCOVERY

- Read `device/internal/v2/dav/dav.go`:
  - `ListEvents(ctx, start, end)` :228-251 — sends ONE `REPORT` to `c.Base`
    with the **plain** body (no `<c:filter>`, no time-range) via
    `c.do(ctx, "REPORT", c.Base, body)` :236. `do()` :906 **never sets a
    Depth header** (only `propfind` :329 sets `Depth`).
  - `parseEvents(s)` :966-1007 — splits on `BEGIN:VEVENT`; for each block
    loops over `unfold(b)`; `splitProp(ln)` returns the key with params cut
    (`DTSTART;TZID=X:…` → key `DTSTART`, value `20261219T230000` — no `Z`);
    `case "DTSTART": e.Start, _ = parseICSTime(v)` :993; keeps the event only
    when `e.Title != "" && !e.Start.IsZero()` :1004.
  - `parseICSTime(v)` :1059-1065 — accepts ONLY `20060102T150405Z` and
    `20060102`. A floating time `20261219T230000` (no `Z`) returns an error
    and a zero `time.Time`.
  - `unfold(s)` :1009-1031 — decodes `&#13;`, unfolds continuation lines,
    splits `\n`. It does NOT stop at `END:VEVENT`.
  - `splitProp(ln)` :1033-1057 — cuts the key at the first `;`, so the TZID
    parameter value is discarded.
  - `Client` has no timezone field. `opendotcfg.File.Zone()` (v2.go:127) is
    the configured zone; the device has **no zoneinfo** on disk
    (`/data/misc/zoneinfo` is empty, `/usr/share/zoneinfo` absent) and the
    binary does not embed `time/tzdata`.
- **Live evidence (the Dot's own account, 2026-12-20, the event the PM made
  on the iPhone 06:51 UTC):**
  - `REPORT <collection>` with the plain body, **no Depth** → 207, 67 bytes:
    `<multistatus xmlns='DAV:'/>` — **zero** events. This is what the Dot
    sends today (`tool.log`: `list_events ok:true summary:none ms:1158`).
  - Plain body + `Depth: 1` → **500**.
  - `<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter
    name="VEVENT"><c:time-range start="20261219T000000Z"
    end="20261222T000000Z"/></c:comp-filter></c:comp-filter></c:filter>` +
    **`Depth: 1`** → **207, 3892 bytes, 1 VEVENT**.
  - The same filter body with no Depth, or `Depth: 0` → 207, 67 bytes, 0.
  - The returned `calendar-data` is CDATA-wrapped and its lines are CRLF
    (`\r\n`), with `DTSTART;TZID=America/Los_Angeles:20261219T230000`,
    `DTEND;TZID=…:20261220T000000`, `SUMMARY:Tattoo butterfly ` (trailing
    space), `UID:…`.
  - The block ALSO contains `BEGIN:VTIMEZONE … BEGIN:STANDARD/DAYLIGHT`
    with **17 more `DTSTART` lines** (`18831118T120702` … `20071104T020000`)
    after the event's `END:VEVENT`.
- **Architecture owner:** `dav` owns the ICS parse and the REPORT. No other
  package reads the event fields.

---

## 1. Overview

**Problem.** `list_events` returns `ok:true` and `"Nothing on then."` on a
calendar that has an event. Two independent causes:

1. **The query asks for nothing.** `ListEvents` sends a calendar-query with
   no filter and no `Depth`, which iCloud answers with an empty multistatus.
2. **The parser drops what comes back.** `parseICSTime` cannot read a
   floating (TZID) time, so `e.Start` is zero and the event is filtered out.
   And the VTIMEZONE block that follows `END:VEVENT` holds 17 more `DTSTART`
   lines that would overwrite the event's own start if the parse ever
   reached them (it currently does — `unfold` does not stop at `END:VEVENT`).

**Solution.**

1. `ListEvents` sends a `<c:filter>` with a `VEVENT` `time-range` built from
   its `start`/`end` (UTC, `20060102T150405Z`), and sends **`Depth: 1`**.
2. `parseICSTime` accepts the floating form `20060102T150405`, read as UTC
   (a fixed zone, `time.UTC`) — the event instant is stored and compared as
   an instant; the display already converts to the Dot's zone.
3. `parseEvents` stops each event block at `END:VEVENT` so VTIMEZONE
   `DTSTART` lines never overwrite the event's own.

| In scope | Out of scope |
|---|---|
| `ListEvents` filter + `Depth: 1` | TZID/DST-exact local times (see §8) |
| `parseICSTime` floating form | `PutEvent`/`DeleteEvent` |
| `parseEvents` stop at `END:VEVENT` | a timezone database on the device |
| tests for the three | the CardDAV `REPORT` path (unchanged) |

---

## 2. Changes by File

### 2.1 `device/internal/v2/dav/dav.go`

**a. `ListEvents` :236 — the filter and the Depth.**

```go
	q := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="` +
		start.UTC().Format("20060102T150405Z") + `" end="` + end.UTC().Format("20060102T150405Z") + `"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	raw, err := c.do(ctx, "REPORT", c.Base, []byte(q))
```

`c.do` must send `Depth: 1` for this call. `do` is shared with the CardDAV
`SearchContacts` REPORT :188 and the PUT/DELETE calls; do **not** add a
blanket Depth to `do`. Add a small variant, `doDepth(ctx, method, url, body,
depth string)`, that sets the header when `depth != ""`, and make `do` call
it with `""`. `ListEvents` calls `doDepth(…, "1")`.

**b. `parseICSTime` :1059 — the floating form.**

```go
func parseICSTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("20060102T150405Z", v); err == nil {
		return t, nil
	}
	if t, err := time.Parse("20060102T150405", v); err == nil {
		return t, nil // floating time: read as UTC (no zoneinfo on the device)
	}
	return time.Parse("20060102", v)
}
```

`time.Parse` without a zone returns UTC, so the instant is stored as UTC.

**c. `parseEvents` :965 — stop at `END:VEVENT`.**

The block is split on `BEGIN:VEVENT`, so the text after the event's
`END:VEVENT` is the VTIMEZONE. Break the inner loop on `END:VEVENT`:

```go
		for _, ln := range unfold(b) {
			if strings.HasPrefix(ln, "END:VEVENT") {
				break
			}
			if strings.HasPrefix(ln, "BEGIN:VALARM") {
```

Keep the existing `BEGIN:VALARM`/`END:VALARM` lines above it.

### 2.2 Files NOT changed

- `device/internal/v2/dav/dav.go` `SearchContacts` :188 and `propfind`
  :329 — CardDAV and PROPFIND already set Depth correctly.
- `PutEvent` :254, `DeleteEvent` :283 — write paths, not the query.
- `device/internal/v2/runtime/runtime.go` `listEvents` — it reads `[]dav.Event`
  and the fields are unchanged.
- `device/internal/v2/dav/dav_test.go` existing tests — untouched; new tests
  go in a new block.

---

## 3. Data Flow

`list_events` tool → `v2wire.listEvents` → `calClient` → `CalendarCollection`
(resolve) → `c.ListEvents(ctx, start, end)`:
1. `ListEvents` builds the filter body with `start`/`end` in UTC.
2. `doDepth(..., "1")` sends `REPORT <collection>` with `Depth: 1` → 207 with
   `calendar-data` (CDATA, CRLF).
3. `parseEvents`: split `BEGIN:VEVENT` → `unfold` → `splitProp` →
   `parseICSTime` (now reads `20261219T230000`) → break at `END:VEVENT`.
4. The range filter in `ListEvents` drops events outside `start`..`end`.
5. `writeJSON` the cache; `runtime.listEvents` speaks the titles.

---

## 4. File Change Summary

| File | Change | Lines (est.) | Risk |
|---|---|---|---|
| `device/internal/v2/dav/dav.go` | filter+Depth, floating time, END:VEVENT | ~45 | low |
| `device/internal/v2/dav/dav_test.go` | new tests | ~120 | low |

---

## 5. Implementation Order

1. `parseICSTime` floating form.
2. `parseEvents` break at `END:VEVENT`.
3. `doDepth` + the `ListEvents` filter body and `Depth: 1`.
4. Tests (below).
5. `gofmt`, `go vet`, `go test ./internal/v2/dav/... ./internal/turn/...
   ./internal/v2/runtime/... ./internal/opendotcfg/... ./internal/setup/...`.

---

## 6. Acceptance Criteria

- [ ] A fixture whose REPORT answers **only** to the filter+Depth:1 shape
      returns the event; the current plain body gets an empty multistatus so
      the test fails on the old code.
- [ ] A `DTSTART;TZID=…:20261219T230000` line yields a non-zero start
      `2026-12-19T23:00:00Z`.
- [ ] A VTIMEZONE block after `END:VEVENT` does not overwrite the event's
      start.
- [ ] A `DTSTART:20261219T230000Z` (Z form) and `DTSTART;VALUE=DATE:20261219`
      still parse.
- [ ] gofmt clean, vet clean, the five packages pass.

---

## 7. Acceptance rows

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | the query carries the time-range filter and Depth:1 | `dav_test.go::TestListEventsSendsFilterAndDepth` | drop Depth:1 or the filter | 2026-12-20 |
| R-2 | a TZID floating DTSTART parses as UTC | `…::TestParseEventsFloatingDTSTART` | remove the floating branch in parseICSTime | 2026-12-20 |
| R-3 | a VTIMEZONE DTSTART does not overwrite the event | `…::TestParseEventsStopsAtEndVevent` | remove the END:VEVENT break | 2026-12-20 |

---

## 8. Edge Cases

| Case | Expected |
|---|---|
| `DTSTART` with `TZID=` (floating) | read as UTC; the instant is off by the zone offset — **accepted**, see below |
| `DTSTART:…Z` | UTC, as today |
| `DTSTART;VALUE=DATE:20261219` | `20060102` still parses (all-day) |
| VTIMEZONE after `END:VEVENT` | ignored (break) |
| VALARM inside the VEVENT | still parsed (trigger before the break) |
| empty calendar | 207 empty multistatus → 0 events, `"Nothing on then."` |
| plain body / no Depth | iCloud returns nothing — the reason for the filter |
| Depth:1 with no filter on iCloud | 500 — do not send that |

**Accepted limitation (stated, not fixed).** iCloud sends
`DTSTART;TZID=America/Los_Angeles:20261219T230000`. The device has no
zoneinfo and `parseICSTime` discards the TZID, so the floating time is read
as UTC: the event shows at **23:00** local-less instead of 23:00 PDT — a
7–8 hour error in the spoken time. Reading the TZID properly needs either
the VTIMEZONE block parsed or an embedded `time/tzdata` (~450 KB); both are
a separate change. This spec records the limitation; R-2 pins the UTC read.

---

## 9. ARCHITECTURE.md Updates Required

There is no `ARCHITECTURE.md` in this tree; nothing to update.
