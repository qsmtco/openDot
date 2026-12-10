package redact

import "testing"

func TestApply(t *testing.T) {
	const token = "sk-or-v1-super-secret"
	got := Apply("bearer "+token+" and ?token="+token, []string{token, "yes", ""})
	if got == "" || contains(got, token) || contains(got, "super-secret") {
		t.Fatal(got)
	}
	if Apply("volume is 40", nil) != "volume is 40" {
		t.Fatal("plain text")
	}
}

func contains(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (s == sub || len(s) > 0 && (indexOf(s, sub) >= 0))
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
