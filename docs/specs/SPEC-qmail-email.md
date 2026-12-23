# SPEC: Email via qmail Agent API (replace IMAP/SMTP)

**Date:** 2026-12-22
**Author:** Supervisor (openDot)
**Status:** Draft — for adversarial audit
**Implements:** PM request 2026-12-22 ("the email needs to change to use a different email system… qmail system")
**Depends on:** SPEC-time-date-tools rev 4 (shipped v0.1.12); fix/calendar-contacts-date-window (empty-name ask idiom, shipped PR #61)
**Target branch:** fix/qmail-email (off `main` @ `87263b3`)

DISCOVERY:
- Read `device/internal/v2/mail/mail.go`: `Account{Address,Password,OAuth,IMAPHost,IMAPPort,IMAPTLS,SMTPHost,SMTPPort,SMTPTLS,Dial}`; `Search` (BODY.PEEK, no \Seen) / `Read` (marks \Seen) / `Send` (SMTP+APPEND Sent) / `Check` / `Discover`. Errors are untyped `errors.New("mail: …")` — no sentinels (dav layer has `ErrAuth` etc.; mail does not).
- Read `device/cmd/v2wire.go`: `wireTools` binds `rt.MailSearch/MailRead/MailSend` (:20-22); `mailAccount()` reads cfg, `EmailReady()` gate, `mail.Discover` fallback when hosts empty (:33-56); `listMail` (:65-84) formats only `m.From+" — "+m.Subject` — `m.Body`/`m.Date` are fetched then discarded (traced).
- Read `device/internal/v2/runtime/runtime.go`: func fields (:38-40); exec routing (:703-709); `mailResult` (:1374): fn error → outcome{text+exact "I could not reach the mailbox.", log=err.Error(), ok:false}; len==0 → exact "No matching email."; success → joined lines, text only. **Spoken path (audit round 2, traced):** one LLM round-trip per turn (Decide :433-437 → speakCalls :448-481); tool `text` with no `exact` is joined verbatim and **spoken** — there is NO model paraphrase of tool results (`web_search` is not a precedent: llm/client.go runs search server-side and returns a short answer). Consequences for §2.3: body length == spoken length; cap it client-side. `sendMail` (:1388-1405): `!strings.Contains(to,"@")` → error outcome (returned as Go error, see §3); else `rt.stage("Email "+to+", subject "+subject+". "+body+". Send it?", run)` where run → MailSend, success "Sent.". `stage` (:895) appends " Say yes to save, or no to cancel." to exact. Tool defs (:773-775). No mail prefetch (Prefetch covers reminders + list_events only).
- Read `device/internal/opendotcfg/v2.go`: fields `EmailAddress, EmailPassword, EmailOAuth, IMAPHost, IMAPPort, IMAPTLS, SMTPHost, SMTPPort, SMTPTLS`; `EmailReady()` = address && (password||oauth) (:237); `Secrets()` includes EmailPassword+EmailOAuth (log redaction).
- Read `device/internal/setup/page.html` (:668-678) + `v2form.go` (:80-84): setup form email section.
- Read qmail `src/routes/agent.ts` (all 6 endpoints + refusals), `src/lib/agent.ts` (token row, scopes shape `{mailboxes:{id:{read,draft,send}}}`, `mailboxAllows` requires active && !is_alias_of), `src/http.ts` (error envelope `{error:{code,message}}`), seed script (q@snowymountaintattoo.com = alias of q@smtco.co).
- Read `device/internal/v2/dav/dav.go` HTTP idiom: shared client `&http.Client{Timeout: 15s}` (`DefaultClient()`, :74-78).
- Architecture owner: `device/internal/v2/mail` owns transport; `device/cmd/v2wire.go` owns account construction; `runtime` owns outcomes/speech; `opendotcfg` owns config fields.
- Existing patterns to copy: dav HTTPS+sentinel-error client; `searchContacts` empty-name ask (PR #61); `stage()` confirm flow; `listEvents` window-in-log.

> Compliance: transport behind the existing `MailSearch/MailRead/MailSend` seams; no runtime tool-surface change beyond §2.5; ARCHITECTURE.md mail section updated in the same commit (§9).

---

## 1. Overview

**Problem.** The Dot's email uses hand-rolled IMAP/SMTP (`mail.go`, 531 lines) with the mailbox password stored in plaintext in `config.json`. `listMail` discards message bodies and dates, so `read_email` cannot read content. Empty query produces the false spoken error "I could not reach the mailbox." (same defect class as the fixed contacts bug; seen in tool.log 2026-12-22T01:40Z). Only 3 validation tests exist.

**Solution.** Replace the transport with the qmail Agent API (`https://qmail.smtco.co/agent/*`, Bearer `qm_ag_` token): list/read/send over HTTPS, server-enforced draft confirmation, scoped revocable token, no plaintext mailbox password on the Dot.

**Scope**

| In | Out |
|---|---|
| New `mail` HTTPS client (§2.1) | qmail server changes of any kind |
| Config fields + `EmailReady` + `Secrets` (§2.2) | Minting the agent token (PM, done — token exists) |
| `v2wire.go` rewiring (§2.3) | Attachments (metadata only, v1) |
| Empty-query ask outcome (§2.4) | Mail prefetch (separate follow-up) |
| Body+date in spoken results (§2.4) | Removing old JSON fields from the struct (kept, ignored — §2.2); **but** the setup form gains explicit clear-fields so the plaintext password can be wiped (§2.2, §2.6) |
| Setup form fields (§2.6) | Migration of old IMAP config values |
| Tests (§2.7, §7 rows) + CI list (§9) | IMAP/SMTP code kept as fallback (deleted — §8) |

**Principles.** (1) Same runtime seams and spoken contracts except where a fix is the point. (2) Server is the authority on send permission (draft/confirm/send); the Dot's yes-gate remains the human gate. (3) No secret in `tool.log`: token joins `Secrets()` redaction and is never included in error strings.

## 2. Changes by File

### 2.1 `device/internal/v2/mail/mail.go` — REPLACE (new file, ~330 lines)

Delete the IMAP/SMTP client (`imap` type, `smtpSend`, `Discover`, `login`, `quote`, `fetch`, `append`, `searchIDs`, `literalSize`, `protocolLine`). New API — same three entry points the wiring uses, all context-first, errors as sentinels (copy dav idiom):

```go
package mail

// Account is one qmail mailbox accessed through the Agent API.
type Account struct {
    BaseURL  string // e.g. https://qmail.smtco.co (no trailing path)
    Token    string // qm_ag_… bearer token; never logged
    Mailbox  string // q@smtco.co (the real mailbox, never an alias)
    HTTP     *http.Client // nil → DefaultClient() (15s timeout, dav idiom)
}

type Message struct {
    ID         string
    From       string // "Name <addr>" as stored server-side fields allow
    Subject    string
    Snippet    string
    Body       string // GET one only; "" in list results
    ReceivedAt string // RFC3339 from server (received_at), "" if absent
    Unread     bool
    Direction  string // "in" | "out" from list rows — spoken prefix (§2.3)
}

var (
    ErrNotConfigured = errors.New("mail: qmail is not configured")
    ErrEmptyQuery    = errors.New("mail: empty search")
    ErrUnauthorized  = errors.New("mail: qmail rejected the token")
    ErrScope         = errors.New("mail: token cannot do that for this mailbox")
    ErrNotFound      = errors.New("mail: message not found")
    ErrCapReached    = errors.New("mail: daily send cap reached")
    ErrConfirmExpired = errors.New("mail: send confirmation expired")
    ErrOutcomeUnknown = errors.New("mail: send outcome unknown") // step-3 recovery also failed transport-side; mail may be sent
    ErrServer        = errors.New("mail: qmail server error")
)

func Search(ctx context.Context, a Account, query string, n int) ([]Message, error)
func Read(ctx context.Context, a Account, query string, n int) ([]Message, error)
func Send(ctx context.Context, a Account, to, subject, body string) error
func Check(ctx context.Context, a Account) error
```

Transport rules (traced against `agent.ts`, audit round 1):
- Base URL: trim trailing `/`. Every request: `Authorization: Bearer <Token>`, `Accept: application/json`. POSTs: `Content-Type: application/json`.
- Timeout: `a.HTTP` or package default `&http.Client{Timeout: 15 * time.Second}` (dav.go:74 idiom). **No blind retries.** The ONE sanctioned retry is inside `Send` step 3 (below): a transport error or unusable-confirmation after a step-3 attempt re-issues step 3 ONCE with the same draft+key — the server's same-draft replay (`200 {idempotent:true}`, agent.ts:598-607) makes that safe. Every other call is single-shot; a lost response outside `Send`'s step 3 surfaces as an error (see §8).
- Response limit: read bodies with `io.LimitReader(r, 1<<20)`; overflow → `ErrServer` wrapped. (Server caps: bodyText 500_000 chars at draft-create (agent.ts:34 MAX_BODY_CHARS), list rows carry snippet only; a single GET-one body can be large, hence the 1 MiB guard. There is **no** `bodyTruncated` field and no 12000-char cap — audit verified 0 grep hits.)
- Error envelope: non-2xx → decode `{error:{code,message}}` best-effort, map by **code first** (403 is overloaded in agent.ts — scope, kill switch, confirmation-expired, draft-not-owned all use 403 via `auditRefusal`; status alone cannot disambiguate):
  | code | sentinel |
  |---|---|
  | `unauthorized` (401) | ErrUnauthorized |
  | `scope_refused` (403) | ErrScope |
  | `agent_sending_disabled` (403, kill switch) | ErrScope |
  | `confirmation_required` (403, no confirmation hash on draft) | ErrConfirmExpired — **unreachable in-flow** (client always confirms first, agent.ts:636); defensive mapping only |
  | `confirmation_invalid` (403, already-used OR token mismatch) | ErrConfirmExpired — **unreachable in-flow** (fresh confirm token, used once); defensive mapping only. Only `confirmation_expired` is reachable (5-min TTL) and triggers the re-confirm retry |
  | `confirmation_expired` (403) | ErrConfirmExpired — the ONLY reachable confirmation refusal; Send re-confirms once (§2.1 Send) |
  | `draft_not_owned` (403) | ErrScope |
  | `unknown_mailbox`, `message_not_found`, `draft_not_found`, `reply_target_not_found` (404) | ErrNotFound |
  | `thread_not_found` (404, reply path only — spec never sends `inReplyToMessageId`) | ErrNotFound — **unreachable from this client**; mapping kept harmless/defensive (audit round 3) |
  | `draft_already_sent` (409) | ErrServer variant in Send — **unreachable from this client**: same draft + same key returns `200 {idempotent:true}` BEFORE the 409 check (agent.ts:598-607); 409 fires only when keys differ, and this client never changes key within a call. Mapping kept defensive (audit round 4) |
  | `draft_changed` (409) | ErrServer |
  | `sending_not_enabled` (422) | ErrScope |
  | `cap_reached` (429) | ErrCapReached |
  | `invalid_request` (400, ValidationError) | ErrServer wrapped with code+message |
  | `internal` (500, http.ts routeError catch-all) | ErrServer |
  | anything else / undecodable | ErrServer (status preserved in message) |
  (Exhaustive vs agent.ts audit rounds 1-5 grep: 6 errorJson codes + 11 auditRefusal codes, overlapping on `reply_target_not_found` (emitted by both paths) = 16 distinct codes, plus `internal` and `invalid_request` = 18 names total. Phantom names `confirmation_used`/`sending_disabled` do not exist as codes — `confirmation_used` is a metadata reason only.)
  Returned error format: `fmt.Errorf("%w: %s: %s", sentinel, code, message)` — code+server message allowed (operator-written, speakable); **never** the token, never the request body. Runtime logs pass through `redact.Apply` with the token in `Secrets()` (verified: logTool re-applies redaction; §2.2 adds the token).
- Validation (before any network): `BaseURL=="" || Token=="" || Mailbox==""` → ErrNotConfigured. `Search`/`Read` with `TrimSpace(query)==""` → ErrEmptyQuery (runtime maps to ask, §2.4). `n<=0 → 5`; `n>50 → 50` (server clamps too, agent.ts MAX_LIST_LIMIT=50).
  **Query length:** the server rejects `query.length > 200` where JS `length` counts **UTF-16 code units** (agent.ts) — a rune-count truncation does NOT prevent the 400 (audit round 2: 101 emoji = 101 runes = 202 units). Client truncates by **UTF-16 units**: encode query as UTF-16 (`golang.org/x/text/encoding/unicode` — check if already vendored; else hand-roll: iterate runes, count 1 unit for BMP, 2 for >U+FFFF) and cut at ≤200 units without splitting a surrogate pair. Server-side this is a no-op for ASCII (the common case) and exact for emoji/CJK-extended text.
  **Subject/body caps (audit round 3 LOW):** the server also caps `subject ≤ 998` and `bodyText ≤ 500_000` **JS chars** (agent.ts:461-465). Voice input cannot realistically exceed these; the client truncates subject to ≤998 UTF-16 units and body to ≤500_000 UTF-16 units (same helper as query) before draft-create, so a pathological model output fails soft (truncated send) instead of a 400 refusal. No spoken marker on truncation (send readback already speaks subject+body via stage()).
- `Search`: `GET /agent/messages?mailbox=<Mailbox>&query=<q>&limit=<n>` (url.Values encoding).
  Empty `query` param is legal server-side (lists newest) — the client still rejects empty queries itself (ErrEmptyQuery) so the runtime can ask.
  Map `messages[]` → `[]Message` (From: `from.name+" <"+from.address+">"` when name non-empty else address; `ReceivedAt=receivedAt`; `Unread=unread`; **`Direction=direction`** — list rows include sent mail (`direction:"out"`) unless `unread=true`; §2.3 prefixes spoken lines accordingly). Order: server newest-first; keep server order.
- `Read`: Search, then for each message `GET /agent/messages/<id>` (fills Body from the **`bodyText`** JSON key (camelCase, agent.ts:394); inbound bodies are **uncapped** server-side — ingest moves >64 KiB to R2 with no length cap (audit round 4); the client 1 MiB LimitReader is the only guard, and overflow → ErrServer for that message only, partial semantics below), then `POST /agent/messages/<id>/read` with `{}`.
  **Mark-read failure semantics (audit #6):** if the GET succeeded but POST fails, DO NOT discard fetched bodies. Return all fetched messages plus a joined error `errors.Join(errs...)` wrapped once (`fmt.Errorf("%w: %s", ErrServer, joined)`); runtime speaks the messages and logs the error (mailResult success-with-error path, §2.4.3). If a GET fails mid-loop, return messages fetched so far + the error joined the same way (partial read beats unreachable).
- `Send` (key first, then draft→confirm→send, ctx-checked between each):
  0. **Generate the idempotency key BEFORE creating any draft**: 16 bytes `crypto/rand` → 32 hex chars (server requires 8–200 chars, agent.ts:579). Rand failure → ErrServer, **no draft created** (generating after step 1 orphans one). **Why random, not a content hash (audit #1, simulated):** the server stores `agent:<tokenId>:<key>` under a **global UNIQUE** partial index on `messages.idempotency_key` (migrations/0002_outbound.sql:5), but its replay check is **per-draft**. A deterministic content key therefore (a) makes a legitimate second identical email fail 500, and (b) breaks any cross-call retry (new draft + same key → unique violation → 500). Random-per-call keys make distinct sends distinct; the same key is reused only for the in-call step-3 retry below.
  1. `POST /agent/drafts` `{mailbox, to:[to], subject, bodyText: body}` → **201** `{draft:{id,…}}` (`draftSummary`). Missing/empty `draft.id` → ErrServer. (Draft scope only — a draft-scoped token CAN create drafts; `sending_not_enabled`/kill switch/cap are enforced at send, not here.)
  2. `POST /agent/drafts/<id>/confirm` `{}` → `{confirmationToken, expiresAt}`. **TTL 5 minutes** (`CONFIRMATION_TTL_MS`, lib/agent.ts:9). Empty token → ErrServer.
  3. `POST /agent/drafts/<id>/send` `{confirmationToken, idempotencyKey}`.
  - **Step-3 outcome rule (audit rounds 4-6):** after the first step-3 attempt, ONE recovery is issued ONLY on (a) transport error/timeout (incl. ctx cancellation — see below), (b) `confirmation_expired`, or (c) **500 `internal`** (audit round 6 BUG #14: step 3 commits via `DB.batch` (agent.ts:849) and only THEN awaits `SEND_QUEUE.send` (:867); a queue failure throws into `routeError` → 500 `internal` **with the mail already committed** (row left `delivery_status='scheduled'`, no sweeper re-enqueues it) — indistinguishable client-side from a pre-commit 500 (batch failing atomically), so a 500 on ANY step-3 attempt is outcome-unknown-class and MUST trigger recovery). Definitive **pre-commit refusals do NOT trigger recovery** and return their sentinel directly: `ErrScope` (scope/kill-switch/sending-disabled), `ErrCapReached`, `ErrNotFound`, `draft_changed`→ErrServer. Recovery = re-confirm first if the failure was a confirmation code, then re-issue step 3 ONCE with the **same draft id + same key**. Server replay (`200 {idempotent:true}`, agent.ts:598-607) makes a committed-but-unseen send return success exactly once — no duplicate.
  - **Recovery-failure classification (audit round 5 BUG #10, proof corrected round 6 BUG #15):** the recovery attempt's outcome decides the sentinel. Soundness rests on an unstated-until-now assumption, here named: **token, mailbox, scopes, and draft id are unchanged between the two attempts** (true by construction — same `Send` call, same `Account`, same draft). Under that assumption, six checks run BEFORE the replay check (`unauthorized`, key-length `invalid_request`, `draft_not_found`, `draft_not_owned`, `unknown_mailbox`, `scope_refused` send-scope — agent.ts:573-594) and all six passed on attempt 1, so they pass identically on recovery; reaching any POST-replay refusal therefore proves no prior commit (had attempt 1 committed, the replay check would have fired first). So: recovery returns definitive post-replay pre-commit refusal (kill switch, confirmation family exhausted, `draft_changed`, cap, sending-disabled) → that sentinel, spoken "was not sent" is TRUE. Recovery fails transport-side, OR returns 500/`internal` (may follow a commit) → **`ErrOutcomeUnknown`** — runtime speaks *"I may have sent that — please check your Sent folder before asking again"* (§2.4), never "The email was not sent."
  - **Ctx cancellation (audit round 5 BUG #11):** a cancelled turn ctx (barge-in/button) surfaces as a transport-class error wrapping `context.Canceled`. Treat it EXACTLY like a step-3 transport failure (recovery on the dead ctx fails instantly → ErrOutcomeUnknown). Do NOT special-case `context.Canceled` to ErrServer — that would speak the false "was not sent" line (log-only, since playback is cancelled too, but logged outcomes must stay honest).
  - **`draft_already_sent` (409): unreachable from this client** — same draft + same key returns `200 {idempotent:true}` before the 409 check (agent.ts:598-607); 409 requires a different key on an already-sent draft, which this client never sends. If it ever arrives → ErrServer (defensive).
  - `409 draft_changed` → ErrServer wrapped.
  - `429 cap_reached` → ErrCapReached (runtime speaks the cap line, §2.4).
  - Success: `{ok:true, idempotent:bool}` — both are success. (`idempotent:true` only on same-draft replay.)
  - **Restart honesty:** if the process dies between the yes-gate and `Send`, nothing was drafted (draft creation happens inside `Send`, after the yes). If the person says yes and `Send` fails mid-flow, an orphan draft may exist server-side — visible/editable in the PWA, never auto-sent. Acceptable; documented, no cleanup endpoint exists.
- `Check`: `GET /agent/messages?mailbox=<Mailbox>&limit=1` → nil on 2xx (validates token + scope + mailbox in one call; server audits it as `agent.list`, acceptable).

### 2.2 `device/internal/opendotcfg/v2.go` — ADD fields, change readiness

Add (near existing email fields, same JSON tag style):
```go
QmailURL     string `json:"qmailURL,omitempty"`     // https://qmail.smtco.co
QmailToken   string `json:"qmailToken,omitempty"`   // qm_ag_… bearer token
QmailMailbox string `json:"qmailMailbox,omitempty"` // q@smtco.co
```
- `EmailReady()` = `QmailURL && QmailToken && QmailMailbox` all non-empty (trimmed). `EmailAddress` is NOT required: the From identity is server-side (the mailbox), never sent by the client. The old password/oauth path is gone from readiness.
- `Secrets()`: ADD `f.V2.QmailToken` (keep EmailPassword/EmailOAuth in the list — old values may still sit in existing configs during migration).
- Old fields (`EmailPassword, EmailOAuth, IMAPHost/Port/TLS, SMTPHost/Port/TLS, EmailAddress`) **stay in the struct and JSON** (ignored by the new transport) for one release — removing JSON fields risks config round-trip loss on downgrade; removal is a follow-up after v0.1.14 ships clean. `Defaults()` IMAPTLS/SMTPTLS defaults unchanged (harmless).
- **Migration honesty (audit):** keeping the fields means the **plaintext password stays on disk** in existing `config.json` files. That is not acceptable silently: §2.6 adds explicit clear-checkboxes (`clearEmailPassword`, `clearQmailToken`) that zero the stored value on save (**default unchecked** — clearing happens only on the operator's explicit action in the same save that installs the token). `Secrets()` keeps the old secrets listed while present so logs stay redacted during migration.

### 2.3 `device/cmd/v2wire.go` — REWIRE

- `mailAccount()` (:33-56) → build `mail.Account{BaseURL: f.V2.QmailURL, Token: f.V2.QmailToken, Mailbox: f.V2.QmailMailbox}`; gate `f.EmailReady()` else `mail.ErrNotConfigured` wrapped → return `errors.New("email is not set up")` (keep the string the runtime already surfaces). **Delete** the `mail.Discover` fallback block (:43-54) and `domainOf` (:58-63) if unused elsewhere (grep: only mailAccount uses it).
- `listMail` (:65-84): keep signature `func(ctx, q string, markSeen bool) ([]string, error)` (wireTools binds it). Formatting lives in a NEW pure package `device/internal/v2/mailfmt` (audit round 3 HIGH #1/#2 — `device/cmd` does not build off-target: `bindings/mic` is `//go:build server`, `dead_code_test.go:38-40` already documents cmd as unrunnable in CI; nodes there cannot execute):
  `mailfmt.Lines(msgs []mail.Message, withBody bool, loc *time.Location) []string` — pure, stdlib+mail only, host-buildable. **Nil-loc contract (audit round 4 BUG #5):** `time.Time.In(nil)` panics, so `Lines` treats `loc==nil` as `time.Local` (house pattern: `listEvents`/`Prefetch` fall back to `time.Local` on `Zone()` error). Rule: `if loc == nil { loc = time.Local }` as the first line of `Lines`, plus a test `TestLinesNilLocDoesNotPanic`. Caller derivation: `listMail` reads cfg via `mailAccount` — change `mailAccount` to ALSO return the resolved `*time.Location` (`loc, _ := f.Zone(); if loc==nil {loc=time.Local}` — `Zone()` never returns nil loc + nil err except Local default which is non-nil; the guard is belt-and-braces); `listMail` passes it to `Lines`. `listMail` becomes: account → Search/Read → `mailfmt.Lines(...)`. New formatting (fixes body/date loss):
  - **Direction prefix (audit #5):** list rows carry `direction`; sent mail (`out`) must never be spoken as incoming. Line prefix: `Direction=="out"` → `"Sent: "`; otherwise `""`.
  - `search_email` (withBody=false): per message one line: `From — Subject (Mon Dec 21, 6:45 PM)`; when `ReceivedAt==""` omit the parenthetical. Traced data: list gives `receivedAt` (ISO string) — parse with `time.RFC3339`, render **in the device zone** (`cfg.Zone()` via `mailAccount`'s cfg — pass `loc` into `mailfmt.Lines`; there is no `locations` config field — audit round 3); parse failure → omit date, never error the whole call. (Rendering in UTC would speak "2:45 AM" for a 6:45 PM local mail — audit round 2.)
  - `read_email` (withBody=true): header line as above + body. **Tool text is spoken verbatim modulo URL stripping** (`stripSpokenURLs`, runtime.go:624 — URLs in bodies are stripped before speech; bodies should avoid relying on URLs surviving). No model paraphrase round-trip exists, so the body MUST be capped at format time: truncate `Body` to **2000 runes** (approx. 2–3 minutes spoken per message at TTS rates; 5 messages max) and append `…` when cut. Format per message: `<From> — <Subject> (<date>): <Body≤2000 runes>`; if Body=="" line is header only. (Snippet is never used in read output.)
  - Keep the 5-message cap (`mail.Read/Search(...,5)`).
- `sendMail` (:86-92): unchanged shape, calls `mail.Send` (§2.1 three-step). No IMAP Sent-append anymore (server stores the sent message + thread).

### 2.4 `device/internal/v2/runtime/runtime.go` — outcome fixes

1. **Empty query ask** (copy PR #61 contacts idiom): in `mailResult` (:1374), before calling fn: `if strings.TrimSpace(q)==""` → `outcome{text:"What topic should I search for in your email?", exact:same, log:"empty query", ok:true}`. Also map `errors.Is(err, mail.ErrEmptyQuery)` to the same outcome (defensive; note runtime already imports errors). Keep one path primary: the TrimSpace guard; the Is-branch documented as defensive like contacts.
2. **Cap-reached line**: `errors.Is(err, mail.ErrCapReached)` in `mailResult`… no — cap only occurs on send. In `sendMail`'s stage run func: on ErrCapReached return spoken text `"I cannot send more email today — the daily limit is reached."` with the error (stage/confirm speaks the returned text if non-empty — traced confirm(): `text, err := p.run(ctx)`; text used when err!=nil and non-empty). Other Send errors: text "The email was not sent." (existing). ErrConfirmExpired (persistent) also speaks "The email was not sent." — log carries the code for diagnosis. **ErrOutcomeUnknown** (step-3 recovery also failed transport-side): spoken text `"I may have sent that — please check your Sent folder before asking again."` with the error — NEVER "was not sent" (it may be in the inbox; audit round 4 BUG #4).
3. **Success-with-error path (audit #6):** `mailResult` currently treats any fn error as unreachable. Change: if `len(lines)>0` and err!=nil → speak the lines joined (success text path) with `log:"partial: "+err.Error()` and `ok:true` (messages were fetched; mark-read/list lagged). If `len(lines)==0` and err!=nil → existing unreachable outcome. `listMail` must therefore return partial lines + joined error together (§2.1 Read semantics) — the `([]string, error)` signature already allows both non-nil.
4. **Success text unchanged** ("Sent."). `read_email`/`search_email` success outcomes unchanged (joined lines; body now included via §2.3 — runtime code untouched for the pure-success path).
5. Tool descriptions (:773-775): `read_email`: "Read matching email, including the body text." `search_email`: "Search the mailbox by topic. Returns sender, subject and date." `send_email`: unchanged.
6. Imports: runtime.go adds `device/internal/v2/mail` import for the `errors.Is` mappings (mail imports stdlib only → no cycle; verified mail.go import block).

### 2.5 `device/internal/v2/runtime/runtime.go` — NO other changes

exec routing, `stage`, `visible` tool names/params unchanged.

### 2.6 `device/internal/setup/page.html` + `v2form.go`

- page.html email section: replace password/IMAP/SMTP inputs with: `Qmail URL` (text, `qmailURL`), `Qmail agent token` (password input, `qmailToken`, placeholder Saved pattern copied from emailPassword), `Qmail mailbox` (text, `qmailMailbox`). Keep `emailAddress` field (human label; harmless). Update the help paragraph: "Use a qmail agent token (qm_ag_…). It is stored on this Dot and is not shown again. Mailbox must be the real mailbox, e.g. q@smtco.co — aliases are refused by the server."
- **Clear-fields (audit migration):** add two checkboxes in the email section: `Clear saved email app password` (`clearEmailPassword`) and `Clear saved qmail token` (`clearQmailToken`), both **unchecked by default**. When checked on save, v2form zeroes the stored value.
- v2form.go: clear handling runs **BEFORE** `setText` (audit round 2): `if form.Get("clearEmailPassword")=="1" { next.V2.EmailPassword="" }` (same for token). Order matters — `setText` only writes non-empty values, so clear-first then a typed value wins (operator intent: replace), while clear-after-setText would destroy a just-typed token and silently un-ready email. Then `setText(&next.V2.QmailURL,"qmailURL")`, `setText(&next.V2.QmailToken,"qmailToken")`, `setText(&next.V2.QmailMailbox,"qmailMailbox")`. Remove IMAP/SMTP setText lines (:83-84) — old form fields gone. **Do not** add validation that rejects unknown old keys (form posts are lenient today).

### 2.7 `device/internal/v2/mail/mail_test.go` — REPLACE

Fake `httptest.Server` (std lib; plain HTTP httptest ok since Account.BaseURL is used verbatim). Tests:
1. `TestSearchSendsBearerAndMapsFields` — assert Authorization header == "Bearer qm_ag_test", query params mailbox/query/limit; map list JSON incl. from.name join, receivedAt, unread, **direction**.
2. `TestReadMarksSeenAfterFetch` — GET one returns **`bodyText`** (camelCase JSON key, agent.ts:394 — a fake server emitting `body_text` would be false confidence, audit round 4); assert POST /read called once with `{}`; messages carry Body.
3. `TestReadPartialOnMarkReadFailure` — GET succeeds, POST /read returns 500 → Read returns the fetched messages **and** a non-nil joined error (audit #6); bodies not discarded.
4. `TestSendDraftConfirmSendOrder` — httptest records call order draft→confirm→send; assert confirmationToken from step 2 forwarded; assert idempotencyKey is 32 hex chars and **differs between two Send calls** with identical content (audit #1 — random per-call).
5. `TestSendConfirmationExpiredReconfirmsOnce` — step 3 first returns 403 `confirmation_expired` → client re-confirms and retries send once with the **same** draft id and **same** idempotency key → 200. Persistent expiry → ErrConfirmExpired.
6. `TestSendRefusals` — table by **code**: unauthorized→ErrUnauthorized, scope_refused→ErrScope, sending-disabled code→ErrScope, confirmation_expired→ErrConfirmExpired, draft_not_owned→ErrScope, unknown_mailbox→ErrNotFound, draft_changed(409)→ErrServer, sending_not_enabled(422)→ErrScope, cap_reached(429)→ErrCapReached, internal(500)→ErrServer; error string contains code, never contains token.
7. `TestValidationBeforeNetwork` — empty token → ErrNotConfigured; empty query → ErrEmptyQuery; server hit count 0 (counter handler).
8. `TestCheck` — limit=1 list call; 401 → ErrUnauthorized.
9. `TestOversizeResponse` — handler writes >1MiB → ErrServer (LimitReader).
10. `TestDirectionPassthrough` — list row with `direction:"out"` maps to `Message.Direction=="out"` (feeds §2.3 prefix; node for R-7).

### 2.8 `device/internal/v2/mailfmt/` — NEW package (audit round 3 HIGH #1/#2)

`device/cmd` **cannot** host tests: it imports `bindings/mic` (`//go:build server`) and fails off-target (`go test ./cmd/...` → build constraints exclude all Go files; verified this round; repo already documents this at `dead_code_test.go:38-40`). So:
- `mailfmt.go`: `Lines(msgs []mail.Message, withBody bool, loc *time.Location) []string` per §2.3 (direction prefix, header format, zone-rendered date, 2000-rune body cap). Pure function, no I/O.
- `mailfmt_test.go`: R-2 node `TestLinesIncludeBodyAndDate`, R-7 node direction case (`TestLinesPrefixSent`), R-9 node `TestLinesBodyCapped` — all here, same package as the mutations (co-location rule satisfied by construction).
- CI adds `./internal/v2/mailfmt/...` (host-buildable: stdlib + mail types only). **Never** add `./cmd/...` to CI.
Runtime tests (runtime_test.go, append — grep existing mail cases first): empty-query ask outcome (MailSearch stub must NOT be called), ErrCapReached spoken line via sendMail+confirm flow (follow existing stage tests), partial-lines success-with-error outcome (§2.4.3), description strings contain "body".

**Files NOT changed** (already correct):
- `device/internal/v2/runtime/runtime.go` exec/stage/visible plumbing — seams reused as-is.
- `device/internal/v2/dav/*` — untouched; only its HTTP-client idiom is copied.
- qmail server (`/home/mushy/projects/qmail`) — read-only reference; no server change needed.
- `controller/*` — no email surface there.

## 3. Data Flow

```
Person: "read my email about the lease"
→ runtime exec read_email{query} (:705)
→ readMail → mailResult (empty? ask outcome) → rt.MailRead (v2wire listMail markSeen=true)
→ mailAccount() (cfg: QmailURL/Token/Mailbox; EmailReady gate)
→ mail.Read: GET /agent/messages?query=lease&limit=5
             per msg: GET /agent/messages/:id → POST /agent/messages/:id/read
→ []Message{From,Subject,Body,ReceivedAt,Direction} → lines "From — Subject (Mon Dec 21, 6:45 PM): <body ≤2000 runes>"
→ outcome{text: joined} → speakCalls speaks it verbatim (no paraphrase round-trip — audit round 2)

Person: "email Bob about Friday"
→ send_email{to,subject,body} → sendMail → stage(readback)  [yes-gate, unchanged]
→ person: yes → confirm runs MailSend (mail.Send)
→ POST /agent/drafts (201) → POST confirm (5-min TTL token) → POST send {confirmationToken, idempotencyKey=random128}
→ 200 {ok:true} → spoken "Sent."   | 429 → spoken cap line (§2.4.2)   | 403 confirmation_expired → re-confirm once, retry once (same draft+key)
```

Return-value handling: every helper's error is wrapped with its sentinel (`%w`) so `errors.Is` works at the runtime layer; HTTP status/code preserved in the message for `tool.log` (redacted of token via `Secrets()`).

## 4. File Change Summary

| File | Change | Lines | Risk |
|---|---|---|---|
| `device/internal/v2/mail/mail.go` | replace IMAP/SMTP with HTTPS agent client | 531 → ~330 | Med — new transport, fake-server tests |
| `device/internal/v2/mail/mail_test.go` | replace | 154 → ~300 | Low |
| `device/internal/opendotcfg/v2.go` | +3 fields, EmailReady, Secrets | +10 | Low |
| `device/cmd/v2wire.go` | mailAccount + listMail rework, drop Discover/domainOf | ~-30 net | Low–Med |
| `device/internal/v2/runtime/runtime.go` | empty-query ask, cap line, descriptions, import | ~+25 | Low |
| `device/internal/v2/runtime/runtime_test.go` | +tests | +~120 | Low |
| `device/internal/v2/mailfmt/` (**new**) | pure formatter + tests (R-2/R-7/R-9 nodes) | +~200 | Low |
| `device/internal/setup/page.html`, `v2form.go` | form fields + clear-checkboxes (clear BEFORE setText) | ~±20 | Low |
| `.github/workflows/emos-checks.yml` | add `./internal/v2/mail/...` + `./internal/v2/mailfmt/...` (**never** `./cmd/...` — cmd doesn't build off-target) | 1 line | Low |

## 5. Implementation Order

1. `opendotcfg` fields/readiness/secrets (+ compile).
2. `mail` package + tests (fake server green standalone).
3. `v2wire` rewiring + runtime outcome fixes (+ runtime tests).
4. Setup form.
5. Full package + CI-list packages green; gofmt/vet.
6. On-device smoke (PM): set qmail fields in setup UI, ask each §8 case.

## 6. Acceptance Criteria

- [ ] `search_email` with empty query asks "What topic…" and makes **no** HTTP call.
- [ ] `read_email` returns sender, subject, date, **and body (≤2000 runes/message)**; marks exactly the returned messages read server-side; a mark-read failure still speaks the fetched bodies (partial outcome, §2.4.3).
- [ ] `send_email` flow: draft→confirm→send observed at fake server in order; yes-gate unchanged; two identical-content sends use **different** idempotency keys and both succeed (audit #1); `confirmation_expired` retries once with same draft+key (the only reachable confirmation refusal); a first-attempt transport timeout **or 500 `internal`** recovers via the same-draft replay (exactly one mail); double transport failure speaks the outcome-unknown line, never "was not sent" (R-11a/R-11b).
- [ ] 429 cap → spoken cap line, `ok:false` outcome logged.
- [ ] Error-code table (§2.1) maps by code — all 16 distinct agent.ts codes + `internal` + `invalid_request`: unauthorized, scope_refused, agent_sending_disabled, confirmation_required, confirmation_invalid, confirmation_expired, draft_not_owned, unknown_mailbox, message_not_found, draft_not_found, reply_target_not_found, thread_not_found, draft_already_sent, draft_changed, sending_not_enabled, cap_reached, internal, invalid_request → correct sentinels (test table).
- [ ] Token never appears in any returned error string or tool.log line (grep test).
- [ ] Old IMAP/SMTP symbols gone: `grep -rn "IMAP\|SMTP\|BODY.PEEK\|AUTHENTICATE" device/internal/v2/mail/` returns 0 (except historical comments — aim 0).
- [ ] Alias mailbox configured → server 404 `unknown_mailbox` (resolveMailbox rejects aliases) surfaces as spoken "I could not reach the mailbox." (honest unreachable; setup help text warns).
- [ ] Sent mail in results is prefixed "Sent: " (direction round-trip, R-7).
- [ ] CI: `emos-checks.yml` Go line includes `./internal/v2/mail/...` and `./internal/v2/mailfmt/...` (and NOT `./cmd/...` — cmd fails off-target, verified); both packages pass on a host runner (CGO on).

## 7. Acceptance rows (SPEC-47)

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | Empty email query asks for a topic and never calls the server | `runtime_test.go::TestMailEmptyQueryAsks` | drop the TrimSpace guard in `mailResult` (call fn with "") | 2026-12-22 |
| R-2 | read_email returns body text, not only sender+subject | `mailfmt_test.go::TestLinesIncludeBodyAndDate` (same package as mutation — audit r3) | `mailfmt.Lines` drops Body (revert to From—Subject) | 2026-12-22 |
| R-3 | Two identical-content sends are independent (distinct random idempotency keys, both delivered) | `mail_test.go::TestSendDraftConfirmSendOrder` (asserts keys differ across calls) | replace random key with content hash sha256(to\|subject\|body) | 2026-12-22 |
| R-4 | Daily cap refusal speaks the cap line, not unreachable/crash | `runtime_test.go::TestSendMailCapReachedSpeaksCapLine` | map ErrCapReached to the "could not reach" outcome | 2026-12-22 |
| R-5 | Token never appears in errors/logs | `mail_test.go::TestSendRefusals` (assert !Contains(err, token) per row) | include Authorization header in wrapped error | 2026-12-22 |
| R-6 | EmailReady requires the qmail triple, not the old password | `opendotcfg` test `TestEmailReadyQmail` | readiness falls back to password check | 2026-12-22 |
| R-7 | Sent mail is never spoken as incoming | `mailfmt_test.go::TestLinesPrefixSent` | drop the `Direction=="out"` prefix branch | 2026-12-22 |
| R-8a | Mark-read failure returns fetched bodies + joined error (mail layer does not discard) | `mail_test.go::TestReadPartialOnMarkReadFailure` | `Read` aborts on mark-read error discarding bodies (return nil, err) | 2026-12-22 |
| R-8b | Partial lines are spoken, not replaced by the unreachable line | `runtime_test.go::TestMailPartialReadSpeaksBodies` | `mailResult` treats any error as unreachable (drop §2.4.3 branch) | 2026-12-22 |
| R-9 | Spoken read_email body is capped (tool text is spoken verbatim) | `mailfmt_test.go::TestLinesBodyCapped` (same package as mutation) | remove the 2000-rune truncation in `mailfmt.Lines` | 2026-12-22 |
| R-10 | Emoji-heavy query is truncated by UTF-16 units, never 400s | `mail_test.go::TestQueryTruncationUTF16` | truncate by runes instead of UTF-16 units | 2026-12-22 |
| R-11a | Double transport failure at send returns ErrOutcomeUnknown (not ErrServer) | `mail_test.go::TestSendTransportFailureRecoversByReplay` (same package as mutation) | return ErrServer on recovery failure instead of ErrOutcomeUnknown | 2026-12-22 |
| R-11b | ErrOutcomeUnknown speaks the may-have-sent warning, never "was not sent" | `runtime_test.go::TestSendMailOutcomeUnknownSpeaksWarning` (mutation in runtime: map ErrOutcomeUnknown to the not-sent text) | replace the ErrOutcomeUnknown branch text with "The email was not sent." | 2026-12-22 |

Mutation diffs to be registered under `device/internal/v2/runtime/testdata/mutations/` at implementation time (same convention as SPEC-time-date-tools §7); nodes above are the contract. **Co-location rule (audit #4):** each mutation and its node must live in the same Go package; R-2/R-7/R-9 mutations are in `device/internal/v2/mailfmt` with nodes in `mailfmt_test.go` (audit round 3: `device/cmd` cannot host executable tests off-target, so the formatter lives in `mailfmt`, not cmd).

## 8. Edge Cases

| Case | Expected behavior |
|---|---|
| Empty/whitespace query | Ask outcome, no HTTP call (R-1) |
| Query >200 **UTF-16 units** (server ValidationError 400 `invalid_request`; JS length counts units, emoji = 2) | Client pre-truncates by UTF-16 units to ≤200, never splitting a surrogate pair (§2.1 validation, R-10); if server still 400s → ErrServer → spoken unreachable |
| Query of 101+ emoji / CJK-extended text | Truncated to 100 emoji (200 units) client-side; search proceeds |
| Token expired/revoked (401 `unauthorized`) | ErrUnauthorized → spoken unreachable; log shows code `unauthorized` |
| Token lacks **draft** scope (403 `scope_refused` at draft-create) | ErrScope → spoken "The email was not sent." |
| Token lacks **send** scope / kill switch / sending disabled (403/422 at send only) | ErrScope → spoken "The email was not sent." (draft may exist server-side; PWA-visible, never auto-sent) |
| Alias mailbox in config | Server `resolveMailbox` rejects aliases → 404 `unknown_mailbox` → ErrNotFound → spoken unreachable; setup help warns (real mailbox required) |
| Daily cap hit (429 `cap_reached`) | Spoken cap line (R-4) |
| Confirmation expired at send (403 `confirmation_expired`, 5-min TTL — the only reachable confirmation refusal) | Re-confirm once + retry send once (same draft+key); persistent → ErrConfirmExpired → spoken "The email was not sent." (`confirmation_required`/`confirmation_invalid` map to the same sentinel defensively; unreachable in-flow) |
| Draft already sent (409 `draft_already_sent`) | **Unreachable from this client** (same draft+key replays as `200 {idempotent:true}` first); defensive ErrServer if it ever arrives |
| Step-3 transport failure (timeout/reset after possible server commit) OR first-attempt 500 `internal` (may follow the `DB.batch` commit, before queue send) | ONE recovery re-issue (same draft+key) → server replay returns success, exactly one mail; if recovery also fails transport-side OR returns 500/`internal` (may follow a commit) → ErrOutcomeUnknown → spoken "may have sent — check Sent folder" (R-11a/R-11b), NEVER "was not sent" |
| Response lost after server accepted send, person re-asks in a NEW turn | New yes-gate → new `Send` call → new draft + new random key → a second identical email IS delivered (no cross-call dedup). Accepted: the yes-gate is the human decision point; documented limitation (audit #1 — deterministic keys are worse: they 500) |
| Two legitimate identical emails in one day | Both delivered (distinct random keys; audit simulation) |
| Server returns body >1MiB or non-JSON | ErrServer; runtime speaks unreachable (0 lines) or partial bodies (§2.4.3); no panic (LimitReader + decode error check) |
| Message with no from_name / no received_at | From=address only; date parenthetical omitted |
| Sent mail in search results (`direction:"out"`) | Spoken with "Sent: " prefix (R-7) |
| Mark-read POST fails after GETs succeeded | Bodies still spoken (partial outcome §2.4.3, R-8a/R-8b); error logged |
| Network down / DNS fail | Dial error wrapped ErrServer → spoken unreachable, logged |

## 9. ARCHITECTURE.md Updates Required

- Mail transport section: IMAP/SMTP → qmail Agent API; config fields; token handling; remove plaintext-password note.
- CI (audit-verified absent): `internal/v2/mail` is **not** in `emos-checks.yml` today. Add `./internal/v2/mail/...` and `./internal/v2/mailfmt/...` to the Go test line (§4) so the new tests actually run in CI; verify host build (CGO on, same as runtime in PR #61). **Never add `./cmd/...`** — cmd fails off-target (`bindings/mic` is server-tagged; `dead_code_test.go:38-40` documents this; verified this round).

---
*Self-audit (Rule 9): every signature above traced to source read this session (agent.ts endpoints/shapes, http.ts envelope, runtime seams, cfg fields). Items flagged for the adversarial audit: Read abort semantics (§2.1), idempotency-key recipe collision surface, description wording risk, removed-field downgrade behaviour.*
