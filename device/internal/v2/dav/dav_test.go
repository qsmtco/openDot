package dav

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testPassword = "app-password-value"

func TestDiscoverSearchAndDotOrigin(t *testing.T) {
	const password = testPassword
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !strings.HasPrefix(r.URL.Path, "/.well-known/") && (!ok || user != "a@ex.com" || pass != password) {
			http.Error(w, "nope "+password, 401)
			return
		}
		switch {
		case r.URL.Path == "/.well-known/carddav":
			w.Header().Set("Location", "/book/")
			w.WriteHeader(302)
		case r.Method == "REPORT" && strings.Contains(r.URL.Path, "/book"):
			io.WriteString(w, "BEGIN:VCARD\nFN:Shawn Pettigrove\nEMAIL:a@ex.com\nEND:VCARD\nBEGIN:VCARD\nFN:Shawn at the shop\nEMAIL:b@ex.com\nEND:VCARD\n")
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, ".ics"):
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "X-OPENDOT-ORIGIN:dot") {
				t.Fatal(string(body))
			}
			if r.Header.Get("Content-Type") != "text/calendar" {
				t.Fatal(r.Header.Get("Content-Type"))
			}
			w.WriteHeader(201)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	loc, err := Discover(context.Background(), srv.Client(), srv.URL, "carddav")
	if err != nil || !strings.Contains(loc, "/book/") {
		t.Fatal(loc, err)
	}
	if _, err := Discover(context.Background(), srv.Client(), srv.URL, "imap"); err == nil {
		t.Fatal("kind")
	}
	c := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: password, HTTP: srv.Client()}
	people, err := c.SearchContacts(context.Background(), "Shawn")
	if err != nil || len(people) != 2 {
		t.Fatalf("%v %v", people, err)
	}
	bad := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: "wrong-password-value", HTTP: srv.Client()}
	_, err = bad.SearchContacts(context.Background(), "Shawn")
	if err == nil || strings.Contains(err.Error(), "wrong-password-value") {
		t.Fatal(err)
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	err = c.PutEvent(context.Background(), Event{UID: "lunch", Title: "Lunch", Start: time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC), Origin: "dot", Alarm: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PutEvent(context.Background(), Event{}); err == nil {
		t.Fatal("empty event")
	}
}

func TestReadyRejectsHTTPAndEmptyHost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	httpBase := "http" + strings.TrimPrefix(srv.URL, "https")
	c := &Client{Base: httpBase + "/book/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.SearchContacts(context.Background(), "Shawn"); err == nil {
		t.Fatal("http accepted")
	}
	if hits.Load() != 0 {
		t.Fatal("http request hit server")
	}
	c2 := &Client{Base: "https:///book/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c2.SearchContacts(context.Background(), "Shawn"); err == nil {
		t.Fatal("empty host accepted")
	}
	if hits.Load() != 0 {
		t.Fatal("empty-host request hit server")
	}
}

func TestAuthErrorRedactedAnd403NotAuth(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Forbidden") == "1" {
			w.WriteHeader(403)
			io.WriteString(w, "forbidden "+testPassword)
			return
		}
		http.Error(w, "nope "+testPassword, 401)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	_, err := c.SearchContacts(context.Background(), "Shawn")
	if err == nil || !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatal("password leaked")
	}
	// 403 via a transport that tags the request is not available here; use a
	// handler-level switch on path instead.
	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, "forbidden "+testPassword)
	}))
	defer srv2.Close()
	c2 := &Client{Base: srv2.URL + "/book/", User: "a@ex.com", Password: testPassword, HTTP: srv2.Client()}
	_, err = c2.SearchContacts(context.Background(), "Shawn")
	if err == nil || errors.Is(err, ErrAuth) {
		t.Fatalf("403 must not be ErrAuth, got %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatal("password leaked on 403")
	}
}

// Fixture shapes copied from docs/spec-appendix-a-spike.md (redacted identifiers:
// fake DSID 9999, fake host handling via srv.URL for the absolute home-set href).

