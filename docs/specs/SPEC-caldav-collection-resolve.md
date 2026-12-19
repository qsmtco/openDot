# SPEC: CalDAV collection resolve — fix the 403 on every calendar read

**Date:** 2026-12-19
**Author:** Supervisor
**Status:** Draft — for implementation (rev 5, audit rounds 1-4 folded in)
**Depends on:** `docs/spec-icloud-contacts.md` (CardDAV resolve, shipped)
**Target branch:** main

---

## DISCOVERY

- Read `device/internal/v2/dav/dav.go`: `Client{Base,User,Password,HTTP}`;
  `ready()` :101 (non-empty, newline, `ValidateBase`); `http()` :79 (HTTP or
  `DefaultClient`, 15 s timeout :73); `ValidateBase` :87 (https + host, no
  userinfo); `propfind(ctx, urlStr, body, depth)` :329 (no redirects,
  `ErrAuth` on 401, `"dav: server returned <status>"` otherwise, redacts the
  password); `ResolveCollection(ctx)` :371 (memo `resolveMemo` sync.Map keyed
  `resolveKey(Base,User)` = `Base + "|" + User` :360, `InvalidateResolve`
  :363, `resetResolveMemo` :365); `resolveChain` :399 (root PROPFIND
  `propfind` :161 → `current-user-principal` → `addressbook-home-set` →
  PROPFIND depth 1 → pick `<addressbook>`; returns `"dav: no address book
  collection"`); `collectionDoc` :476 + `decodeResponse` :515 /
  `decodePropstat` :554 / `decodeProp` :586 / `decodeResourceType` :622 (they
  already collect `resourcetype` local names and `displayname`); `ListEvents`
  :228 (REPORT at `c.Base`); `PutEvent` :254, `DeleteEvent` :283 (`c.Base`);
  `do()` :706; `parseEvents` :766.
- Read `device/cmd/v2wire.go`: `cardClient` :94 resolves via
  `ResolveCollection` and sets `c.Base = resolved`; `calClient` :111-120 does
  **not** resolve (returns `&dav.Client{Base: f.V2.CalURL, …}`); callers
  `listEvents` :148, `putEvent` :179, `deleteEvent` :187; `listEvents` :148
  has the calendar-cache fallback and `if errors.Is(err, dav.ErrAuth) return
  nil, err` :158.
- Read `device/internal/opendotcfg/v2.go`: `CalAccount` :43, `CalPassword` :44,
  `CalURL` :45, `CalCalendar` :46, `CalReady()` :254 (non-empty account,
  password, URL).
- Read `device/internal/setup/page.html` :684-688: the CalDAV fields and a
  `calCalendar` input (`Default calendar`); `v2form.go` :91 saves
  `calCalendar`; it is read **nowhere** in `device/` (dead field).
- Read `device/internal/v2/dav/dav_test.go`: `TestResolveCollection` :136 is
  the CardDAV fixture; `resetResolveMemo()` is called per test.
