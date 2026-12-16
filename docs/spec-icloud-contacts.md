# SPEC: iCloud CardDAV contacts for the Dot (rev 4.2)

Date: 2026-12-15. Author: Supervisor. Status: Spike gate PASSED 2026-12-15 (Appendix A v2, docs/spec-appendix-a-spike.md); §2.2 amended to the proven authenticated root chain. Rev 4.1 was adversarially reviewed clean (Debugger rounds 1-4; F1/F2 pins applied); §2.2 amendment needs Debugger re-audit in the loop.
Target: branch memory-overhaul-phases-0-1, HEAD b8070b7. Module root: device/ (all go commands cwd=device).

## DISCOVERY (verified rounds 1-2 + Supervisor checks 2026-12-15; spike evidence 2026-12-15)

- dav.go: Client{Base,User,Password,HTTP}; ready() :53 non-empty/newline/url.Parse (accepts http, empty Host). http() :46 HTTP or http.DefaultClient. Discover :67 UNAUTHENTICATED PROPFIND /.well-known/carddav, clones client ErrUseLastResponse :78-80, 3xx->Location :92-98, 2xx->first response>href :103-110, non-2xx error :99-101. SearchContacts :130 REPORT, filter Name||Email :147. PutContact :155 PUT. do() :271 BasicAuth, Content-Type xml (text/vcard|calendar on PUT), redacts c.Password on transport/non-2xx errors, NewRequest errors :273-275 UNredacted. No Depth header in do(); propfind const :112 has Depth set by caller in Discover :85.
- v2wire.go: cardClient() :94 (no ctx), calClient() :102 (no ctx), putContact :134 -> cardClient(), listEvents :142, putEvent :170, deleteEvent :178 (both -> calClient()). searchContacts :110 cache=last-query-filtered subset :117, fallback any error, Name-only filter :125, `len(cached)>0` guard :121. listEvents :142 cache fallback any error incl future ErrAuth (:163 len>0 gate). writeJSON :186 atomicfile.Write 0600; readJSON :194 os.ReadFile+json.Unmarshal.
- atomicfile.Write(path,data,perm) atomicfile.go:20; package imports stdlib only (verified) — dav importing it creates NO cycle.
- opendotcfg.Path const file.go:17. CardReady v2.go:247, CalReady :254 (non-empty only). v2form applyV2 v2form.go:16; setText merges :75-79 (blank keeps saved); errString type http.go:825-827 (setup pkg). page.html CardDAV URL :679, CalDAV URL :682.
- setup tests: dhcp/dns/http/radio _test.go exist; ZERO applyV2/CardURL tests (verified). New file required.
- cmd package not host-testable (build constraints, verified). dav/runtime host tests pass. dav.Discover has NO production caller (grep-verified: only dav_test.go:41) — rev 4.2 keeps it unchanged for compat; ResolveCollection does NOT call it.
- On-device: no card* fields (verified). cal* NOT yet verified — step 5 operationalises check.
- SPIKE (Appendix A v2, PM app-specific password, hyphenated form used as-is, pw_len=19): (1) unauth PROPFIND /.well-known/carddav -> 401 (WWW-Authenticate: X-MobileMe-AuthToken/Basic realm Newcastle); (2) AUTH PROPFIND /.well-known/carddav -> 207 but current-user-principal EMPTY with propstat 404 — well-known is a dead end for principal discovery, authenticated or not; (3) AUTH GET well-known -> 400 Invalid resource URL; (4) AUTH PROPFIND / Depth:0 body <current-user-principal/> -> 207, <current-user-principal><href>/1444134728/principal/</href> inside response>propstat>prop (propstat 200); (5) PROPFIND principal Depth:0 <addressbook-home-set/> -> 207, <addressbook-home-set xmlns=carddav><href xmlns=DAV:>https://p51-contacts.icloud.com:443/1444134728/carddavhome/</href> inside propstat>prop 200; (6) PROPFIND home-set Depth:1 <resourcetype/><displayname/> -> 207: self (resourcetype collection only, href=/1444134728/carddavhome/) + /1444134728/carddavhome/card/ (resourcetype = <collection/> + <addressbook xmlns=carddav/>). NOT yet proven: contact REPORT/GET against the collection — step 7 gate.

## 1. Scope

