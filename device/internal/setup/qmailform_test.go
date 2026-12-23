package setup

import (
	"net/url"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
)

// TestApplyV2QmailFieldsAndClears covers the qmail setup form: the
// three new fields are saved, and the clear checkboxes zero the stored
// secrets. The clear runs BEFORE setText, so a typed value replaces a
// cleared one instead of being silently destroyed.
func TestApplyV2QmailFieldsAndClears(t *testing.T) {
	next := opendotcfg.Defaults()
	form := url.Values{}
	form.Set("qmailURL", "https://qmail.smtco.co")
	form.Set("qmailToken", "qm_ag_new_token")
	form.Set("qmailMailbox", "q@smtco.co")
	if err := applyV2(&next, form); err != nil {
		t.Fatal(err)
	}
	if next.V2.QmailURL != "https://qmail.smtco.co" || next.V2.QmailToken != "qm_ag_new_token" || next.V2.QmailMailbox != "q@smtco.co" {
		t.Fatalf("qmail fields not saved: %+v", next.V2)
	}
	if !next.EmailReady() {
		t.Fatal("the qmail triple must make email ready")
	}

	// A blank field keeps the saved value (secrets are kept when the
	// field is left blank).
	blank := url.Values{}
	blank.Set("qmailURL", "")
	if err := applyV2(&next, blank); err != nil {
		t.Fatal(err)
	}
	if next.V2.QmailToken != "qm_ag_new_token" {
		t.Fatalf("a blank token wiped the saved one: %q", next.V2.QmailToken)
	}

	// The clear checkbox zeroes the token.
	clear := url.Values{}
	clear.Set("clearQmailToken", "1")
	if err := applyV2(&next, clear); err != nil {
		t.Fatal(err)
	}
	if next.V2.QmailToken != "" {
		t.Fatalf("the token was not cleared: %q", next.V2.QmailToken)
	}
	if next.EmailReady() {
		t.Fatal("a cleared token must not leave email ready")
	}

	// The old email app password can be cleared too.
	next.V2.EmailPassword = "old-app-password"
	clearPw := url.Values{}
	clearPw.Set("clearEmailPassword", "1")
	if err := applyV2(&next, clearPw); err != nil {
		t.Fatal(err)
	}
	if next.V2.EmailPassword != "" {
		t.Fatalf("the app password was not cleared: %q", next.V2.EmailPassword)
	}
}

// A clear and a typed value in the same post: the typed value wins
// (clear runs before setText).
func TestApplyV2ClearThenTypedValueWins(t *testing.T) {
	next := opendotcfg.Defaults()
	next.V2.QmailToken = "old-token"
	form := url.Values{}
	form.Set("clearQmailToken", "1")
	form.Set("qmailToken", "new-token")
	if err := applyV2(&next, form); err != nil {
		t.Fatal(err)
	}
	if next.V2.QmailToken != "new-token" {
		t.Fatalf("token = %q, want the typed value to win", next.V2.QmailToken)
	}
}