func TestResolveCollection(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope "+testPassword, 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/" && r.Header.Get("Depth") == "0":
			rootHits.Add(1)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/" && r.Header.Get("Depth") == "0":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/" && r.Header.Get("Depth") == "1":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat><propstat><prop><displayname/></prop><status>HTTP/1.1 404 Not Found</status></propstat></response><response><href>/9999/carddavhome/card/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat><propstat><prop><displayname/></prop><status>HTTP/1.1 404 Not Found</status></propstat></response></multistatus>`)
		case r.Method == "REPORT":
			io.WriteString(w, "BEGIN:VCARD\nFN:Shawn Pettigrove\nEMAIL:a@ex.com\nEND:VCARD\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.ResolveCollection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := srv.URL + "/9999/carddavhome/card/"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// Memo hit (sequential; concurrent duplicate probes accepted per spec).
	got2, err := c.ResolveCollection(context.Background())
	if err != nil || got2 != want {
		t.Fatalf("memo: %q %v", got2, err)
	}
	if rootHits.Load() != 1 {
		t.Fatalf("root hits = %d, want 1 (memo)", rootHits.Load())
	}
	// Full URL passthrough: no probing.
	c3 := &Client{Base: srv.URL + "/9999/carddavhome/card/", User: "resolve2@ex.com", Password: testPassword, HTTP: srv.Client()}
	got3, err := c3.ResolveCollection(context.Background())
	if err != nil || got3 != c3.Base {
		t.Fatalf("passthrough: %q %v", got3, err)
	}
}

func TestSearchWithCache(t *testing.T) {
	resetResolveMemo()
	cachePath := filepath.Join(t.TempDir(), "contacts-cache.json")
	// Success path with a full collection URL (no resolve probes).
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "cache@ex.com" || pass != testPassword {
			http.Error(w, "nope "+testPassword, 401)
			return
		}
		io.WriteString(w, "BEGIN:VCARD\nFN:Shawn Pettigrove\nEMAIL:a@ex.com\nEND:VCARD\nBEGIN:VCARD\nFN:Bob Ray\nEMAIL:bob@ex.com\nEND:VCARD\n")
	}))
	c := &Client{Base: srv.URL + "/book/", User: "cache@ex.com", Password: testPassword, HTTP: srv.Client()}
	people, err := SearchWithCache(context.Background(), c, "Shawn", cachePath)
	if err != nil || len(people) != 1 {
		t.Fatalf("success: %v %v", people, err)
	}
	srv.Close()

	// Auth: no cache fallback (even with a valid cache present).
	srvAuth := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", 401)
	}))
	defer srvAuth.Close()
	ca := &Client{Base: srvAuth.URL + "/book/", User: "cache@ex.com", Password: testPassword, HTTP: srvAuth.Client()}
	if _, err := SearchWithCache(context.Background(), ca, "Shawn", cachePath); !errors.Is(err, ErrAuth) {
		t.Fatalf("auth: want ErrAuth, got %v", err)
	}

	// Network + parsed cache: Name||Email filter.
	dead := &Client{Base: "https://127.0.0.1:1/book/", User: "cache@ex.com", Password: testPassword, HTTP: &http.Client{Timeout: time.Second}}
	people, err = SearchWithCache(context.Background(), dead, "a@ex.com", cachePath)
	if err != nil || len(people) != 1 || people[0].Name != "Shawn Pettigrove" {
		t.Fatalf("cache email fallback: %v %v", people, err)
	}

	// Network + no cache: original error.
	missing := filepath.Join(t.TempDir(), "absent.json")
	if _, err := SearchWithCache(context.Background(), dead, "Shawn", missing); err == nil {
		t.Fatal("missing cache: want error")
	}

	// Network + parsed empty cache: (empty, nil) per pinned rule.
	emptyPath := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(emptyPath, []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	people, err = SearchWithCache(context.Background(), dead, "Shawn", emptyPath)
	if err != nil || len(people) != 0 {
		t.Fatalf("empty cache: %v %v", people, err)
	}

	// Corrupt cache → original error (no fallback).
	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SearchWithCache(context.Background(), dead, "Shawn", corruptPath); err == nil {
		t.Fatal("corrupt cache: want error")
	}

	// Empty query: rejected before resolve/REPORT/cache (seeded cache untouched).
	if people, err := SearchWithCache(context.Background(), dead, "", cachePath); !errors.Is(err, ErrEmptyQuery) || len(people) != 0 {
		t.Fatalf("empty query: %v %v", people, err)
	}
	if people, err := SearchWithCache(context.Background(), dead, "   ", cachePath); !errors.Is(err, ErrEmptyQuery) || len(people) != 0 {
		t.Fatalf("whitespace query: %v %v", people, err)
	}
}

func TestValidateBaseUserinfoSentinel(t *testing.T) {
	if err := ValidateBase("https://user:pass@contacts.icloud.com/"); !errors.Is(err, errBadURL) {
		t.Fatalf("userinfo: want errBadURL, got %v", err)
	}
	if err := ValidateBase("https://contacts.icloud.com/"); err != nil {
		t.Fatalf("valid: %v", err)
	}
}

func TestShortPasswordRedacted(t *testing.T) {
	const shortPw = "abcd"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope "+shortPw, 401)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: shortPw, HTTP: srv.Client()}
	_, err := c.SearchContacts(context.Background(), "Shawn")
	if err == nil || !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if strings.Contains(err.Error(), shortPw) {
		t.Fatalf("short password leaked: %v", err)
	}
}

func TestDefaultClientTimeout(t *testing.T) {
	if DefaultClient().Timeout != 15*time.Second {
		t.Fatalf("timeout = %v", DefaultClient().Timeout)
	}
	c := &Client{}
	if c.http() != DefaultClient() {
		t.Fatal("nil HTTP must use DefaultClient")
	}
}

// resolveServer builds the Appendix-A-shaped mock chain. rootHits counts step-A probes.
func resolveServer(t *testing.T, rootHits *atomic.Int32) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope "+testPassword, 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/" && r.Header.Get("Depth") == "0":
			rootHits.Add(1)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/" && r.Header.Get("Depth") == "0":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/" && r.Header.Get("Depth") == "1":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat><propstat><prop><displayname/></prop><status>HTTP/1.1 404 Not Found</status></propstat></response><response><href>/9999/carddavhome/card/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat><propstat><prop><displayname/></prop><status>HTTP/1.1 404 Not Found</status></propstat></response></multistatus>`)
		case r.Method == "REPORT":
			io.WriteString(w, "BEGIN:VCARD\nFN:Shawn Pettigrove\nEMAIL:a@ex.com\nEND:VCARD\n")
		default:
			http.NotFound(w, r)
		}
	}))
	return srv
}

