package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const testToken = "qm_ag_test_token_value"

// newFakeQmail starts an httptest server that records every request path
// and body and answers from the scripted handler.
func newFakeQmail(t *testing.T, handler func(seq int, r *http.Request, body string) (int, string)) *fakeQmail {
	t.Helper()
	fq := &fakeQmail{bodies: map[string][]string{}}
	fq.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fq.mu.Lock()
		fq.paths = append(fq.paths, r.URL.Path+"?"+r.URL.RawQuery)
		fq.bodies[r.URL.Path] = append(fq.bodies[r.URL.Path], string(raw))
		fq.mu.Unlock()
		status, out := handler(fq.seq(r.URL.Path), r, string(raw))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(fq.srv.Close)
	return fq
}

type fakeQmail struct {
	srv    *httptest.Server
	mu     sync.Mutex
	paths  []string
	bodies map[string][]string
}

// seq is the number of requests seen for one path.
func (fq *fakeQmail) seq(path string) int {
	fq.mu.Lock()
	defer fq.mu.Unlock()
	return len(fq.bodies[path])
}

// callsTo counts recorded requests whose path contains suffix.
func (fq *fakeQmail) callsTo(suffix string) int {
	fq.mu.Lock()
	defer fq.mu.Unlock()
	n := 0
	for _, p := range fq.paths {
		if strings.Contains(p, suffix) {
			n++
		}
	}
	return n
}

// lastBody returns the most recent recorded body for a path suffix.
func (fq *fakeQmail) lastBody(suffix string) string {
	fq.mu.Lock()
	defer fq.mu.Unlock()
	var best []string
	for path, bodies := range fq.bodies {
		if strings.Contains(path, suffix) {
			best = bodies
		}
	}
	if len(best) == 0 {
		return ""
	}
	return best[len(best)-1]
}

func acct(url string) Account {
	return Account{BaseURL: url, Token: testToken, Mailbox: "q@smtco.co"}
}

func TestSearchSendsBearerAndMapsFields(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("mailbox") != "q@smtco.co" || r.URL.Query().Get("query") != "lease" || r.URL.Query().Get("limit") != "5" {
			t.Errorf("query params: %v", r.URL.RawQuery)
		}
		return 200, `{"messages":[` +
			`{"id":"m1","from":{"name":"Ada Lovelace","address":"ada@ex.com"},"subject":"Lease","snippet":"the lease","receivedAt":"2026-12-21T18:45:00Z","unread":true,"direction":"in"},` +
			`{"id":"m2","from":{"name":"","address":"bob@ex.com"},"subject":"Hi","receivedAt":"","unread":false,"direction":"out"}]}`
	})
	msgs, err := Search(context.Background(), acct(fq.srv.URL), "lease", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("len=%d", len(msgs))
	}
	if msgs[0].From != "Ada Lovelace <ada@ex.com>" || msgs[0].Subject != "Lease" || msgs[0].ReceivedAt != "2026-12-21T18:45:00Z" || !msgs[0].Unread || msgs[0].Direction != "in" {
		t.Fatalf("m1: %+v", msgs[0])
	}
	if msgs[1].From != "bob@ex.com" || msgs[1].Direction != "out" || msgs[1].ReceivedAt != "" {
		t.Fatalf("m2: %+v", msgs[1])
	}
	if msgs[0].Body != "" {
		t.Fatal("list rows must not carry a body")
	}
}

func TestReadMarksSeenAfterFetch(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/read"):
			if body != "" && body != "{}" {
				t.Errorf("read POST body = %q, want empty/{}", body)
			}
			return 200, `{}`
		case strings.HasPrefix(r.URL.Path, "/agent/messages/m1"):
			// camelCase bodyText: a fake emitting body_text would be false confidence.
			return 200, `{"id":"m1","bodyText":"The lease is signed."}`
		default:
			return 200, `{"messages":[{"id":"m1","from":{"name":"Ada","address":"ada@ex.com"},"subject":"Lease","direction":"in","unread":true}]}`
		}
	})
	msgs, err := Read(context.Background(), acct(fq.srv.URL), "lease", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Body != "The lease is signed." {
		t.Fatalf("%+v", msgs)
	}
	if fq.callsTo("/read") != 1 {
		t.Fatalf("mark-read calls = %d", fq.callsTo("/read"))
	}
}

