// Package mailfmt renders mail messages as the spoken lines the Dot
// says. It is pure: no I/O, no config, stdlib plus the mail types only,
// so it builds and tests on a host runner (device/cmd cannot).
package mailfmt

import (
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/v2/mail"
)

// BodyRunes caps the spoken body of one message. Tool text is spoken
// verbatim, so the cap belongs here, not in the model.
const BodyRunes = 2000

// Lines renders messages as one spoken line each. withBody adds the
// body (read_email); otherwise the line is the header only
// (search_email). A nil loc means time.Local — time.Time.In(nil)
// panics, so the guard is the first thing Lines does.
//
// Sent mail (direction "out") is prefixed "Sent: " so it is never
// spoken as incoming. A message with no received_at has no date
// parenthetical, and a date that does not parse is omitted rather than
// failing the whole call.
func Lines(msgs []mail.Message, withBody bool, loc *time.Location) []string {
	if loc == nil {
		loc = time.Local
	}
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		line := header(m, loc)
		if withBody && m.Body != "" {
			line += ": " + capBody(m.Body)
		}
		if m.Direction == "out" {
			line = "Sent: " + line
		}
		out = append(out, line)
	}
	return out
}

// header renders "From — Subject (Mon Dec 21, 6:45 PM)".
func header(m mail.Message, loc *time.Location) string {
	line := m.From + " — " + m.Subject
	if when, ok := parseReceived(m.ReceivedAt); ok {
		line += " (" + when.In(loc).Format("Mon Jan 2, 3:04 PM") + ")"
	}
	return line
}

// parseReceived parses the server's received_at. An empty or malformed
// value yields no date: the line is still spoken, without the
// parenthetical.
func parseReceived(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// capBody truncates the body to BodyRunes runes and marks the cut with
// an ellipsis.
func capBody(body string) string {
	r := []rune(body)
	if len(r) <= BodyRunes {
		return body
	}
	return string(r[:BodyRunes]) + "…"
}
