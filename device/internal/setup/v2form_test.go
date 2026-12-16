package setup

import (
	"net/url"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
)

func TestApplyV2DAVURLs(t *testing.T) {
	tests := []struct {
		name    string
		saved   string // pre-seeded next.V2.CardURL
		form    string // posted cardURL ("" = blank)
		wantErr bool
		want    string // expected saved value on success
	}{
		{"form http", "", "http://contacts.icloud.com/", true, ""},
		{"https empty host", "", "https:///book", true, ""},
		{"https valid", "", "https://contacts.icloud.com/", false, "https://contacts.icloud.com/"},
		{"blank keeps saved https", "https://contacts.icloud.com/", "", false, "https://contacts.icloud.com/"},
		{"blank keeps saved http (merged rule)", "http://contacts.icloud.com/", "", true, ""},
		{"form userinfo", "", "https://user:pass@contacts.icloud.com/", true, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			next := opendotcfg.Defaults()
			next.V2.CardURL = tc.saved
			form := url.Values{}
			if tc.form != "" {
				form.Set("cardURL", tc.form)
			}
			err := applyV2(&next, form)
			if tc.wantErr && err == nil {
				t.Fatalf("want error, saved CardURL=%q", next.V2.CardURL)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.wantErr && next.V2.CardURL != tc.want {
				t.Fatalf("saved = %q, want %q", next.V2.CardURL, tc.want)
			}
		})
	}
}

func TestApplyV2CalURLs(t *testing.T) {
	tests := []struct {
		name    string
		saved   string
		form    string
		wantErr bool
		want    string
	}{
		{"form http", "", "http://caldav.icloud.com/", true, ""},
		{"https empty host", "", "https:///book", true, ""},
		{"https valid", "", "https://caldav.icloud.com/", false, "https://caldav.icloud.com/"},
		{"blank keeps saved https", "https://caldav.icloud.com/", "", false, "https://caldav.icloud.com/"},
		{"blank keeps saved http (merged rule)", "http://caldav.icloud.com/", "", true, ""},
		{"form userinfo", "", "https://user:pass@caldav.icloud.com/", true, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			next := opendotcfg.Defaults()
			next.V2.CalURL = tc.saved
			form := url.Values{}
			if tc.form != "" {
				form.Set("calURL", tc.form)
			}
			err := applyV2(&next, form)
			if tc.wantErr && err == nil {
				t.Fatalf("want error, saved CalURL=%q", next.V2.CalURL)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.wantErr && next.V2.CalURL != tc.want {
				t.Fatalf("saved = %q, want %q", next.V2.CalURL, tc.want)
			}
		})
	}
}