func TestReadPartialOnMarkReadFailure(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/read"):
			return 500, `{"error":{"code":"internal","message":"mark failed"}}`
		case strings.HasPrefix(r.URL.Path, "/agent/messages/m"):
			return 200, `{"id":"m1","bodyText":"Body kept."}`
		default:
			return 200, `{"messages":[{"id":"m1","from":{"name":"Ada","address":"ada@ex.com"},"subject":"Lease","direction":"in"}]}`
		}
	})
	msgs, err := Read(context.Background(), acct(fq.srv.URL), "lease", 5)
	if err == nil {
		t.Fatal("want a joined error")
	}
	if !errors.Is(err, ErrServer) {
		t.Fatalf("err = %v", err)
	}
	if len(msgs) != 1 || msgs[0].Body != "Body kept." {
		t.Fatalf("bodies discarded: %+v", msgs)
	}
}

func TestSendDraftConfirmSendOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/agent/drafts":
			order = append(order, "draft")
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			order = append(order, "confirm")
			return 200, `{"confirmationToken":"ctok","expiresAt":"2026-12-22T00:05:00Z"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			order = append(order, "send")
			return 200, `{"ok":true,"idempotent":false}`
		}
		t.Errorf("unexpected path %q", r.URL.Path)
		return 500, `{}`
	})
	a := acct(fq.srv.URL)
	if err := Send(context.Background(), a, "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "draft,confirm,send" {
		t.Fatalf("order = %v", order)
	}
	var sent struct {
		ConfirmationToken string `json:"confirmationToken"`
		IdempotencyKey    string `json:"idempotencyKey"`
	}
	if err := json.Unmarshal([]byte(fq.lastBody("/send")), &sent); err != nil {
		t.Fatal(err, fq.lastBody("/send"))
	}
	if sent.ConfirmationToken != "ctok" {
		t.Fatalf("confirmation token forwarded = %q", sent.ConfirmationToken)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(sent.IdempotencyKey) {
		t.Fatalf("idempotency key = %q, want 32 hex chars", sent.IdempotencyKey)
	}
	// Identical content twice: the keys must differ (random per call, so
	// a second identical email is a distinct send, not a replay).
	first := sent.IdempotencyKey
	if err := Send(context.Background(), a, "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatal(err)
	}
	var second struct {
		IdempotencyKey string `json:"idempotencyKey"`
	}
	if err := json.Unmarshal([]byte(fq.lastBody("/send")), &second); err != nil {
		t.Fatal(err)
	}
	if second.IdempotencyKey == first {
		t.Fatalf("two identical sends reused the key %q", first)
	}
}

func TestSendConfirmationExpiredReconfirmsOnce(t *testing.T) {
	var mu sync.Mutex
	var confirms, sends int
	var firstKey, secondKey string
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			confirms++
			return 200, fmt.Sprintf(`{"confirmationToken":"ctok%d"}`, confirms)
		case strings.HasSuffix(r.URL.Path, "/send"):
			sends++
			var s struct {
				ConfirmationToken string `json:"confirmationToken"`
				IdempotencyKey    string `json:"idempotencyKey"`
			}
			_ = json.Unmarshal([]byte(body), &s)
			if sends == 1 {
				firstKey = s.IdempotencyKey
				return 403, `{"error":{"code":"confirmation_expired","message":"expired"}}`
			}
			secondKey = s.IdempotencyKey
			return 200, `{"ok":true,"idempotent":false}`
		}
		return 500, `{}`
	})
	if err := Send(context.Background(), acct(fq.srv.URL), "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatal(err)
	}
	if confirms != 2 || sends != 2 {
		t.Fatalf("confirms=%d sends=%d (want one re-confirm and one retry)", confirms, sends)
	}
	if firstKey == "" || firstKey != secondKey {
		t.Fatalf("keys: first=%q second=%q (the replay must reuse the same key)", firstKey, secondKey)
	}
}

func TestSendPersistentConfirmationExpiredReturnsSentinel(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 403, `{"error":{"code":"confirmation_expired","message":"expired"}}`
		}
		return 500, `{}`
	})
	err := Send(context.Background(), acct(fq.srv.URL), "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrConfirmExpired) {
		t.Fatalf("persistent expiry: %v, want ErrConfirmExpired", err)
	}
	if errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal("a refused send must not be outcome-unknown")
	}
}

func TestSendRefusals(t *testing.T) {
	// stage names the call the refusal lands on: the send-only codes
	// (kill switch, confirmation family, ownership, cap) exist only at
	// step 3, while validation and mailbox codes refuse the draft-create
	// call. A 500 internal MUST be injected at draft-create: at step 3 it
	// triggers the sanctioned recovery (§2.1) and a second 500 ends as
	// ErrOutcomeUnknown, not ErrServer.
	cases := []struct {
		code     string
		status   int
		stage    string
		sentinel error
	}{
		{"unauthorized", 401, "draft", ErrUnauthorized},
		{"scope_refused", 403, "draft", ErrScope}, // no draft scope
		{"unknown_mailbox", 404, "draft", ErrNotFound},
		{"draft_not_found", 404, "draft", ErrNotFound},
		{"message_not_found", 404, "draft", ErrNotFound},
		{"reply_target_not_found", 404, "draft", ErrNotFound},
		{"thread_not_found", 404, "draft", ErrNotFound},
		{"invalid_request", 400, "draft", ErrServer},
		{"internal", 500, "draft", ErrServer},
		{"agent_sending_disabled", 403, "send", ErrScope},
		{"draft_not_owned", 403, "send", ErrScope},
		{"confirmation_required", 403, "send", ErrConfirmExpired},
		{"confirmation_invalid", 403, "send", ErrConfirmExpired},
		{"confirmation_expired", 403, "send", ErrConfirmExpired},
		{"draft_changed", 409, "send", ErrServer},
		{"draft_already_sent", 409, "send", ErrServer},
		{"sending_not_enabled", 422, "send", ErrScope},
		{"cap_reached", 429, "send", ErrCapReached},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
				refuse := tc.stage == "draft" && r.URL.Path == "/agent/drafts" ||
					tc.stage == "send" && strings.HasSuffix(r.URL.Path, "/send")
				switch {
				case refuse:
					return tc.status, fmt.Sprintf(`{"error":{"code":%q,"message":"server said"}}`, tc.code)
				case r.URL.Path == "/agent/drafts":
					return 201, `{"draft":{"id":"d1"}}`
				case strings.HasSuffix(r.URL.Path, "/confirm"):
					return 200, `{"confirmationToken":"ctok"}`
				case strings.HasSuffix(r.URL.Path, "/send"):
					return 200, `{"ok":true,"idempotent":false}`
				}
				return 500, `{}`
			})
			err := Send(context.Background(), acct(fq.srv.URL), "bob@ex.com", "Hi", "Body")
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("code %s (stage %s): err = %v, want %v", tc.code, tc.stage, err, tc.sentinel)
			}
			if !strings.Contains(err.Error(), tc.code) {
				t.Fatalf("code %s: the error string drops the code: %v", tc.code, err)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatalf("code %s: token leaked: %v", tc.code, err)
			}
		})
	}
}

func TestValidationBeforeNetwork(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		return 200, `{"messages":[]}`
	})
	noToken := Account{BaseURL: fq.srv.URL, Mailbox: "q@smtco.co"}
	if _, err := Search(context.Background(), noToken, "lease", 5); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("empty token: %v", err)
	}
	if err := Send(context.Background(), noToken, "b@e.com", "s", "b"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("send with empty token: %v", err)
	}
	noMailbox := Account{BaseURL: fq.srv.URL, Token: testToken}
	if _, err := Search(context.Background(), noMailbox, "lease", 5); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("empty mailbox: %v", err)
	}
	if _, err := Search(context.Background(), acct(fq.srv.URL), "   ", 5); !errors.Is(err, ErrEmptyQuery) {
		t.Fatalf("empty query: %v", err)
	}
	if fq.callsTo("/agent/messages") != 0 {
		t.Fatalf("the server was hit %d times on validation failures", fq.callsTo("/agent/messages"))
	}
}

func TestCheck(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		if r.URL.Query().Get("limit") != "1" || r.URL.Query().Get("mailbox") != "q@smtco.co" {
			t.Errorf("check params: %v", r.URL.RawQuery)
		}
		return 200, `{"messages":[]}`
	})
	if err := Check(context.Background(), acct(fq.srv.URL)); err != nil {
		t.Fatal(err)
	}
	deny := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		return 401, `{"error":{"code":"unauthorized","message":"no"}}`
	})
	if err := Check(context.Background(), acct(deny.srv.URL)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("401: %v", err)
	}
}

func TestOversizeResponse(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+100)
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		return 200, `{"messages":[{"id":"m1","bodyText":"` + big + `"}]}`
	})
	if _, err := Search(context.Background(), acct(fq.srv.URL), "lease", 5); !errors.Is(err, ErrServer) {
		t.Fatalf("oversize response: %v", err)
	}
}

func TestDirectionPassthrough(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		return 200, `{"messages":[{"id":"m9","from":{"name":"Me","address":"q@smtco.co"},"subject":"Outgoing","direction":"out","unread":false}]}`
	})
	msgs, err := Search(context.Background(), acct(fq.srv.URL), "outgoing", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Direction != "out" {
		t.Fatalf("%+v", msgs)
	}
}

func TestQueryTruncationUTF16(t *testing.T) {
	var got string
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		got = r.URL.Query().Get("query")
		return 200, `{"messages":[]}`
	})
	emoji := strings.Repeat("😀", 101) // 101 runes, 202 UTF-16 units
	if _, err := Search(context.Background(), acct(fq.srv.URL), emoji, 5); err != nil {
		t.Fatal(err)
	}
	if units := utf16Units(got); units > 200 {
		t.Fatalf("sent %d UTF-16 units; the server rejects more than 200", units)
	}
	// The cut must not split a surrogate pair.
	for _, r := range got {
		if r == 0xFFFD {
			t.Fatalf("the query was cut mid-surrogate: %q", got)
		}
	}
	// ASCII at the cap passes through untouched.
	long := strings.Repeat("a", 200)
	if _, err := Search(context.Background(), acct(fq.srv.URL), long, 5); err != nil {
		t.Fatal(err)
	}
	if got != long {
		t.Fatalf("an ASCII 200-unit query was altered")
	}
}

func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// flakyTransport fails the first failSend /send requests at the
// transport boundary — a dial failure the client cannot tell from a
// lost response — while recording every /send request body it sees, so
// the test can compare the keys of BOTH attempts (a failed request
// never reaches the fake server).
type flakyTransport struct {
	failSend int
	seen     int
	err      error
	mu       sync.Mutex
	keys     []string
}

func (t *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/send") {
		var raw []byte
		if r.Body != nil {
			raw, _ = io.ReadAll(r.Body)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var s struct {
			IdempotencyKey string `json:"idempotencyKey"`
		}
		_ = json.Unmarshal(raw, &s)
		t.mu.Lock()
		t.keys = append(t.keys, s.IdempotencyKey)
		t.mu.Unlock()
		t.seen++
		if t.seen <= t.failSend {
			return nil, t.err
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestSendTransportFailureRecoversByReplay(t *testing.T) {
	// One transport failure on step 3: the recovery re-issues the same
	// draft + same key and the server replays it as idempotent success.
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a := acct(fq.srv.URL)
	ft := &flakyTransport{failSend: 1, err: errors.New("dial tcp: connection reset by peer")}
	a.HTTP = &http.Client{Transport: ft}
	if err := Send(context.Background(), a, "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatalf("the replay recovery should have succeeded: %v", err)
	}
	if len(ft.keys) != 2 || ft.keys[0] == "" || ft.keys[0] != ft.keys[1] {
		t.Fatalf("keys=%v (the recovery must reissue the same draft+key)", ft.keys)
	}

	// Both attempts fail transport-side: the outcome is genuinely
	// unknown, never "was not sent".
	fq2 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a2 := acct(fq2.srv.URL)
	a2.HTTP = &http.Client{Transport: &flakyTransport{failSend: 2, err: errors.New("dial tcp: connection reset by peer")}}
	err := Send(context.Background(), a2, "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("double transport failure: %v, want ErrOutcomeUnknown", err)
	}

	// A cancelled turn ctx is transport-class too: recovery on the dead
	// ctx fails instantly and must be outcome-unknown, not "not sent".
	fq3 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a3 := acct(fq3.srv.URL)
	a3.HTTP = &http.Client{Transport: &flakyTransport{failSend: 2, err: fmt.Errorf("post: %w", context.Canceled)}}
	err = Send(context.Background(), a3, "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("cancelled ctx: %v, want ErrOutcomeUnknown", err)
	}
}

func TestSendInternal500RecoversThenUnknown(t *testing.T) {
	// A 500 internal on step 3 may follow a server-side commit, so it
	// recovers once; a second 500 leaves the outcome unknown.
	var mu sync.Mutex
	var sends int
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			sends++
			if sends == 1 {
				return 500, `{"error":{"code":"internal","message":"queue send failed"}}`
			}
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	if err := Send(context.Background(), acct(fq.srv.URL), "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatalf("a 500 internal must recover by replay: %v", err)
	}
	if sends != 2 {
		t.Fatalf("sends=%d, want the one sanctioned recovery", sends)
	}

	fq2 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 500, `{"error":{"code":"internal","message":"queue send failed"}}`
		}
		return 500, `{}`
	})
	err := Send(context.Background(), acct(fq2.srv.URL), "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("double 500: %v, want ErrOutcomeUnknown", err)
	}
}

func TestSendCapReachedDoesNotRecover(t *testing.T) {
	var sends int
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			sends++
			return 429, `{"error":{"code":"cap_reached","message":"cap"}}`
		}
		return 500, `{}`
	})
	err := Send(context.Background(), acct(fq.srv.URL), "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrCapReached) {
		t.Fatalf("cap: %v, want ErrCapReached", err)
	}
	if errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal("a pre-commit refusal must not be outcome-unknown")
	}
	if sends != 1 {
		t.Fatalf("sends=%d, want 1 (a definitive refusal must not recover)", sends)
	}
}

func TestTokenNeverInErrorStrings(t *testing.T) {
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		return 401, `{"error":{"code":"unauthorized","message":"token rejected"}}`
	})
	_, err := Search(context.Background(), acct(fq.srv.URL), "lease", 5)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token leaked: %v", err)
	}
}

// TestDialFailureWrappedErrServerAndTransport is the FINDING-1 node: the
// spec's §8 row requires a dial error wrapped ErrServer, and the
// ErrTransport marker is what keeps the Send recovery gate able to tell
// transport apart from a definitive refusal now that the error is
// ErrServer-typed. The *url.Error must stay reachable in the chain, and
// the token must stay out of the message.
func TestDialFailureWrappedErrServerAndTransport(t *testing.T) {
	// A closed port: the dial fails before any byte is written.
	a := Account{BaseURL: "http://127.0.0.1:1", Token: testToken, Mailbox: "q@smtco.co"}
	_, err := Search(context.Background(), a, "lease", 5)
	if err == nil {
		t.Fatal("want a dial error")
	}
	if !errors.Is(err, ErrServer) {
		t.Fatalf("dial error is not ErrServer (§8): %v", err)
	}
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("dial error is not ErrTransport: %v", err)
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Fatalf("the *url.Error is not reachable in the chain: %v", err)
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("the underlying dial detail is lost: %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token leaked into the transport error: %v", err)
	}
	// errors.Is context.Canceled must still work through the double wrap:
	// a cancelled turn ctx is transport-class (§2.1). An already-cancelled
	// context fails client.Do before any dial.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Search(ctx, Account{BaseURL: "http://127.0.0.1:1", Token: testToken, Mailbox: "q@smtco.co"}, "lease", 5)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("context.Canceled not reachable through the wrap: %v", err)
	}
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("a cancelled ctx is not transport-class: %v", err)
	}
	if !errors.Is(err, ErrServer) {
		t.Fatalf("a cancelled ctx is not wrapped ErrServer: %v", err)
	}
}

// The recovery matrix must be UNCHANGED by the wrap: a transport failure
// on step 3 still recovers by replay (same draft + same key), a double
// transport failure still ends ErrOutcomeUnknown, and a cancelled ctx is
// still transport-class. The ErrServer half of the wrap must not make
// the gate treat transport as a definitive refusal.
func TestTransportWrapKeepsRecoveryMatrix(t *testing.T) {
	// Transport failure then success: replay recovery, exactly one mail.
	fq := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a := acct(fq.srv.URL)
	ft := &flakyTransport{failSend: 1, err: errors.New("dial tcp: connection reset by peer")}
	a.HTTP = &http.Client{Transport: ft}
	if err := Send(context.Background(), a, "bob@ex.com", "Hi", "Body"); err != nil {
		t.Fatalf("transport replay recovery broke: %v", err)
	}
	if len(ft.keys) != 2 || ft.keys[0] == "" || ft.keys[0] != ft.keys[1] {
		t.Fatalf("keys=%v (the recovery must reissue the same draft+key)", ft.keys)
	}

	// Double transport failure: ErrOutcomeUnknown, never ErrServer alone
	// and never "was not sent".
	fq2 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a2 := acct(fq2.srv.URL)
	a2.HTTP = &http.Client{Transport: &flakyTransport{failSend: 2, err: errors.New("dial tcp: connection reset by peer")}}
	err := Send(context.Background(), a2, "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("double transport failure: %v, want ErrOutcomeUnknown", err)
	}

	// A cancelled ctx on step 3: recovery on the dead ctx fails
	// instantly, still ErrOutcomeUnknown.
	fq3 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 200, `{"ok":true,"idempotent":true}`
		}
		return 500, `{}`
	})
	a3 := acct(fq3.srv.URL)
	a3.HTTP = &http.Client{Transport: &flakyTransport{failSend: 2, err: fmt.Errorf("post: %w", context.Canceled)}}
	err = Send(context.Background(), a3, "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("cancelled ctx: %v, want ErrOutcomeUnknown", err)
	}

	// A definitive refusal after the wrap: the recovery gate must still
	// refuse — ErrCapReached without ErrTransport never recovers.
	fq4 := newFakeQmail(t, func(seq int, r *http.Request, body string) (int, string) {
		switch {
		case r.URL.Path == "/agent/drafts":
			return 201, `{"draft":{"id":"d1"}}`
		case strings.HasSuffix(r.URL.Path, "/confirm"):
			return 200, `{"confirmationToken":"ctok"}`
		case strings.HasSuffix(r.URL.Path, "/send"):
			return 429, `{"error":{"code":"cap_reached","message":"cap"}}`
		}
		return 500, `{}`
	})
	err = Send(context.Background(), acct(fq4.srv.URL), "bob@ex.com", "Hi", "Body")
	if !errors.Is(err, ErrCapReached) || errors.Is(err, ErrTransport) {
		t.Fatalf("cap: %v (a refusal must not carry or be classified as transport)", err)
	}
}
