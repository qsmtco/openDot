package opendotcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEmailReadyQmail is the R-6 node (SPEC-qmail-email §7): readiness is
// the qmail triple — base URL, agent token, and the real mailbox — and
// never the old IMAP/SMTP password path. The mutation registered for
// this row is "readiness falls back to the password check".
func TestEmailReadyQmail(t *testing.T) {
	f := Defaults()
	if f.EmailReady() {
		t.Fatal("a default config must not be email-ready")
	}
	// The old password fields alone do not make it ready.
	f.V2.EmailAddress = "q@smtco.co"
	f.V2.EmailPassword = "old-app-password"
	if f.EmailReady() {
		t.Fatal("the old password path must not satisfy readiness")
	}
	// Each of the three qmail fields is required.
	f.V2.QmailURL = "https://qmail.smtco.co"
	if f.EmailReady() {
		t.Fatal("a URL alone must not be ready")
	}
	f.V2.QmailToken = "qm_ag_token_value"
	if f.EmailReady() {
		t.Fatal("a URL and token without a mailbox must not be ready")
	}
	f.V2.QmailMailbox = "q@smtco.co"
	if !f.EmailReady() {
		t.Fatal("the qmail triple must be ready")
	}
	// Whitespace is not a value.
	f.V2.QmailMailbox = "   "
	if f.EmailReady() {
		t.Fatal("a blank mailbox must not be ready")
	}
	f.V2.QmailMailbox = "q@smtco.co"

	// The agent token is a secret: it must be in the redaction list so
	// tool.log can never carry it.
	found := false
	for _, s := range f.Secrets() {
		if s == f.V2.QmailToken {
			found = true
		}
	}
	if !found {
		t.Fatalf("the qmail token is not in Secrets(): %v", f.Secrets())
	}

	// The old fields survive in the struct and in the saved JSON for one
	// release (removing JSON fields risks a downgrade losing them).
	if f.V2.EmailPassword != "old-app-password" || f.V2.EmailAddress != "q@smtco.co" {
		t.Fatalf("the old fields must stay in the struct: %+v", f.V2)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := Save(path, f); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"qmailURL", "qmailToken", "qmailMailbox", "emailPassword"} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("the saved config drops %q: %s", key, raw)
		}
	}
	// A saved config round-trips the triple.
	back := Read(path)
	if !back.EmailReady() || back.V2.QmailToken != f.V2.QmailToken || back.V2.QmailMailbox != f.V2.QmailMailbox {
		t.Fatalf("round trip lost the qmail settings: %+v", back.V2)
	}
}