In: authenticated CardDAV resolution (principal->home-set->collection) in dav pkg; https+Host before any request; ErrAuth 401-only sentinel; shared timeout client; SearchWithCache extraction with pinned empty-cache rule; CalDAV parity (https+timeout+auth-no-cache); v2form save validation with new tests; settings help; spike gate deriving XML structs from live iCloud evidence; live voice test, manual iPhone cleanup.
Out: Google OAuth, email, DelContact tool, full-book cache redesign, local DB.

## 2. Changes

### 2.1 dav.go — ready, client, auth

a) ready(): parse err->err; require Scheme==https && Host!="" else errors.New("dav: server url must use https"). All methods. Fixtures set User+Password+Base.
b) var defaultHTTP=&http.Client{Timeout:15s}; func DefaultClient() *http.Client{return defaultHTTP}. MUST NOT be mutated (callers set Timeout only on own clients). http() returns DefaultClient() if HTTP nil.
c) var ErrAuth=errors.New("dav: authentication failed"). do(): 401 -> fmt.Errorf("%w: %s",ErrAuth,status). 403 NOT auth. Applies all do() methods (Card+Cal). Redact NewRequest + transport errors with []string{c.Password} (extend :273-275 to match :290).

### 2.2 dav.go — ResolveCollection (spike-proven, rev 4.2)

SPIKE GATE PASSED (see DISCOVERY). Rev 4.1's STOP condition fired: unauth well-known = 401 AND auth well-known = empty principal (propstat 404). Rev 4.2 replaces step 1: NO Discover call, NO well-known. Chain = authenticated PROPFIND on Base root -> principal -> home-set -> collection. Discover() itself unchanged (no production caller; kept for compat).

Parse derivation rule retained (per N1), now with evidence: mock XML in tests MUST be copied from Appendix A fixture shapes (redacted identifiers OK: replace 1444134728 with a fake DSID, p51-contacts with test host), never shaped to hypothetical tags. encoding/xml namespace behaviour MUST be proven by the test: tags without namespace URLs match by local name (as existing :103 `response>href` relies on); the `*` wildcard child match in step 4 is UNPROVEN — if it fails to decode, fall back to nested struct (explicit collection/addressbook child bools) or custom UnmarshalXML collecting resourcetype child local names. Implementer picks by test outcome and notes the choice in the report.

ResolveCollection(ctx) (string,error) on *Client:
- ready() check first (incomplete account / invalid URL -> error, no request). Parse Base; if u.Path not "" and not "/": return Base unchanged (operator gave a full collection URL; no probing — pre-existing behaviour preserved).
- Memo lookup (below) before any probe.
- propfind helper: func (c *Client) propfind(ctx,urlStr,body string,depth string)([]byte,error) — BasicAuth c.User/c.Password, Content-Type application/xml; charset=utf-8 (spike used this), Depth: depth, no-redirect clone of c.http() (ErrUseLastResponse, like Discover :78-80). 3xx at ANY step = error including absolute Location (password-redacted) — iCloud chain needs no redirects (proof: all 207). Non-2xx: 401 -> fmt.Errorf("%w: ...",ErrAuth,...); else redacted-body error via redact.Apply(...,[]string{c.Password}). Transport/NewRequest errors redacted the same way (fixes do() :273-275 class). Body read capped 1<<20 (as Discover :102).
- Step A principal: PROPFIND <origin>/ Depth:0, body = propfind const shape (`<d:propfind xmlns:d="DAV:"><d:prop><d:current-user-principal/></d:prop></d:propfind>`, reuse existing const :112). origin = scheme://host of Base (ignore Base path/query — guaranteed "/" here). Parse per fixture:
  type principalDoc struct{ HREFs []string `xml:"response>propstat>prop>current-user-principal>href"` }
  Take first non-empty href; empty/none -> error "dav: no current-user-principal". principalURL = absolute(origin, href).