func TestResolveStepB401MemoEmpty(t *testing.T) {
	resetResolveMemo()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/":
			http.Error(w, "nope", 401)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.ResolveCollection(context.Background()); !errors.Is(err, ErrAuth) {
		t.Fatalf("step B: want ErrAuth, got %v", err)
	}
	if _, ok := resolveMemo.Load(resolveKey(c.Base, c.User)); ok {
		t.Fatal("memo must be empty after step B 401")
	}
}

func TestResolveStepC401MemoEmpty(t *testing.T) {
	resetResolveMemo()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/":
			http.Error(w, "nope", 401)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.ResolveCollection(context.Background()); !errors.Is(err, ErrAuth) {
		t.Fatalf("step C: want ErrAuth, got %v", err)
	}
	if _, ok := resolveMemo.Load(resolveKey(c.Base, c.User)); ok {
		t.Fatal("memo must be empty after step C 401")
	}
}

func TestResolveStepA3xxLocation(t *testing.T) {
	resetResolveMemo()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", srvTarget)
		w.WriteHeader(302)
	}))
	defer srv.Close()
	srvTarget = srv.URL + "/moved/"
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	_, err := c.ResolveCollection(context.Background())
	if err == nil || !strings.Contains(err.Error(), srvTarget) {
		t.Fatalf("want Location in error, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
}

var srvTarget string

func TestResolveMalformedXML(t *testing.T) {
	resetResolveMemo()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<multistatus><response><href>/`)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.ResolveCollection(context.Background()); err == nil {
		t.Fatal("malformed XML must error")
	}
}

func TestResolveMissingElements(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty principal", `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>  </href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetResolveMemo()
			var reports atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "REPORT" {
					reports.Add(1)
				}
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
			if _, err := c.ResolveCollection(context.Background()); err == nil {
				t.Fatal("want error")
			}
			if reports.Load() != 0 {
				t.Fatal("REPORT issued")
			}
		})
	}
	// Empty home-set href.
	t.Run("empty home-set", func(t *testing.T) {
		resetResolveMemo()
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
			case "/9999/principal/":
				io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:"> </href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
		if _, err := c.ResolveCollection(context.Background()); err == nil {
			t.Fatal("want error")
		}
	})
	// No addressbook collection.
	t.Run("no addressbook", func(t *testing.T) {
		resetResolveMemo()
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			home := srv.URL + "/9999/carddavhome/"
			switch r.URL.Path {
			case "/":
				io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
			case "/9999/principal/":
				io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
			case "/9999/carddavhome/":
				io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
		if _, err := c.ResolveCollection(context.Background()); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestResolveSelfEntryWithAddressbookExcluded(t *testing.T) {
	resetResolveMemo()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/" && r.Header.Get("Depth") == "1":
			// Self entry (href == home) ALSO carries addressbook — must be skipped.
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response><response><href>/9999/carddavhome/card/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.ResolveCollection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/9999/carddavhome/card/"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestInvalidateResolveReprobes(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := resolveServer(t, &rootHits)
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.ResolveCollection(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rootHits.Load() != 1 {
		t.Fatalf("hits = %d", rootHits.Load())
	}
	InvalidateResolve(c.Base, c.User)
	if _, err := c.ResolveCollection(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rootHits.Load() != 2 {
		t.Fatalf("hits after invalidate = %d, want 2", rootHits.Load())
	}
}

func TestSearchWithCacheReport401DeletesMemo(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/" && r.Header.Get("Depth") == "0":
			rootHits.Add(1)
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response><response><href>/9999/carddavhome/card/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "REPORT":
			http.Error(w, "nope", 401)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	cachePath := filepath.Join(t.TempDir(), "c.json")
	if _, err := SearchWithCache(context.Background(), c, "Shawn", cachePath); !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if _, ok := resolveMemo.Load(resolveKey(c.Base, c.User)); ok {
		t.Fatal("memo must be deleted after REPORT 401")
	}
	// Next resolve re-probes.
	if _, err := c.ResolveCollection(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rootHits.Load() != 2 {
		t.Fatalf("hits = %d, want 2", rootHits.Load())
	}
}

func TestResolvePaddedPrincipalHref(t *testing.T) {
	resetResolveMemo()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		home := srv.URL + "/9999/carddavhome/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/":
			// Padded principal href: spaces/newline around the path (benign server quirk).
			io.WriteString(w, "<?xml version=\"1.0\"?><multistatus xmlns=\"DAV:\"><response><href>/</href><propstat><prop><current-user-principal><href>\n  /9999/principal/  \n</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>")
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><addressbook-home-set xmlns="urn:ietf:params:xml:ns:carddav"><href xmlns="DAV:">`+home+`</href></addressbook-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/carddavhome/":
			io.WriteString(w, `<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/9999/carddavhome/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response><response><href>/9999/carddavhome/card/</href><propstat><prop><resourcetype><collection/><addressbook xmlns="urn:ietf:params:xml:ns:carddav"/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.ResolveCollection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/9999/carddavhome/card/"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// calServer serves the CalDAV resolve chain (SPEC-caldav-collection-resolve):
// PROPFIND / depth 0 -> principal; PROPFIND principal -> calendar-home-set
// (absolute href); PROPFIND home depth 1 -> homeXML (the caller supplies the
// collection listing). REPORT -> 207 with event data on any path containing
// "/calendars/", 403 elsewhere (the bare host, as iCloud does).
func calServer(t *testing.T, rootHits *atomic.Int32, homeXML func(srvURL string) string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "resolve@ex.com" || pass != testPassword {
			http.Error(w, "nope "+testPassword, 401)
			return
		}
		home := srv.URL + "/9999/calendars/"
		switch {
		case r.Method == "PROPFIND" && r.URL.Path == "/" && r.Header.Get("Depth") == "0":
			rootHits.Add(1)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/</href><propstat><prop><current-user-principal><href>/9999/principal/</href></current-user-principal></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/principal/" && r.Header.Get("Depth") == "0":
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:"><response><href>/9999/principal/</href><propstat><prop><calendar-home-set xmlns="urn:ietf:params:xml:ns:caldav"><href xmlns="DAV:">`+home+`</href></calendar-home-set></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
		case r.Method == "PROPFIND" && r.URL.Path == "/9999/calendars/" && r.Header.Get("Depth") == "1":
			io.WriteString(w, homeXML(srv.URL))
		case r.Method == "REPORT" && strings.Contains(r.URL.Path, "/calendars/"):
			io.WriteString(w, "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:lunch-1\r\nSUMMARY:Lunch\r\nDTSTART:20261220T120000Z\r\nDTEND:20261220T130000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
		case r.Method == "REPORT":
			w.WriteHeader(403)
			io.WriteString(w, "forbidden")
		default:
			http.NotFound(w, r)
		}
	}))
	return srv
}

// calResponse renders one <response> for the home listing: href, displayname,
// resourcetype locals, and supported-calendar-component-set comps.
func calResponse(href, name string, rts, comps []string) string {
	var rt strings.Builder
	for _, x := range rts {
		rt.WriteString("<" + x + "/>")
	}
	var cs strings.Builder
	for _, x := range comps {
		cs.WriteString("<comp name='" + x + "'/>")
	}
	return `<response><href>` + href + `</href><propstat><prop><resourcetype>` + rt.String() +
		`</resourcetype><displayname>` + name + `</displayname><supported-calendar-component-set xmlns="urn:ietf:params:xml:ns:caldav">` +
		cs.String() + `</supported-calendar-component-set></prop><status>HTTP/1.1 200 OK</status></propstat></response>`
}

// R-1: a bare calURL resolves to a calendar collection that REPORTs 207.
func TestCalendarCollectionPicksVeventCalendar(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := calServer(t, &rootHits, func(srvURL string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:">` +
			calResponse("/9999/calendars/", "", []string{"collection"}, []string{"VEVENT", "VTODO", "VFREEBUSY"}) +
			calResponse("/9999/calendars/home/", "Home", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			calResponse("/9999/calendars/work/", "Work", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			`</multistatus>`
	})
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.CalendarCollection(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/9999/calendars/home/"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// The resolved client REPORTs on the collection (207) and lists the event.
	clone := *c
	clone.Base = got
	events, err := clone.ListEvents(context.Background(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC))
	if err != nil || len(events) != 1 || events[0].Title != "Lunch" {
		t.Fatalf("ListEvents on resolved: %v %v", events, err)
	}
	// The unresolved client (REPORT on /) 403s — the failure this fixes.
	if _, err := c.ListEvents(context.Background(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)); err == nil || errors.Is(err, ErrAuth) {
		t.Fatalf("REPORT on / must be a non-auth error, got %v", err)
	}
	// Memo: a second resolve does not re-probe.
	got2, err := c.CalendarCollection(context.Background(), "")
	if err != nil || got2 != got {
		t.Fatalf("memo: %q %v", got2, err)
	}
	if rootHits.Load() != 1 {
		t.Fatalf("root hits = %d, want 1 (memo)", rootHits.Load())
	}
}

// R-2: a VTODO-only calendar listed FIRST is skipped (components filter), as
// are the schedule inbox/outbox (no <calendar> resourcetype).
func TestCalendarCollectionSkipsVTodoOnly(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := calServer(t, &rootHits, func(srvURL string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:">` +
			calResponse("/9999/calendars/reminders/", "Reminders", []string{"collection", "calendar"}, []string{"VTODO"}) +
			calResponse("/9999/calendars/inbox/", "Inbox", []string{"schedule-inbox"}, []string{"VEVENT"}) +
			calResponse("/9999/calendars/home/", "Home", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			`</multistatus>`
	})
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.CalendarCollection(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/9999/calendars/home/"; got != want {
		t.Fatalf("got %q want %q (VTODO-only/inbox must be skipped)", got, want)
	}
}

// R-3: want selects by exact displayname; an unknown name errors.
func TestCalendarCollectionByName(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := calServer(t, &rootHits, func(srvURL string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:">` +
			calResponse("/9999/calendars/home/", "Home", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			calResponse("/9999/calendars/work/", "Work", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			`</multistatus>`
	})
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.CalendarCollection(context.Background(), "Work")
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/9999/calendars/work/"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// Unknown name: exact error, no memo entry under that key.
	if _, err := c.CalendarCollection(context.Background(), "Nope"); err == nil || err.Error() != "dav: no calendar named Nope" {
		t.Fatalf("unknown name: %v", err)
	}
	if _, ok := resolveMemo.Load(calResolveKey(c.Base, c.User, "Nope")); ok {
		t.Fatal("failed named resolve must not memoise")
	}
}

// R-4: a calURL with a path is used as-is, no probes.
func TestCalendarCollectionPassthrough(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := calServer(t, &rootHits, func(srvURL string) string { return "" })
	defer srv.Close()
	c := &Client{Base: srv.URL + "/9999/calendars/home/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	got, err := c.CalendarCollection(context.Background(), "")
	if err != nil || got != c.Base {
		t.Fatalf("passthrough: %q %v", got, err)
	}
	if rootHits.Load() != 0 {
		t.Fatalf("root hits = %d, want 0 (no probes)", rootHits.Load())
	}
}

// R-5: a 401 on resolve is ErrAuth and stores no memo entry; the next call
// probes again.
func TestCalendarResolve401NoMemo(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rootHits.Add(1)
		http.Error(w, "nope", 401)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.CalendarCollection(context.Background(), ""); !errors.Is(err, ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if _, ok := resolveMemo.Load(calResolveKey(c.Base, c.User, "")); ok {
		t.Fatal("failed resolve must not store a memo entry")
	}
	// Next call probes again (no memoised failure to short-circuit it).
	if _, err := c.CalendarCollection(context.Background(), ""); !errors.Is(err, ErrAuth) {
		t.Fatalf("second: want ErrAuth, got %v", err)
	}
	if rootHits.Load() != 2 {
		t.Fatalf("root hits = %d, want 2 (re-probe)", rootHits.Load())
	}
}

// A 403 on PROPFIND is an ordinary error, not ErrAuth (spec §8).
func TestCalendarResolve403NotAuth(t *testing.T) {
	resetResolveMemo()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.CalendarCollection(context.Background(), ""); err == nil || errors.Is(err, ErrAuth) {
		t.Fatalf("403 must not be ErrAuth, got %v", err)
	}
}

// InvalidateCalendarResolve drops calendar memo entries (any want) but
// leaves the bare CardDAV key untouched.
func TestInvalidateCalendarResolveReprobes(t *testing.T) {
	resetResolveMemo()
	var rootHits atomic.Int32
	srv := calServer(t, &rootHits, func(srvURL string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><multistatus xmlns="DAV:">` +
			calResponse("/9999/calendars/home/", "Home", []string{"collection", "calendar"}, []string{"VEVENT"}) +
			`</multistatus>`
	})
	defer srv.Close()
	c := &Client{Base: srv.URL + "/", User: "resolve@ex.com", Password: testPassword, HTTP: srv.Client()}
	if _, err := c.CalendarCollection(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CalendarCollection(context.Background(), "Home"); err != nil {
		t.Fatal(err)
	}
	if rootHits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 (one per want key)", rootHits.Load())
	}
	// Seed a CardDAV entry under the bare key; invalidation must not touch it.
	resolveMemo.Store(resolveKey(c.Base, c.User), "carddav-marker")
	InvalidateCalendarResolve(c.Base, c.User)
	if v, ok := resolveMemo.Load(resolveKey(c.Base, c.User)); !ok || v.(string) != "carddav-marker" {
		t.Fatal("InvalidateCalendarResolve touched the CardDAV key")
	}
	if _, err := c.CalendarCollection(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if rootHits.Load() != 3 {
		t.Fatalf("hits after invalidate = %d, want 3 (re-probe)", rootHits.Load())
	}
}

func TestSearchWithCache500BodyNotClassified(t *testing.T) {
	resetResolveMemo()
	cachePath := filepath.Join(t.TempDir(), "contacts-cache.json")
	if err := os.WriteFile(cachePath, []byte(`[{"UID":"1","Name":"Shawn Pettigrove","Email":"a@ex.com","Phone":""}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, "dav: server url must use https")
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/book/", User: "cache@ex.com", Password: testPassword, HTTP: srv.Client()}
	people, err := SearchWithCache(context.Background(), c, "Shawn", cachePath)
	if err != nil || len(people) != 1 {
		t.Fatalf("500 body must fall back to cache: %v %v", people, err)
	}
}

// Provenance: fixture shape matches the live iCloud REPORT observed 2026-12-16
// via probe (address-data with &#13; entities; appendix A proves the PROPFIND
// chain only, REPORT shape from the live probe). No committed capture exists.
func TestParseCardsCRLFAndEntityLines(t *testing.T) {
	// iCloud REPORT shape: card data is XML text, each CRLF inside <address-data>
	// is the &#13; character reference + a real LF. A folded line continues on
	// the next line after CRLF + one space.
	raw := "<?xml version=\"1.0\"?><multistatus xmlns=\"DAV:\"><response><propstat><prop>" +
		"<address-data>BEGIN:VCARD&#13;\nVERSION:3.0&#13;\nFN:Dot Long&#13;\n Name&#13;\nEMAIL:dot@ex.com&#13;\nTEL:+1 555&#13;\nEND:VCARD&#13;\n</address-data>" +
		"</prop></propstat></response></multistatus>"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "a@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		if r.Method != "REPORT" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, raw)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	people, err := c.SearchContacts(context.Background(), "Dot")
	if err != nil || len(people) != 1 {
		t.Fatalf("%v %v", people, err)
	}
	for _, tc := range []struct{ got, want string }{
		{people[0].Name, "Dot LongName"},
		{people[0].Email, "dot@ex.com"},
		{people[0].Phone, "+1 555"},
	} {
		if tc.got != tc.want {
			t.Fatalf("field = %q, want %q", tc.got, tc.want)
		}
		if strings.ContainsAny(tc.got, "\r") || strings.Contains(tc.got, "&#13;") {
			t.Fatalf("field carries CR/entity: %q", tc.got)
		}
	}
	// Plain CRLF bytes (no XML entity) must parse clean too.
	plain := parseCards("BEGIN:VCARD\r\nFN:Plain Name\r\nEMAIL:p@ex.com\r\nEND:VCARD\r\n")
	if len(plain) != 1 || plain[0].Name != "Plain Name" || plain[0].Email != "p@ex.com" {
		t.Fatalf("plain CRLF: %+v", plain)
	}
	// Shared unfold also covers ICS: folded CRLF summary unfolds, no CR.
	evs := parseEvents("BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Long title&#13;\n continues\r\nDTSTART:20261213T180000Z\r\nEND:VEVENT\r\n")
	if len(evs) != 1 || evs[0].Title != "Long titlecontinues" {
		t.Fatalf("ICS unfold: %+v", evs)
	}
	// Hex character-reference forms decode the same way (&#xD; and &#XD;).
	hexPeople := parseCards("BEGIN:VCARD&#xD;\nFN:Hex Name&#XD;\nEMAIL:hex@ex.com&#xD;\nEND:VCARD&#XD;\n")
	if len(hexPeople) != 1 || hexPeople[0].Name != "Hex Name" || hexPeople[0].Email != "hex@ex.com" {
		t.Fatalf("hex entity: %+v", hexPeople)
	}
	// Tab folding (RFC 5545 WSP): CRLF+TAB continuation unfolds like space.
	tabbed := parseCards("BEGIN:VCARD\r\nFN:Tab Folded&#13;\n\tName\r\nEMAIL:tab@ex.com\r\nEND:VCARD\r\n")
	if len(tabbed) != 1 || tabbed[0].Name != "Tab FoldedName" || tabbed[0].Email != "tab@ex.com" {
		t.Fatalf("tab fold: %+v", tabbed)
	}
}

// iCloud stores many emails/phones as grouped props
// (item1.EMAIL;type=INTERNET;type=pref:value). splitProp strips the
// group prefix after the param cut, so grouped lines parse like plain
// ones in both parseCards and parseEvents.
func TestParseCardsGroupedProps(t *testing.T) {
	people := parseCards("BEGIN:VCARD\r\n" +
		"VERSION:3.0\r\n" +
		"FN:Micah Example\r\n" +
		"item1.EMAIL;type=INTERNET;type=pref:micah@ex.com\r\n" +
		"TEL;type=MAIN:+1 949 000 1111\r\n" +
		"item2.TEL;type=CELL:+1 949 000 2222\r\n" +
		"END:VCARD\r\n")
	if len(people) != 1 {
		t.Fatalf("grouped: %+v", people)
	}
	if people[0].Name != "Micah Example" || people[0].Email != "micah@ex.com" {
		t.Fatalf("grouped name/email: %+v", people[0])
	}
	// parseCards assigns per line, so Phone is LAST-wins in document
	// order (here the CELL second number overwrites the MAIN pref
	// first). Pinned as-is: grouping support must not silently change
	// which number wins; pref-aware selection is a later decision.
	if people[0].Phone != "+1 949 000 2222" {
		t.Fatalf("grouped phone = %q, want last-wins %q", people[0].Phone, "+1 949 000 2222")
	}
	// Uppercase group prefix (already uppercased head) and plain typed
	// props parse the same way.
	upper := parseCards("BEGIN:VCARD\r\nFN:Upper Group\r\nITEM1.EMAIL:up@ex.com\r\nEMAIL;type=HOME:home@ex.com\r\nEND:VCARD\r\n")
	if len(upper) != 1 || upper[0].Email != "home@ex.com" {
		t.Fatalf("upper/plain typed email (last wins): %+v", upper)
	}
	// Lowercase group+prop: ToUpper runs before the dot-strip, so
	// 'item1.email' still lands on EMAIL. Separate second card keeps
	// the last-wins Email assertions above untouched.
	lower := parseCards("BEGIN:VCARD\r\nFN:First Card\r\nEMAIL:first@ex.com\r\nEND:VCARD\r\n" +
		"BEGIN:VCARD\r\nFN:Lower Group\r\nitem1.email;type=home:lower@ex.com\r\nEND:VCARD\r\n")
	if len(lower) != 2 || lower[1].Name != "Lower Group" || lower[1].Email != "lower@ex.com" {
		t.Fatalf("lowercase grouped email: %+v", lower)
	}
	// A trailing-dot key strips to empty: splitProp returns ok=false,
	// the line is skipped, and the card still parses without it.
	dotted := parseCards("BEGIN:VCARD\r\nFN:Dotted Key\r\nEMAIL.:dot@ex.com\r\nTEL:555\r\nEND:VCARD\r\n")
	if len(dotted) != 1 || dotted[0].Name != "Dotted Key" || dotted[0].Email != "" || dotted[0].Phone != "555" {
		t.Fatalf("trailing-dot key must be skipped: %+v", dotted)
	}
	// Shared splitProp: a grouped ICS prop now matches its switch case.
	evs := parseEvents("BEGIN:VEVENT\r\nUID:u1\r\nitem1.SUMMARY:Grouped title\r\nDTSTART:20261213T180000Z\r\nEND:VEVENT\r\n")
	if len(evs) != 1 || evs[0].Title != "Grouped title" {
		t.Fatalf("grouped ICS summary: %+v", evs)
	}
}

var revRe = regexp.MustCompile(`(?m)^REV:\d{8}T\d{6}Z\r?$`)

func TestPutContactVCardShape(t *testing.T) {
	var bodies []string
	var ctype string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "a@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		if r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		ctype = r.Header.Get("Content-Type")
		w.WriteHeader(201)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/book/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	if err := c.PutContact(context.Background(), Person{UID: "del1", Name: "Dot Test DeleteMe", Email: "d@ex.com", Phone: "+1 555"}); err != nil {
		t.Fatal(err)
	}
	if err := c.PutContact(context.Background(), Person{UID: "solo1", Name: "Solo"}); err != nil {
		t.Fatal(err)
	}
	if ctype != "text/vcard" {
		t.Fatalf("Content-Type = %q", ctype)
	}
	if len(bodies) != 2 {
		t.Fatalf("bodies = %d", len(bodies))
	}
	b0, b1 := bodies[0], bodies[1]
	for _, want := range []string{
		"BEGIN:VCARD\r\n", "VERSION:3.0\r\n", "PRODID:-//openDot//EN\r\n",
		"UID:del1\r\n", "N:DeleteMe;Dot Test;;;\r\n", "FN:Dot Test DeleteMe\r\n",
		"EMAIL:d@ex.com\r\n", "TEL:+1 555\r\n", "END:VCARD\r\n",
	} {
		if !strings.Contains(b0, want) {
			t.Fatalf("body missing %q:\n%q", want, b0)
		}
	}
	if !revRe.MatchString(b0) {
		t.Fatalf("body missing REV:<utc> line:\n%q", b0)
	}
	// Field order: PRODID and REV precede UID per the live-probed shape.
	if strings.Index(b0, "PRODID:") > strings.Index(b0, "UID:") || strings.Index(b0, "REV:") > strings.Index(b0, "UID:") {
		t.Fatalf("PRODID/REV must precede UID:\n%q", b0)
	}
	// Single-token name: Family = token, Given empty -> N:<token>;;;;
	if !strings.Contains(b1, "N:Solo;;;;\r\n") {
		t.Fatalf("single-token N wrong:\n%q", b1)
	}
	if !strings.Contains(b1, "FN:Solo\r\n") || strings.Contains(b1, "EMAIL:") || strings.Contains(b1, "TEL:") {
		t.Fatalf("single-token body wrong:\n%q", b1)
	}
	if !revRe.MatchString(b1) {
		t.Fatalf("single-token body missing REV:\n%q", b1)
	}
	// Escaping still applies to N components and FN.
	if err := c.PutContact(context.Background(), Person{UID: "esc1", Name: "Doe, Jane; Jr"}); err != nil {
		t.Fatal(err)
	}
	b2 := bodies[2]
	if !strings.Contains(b2, "N:Jr;Doe\\, Jane\\;;;;\r\n") || !strings.Contains(b2, "FN:Doe\\, Jane\\; Jr\r\n") {
		t.Fatalf("escaped body wrong:\n%q", b2)
	}
	// Interior CR / CRLF in a name must not emit a bare CR or inject a
	// pseudo-property: CR is stripped like LF by escape() before assembly.
	if err := c.PutContact(context.Background(), Person{UID: "cr1", Name: "Doe\rJane\r\nX:Z"}); err != nil {
		t.Fatal(err)
	}
	b3 := bodies[3]
	if stripped := strings.ReplaceAll(b3, "\r\n", ""); strings.Contains(stripped, "\r") {
		t.Fatalf("body carries bare CR outside CRLF delimiters:\n%q", b3)
	}
	if !strings.Contains(b3, "FN:Doe Jane X:Z\r\n") {
		t.Fatalf("FN line wrong after CR strip:\n%q", b3)
	}
	// Exactly one FN line and no injected X:Z pseudo-property line.
	if n := strings.Count(b3, "FN:"); n != 1 || strings.Contains(b3, "\r\nX:Z") {
		t.Fatalf("pseudo-property injected:\n%q", b3)
	}
}
