// Package mail reads and sends email through the qmail Agent API.
// The mailbox password never touches the Dot: one scoped, revocable
// agent token (qm_ag_…) authenticates every call and is never logged
// and never included in an error string.
package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Account is one qmail mailbox accessed through the Agent API.
type Account struct {
	BaseURL string // e.g. https://qmail.smtco.co (no trailing path)
	Token   string // qm_ag_… bearer token; never logged
	Mailbox string // q@smtco.co (the real mailbox, never an alias)
	HTTP    *http.Client
}

// Message is one mail row as the server stores it.
type Message struct {
	ID         string
	From       string // "Name <addr>" when a name is stored, else the address
	Subject    string
	Snippet    string
	Body       string // GET one only; "" in list results
	ReceivedAt string // RFC3339 from the server (received_at), "" if absent
	Unread     bool
	Direction  string // "in" | "out" from list rows — spoken prefix
}

// Sentinels wrap every failure this package returns so the runtime can
// speak the right line with errors.Is.
var (
	ErrNotConfigured  = errors.New("mail: qmail is not configured")
	ErrEmptyQuery     = errors.New("mail: empty search")
	ErrUnauthorized   = errors.New("mail: qmail rejected the token")
	ErrScope          = errors.New("mail: token cannot do that for this mailbox")
	ErrNotFound       = errors.New("mail: message not found")
	ErrCapReached     = errors.New("mail: daily send cap reached")
	ErrConfirmExpired = errors.New("mail: send confirmation expired")
	ErrOutcomeUnknown = errors.New("mail: send outcome unknown") // step-3 recovery also failed transport-side; mail may be sent
	ErrServer         = errors.New("mail: qmail server error")
	ErrTransport      = errors.New("mail: transport failed") // dial, DNS, timeout, lost or severed response; always wrapped together with ErrServer
)

const (
	defaultLimit  = 5
	maxLimit      = 50 // server clamp too (MAX_LIST_LIMIT)
	responseLimit = 1 << 20
	// Server-side JS-length caps (agent.ts); JS length counts UTF-16
	// code units, so the client truncates by units, not runes.
	maxQueryUnits   = 200
	maxSubjectUnits = 998
	maxBodyUnits    = 500000
)

// DefaultClient returns the shared timeout client (dav idiom).
func DefaultClient() *http.Client { return &http.Client{Timeout: 15 * time.Second} }

func (a Account) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return DefaultClient()
}

func (a Account) validate() error {
	if a.BaseURL == "" || a.Token == "" || a.Mailbox == "" {
		return ErrNotConfigured
	}
	return nil
}

// Search returns up to n messages matching the query, newest first.
func Search(ctx context.Context, a Account, query string, n int) ([]Message, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	q := truncateUTF16(strings.TrimSpace(query), maxQueryUnits)
	if q == "" {
		return nil, ErrEmptyQuery
	}
	n = clampLimit(n)
	v := url.Values{"mailbox": {a.Mailbox}, "query": {q}, "limit": {fmt.Sprintf("%d", n)}}
	body, err := a.do(ctx, http.MethodGet, "/agent/messages?"+v.Encode(), "")
	if err != nil {
		return nil, err
	}
	return decodeList(body)
}

// Read is Search that fetches every body and marks each message read.
// Fetched messages are never discarded: a GET or mark-read failure mid
// loop returns the messages fetched so far together with the joined
// error (partial read beats unreachable).
func Read(ctx context.Context, a Account, query string, n int) ([]Message, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	msgs, err := Search(ctx, a, query, n)
	if err != nil {
		return nil, err
	}
	var errs []error
	for i := range msgs {
		b, err := a.do(ctx, http.MethodGet, "/agent/messages/"+url.PathEscape(msgs[i].ID), "")
		if err != nil {
			errs = append(errs, err)
			break
		}
		bodyText, derr := decodeOneBody(b)
		if derr != nil {
			errs = append(errs, fmt.Errorf("%w: message %s: %v", ErrServer, msgs[i].ID, derr))
			continue
		}
		msgs[i].Body = bodyText
		if _, err := a.do(ctx, http.MethodPost, "/agent/messages/"+url.PathEscape(msgs[i].ID)+"/read", "{}"); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return msgs, fmt.Errorf("%w: %s", ErrServer, errors.Join(errs...))
	}
	return msgs, nil
}

