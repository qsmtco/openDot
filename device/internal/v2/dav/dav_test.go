package dav

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDiscoverSearchAndDotOrigin(t *testing.T) {
	const password = "app-password-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	err = c.PutEvent(context.Background(), Event{UID: "lunch", Title: "Lunch", Start: time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC), Origin: "dot", Alarm: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PutEvent(context.Background(), Event{}); err == nil {
		t.Fatal("empty event")
	}
}