- **Live evidence (iCloud, 2026-12-19, the Dot's saved credentials):**
  - `REPORT /` (bare host) → **403** — the current failure.
  - `PROPFIND /` `<d:current-user-principal>` → `/1444134728/principal/`.
  - `PROPFIND <principal>` `<c:calendar-home-set>` →
    `https://p52-caldav.icloud.com:443/1444134728/calendars/` (absolute href,
    different host).
  - `PROPFIND <home> Depth:1` → 9 responses. `resourcetype`:
    `<collection/>` (home), `<collection/><calendar/>` for Home, Calendar,
    Reminders, Work and the shared Family; `schedule-inbox`, `notification`,
    `schedule-outbox` are not calendars.
  - `supported-calendar-component-set`: home collection `[VEVENT VTODO
    VFREEBUSY]`, Home `[VEVENT]`, Calendar `[VEVENT]`, Reminders `[VTODO]`,
    Work `[VEVENT]`, Family `[VEVENT]`, inbox `[VEVENT]`, outbox
    `[VEVENT VTODO]`, notification `[]`.
  - **Cross-host the resolve chain holds.** `PROPFIND <home> Depth:1` on
    `p52-caldav.icloud.com` → **207**, 9 responses (the same collection list).
    `REPORT /1444134728/calendars/work/` on that host → **207** with event
    data. `REPORT` on the bare `caldav.icloud.com` host → **403**.
- **Architecture owner:** `dav` package owns DAV transport/resolve; `v2wire.go`
  owns the config → Client adapters. Existing pattern to copy:
  `ResolveCollection`/`resolveChain` + memo, and the `SearchWithCache` shape.

---

## 1. Overview

**Problem.** `calClient` builds a client at the bare `calURL`
(`https://caldav.icloud.com`). `ListEvents` sends `REPORT` to that host.
iCloud answers **403**, so every calendar read fails. No calendar feature
works (`list_events`, `create_event`, `delete_event`, alerts).

**Solution.** Give CalDAV the same collection resolve that CardDAV already
has: principal → `calendar-home-set` → pick a calendar collection → use it as
`c.Base`. Memoise it per (base, user), like the CardDAV memo. Reuse the
existing `collectionDoc` XML decoder (it already returns `resourcetype` and
`displayname`). Choose the collection by `calCalendar` (a displayname) when
set, else the first `<calendar/>` collection; skip the non-calendar
collections (`schedule-inbox`, `notification`, `schedule-outbox`).

| In scope | Out of scope |
|---|---|
| `dav`: a CalDAV resolve (home-set + calendar pick) with memo | changing `ListEvents`/`PutEvent`/`DeleteEvent` bodies |
| `dav`: component-set parsing (to skip VTODO-only Reminders) | iCloud-specific URLs / well-known discovery |
| `v2wire`: `calClient` resolves, keeps `CardURL`/`calURL` semantics | a settings UI change (the `calCalendar` field already exists) |
| tests for the new resolve | a second HTTP probe when `calURL` already has a path |

**Principles.** `dav` owns protocol; `v2wire` owns config wiring. Keep the
`ErrAuth` (401-only) sentinel. Keep the resolve memo keyed on the CONFIGURED
base + user, not the resolved URL.

---

## 2. Changes by File

### 2.1 `device/internal/v2/dav/dav.go`

Add a CalDAV twin of `ResolveCollection`, reusing `resolveChain`'s first two
steps. **Do not change CardDAV's `ResolveCollection`/`resolveChain`.**

```go
// CalendarCollection resolves the CalDAV calendar collection for c, using the
// configured displayname (want) when non-empty. It returns c.Base unchanged
// when c.Base already names a collection (a non-empty path other than "/"),
// and memoises the result under resolveKey(c.Base, c.User) with the
// "cal|" prefix so it cannot collide with the CardDAV memo.
func (c *Client) CalendarCollection(ctx context.Context, want string) (string, error)
```

Steps (each traced against the current code):

1. `if err := c.ready(); err != nil { return "", err }` (`ready` :101).
2. `u, err := url.Parse(c.Base)`; if `u.Path != "" && u.Path != "/"` →
   `return c.Base, nil` (a full calendar URL is used as given, as
   `ResolveCollection` :379-381 does).
3. Memo lookup with `calResolveKey(c.Base, c.User, want)` (see the pinned
   key below). Value: the resolved URL string.
4. `PROPFIND origin+"/"` with the `propfind` const (:161) via
   `c.propfind(ctx, origin+"/", propfind, "0")` (the call shape at :402) →
   `current-user-principal` href → `absolute(origin, href)` (`absolute` :163;
   the live href is a path).
5. `PROPFIND <principal>` depth `0` with
   `<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-home-set/></d:prop></d:propfind>`
   → `calendar-home-set>href` (live: an **absolute** URL on a different host,
   `https://p52-caldav.icloud.com:443/1444134728/calendars/`) →
   `absolute(principalURL, href)`.
6. `PROPFIND <home>` depth `1` with a body that asks for `resourcetype`,
   `displayname` **and** `supported-calendar-component-set`:

   ```html
   <d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:resourcetype/><d:displayname/><c:supported-calendar-component-set/></d:prop></d:propfind>
   ```

   Decode with `collectionDoc` (:476). **Extend the decoder return chain to
   carry components.** The chain is `collectionDoc.UnmarshalXML` → (its body
   calls) `decodeResponse` (:515, returns `(href, rts, dn, error)`) →
   `decodePropstat` (:554, `(rts, dn, error)`) → `decodeProp` (:586,
   `(rts, dn, error)`). `UnmarshalXML` is the `xml.Unmarshaler` interface
   method and keeps its signature; the three `decode*` functions each gain a
   `comps []string` return (all call sites are inside `dav.go`), and the
   per-response struct in `collectionDoc` gains `Components []string`. In
   `decodeProp` add a `case "supported-calendar-component-set":` that calls
   the new `decodeCompSet(dec)` and appends. `decodeCompSet` reads
   `<comp name='...'>` attribute values until
   `</supported-calendar-component-set>`:

   ```go
   func decodeCompSet(dec *xml.Decoder) ([]string, error) {
   	var out []string
   	for {
   		tok, err := dec.Token()
   		if err != nil {
   			return out, err
   		}
   		switch t := tok.(type) {
   		case xml.StartElement:
   			if t.Name.Local == "comp" {
   				for _, a := range t.Attr {
   					if a.Name.Local == "name" {
   						out = append(out, a.Value)
   					}
   				}
   			}
   			if err := dec.Skip(); err != nil {
   				return out, err
   			}
   		case xml.EndElement:
   			if t.Name.Local == "supported-calendar-component-set" {
   				return out, nil
   			}
   		}
   	}
   }
   ```

   (Verified against the live iCloud XML at `/tmp/cal_compset.xml`: this
   yields `["VEVENT"]`, `["VTODO"]`, `[]` etc. and never errors. The CardDAV
   `resolveChain` passes the widened returns through unchanged — it ignores
   the new `comps` values.)
7. Pick the collection: skip `schedule-inbox`, `notification`,
   `schedule-outbox` (they carry no `<calendar>` resourcetype); keep entries
   whose `ResourceTypes` contains `"calendar"` **and** whose components
   include `"VEVENT"` (Reminders is `[VTODO]` only). Then:
   - if `want != ""`, return the calendar whose `DisplayName == want`;
     if none matches → `errors.New("dav: no calendar named " + want)`;
   - else return the first calendar with `VEVENT` (the live order puts
     `Home` first — but do not depend on order beyond "first").
8. If nothing matched → `errors.New("dav: no calendar collection")`.
9. Store the resolved URL in the memo and return it.

**Memo write is success-only.** Bind the key first, then probe, then store;
mirror `ResolveCollection` (`dav.go:382-394`) including its ErrAuth `Delete`,
which on this path is a no-op but keeps the two functions symmetric:

```go
key := calResolveKey(c.Base, c.User, want)
if v, ok := resolveMemo.Load(key); ok {
	if s, ok := v.(string); ok {
		return s, nil
	}
}
resolved, err := c.calendarChain(ctx, u, want)
if err != nil {
	if errors.Is(err, ErrAuth) {
		resolveMemo.Delete(key)
	}
	return "", err
}
resolveMemo.Store(key, resolved)
```

`calendarChain(ctx, u, want)` is a new unexported helper — the CalDAV twin of
`resolveChain` (:399) — that runs steps 4-7.

Note on the Delete: it IS reachable only when step 3 missed (a hit returns
early), so it clears nothing on a fresh failure, and a key that failed was
never stored anyway. The real stale-memo recovery on a credential change is
the `v2wire`-level `dav.InvalidateCalendarResolve` (§2.2) — that is what
clears a previously memoised URL when a later REPORT returns 401.

**Memo key (pinned, one spelling):** `calResolveKey(base, user, want)` =
`resolveKey(base, user) + "|cal|" + want`. `resolveKey` (:360) is untouched,
so the CardDAV key `Base|User` and the CalDAV key `Base|User|cal|<want>`
never collide (the CardDAV key can never end in `|cal|…`). Store the value
under the **configured** `c.Base` and `c.User` (before `c.Base` is replaced
by the resolved URL).

`InvalidateResolve` (:363) deletes `resolveKey(base, user)` only. Add
`InvalidateCalendarResolve(base, user string)`: range `resolveMemo` and
delete every key that has the prefix `resolveKey(base, user) + "|cal|"`
(use `strings.HasPrefix`; the prefix ends in `|cal|`, so the bare CardDAV key
does not match). Same shape as `resetResolveMemo` (:365).

**ListEvents/PutEvent/DeleteEvent bodies: unchanged.** They use `c.Base`.
The resolved calendar URL goes in `c.Base`, exactly as `SearchWithCache` :647
clones the client for CardDAV (`clone := *c` :659).

### 2.2 `device/cmd/v2wire.go`

```go
func calClient(ctx context.Context) (*dav.Client, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CalReady() {
		return nil, errors.New("calendar is not set up")
	}
	if err := dav.ValidateBase(f.V2.CalURL); err != nil {
		return nil, err
	}
	c := &dav.Client{Base: f.V2.CalURL, User: f.V2.CalAccount, Password: f.V2.CalPassword, HTTP: dav.DefaultClient()}
	resolved, err := c.CalendarCollection(ctx, f.V2.CalCalendar)
	if err != nil {
		return nil, err
	}
	c.Base = resolved
	return c, nil
}
```

The three callers (`listEvents` :148, `putEvent` :179, `deleteEvent` :187)
need no signature change: they already call `calClient(ctx)`.

Add the CardDAV-style invalidation on `ErrAuth` in the three adapters, as
`putContact` :140 does: on `errors.Is(err, dav.ErrAuth)` call
`dav.InvalidateCalendarResolve(f.V2.CalURL, f.V2.CalAccount)` before
returning. **Capture the configured `CalURL`/`CalAccount` before resolution**
(the memo key input), not the resolved `c.Base` — same rule as `putContact`.

### 2.3 `device/internal/setup/page.html`

Optionally add a help line under `Default calendar` (:688) naming it as the
displayname to use. Text only; no new field.

### Files NOT changed

- `device/internal/v2/dav/dav.go` `ResolveCollection`/`resolveChain` logic —
  the CardDAV path is correct and shipped; do not touch it. (Its
  `decodeResponse`/`decodePropstat`/`decodeProp` callees DO change signature —
  see §2.1 — but `resolveChain`'s own logic is unchanged: it ignores the new
  `comps` return.)
- `device/internal/v2/dav/dav.go` `ListEvents`, `PutEvent`, `DeleteEvent` —
  they use `c.Base`; resolution supplies it.
- `device/internal/opendotcfg/v2.go` — `CalReady()` and `CalCalendar` already
  exist.
- `device/internal/v2/dav/dav_test.go` CardDAV fixtures — untouched; new tests
  go in a new block.

---

## 3. Data Flow

`list_events` tool → `runtime.exec` → `rt.Events(ctx,start,end)` →
`v2wire.listEvents` → `calClient(ctx)`:
1. `opendotcfg.Read` → `CalReady()` gate → `ValidateBase(CalURL)`.
2. `c.CalendarCollection(ctx, f.V2.CalCalendar)`: memo hit (fast path) or
   PROPFIND / → principal → PROPFIND principal → home-set → PROPFIND home
   depth 1 → pick calendar → memo store.
3. `c.Base = resolved`.
4. `c.ListEvents(ctx, start, end)` → REPORT on the resolved calendar → 207.
5. `writeJSON("/data/opendot/calendar-cache.json", events)` and return.

`create_event`/`delete_event` go through `calClient` too, so they inherit the
resolve. First call in a fresh process pays 3 PROPFINDs (~1.4 s live, cold);
later calls hit the memo.

---

## 4. File Change Summary

| File | Change | Lines (est.) | Risk |
|---|---|---|---|
| `device/internal/v2/dav/dav.go` | CalendarCollection + decodeCompSet + memo/invalidate | ~120 | medium |
| `device/cmd/v2wire.go` | calClient resolves; ErrAuth invalidation in 3 adapters | ~25 | low |
| `device/internal/setup/page.html` | one help line | 2 | none |
| `device/internal/v2/dav/dav_test.go` | new tests | ~150 | low |
| `.github/workflows/emos-checks.yml` | add `./internal/v2/dav/...` to :127 | 1 | none |

---

## 5. Implementation Order

1. `decodeCompSet` + extend the decoder tuple (`decodeResponse`,
   `decodePropstat`, `decodeProp`, the `collectionDoc` struct) to carry
   components. Verify with a fixture from the live XML shape (single-quoted
   `name`).
2. `CalendarCollection` (memo, principal, home-set, pick, errors).
3. `InvalidateCalendarResolve`.
4. `v2wire.calClient` + the 3 ErrAuth invalidations.
5. Tests (below).
6. `gofmt -l`, `go vet`, `go test ./internal/v2/dav/... ./internal/turn/...
   ./internal/v2/runtime/... ./internal/opendotcfg/... ./internal/setup/...`.
7. **CI coverage (rev 1):** `.github/workflows/emos-checks.yml:127` does not
   list `internal/v2/dav` — the new tests would never run in CI. Add
   `./internal/v2/dav/...` to that package list in this same change.

**Do not try to make `device/cmd` host-testable.** `internal/bindings/mic` is
`//go:build server` only, so `package main` does not build on the host. Test
the resolve in `dav`; leave `v2wire.calClient` to `go vet`.

---

## 6. Acceptance Criteria

- [ ] A bare `calURL` (`https://caldav.icloud.com`) resolves to a calendar
      collection and `ListEvents` succeeds (fixture server: REPORT returns 207
      only on the resolved path, 403 on `/`, so an unresolved client fails).
- [ ] A `calURL` with a path is used as-is, no PROPFIND probes.
- [ ] The memo avoids repeat probes within one process.
- [ ] `calCalendar` selects by displayname; an unknown name errors.
- [ ] VTODO-only collections (Reminders) and the schedule inbox/outbox are
      never chosen.
- [ ] `ErrAuth` (401) on resolve is returned; a failed resolve stores **no**
      memo entry (the next call probes again).
- [ ] A 401 on a later REPORT clears a memoised entry through
      `InvalidateCalendarResolve` (§2.2).
- [ ] gofmt clean, vet clean, the five test packages pass.

---

## 7. Acceptance rows

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | a bare calURL resolves to a calendar collection that REPORTs 207 (unresolved REPORTs 403) | `device/internal/v2/dav/dav_test.go::TestCalendarCollectionPicksVeventCalendar` | return `c.Base` before probing (drop the resolve) | 2026-12-19 |
| R-2 | VTODO-only (Reminders) collections are not chosen | `…::TestCalendarCollectionSkipsVTodoOnly` | drop the VEVENT component filter | 2026-12-19 |
| R-3 | `calCalendar` selects by displayname | `…::TestCalendarCollectionByName` | ignore `want` | 2026-12-19 |
| R-4 | a path in calURL skips probing | `…::TestCalendarCollectionPassthrough` | remove the path early-return **in `CalendarCollection`** (the same two lines also sit in `ResolveCollection` :379-381 — mutate the `CalendarCollection` one only) | 2026-12-19 |
| R-5 | a 401 on resolve is ErrAuth, and a failed resolve stores no memo entry | `…::TestCalendarResolve401NoMemo` | (a) store the memo before the error check **and** (b) drop the ErrAuth `Delete` | 2026-12-19 |

**Why R-5's mutation needs both parts.** With only (a), the 401 path still
hits the block's own `Delete` (it IS `ErrAuth`), so the memo ends empty and
the mutant survives. Adding (b) leaves the stored `""` behind, the assertion
fails, and the (otherwise inert) `Delete` gets a purpose. Alternative: keep
mutation (a) alone and fixture the failure as a **403** in the node — the
`Delete` does not fire there and the stale `""` is observable (and it pins
the silent `resolved == ""` path). Pick one; do not use (a) alone with a 401
fixture.

**Note on R-1:** `device/cmd` is NOT host-testable — `internal/bindings/mic`
is `//go:build server` only, so `package main` does not compile on the host
and a test cannot call `calClient`. R-1's mutation therefore lives in the
`dav` package (`CalendarCollection`), not in `v2wire.calClient`. The `v2wire`
change is verified by `go vet`/build only.

---

## 8. Edge Cases

| Case | Expected |
|---|---|
| `calURL` = bare host | resolve: 3 PROPFINDs then REPORT on the collection |
| `calURL` already has a path | use as-is, no probe |
| `calCalendar` empty | first calendar with VEVENT |
| `calCalendar` set but no match | `dav: no calendar named <want>`, no REPORT |
| `calCalendar` differs only in case (`work` vs `Work`) | no match (comparison is exact, `DisplayName == want`) — the user must type the displayname exactly |
| `calCalendar` once set cannot be cleared (`v2form.go` `setText` ignores a blank, :75-79) | a stale name hard-fails every calendar read. Accepted for this spec: tell the user to type the exact displayname; a clear-path is a separate change |
| home has only VTODO (Reminders) calendars | `dav: no calendar collection` |
| home-set href is absolute on another host | `absolute()` resolves it (live: p52-caldav.icloud.com) |
| 401 on any PROPFIND | `ErrAuth`, nothing stored in the memo, caller returns it; a later 401 on a REPORT clears any memoised entry via `InvalidateCalendarResolve` (§2.2) |
| 403 on PROPFIND | ordinary error (not ErrAuth) |
| network down | ordinary error, cache fallback in listEvents as today |
| concurrent first calls | duplicate probes accepted (no singleflight, as CardDAV) |
| `CalReady()` false | `calendar is not set up` (unchanged) |

---

## 9. ARCHITECTURE.md Updates Required

There is no `ARCHITECTURE.md` in this tree; nothing to update.
