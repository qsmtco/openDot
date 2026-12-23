package mailfmt

import (
	"strings"
	"testing"
	"time"

	"github.com/wilbowes/EchoMuse/internal/v2/mail"
)

func la(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// TestLinesIncludeBodyAndDate is the R-2 node: read_email must speak the
// body text, not only sender and subject.
func TestLinesIncludeBodyAndDate(t *testing.T) {
	loc := la(t)
	msgs := []mail.Message{{
		From:       "Ada Lovelace <ada@ex.com>",
		Subject:    "Lease",
		Body:       "The lease is signed.",
		ReceivedAt: "2026-12-22T02:45:00Z", // 18:45 the day before, Pacific
		Direction:  "in",
	}}
	lines := Lines(msgs, true, loc)
	if len(lines) != 1 {
		t.Fatalf("lines = %v", lines)
	}
	want := "Ada Lovelace <ada@ex.com> — Lease (Mon Dec 21, 6:45 PM): The lease is signed."
	if lines[0] != want {
		t.Fatalf("line = %q want %q", lines[0], want)
	}
	// The header-only form (search_email) has no body.
	head := Lines(msgs, false, loc)
	if head[0] != "Ada Lovelace <ada@ex.com> — Lease (Mon Dec 21, 6:45 PM)" {
		t.Fatalf("header line = %q", head[0])
	}
}

// TestLinesPrefixSent is the R-7 node: sent mail is never spoken as
// incoming.
func TestLinesPrefixSent(t *testing.T) {
	loc := la(t)
	msgs := []mail.Message{
		{From: "Ada <ada@ex.com>", Subject: "Re: lease", Direction: "out"},
		{From: "Bob <bob@ex.com>", Subject: "Hello", Direction: "in"},
		{From: "Cleo <cleo@ex.com>", Subject: "No direction"},
	}
	lines := Lines(msgs, false, loc)
	if !strings.HasPrefix(lines[0], "Sent: ") {
		t.Fatalf("outgoing line = %q", lines[0])
	}
	if strings.HasPrefix(lines[1], "Sent: ") {
		t.Fatalf("incoming line = %q", lines[1])
	}
	if strings.HasPrefix(lines[2], "Sent: ") {
		t.Fatalf("undirected line = %q", lines[2])
	}
}

// TestLinesBodyCapped is the R-9 node: the spoken body is capped, and
// the cut is marked.
func TestLinesBodyCapped(t *testing.T) {
	loc := la(t)
	body := strings.Repeat("a", BodyRunes+500)
	lines := Lines([]mail.Message{{From: "A <a@ex.com>", Subject: "Long", Body: body}}, true, loc)
	if len(lines) != 1 {
		t.Fatal("want one line")
	}
	if !strings.Contains(lines[0], "…") {
		t.Fatal("a capped body must be marked")
	}
	// The spoken body is at most BodyRunes runes plus the marker.
	got := lines[0]
	idx := strings.Index(got, ": ")
	if idx < 0 {
		t.Fatalf("line = %q", got)
	}
	spoken := got[idx+2:]
	if r := len([]rune(spoken)); r > BodyRunes+1 {
		t.Fatalf("spoken body is %d runes, cap is %d", r, BodyRunes)
	}
	// A body at the cap is not truncated.
	exact := strings.Repeat("b", BodyRunes)
	lines = Lines([]mail.Message{{From: "A <a@ex.com>", Subject: "Long", Body: exact}}, true, loc)
	if strings.Contains(lines[0], "…") {
		t.Fatal("a body at the cap must not be cut")
	}
}

// TestLinesNilLocDoesNotPanic pins the nil-loc contract: time.Time.In(nil)
// panics, so Lines falls back to time.Local.
func TestLinesNilLocDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Lines panicked on a nil loc: %v", r)
		}
	}()
	lines := Lines([]mail.Message{{From: "A <a@ex.com>", Subject: "Hi", ReceivedAt: "2026-12-21T18:45:00Z"}}, true, nil)
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("lines = %v", lines)
	}
}

// A message with no received_at has no date parenthetical; a malformed
// date is omitted rather than failing the call.
func TestLinesDateOmittedWhenAbsentOrBad(t *testing.T) {
	loc := la(t)
	lines := Lines([]mail.Message{
		{From: "A <a@ex.com>", Subject: "No date"},
		{From: "B <b@ex.com>", Subject: "Bad date", ReceivedAt: "not-a-time"},
	}, false, loc)
	if strings.Contains(lines[0], "(") {
		t.Fatalf("line = %q, want no parenthetical", lines[0])
	}
	if strings.Contains(lines[1], "(") {
		t.Fatalf("line = %q, want no parenthetical", lines[1])
	}
}

// The date renders in the device zone, not in UTC: 02:45Z is 18:45 the
// previous evening in Pacific.
func TestLinesDateUsesDeviceZone(t *testing.T) {
	loc := la(t)
	utc := time.UTC
	pacific := Lines([]mail.Message{{From: "A <a@ex.com>", Subject: "S", ReceivedAt: "2026-12-22T02:45:00Z"}}, false, loc)
	inUTC := Lines([]mail.Message{{From: "A <a@ex.com>", Subject: "S", ReceivedAt: "2026-12-22T02:45:00Z"}}, false, utc)
	if pacific[0] == inUTC[0] {
		t.Fatalf("the zone was ignored: %q == %q", pacific[0], inUTC[0])
	}
	if !strings.Contains(pacific[0], "6:45 PM") {
		t.Fatalf("pacific line = %q", pacific[0])
	}
}

// An empty message list renders no lines.
func TestLinesEmpty(t *testing.T) {
	if got := Lines(nil, true, la(t)); len(got) != 0 {
		t.Fatalf("lines = %v", got)
	}
}