// Send creates a draft, confirms it, and sends it with a random
// idempotency key generated BEFORE the draft exists — a rand failure
// must not orphan a draft server-side. One recovery re-issue is
// sanctioned on step 3 only: a transport failure (incl. ctx
// cancellation), 403 confirmation_expired, or 500 internal may follow a
// server-side commit, so the same draft id + same key is re-sent once
// and the server's same-draft replay makes that safe. Definitive
// pre-commit refusals return their sentinel directly. A recovery that
// fails transport-side or with 500 returns ErrOutcomeUnknown: the mail
// may be sent, and the runtime must never say it was not.
func Send(ctx context.Context, a Account, to, subject, body string) error {
	if err := a.validate(); err != nil {
		return err
	}
	key, err := newKey()
	if err != nil {
		return err // no draft exists yet: nothing orphaned
	}
	draftBody, _ := json.Marshal(map[string]any{
		"mailbox":  a.Mailbox,
		"to":       []string{to},
		"subject":  truncateUTF16(subject, maxSubjectUnits),
		"bodyText": truncateUTF16(body, maxBodyUnits),
	})
	raw, err := a.do(ctx, http.MethodPost, "/agent/drafts", string(draftBody))
	if err != nil {
		return err
	}
	var created struct {
		Draft struct {
			ID string `json:"id"`
		} `json:"draft"`
	}
	if err := strictJSON(raw, &created); err != nil {
		return fmt.Errorf("%w: draft: %v", ErrServer, err)
	}
	id := created.Draft.ID
	if id == "" {
		return fmt.Errorf("%w: draft has no id", ErrServer)
	}

	confirm := func() (token string, err error) {
		raw, err := a.do(ctx, http.MethodPost, "/agent/drafts/"+url.PathEscape(id)+"/confirm", "{}")
		if err != nil {
			return "", err
		}
		var c struct {
			ConfirmationToken string `json:"confirmationToken"`
		}
		if err := strictJSON(raw, &c); err != nil {
			return "", fmt.Errorf("%w: confirm: %v", ErrServer, err)
		}
		if c.ConfirmationToken == "" {
			return "", fmt.Errorf("%w: confirm returned no token", ErrServer)
		}
		return c.ConfirmationToken, nil
	}
	send := func(token string) error {
		b, _ := json.Marshal(map[string]string{"confirmationToken": token, "idempotencyKey": key})
		_, err := a.do(ctx, http.MethodPost, "/agent/drafts/"+url.PathEscape(id)+"/send", string(b))
		return err
	}

	token, err := confirm()
	if err != nil {
		return err
	}
	err = send(token)
	if err == nil {
		return nil
	}
	// Step-3 outcome rule: recovery only on transport-class failure,
	// confirmation_expired, or a 5xx. Definitive pre-commit refusals
	// return directly — the mail was not sent.
	if !recoverableSendFailure(err) {
		return err
	}
	// Re-confirm first when the failure was a confirmation code; the
	// token is single-use and the 5-minute TTL may have lapsed. A
	// re-confirm failure classifies like any recovery failure, except
	// that a persistent confirmation refusal is definitive ("was not
	// sent" is true: the send never left pre-commit).
	if errors.Is(err, ErrConfirmExpired) {
		token, err = confirm()
		if err != nil {
			return classifyRecoveryFailure(err)
		}
	}
	// The ctx may have died with the transport failure; a recovery on a
	// dead ctx fails instantly and lands in ErrOutcomeUnknown below.
	err = send(token)
	if err == nil {
		return nil
	}
	return classifyRecoveryFailure(err)
}

// classifyRecoveryFailure decides the sentinel for a failed recovery
// attempt (§2.1 recovery-failure classification). A definitive
// post-replay pre-commit refusal means the send never committed — that
// sentinel returns directly. Transport-class or 5xx means the first
// attempt may have committed: ErrOutcomeUnknown.
func classifyRecoveryFailure(err error) error {
	if errors.Is(err, ErrConfirmExpired) {
		return err
	}
	if recoverableSendFailure(err) {
		return fmt.Errorf("%w: %s", ErrOutcomeUnknown, err.Error())
	}
	return err
}