- Step B home-set: PROPFIND principalURL Depth:0, body `<d:propfind xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><card:addressbook-home-set/></d:prop></d:propfind>`. Parse:
  type homeSetDoc struct{ HREFs []string `xml:"response>propstat>prop>addressbook-home-set>href"` }
  First non-empty -> homeSetURL = absolute(principalURL, href) (fixture href is absolute https://p51-...:443/... — absolute() must pass through; existing absolute() :114 handles http(s) prefix). Empty -> error.
- Step C collections: PROPFIND homeSetURL Depth:1, body = propfind for resourcetype+displayname (`<d:prop><d:resourcetype/><d:displayname/></d:prop>`). Parse per fixture:
  type collectionDoc struct{ Responses []struct{ HREF string `xml:"href"`; ResourceTypes []string `xml:"propstat>prop>resourcetype>*"`; DisplayName string `xml:"propstat>prop>displayname"` } `xml:"response"` }
  Match: ResourceTypes contains "addressbook" (local name). EXCLUDE the response whose href resolves equal to homeSetURL (Depth:1 self entry; fixture self has collection-only resourcetype, so match alone suffices, exclusion is belt-and-braces — implement both, compare via absolute()). First match -> return absolute(homeSetURL, href). None -> error "dav: no address book collection".
- Memo: var resolveMemo sync.Map, key Base+"|"+User (exact strings, case-sensitive; documented). Value string. Get before probing; Store on success only. Singleflight NOT implemented: concurrent misses duplicate probes — accepted, documented in code comment. Invalidation: delete key when ResolveCollection itself returns ErrAuth; SearchWithCache REPORT-layer ErrAuth also deletes (§2.3); PUT path: v2wire putContact/putEvent on ErrAuth calls exported dav.InvalidateResolve(base,user) (NEW exported func, per N3). Test reset: unexported resetResolveMemo() in dav package (same-package tests only; NOT exported). Tests use unique Base+User per test regardless.

### 2.3 dav.go — SearchWithCache extraction

func SearchWithCache(ctx context.Context, c *Client, query string, cachePath string) ([]Person, error) — in package dav.
Deps: dav imports internal/atomicfile (verified stdlib-only, no cycle) + encoding/json.
Logic: resolvedBase via c.ResolveCollection(ctx) (memo inside); probe Client clone with Base=resolved (do not mutate caller). REPORT via existing SearchContacts on clone.
- Success: write cache = result AS RETURNED (last-query filtered subset — truth stated, not full book), atomicfile 0600, ignore write error (existing _ pattern), return result.
- ErrAuth (resolve or REPORT): delete memo key; return nil,err. NO cache.
- Other error: read cachePath. If read/parse FAILS or file absent: return nil,originalErr. If parses (including empty list []Person{}): filter Name||Email (aligned with live) and return filtered,nil — empty list cache therefore returns (empty,nil). [Pinned rule resolving R4 contradiction: parsed-empty = existed-and-read.]
PutContact path: v2wire resolves via cardClient (2.4); no cache.
Behaviour change noted: cached email search now works (Name||Email); operators expect different cache hits.

### 2.4 v2wire.go — thin adapters

cardClient(ctx): config; CardReady else not set up; parse CardURL err->return err; https+Host check (error before probe); c:=&dav.Client{Base,User,Password,HTTP:dav.DefaultClient()}; resolved,err:=c.ResolveCollection(ctx); err->return err; c.Base=resolved; return c.
calClient(ctx): config; CalReady (named) else calendar is not set up; parse; https+Host; return &dav.Client{...,HTTP:dav.DefaultClient()}. NO discovery. Callers updated ALL: listEvents(ctx) :143, putEvent :171, deleteEvent :179 (signature gains ctx where missing — check putEvent/deleteEvent current sigs: putEvent(ctx...) exists :170, deleteEvent(ctx...) :178; only calClient() gains ctx).
searchContacts(ctx,name) adapter (per N2 gate): FIRST read config; if !CardReady() return errors.New("contacts are not set up") — before ValidateBase, before SearchWithCache, NO cache read on this path (preserves today's v2wire.go:96-98 gate). Then dav.ValidateBase(rawCardURL) exported helper (parse+https+Host, single implementation used by cardClient, search adapter, and ready() internally). Construct unresolved client (Base=CardURL, HTTP=dav.DefaultClient()) and call dav.SearchWithCache(ctx,c,name,"/data/opendot/contacts-cache.json"). SearchWithCache additionally: incomplete-account/ready errors must NOT reach cache fallback — adapter gate makes this unreachable for empty config; as belt: SearchWithCache treats ready()-validation errors (incomplete account) as immediate return, same class as ErrAuth no-cache. PutContact adapter: cardClient(ctx) resolved path; on errors.Is(err,dav.ErrAuth) call dav.InvalidateResolve(configuredCardURL, cardAccount) — pinned: pre-resolution configured values (memo key input), NOT resolved c.Base (per F1).
listEvents auth rule (per R7 decision): if errors.Is(err,dav.ErrAuth) return nil,err (NO calendar-cache fallback); else existing cache fallback. §3 matrix scoped accordingly.

### 2.5 page.html + v2form.go

Help immediately above CardDAV URL (:679): "iCloud: app-specific password from appleid.apple.com. Account: Apple ID email. URL: https://contacts.icloud.com — Dot finds the address book. HTTPS only." Above CalDAV URL (:682): "HTTPS only."
v2form applyV2: AFTER setText merges (validate MERGED next.V2.CardURL/CalURL — pinned choice: legacy saved http value blocks future saves with error until corrected; blank-submit keeps saved and revalidates it). Implement helper validateDAVURL(field,val string) error: val=="" ok; parse+https+Host else errString(field+" must be a valid https URL."). Call for cardURL and calURL. Errors abort save (existing caller pattern :15).
New test file device/internal/setup/v2form_test.go: TestApplyV2DAVURLs cases: (1) form http cardURL -> err; (2) https:///book -> err; (3) https valid -> ok and saved; (4) blank form + saved https -> ok unchanged; (5) blank form + saved http (seed next) -> err (merged rule). Existing setup tests untouched.

### 2.6 dav tests (cwd=device, TLS server)

dav_test.go: NewServer->NewTLSServer all sites (:15,:41,:48,:53,:58); HTTP=srv.Client(). New tests: ReadyRejectsHTTP (full fixture, hit count 0), ReadyRejectsEmptyHost, AuthErrorRedacted (marker=c.Password, Is ErrAuth, marker absent, 403-case Not ErrAuth), ResolveCollection (mock chain per spike shapes; resetResolveMemo in setup; unique Base+User; sequential memo hit count==1 documented race-accepted), SearchWithCache (success/auth-no-cache/network-fallback via closed server/empty-list-cache returns empty,nil).
Commands verbatim: cd device && go test ./internal/v2/dav/... ./internal/v2/runtime/... ./internal/setup/...

### NOT changed
server.go, runtime.go, opendotcfg/v2.go. REPORT/PUT wire bodies unchanged.

## 3. Failure matrix

- No config (CardReady false): adapter returns "contacts are not set up" before ValidateBase/SearchWithCache; NO cache read (§2.4 gate).
- Invalid/http URL: rejected at v2form save (merged), cardClient/adapter precheck, ready(). No request.
- 401 resolve or REPORT (contacts): ErrAuth, memo deleted, no cache, spoken cannot-reach.
- 401 calendar: ErrAuth, no calendar-cache fallback (new), same spoken path for calendar tool.
- 403: ordinary error -> cache fallback (contacts+calendar). Accepted stale risk.
- Network + cache parsed: filtered cache (Name||Email), possibly empty -> don't have contact.
- Network + no/bad cache: original error.
- Resolve chain missing element/collection: error, no REPORT, no origin fallback.
- Timeout: 15s/req; unmemoised resolve = 3 probes (root/principal/collections) + REPORT ≈60s worst, turn ctx may cut earlier (untraced).

## 4. Order

0. DONE: spike gate passed; §2.2 amended (rev 4.2). Remaining spike debt: contact REPORT not yet proven against live iCloud — step 7 proves it end-to-end (search known contact) before any PUT.
1. dav ready/client/ErrAuth/redact + tests.
2. dav ResolveCollection+propfind+memo + SearchWithCache + tests (fixtures from Appendix A shapes).
3. v2wire adapters (all cal callers), page help, v2form+new tests.
4. cd device && go test ./internal/v2/dav/... ./internal/v2/runtime/... ./internal/setup/... verbatim output.
5. Device cal/card check (operational): serial slow-send grep -o '"cal[^"]*"[^,]*' and card equivalent on /data/opendot/config.json (const Path). Pass: both absent/empty or https-only. Fail (http non-empty): STOP, record in diary, amend spec. Record output verbatim.
6. PM enters iCloud settings (CardURL https://contacts.icloud.com, account=Apple ID email, app-specific password). Build+deploy existing path.
7. Voice test: search known contact (proves REPORT against resolved collection); add Dot Test DeleteMe; PM verifies on iPhone + deletes manually (no DelContact). PUT only with PM present.
8. Grep both constructors: grep -n "dav.Client{" device/cmd/v2wire.go.

## 5. Risks
REPORT against p51 shard unproven until step 7 (discovery chain only is proven). Cache subset semantics persist. Memo duplicate probes concurrent. https breaks hypothetical http LAN DAV (step5 gate). Appendix A file contains PM email + DSID paths — scrub before committing; spike_icloud2.py likewise.
