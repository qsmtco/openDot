package dav

import (
	"context"
	"errors"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// R-1: ListEvents must send the VEVENT time-range filter (UTC start/end)
// and Depth: 1 — iCloud answers an empty multistatus without both.
func TestListEventsSendsFilterAndDepth(t *testing.T) {
	var body, depth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "a@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		if r.Method != "REPORT" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body, depth = string(b), r.Header.Get("Depth")
		io.WriteString(w, "<multistatus xmlns='DAV:'><response><propstat><prop><calendar-data>BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Tattoo butterfly \r\nDTSTART;TZID=America/Los_Angeles:20261219T230000\r\nDTEND;TZID=America/Los_Angeles:20261220T000000\r\nEND:VEVENT\r\n</calendar-data></prop></propstat></response></multistatus>")
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL + "/cal/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	evs, err := c.ListEvents(context.Background(), start, end)
	if err != nil {
		t.Fatal(err)
	}
	if depth != "1" {
		t.Fatalf("Depth = %q, want 1", depth)
	}
	for _, want := range []string{
		`<c:filter>`, `<c:comp-filter name="VCALENDAR">`, `<c:comp-filter name="VEVENT">`,
		`<c:time-range start="20261220T000000Z" end="20261221T000000Z"/>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%q", want, body)
		}
	}
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want the one event in window", evs)
	}
}

// R-2: a TZID floating DTSTART is read in its zone, not as UTC.
func TestParseEventsTZIDInstant(t *testing.T) {
	evs := parseEvents("BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Tattoo butterfly \r\n" +
		"DTSTART;TZID=America/Los_Angeles:20261219T230000\r\n" +
		"DTEND;TZID=America/Los_Angeles:20261220T000000\r\nEND:VEVENT\r\n")
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v", evs[0].Start, want)
	}
	if want := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v", evs[0].End, want)
	}
	if evs[0].TZ != "America/Los_Angeles" {
		t.Fatalf("TZ = %q, want verbatim America/Los_Angeles", evs[0].TZ)
	}
	// Z form stays absolute; DATE form parses in the given zone.
	abs := parseEvents("BEGIN:VEVENT\r\nUID:u2\r\nSUMMARY:Abs\r\nDTSTART:20261219T230000Z\r\nEND:VEVENT\r\n")
	if len(abs) != 1 || !abs[0].Start.Equal(time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC)) {
		t.Fatalf("Z form: %+v", abs)
	}
	day := parseEvents("BEGIN:VEVENT\r\nUID:u3\r\nSUMMARY:All day\r\nDTSTART;VALUE=DATE:20261219\r\nEND:VEVENT\r\n")
	if len(day) != 1 || !day[0].Start.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("DATE form: %+v", day)
	}
}

// R-3: parsing stops at END:VEVENT, so a trailing VTIMEZONE DTSTART
// (17 in the live response) cannot overwrite the event; VALARM inside
// the VEVENT is still parsed before the break.
func TestParseEventsStopsAtEndVevent(t *testing.T) {
	raw := "BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID:America/Los_Angeles\r\n" +
		"BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Real event\r\n" +
		"DTSTART;TZID=America/Los_Angeles:20261219T230000\r\n" +
		"DTEND;TZID=America/Los_Angeles:20261220T000000\r\n" +
		"BEGIN:VALARM\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n" +
		"END:VEVENT\r\n" +
		"BEGIN:VTIMEZONE\r\nDTSTART:19700101T000000Z\r\nSUMMARY:Zone impostor\r\nEND:VTIMEZONE\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v (VTIMEZONE DTSTART must not overwrite)", evs[0].Start, want)
	}
	if evs[0].Title != "Real event" {
		t.Fatalf("Title = %q", evs[0].Title)
	}
	if evs[0].Alarm != 15*time.Minute {
		t.Fatalf("Alarm = %v, want 15m (VALARM before END:VEVENT still parsed)", evs[0].Alarm)
	}
}

// R-4: an unknown TZID falls back to UTC and the event still parses.
func TestParseEventsUnknownTZIDFallsBack(t *testing.T) {
	evs := parseEvents("BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Nowhere\r\n" +
		"DTSTART;TZID=Nope/Nowhere:20261219T230000\r\nEND:VEVENT\r\n")
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want 1 (no error, UTC fallback)", evs)
	}
	if want := time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want UTC fallback %v", evs[0].Start, want)
	}
}

// R-2b: ListEvents must convert the range to UTC before formatting the
// time-range filter, even when the caller passes times in another zone.
// Dropping .UTC() at dav.go:237 survives UTC-only tests, so pin it here.
func TestListEventsConvertsRangeToUTC(t *testing.T) {
	var body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "a@ex.com" || pass != testPassword {
			http.Error(w, "nope", 401)
			return
		}
		if r.Method != "REPORT" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		io.WriteString(w, "<multistatus xmlns='DAV:'/>")
	}))
	defer srv.Close()
	zone := time.FixedZone("UTC-8", -8*60*60)
	c := &Client{Base: srv.URL + "/cal/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
	start := time.Date(2026, 12, 19, 16, 0, 0, 0, zone) // 2026-12-20T00:00:00Z
	end := time.Date(2026, 12, 20, 16, 0, 0, 0, zone)   // 2026-12-21T00:00:00Z
	if _, err := c.ListEvents(context.Background(), start, end); err != nil {
		t.Fatal(err)
	}
	want := `<c:time-range start="20261220T000000Z" end="20261221T000000Z"/>`
	if !strings.Contains(body, want) {
		t.Fatalf("body missing UTC-converted %q:\n%q", want, body)
	}
}

// R-1b (HIGH): a TZID-less DTEND parses as UTC while the TZID DTSTART is
// in the event zone, so End can precede Start and the overlap test
// would drop the event. ListEvents must clear such an End so the
// Start+1h fallback runs; a valid TZID+TZID pair is untouched.
func TestListEventsEndPrecedesStartFallback(t *testing.T) {
	cases := []struct {
		name     string
		ics      string
		wantEnd  time.Time
		wantKept bool
	}{
		{
			// R-7 (rev 5): 2-hour event with a floating DTEND. The true End
			// (12:00 in the event zone = 20:00Z) is 2h after Start, so
			// Start+1h (19:00Z) cannot pass by accident if the clear fires.
			name: "TZID DTSTART, floating DTEND (2-hour event, true End)",
			ics: "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Mixed\r\n" +
				"DTSTART;TZID=America/Los_Angeles:20261219T100000\r\n" +
				"DTEND:20261219T120000\r\nEND:VEVENT\r\n",
			wantEnd:  time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC), // 12:00 PST, real End
			wantKept: true,
		},
		{
			name: "Z DTSTART, floating DTEND",
			ics: "BEGIN:VEVENT\r\nUID:u2\r\nSUMMARY:Mixed Z\r\n" +
				"DTSTART:20261219T180000Z\r\n" +
				"DTEND:20261219T110000\r\nEND:VEVENT\r\n",
			wantEnd:  time.Date(2026, 12, 19, 19, 0, 0, 0, time.UTC), // floating DTEND: evTZID "" -> UTC, End<=Start -> Start+1h invariant repair
			wantKept: true,
		},
		{
			name: "TZID+TZID valid pair untouched",
			ics: "BEGIN:VEVENT\r\nUID:u3\r\nSUMMARY:Both zoned\r\n" +
				"DTSTART;TZID=America/Los_Angeles:20261219T100000\r\n" +
				"DTEND;TZID=America/Los_Angeles:20261219T120000\r\nEND:VEVENT\r\n",
			wantEnd:  time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC), // 12:00 PST, real End (fallback would be 19:00Z)
			wantKept: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if user, pass, ok := r.BasicAuth(); !ok || user != "a@ex.com" || pass != testPassword {
					http.Error(w, "nope", 401)
					return
				}
				if r.Method != "REPORT" {
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, "<multistatus xmlns='DAV:'><response><propstat><prop><calendar-data>"+tc.ics+"</calendar-data></prop></propstat></response></multistatus>")
			}))
			defer srv.Close()
			c := &Client{Base: srv.URL + "/cal/", User: "a@ex.com", Password: testPassword, HTTP: srv.Client()}
			start := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
			end := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
			evs, err := c.ListEvents(context.Background(), start, end)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantKept && len(evs) != 1 {
				t.Fatalf("events = %+v, want 1 kept", evs)
			}
			if len(evs) == 1 && !evs[0].End.Equal(tc.wantEnd) {
				t.Fatalf("End = %v, want %v", evs[0].End, tc.wantEnd)
			}
		})
	}
}

// LOW: a quoted TZID param value (legal per RFC 5545 3.1) resolves in
// its zone; a trailing impostor DTSTART/SUMMARY after a well-formed
// END:VEVENT must not overwrite the event.
func TestParseEventsQuotedTZID(t *testing.T) {
	raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Quoted\r\n" +
		"DTSTART;TZID=\"America/Los_Angeles\":20261219T230000\r\n" +
		"DTEND;TZID=\"America/Los_Angeles\":20261220T000000\r\n" +
		"END:VEVENT\r\n" +
		"DTSTART:19700101T000000Z\r\nSUMMARY:Zone impostor\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v (quoted TZID must resolve)", evs[0].Start, want)
	}
	if want := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v", evs[0].End, want)
	}
	if evs[0].TZ != "America/Los_Angeles" {
		t.Fatalf("TZ = %q, want unquoted America/Los_Angeles", evs[0].TZ)
	}
	if evs[0].Title != "Quoted" {
		t.Fatalf("Title = %q, want the real event (impostor after END:VEVENT must be ignored)", evs[0].Title)
	}
}

// LOW (trim): a leading-whitespace END:VEVENT immediately after
// BEGIN:VEVENT — the only position where unfold() folding (CRLF +
// space) leaves it as its own line, merged into the block head
// "BEGIN:VEVENT END:VEVENT" — still stops the parse, so the impostor
// DTSTART/SUMMARY that follow produce no event. Without the loop
// TrimSpace in parseEvents this returns 1 event.
func TestParseEventsTrimmedEndVevent(t *testing.T) {
	raw := "BEGIN:VEVENT\r\n  END:VEVENT\r\nDTSTART:19700101T000000Z\r\nSUMMARY:Imp\r\n"
	if evs := parseEvents(raw); len(evs) != 0 {
		t.Fatalf("events = %+v, want 0 (whitespace END:VEVENT must stop the parse)", evs)
	}
}

// R-6 (rev 5): a floating DTEND (no TZID) is read in the EVENT's zone
// (the DTSTART zone), not UTC — RFC 5545 3.6.1. iCloud emits DTEND
// before DTSTART, so this also pins the two-pass parse. A DTEND with
// its own TZID still wins.
func TestParseEventsFloatingDTENDInheritsEventZone(t *testing.T) {
	// DTEND before DTSTART (iCloud's real alphabetical order), floating
	// DTEND: 12:00 in America/Los_Angeles = 20:00Z, its true instant.
	evs := parseEvents("BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Mixed\r\n" +
		"DTEND:20261219T120000\r\n" +
		"DTSTART;TZID=America/Los_Angeles:20261219T100000\r\nEND:VEVENT\r\n")
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v", evs[0].Start, want)
	}
	if want := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v (floating DTEND must inherit the event zone)", evs[0].End, want)
	}
	// DTEND with its own TZID wins over the event zone.
	own := parseEvents("BEGIN:VEVENT\r\nUID:u2\r\nSUMMARY:Own zone\r\n" +
		"DTSTART;TZID=America/Los_Angeles:20261219T100000\r\n" +
		"DTEND;TZID=UTC:20261219T120000\r\nEND:VEVENT\r\n")
	if len(own) != 1 {
		t.Fatalf("own-TZID events = %+v", own)
	}
	if want := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC); !own[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v (DTEND's own TZID wins)", own[0].End, want)
	}
}

// R-8 (rev 5): a VALARM's SUMMARY/DTSTART must not overwrite the event
// (RFC 5545 3.6.6 EMAIL alarms carry SUMMARY). TRIGGER still parses.
func TestParseEventsAlarmDoesNotOverwriteEvent(t *testing.T) {
	raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Dentist\r\n" +
		"DTSTART;TZID=America/Los_Angeles:20261219T100000\r\n" +
		"DTEND;TZID=America/Los_Angeles:20261219T110000\r\n" +
		"BEGIN:VALARM\r\nACTION:EMAIL\r\nSUMMARY:Alarm subject line\r\n" +
		"DTSTART:19700101T000000Z\r\nDTEND:19700101T010000Z\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n" +
		"END:VEVENT\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Title != "Dentist" {
		t.Fatalf("Title = %q, want event subject (alarm SUMMARY must not overwrite)", evs[0].Title)
	}
	if want := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v (alarm DTSTART must not overwrite)", evs[0].Start, want)
	}
	if evs[0].TZ != "America/Los_Angeles" {
		t.Fatalf("TZ = %q, want the event DTSTART zone", evs[0].TZ)
	}
	if want := time.Date(2026, 12, 19, 19, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v (alarm DTEND must not overwrite)", evs[0].End, want)
	}
	if evs[0].Alarm != 15*time.Minute {
		t.Fatalf("Alarm = %v, want 15m (TRIGGER inside the alarm still parsed)", evs[0].Alarm)
	}
}

// R-5 (rev 5): the zone database must be embedded by THIS package's
// non-test source UNDER THE DEVICE'S BUILD CONTEXT. A LoadLocation
// assertion would pass on any host with on-disk zoneinfo (CI), hiding a
// missing import that breaks the Dot; go/parser alone also passes for
// build-excluded files (//go:build never, _windows/_js/_plan9 suffixes,
// !server) that go list -deps shows are NOT in the Dot's build. So scan
// with go/build MatchFile for GOOS=android/GOARCH=arm/BuildTags=[server]
// (the Dot builds -tags server), still skipping _test.go; a MatchFile
// error counts as a non-match (that file is skipped, never fatal).
func TestTZDataImportPresent(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	ctx := build.Default
	ctx.GOOS = "android"
	ctx.GOARCH = "arm"
	ctx.BuildTags = []string{"server"}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		matched, merr := ctx.MatchFile(".", name)
		if merr != nil || !matched {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if path == "time/tzdata" && imp.Name != nil && imp.Name.Name == "_" {
				return
			}
		}
	}
	t.Fatal(`no non-test .go file in dav blank-imports "time/tzdata" for android/arm/server`)
}

// R-9 (rev 6): a VALARM before the event's DTSTART must not drop the
// DTSTART's TZID. Pass 1 skips the terminated VALARM and keeps scanning,
// so DTSTART;TZID=Europe/Berlin:20260101T100000 (CET, UTC+1) is 09:00Z.
func TestParseEventsDtstartAfterValarm(t *testing.T) {
	raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Berlin\r\n" +
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n" +
		"DTSTART;TZID=Europe/Berlin:20260101T100000\r\n" +
		"DTEND;TZID=Europe/Berlin:20260101T120000\r\nEND:VEVENT\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC); !evs[0].Start.Equal(want) {
		t.Fatalf("Start = %v, want %v (VALARM before DTSTART must not drop its TZID)", evs[0].Start, want)
	}
	if evs[0].TZ != "Europe/Berlin" {
		t.Fatalf("TZ = %q, want %q", evs[0].TZ, "Europe/Berlin")
	}
}

// R-10 (rev 6): an unterminated VALARM (no END:VALARM) must not swallow
// the event's own DTEND. alarmGate is false for the DTEND line, so it
// parses; TRIGGER inside the unterminated alarm still parses via anyAlarm.
func TestParseEventsUnterminatedValarm(t *testing.T) {
	raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Unterminated\r\n" +
		"DTSTART:20260101T100000Z\r\n" +
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\n" +
		"DTEND:20260101T120000Z\r\nEND:VEVENT\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v (unterminated VALARM must not swallow the event DTEND)", evs[0].End, want)
	}
	if evs[0].Alarm != 15*time.Minute {
		t.Fatalf("Alarm = %v, want 15m (TRIGGER inside an unterminated alarm still parsed)", evs[0].Alarm)
	}
}

// R-11 (rev 6; rev 7): a nested VALARM's SUMMARY must not leak into the
// event, including the mid-alarm SUMMARY (and X-OPENDOT-ORIGIN) after the
// inner END:VALARM — the inner END:VALARM must not clear the gate early.
// alarmMask pairs BEGIN/END nesting-aware, so the gate holds until the
// OUTER END:VALARM; the DTEND after it then parses (gate RELEASE). Kills
// the rev-5 boolean gate (clears at the inner END:VALARM and leaks
// "Mid alarm"/"Mid origin") and the pop-all-opens / mismatched-pairing
// shape. A flat depth counter survives this test (it stays 1 at the
// inner END) — R-11 does not claim to kill it.
func TestParseEventsNestedValarm(t *testing.T) {
	raw := "BEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Outer\r\n" +
		"DTSTART:20260101T100000Z\r\n" +
		"BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\n" +
		"BEGIN:VALARM\r\nSUMMARY:Inner alarm\r\nTRIGGER:-PT5M\r\nEND:VALARM\r\n" +
		"SUMMARY:Mid alarm\r\nX-OPENDOT-ORIGIN:Mid origin\r\nEND:VALARM\r\n" +
		"DTEND:20260101T120000Z\r\nEND:VEVENT\r\n"
	evs := parseEvents(raw)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	if evs[0].Title != "Outer" {
		t.Fatalf("Title = %q, want %q (a nested VALARM SUMMARY must not leak, including after the inner END:VALARM)", evs[0].Title, "Outer")
	}
	if evs[0].Origin != "" {
		t.Fatalf("Origin = %q, want %q (the inner END:VALARM must not clear the gate early)", evs[0].Origin, "")
	}
	if want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC); !evs[0].End.Equal(want) {
		t.Fatalf("End = %v, want %v (the gate must be RELEASED after the outer END:VALARM)", evs[0].End, want)
	}
}

// R-12 (rev 7): an UNTERMINATED VALARM's own SUMMARY / LOCATION / DTSTART
// must not leak into the event. R-10 only requires the event's DTEND to
// survive; everything else in a contaminated (unclosed) alarm is blocked.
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

// R-13 (rev 8): a DTEND inside a TERMINATED VALARM never becomes the
// event's End — the alarm gate holds until the OUTER END:VALARM. The
// mid-alarm DTEND sits after the inner END:VALARM and is the block's
// LAST DTEND (a trailing event-level DTEND would overwrite a leaked
// value and mask the leak), so End must remain zero. Kills a gate mask
// of [first BEGIN:VALARM .. first END:VALARM]: under it the gate drops
// at the inner END, the DTEND escapes (k == "DTEND" passes the rev-7
// anyAlarm check), and End becomes 2026-01-01T23:59:59Z.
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

// R-14 (rev 9): a DTEND inside the OUTER VALARM — placed between the two
// BEGIN:VALARMs — never becomes the event's End. Shape S1 (same synthetic
// class as R-13; RFC 5545 3.6.6 gives VALARM no DTEND). Kills a gate mask
// of [last BEGIN:VALARM .. last END:VALARM], which survives the whole
// rev-8 package including R-13; under it the gate starts at the inner
// BEGIN, the DTEND escapes, and End becomes 2026-01-01T23:59:59Z.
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