// recoverableSendFailure reports whether err is transport-class (any
// non-sentinel HTTP/dial failure, incl. wrapped context.Canceled) or an
// HTTP-5xx on step 3 — the outcomes where the server may have committed
// the send before answering. A 5xx with an undecodable body still
// counts (§2.1: undecodable → ErrServer with the status preserved).
func recoverableSendFailure(err error) bool {
	// Transport-class FIRST: since the §8 wrap, a transport error also
	// satisfies ErrServer, so the definitive-sentinel list below would
	// misclassify it and stop the recovery. ErrTransport is the marker,
	// detected explicitly — never by fall-through.
	if errors.Is(err, ErrTransport) {
		return true
	}
	if errors.Is(err, ErrConfirmExpired) {
		return true
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.status >= 500
	}
	for _, s := range []error{ErrUnauthorized, ErrScope, ErrNotFound, ErrCapReached, ErrServer, ErrNotConfigured, ErrEmptyQuery, ErrOutcomeUnknown} {
		if errors.Is(err, s) {
			// A definitive sentinel: pre-commit refusals (scope, cap,
			// draft_changed 409, …) never recover.
			return false
		}
	}
	// Defensive default for anything unclassified: a lost outcome is
	// treated as recoverable rather than risk a false "was not sent".
	return true
}

// Check validates the token, scope, and mailbox with one list call.
func Check(ctx context.Context, a Account) error {
	if err := a.validate(); err != nil {
		return err
	}
	v := url.Values{"mailbox": {a.Mailbox}, "limit": {"1"}}
	_, err := a.do(ctx, http.MethodGet, "/agent/messages?"+v.Encode(), "")
	return err
}

func clampLimit(n int) int {
	if n <= 0 {
		return defaultLimit
	}
	if n > maxLimit {
		return maxLimit
	}
	return n
}

// newKey is 16 random bytes as 32 hex chars (server requires 8-200).
func newKey() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("%w: idempotency key: %v", ErrServer, err)
	}
	return hex.EncodeToString(b), nil
}

// baseURL normalises a bare host ("qmail.smtco.co") to https://, which
// users type into the setup form; without a scheme http.NewRequest
// fails with unsupported protocol scheme "".
func (a Account) baseURL() string {
	u := strings.TrimSpace(strings.TrimRight(a.BaseURL, "/"))
	if u != "" && !strings.Contains(u, "://") {
		u = "https://" + u
	}
	return u
}

func (a Account) do(ctx context.Context, method, path, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL()+path, strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrServer, err)
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client().Do(req)
	if err != nil {
		// Transport-class: dial failure, DNS failure, timeout, or a
		// cancelled context. §8 requires the dial error wrapped in
		// ErrServer; ErrTransport marks it so the Send recovery gate
		// can tell transport apart from a definitive refusal without
		// relying on the error being untyped. All three are %w, so
		// errors.Is/As still reach the original *url.Error (and
		// context.Canceled through it). The token is never in the
		// message: the header is not part of url.Error.
		return nil, fmt.Errorf("%w: %w: %w", ErrServer, ErrTransport, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	if err != nil {
		// A severed response mid-read is the same lost-outcome class as
		// a failed dial: transport-class AND a server failure, and the
		// same honest default applies. Marked ErrTransport so the Send
		// recovery gate classifies it explicitly, not by fall-through.
		return nil, fmt.Errorf("%w: %w: %w", ErrServer, ErrTransport, err)
	}
	if len(raw) > responseLimit {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrServer, responseLimit)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, nil
	}
	return nil, decodeError(resp.StatusCode, raw)
}

// decodeOneBody extracts bodyText from a GET-one response. The spec pins
// the camelCase key but not the envelope: the flat message object is
// tried first, then a {message:{…}} wrapper (flagged in the report). A
// message with an empty body is not an error — the key must be present.
func decodeOneBody(raw []byte) (string, error) {
	var flat struct {
		BodyText *string `json:"bodyText"`
	}
	if err := json.Unmarshal(raw, &flat); err == nil && flat.BodyText != nil {
		return *flat.BodyText, nil
	}
	var wrapped struct {
		Message struct {
			BodyText *string `json:"bodyText"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Message.BodyText != nil {
		return *wrapped.Message.BodyText, nil
	}
	return "", errors.New("no bodyText in response")
}

// jsonMessage mirrors the server's camelCase keys.
type jsonMessage struct {
	ID   string `json:"id"`
	From struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	} `json:"from"`
	Subject    string `json:"subject"`
	Snippet    string `json:"snippet"`
	BodyText   string `json:"bodyText"`
	ReceivedAt string `json:"receivedAt"`
	Unread     bool   `json:"unread"`
	Direction  string `json:"direction"`
}

func decodeList(raw []byte) ([]Message, error) {
	var page struct {
		Messages []jsonMessage `json:"messages"`
	}
	if err := strictJSON(raw, &page); err != nil {
		return nil, fmt.Errorf("%w: list: %v", ErrServer, err)
	}
	out := make([]Message, 0, len(page.Messages))
	for _, m := range page.Messages {
		from := m.From.Address
		if m.From.Name != "" {
			from = m.From.Name + " <" + m.From.Address + ">"
		}
		out = append(out, Message{
			ID: m.ID, From: from, Subject: m.Subject, Snippet: m.Snippet,
			ReceivedAt: m.ReceivedAt, Unread: m.Unread, Direction: m.Direction,
		})
	}
	return out, nil
}

// strictJSON decodes one response body and surfaces decode failures as
// ErrServer instead of silently returning zero values.
func strictJSON(raw []byte, v any) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%w: response: %v", ErrServer, err)
	}
	return nil
}

// apiError is a decoded {error:{code,message}} envelope. The code is
// carried for the code-first mapping; the HTTP status backs the
// outcome-unknown classification when the body is undecodable.
type apiError struct {
	sentinel error
	code     string
	message  string
	status   int
}

func (e *apiError) Error() string {
	if e.code == "" {
		return e.sentinel.Error() + ": " + e.message
	}
	return e.sentinel.Error() + ": " + e.code + ": " + e.message
}
func (e *apiError) Unwrap() error { return e.sentinel }

// decodeError maps a non-2xx response by its code first (403 is
// overloaded: scope, kill switch, confirmation family, draft ownership
// all arrive as 403), falling back to the status.
func decodeError(status int, raw []byte) error {
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	code, message := env.Error.Code, env.Error.Message
	sentinel := func() error {
		switch code {
		case "unauthorized":
			return ErrUnauthorized
		case "scope_refused", "agent_sending_disabled", "draft_not_owned", "sending_not_enabled":
			return ErrScope
		case "confirmation_required", "confirmation_invalid", "confirmation_expired":
			return ErrConfirmExpired
		case "unknown_mailbox", "message_not_found", "draft_not_found", "reply_target_not_found", "thread_not_found":
			return ErrNotFound
		case "draft_already_sent", "draft_changed":
			return ErrServer
		case "cap_reached":
			return ErrCapReached
		case "invalid_request", "internal":
			return ErrServer
		case "":
			// Undecodable envelope: fall through to the status mapping.
		default:
			return ErrServer
		}
		switch {
		case status == 401:
			return ErrUnauthorized
		case status == 403:
			return ErrScope
		case status == 404:
			return ErrNotFound
		case status == 429:
			return ErrCapReached
		}
		return ErrServer
	}()
	return &apiError{sentinel: sentinel, code: code, message: message, status: status}
}

// truncateUTF16 cuts s to at most max UTF-16 code units without
// splitting a surrogate pair. JS string length counts units, not runes,
// so this is the only cut that matches the server's caps. Hand-rolled:
// golang.org/x/text is not vendored (go.sum check, implementation round 1).
func truncateUTF16(s string, max int) string {
	units := 0
	for i, r := range s {
		u := 1
		if r > 0xFFFF {
			u = 2
		}
		if units+u > max {
			return s[:i]
		}
		units += u
	}
	return s
}
