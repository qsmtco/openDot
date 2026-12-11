// Package dav speaks a small slice of CardDAV and CalDAV.
package dav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/v2/redact"
)

// Client is one CardDAV or CalDAV collection. Password is never logged.
type Client struct {
	Base     string
	User     string
	Password string
	HTTP     *http.Client
}

// Person is one contact.
type Person struct {
	UID   string
	Name  string
	Email string
	Phone string
}

// Event is one calendar event. Origin "dot" means the Dot created it.
type Event struct {
	UID      string
	Title    string
	Start    time.Time
	End      time.Time
	Location string
	TZ       string
	Alarm    time.Duration
	Origin   string
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) ready() error {
	if strings.TrimSpace(c.Base) == "" || strings.TrimSpace(c.User) == "" || strings.TrimSpace(c.Password) == "" {
		return errors.New("dav: account is incomplete")
	}
	if strings.ContainsAny(c.Password, "\r\n") {
		return errors.New("dav: password contains a newline")
	}
	if _, err := url.Parse(c.Base); err != nil {
		return errors.New("dav: server url is invalid")
	}
	return nil
}

// Discover follows /.well-known/carddav or /.well-known/caldav.
func Discover(ctx context.Context, client *http.Client, origin, kind string) (string, error) {
	if kind != "carddav" && kind != "caldav" {
		return "", errors.New("dav: kind must be carddav or caldav")
	}
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" || !(strings.HasPrefix(origin, "https://") || strings.HasPrefix(origin, "http://")) {
		return "", errors.New("dav: origin must be an http(s) url")
	}
	if client == nil {
		client = http.DefaultClient
	}
	noredirect := *client
	noredirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &noredirect
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", origin+"/.well-known/"+kind, strings.NewReader(propfind))
	if err != nil {
		return "", err
	}
	req.Header.Set("Depth", "0")
	req.Header.Set("Content-Type", "application/xml")
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("dav: could not find the server")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return "", errors.New("dav: discovery redirect had no location")
		}
		return absolute(origin, loc), nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", errors.New("dav: could not find the server; type the url")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var doc struct {
		Href []string `xml:"response>href"`
	}
	if xml.Unmarshal(body, &doc) != nil || len(doc.Href) == 0 || doc.Href[0] == "" {
		return "", errors.New("dav: discovery response had no collection")
	}
	return absolute(origin, doc.Href[0]), nil
}

const propfind = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop><d:current-user-principal/></d:prop></d:propfind>`

func absolute(origin, href string) string {
	if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
		return href
	}
	u, err := url.Parse(origin)
	if err != nil {
		return href
	}
	ref, err := url.Parse(href)
	if err != nil {
		return href
	}
	return u.ResolveReference(ref).String()
}

// SearchContacts returns people whose name contains q. The server wins over any cache.
func (c *Client) SearchContacts(ctx context.Context, q string) ([]Person, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, errors.New("dav: empty name")
	}
	body := `<?xml version="1.0"?><card:addressbook-query xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><d:getetag/><card:address-data/></d:prop></card:addressbook-query>`
	raw, err := c.do(ctx, "REPORT", c.Base, []byte(body))
	if err != nil {
		return nil, err
	}
	people := parseCards(string(raw))
	ql := strings.ToLower(q)
	var out []Person
	for _, p := range people {
		if strings.Contains(strings.ToLower(p.Name), ql) || strings.Contains(strings.ToLower(p.Email), ql) {
			out = append(out, p)
		}
	}
	return out, nil
}

// PutContact writes one vCard. The caller has already confirmed.
func (c *Client) PutContact(ctx context.Context, p Person) error {
	if err := c.ready(); err != nil {
		return err
	}
	if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.UID) == "" {
		return errors.New("dav: contact needs a name and id")
	}
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:" + escape(p.UID) + "\r\nFN:" + escape(p.Name) + "\r\n"
	if p.Email != "" {
		card += "EMAIL:" + escape(p.Email) + "\r\n"
	}
	if p.Phone != "" {
		card += "TEL:" + escape(p.Phone) + "\r\n"
	}
	card += "END:VCARD\r\n"
	_, err := c.do(ctx, http.MethodPut, strings.TrimRight(c.Base, "/")+"/"+url.PathEscape(p.UID)+".vcf", []byte(card))
	return err
}

// ListEvents returns events overlapping the range.
func (c *Client) ListEvents(ctx context.Context, start, end time.Time) ([]Event, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	if !end.After(start) {
		return nil, errors.New("dav: the range is empty")
	}
	body := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-data/></d:prop></c:calendar-query>`
	raw, err := c.do(ctx, "REPORT", c.Base, []byte(body))
	if err != nil {
		return nil, err
	}
	all := parseEvents(string(raw))
	var out []Event
	for _, e := range all {
		if e.End.IsZero() {
			e.End = e.Start.Add(time.Hour)
		}
		if e.Start.Before(end) && e.End.After(start) {
			out = append(out, e)
		}
	}
	return out, nil
}

// PutEvent writes one event. Origin dot is stored so only those alerts are spoken.
func (c *Client) PutEvent(ctx context.Context, e Event) error {
	if err := c.ready(); err != nil {
		return err
	}
	if e.UID == "" || e.Title == "" || e.Start.IsZero() {
		return errors.New("dav: event needs a title, id, and start")
	}
	if e.TZ == "" {
		e.TZ = "UTC"
	}
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + escape(e.UID) + "\r\nSUMMARY:" + escape(e.Title) + "\r\nDTSTART:" + e.Start.UTC().Format("20060102T150405Z") + "\r\n"
	if !e.End.IsZero() {
		ics += "DTEND:" + e.End.UTC().Format("20060102T150405Z") + "\r\n"
	}
	if e.Location != "" {
		ics += "LOCATION:" + escape(e.Location) + "\r\n"
	}
	if e.Origin != "" {
		ics += "X-OPENDOT-ORIGIN:" + escape(e.Origin) + "\r\n"
	}
	if e.Alarm > 0 {
		ics += "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT" + fmtMinutes(e.Alarm) + "M\r\nEND:VALARM\r\n"
	}
	ics += "END:VEVENT\r\nEND:VCALENDAR\r\n"
	_, err := c.do(ctx, http.MethodPut, strings.TrimRight(c.Base, "/")+"/"+url.PathEscape(e.UID)+".ics", []byte(ics))
	return err
}

// DeleteEvent removes one event by uid.
func (c *Client) DeleteEvent(ctx context.Context, uid string) error {
	if err := c.ready(); err != nil {
		return err
	}
	if uid == "" || strings.Contains(uid, "/") {
		return errors.New("dav: bad event id")
	}
	_, err := c.do(ctx, http.MethodDelete, strings.TrimRight(c.Base, "/")+"/"+url.PathEscape(uid)+".ics", nil)
	return err
}

func fmtMinutes(d time.Duration) string {
	n := int(d / time.Minute)
	if n < 1 {
		n = 1
	}
	return itoa(n)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func escape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, ",", "\\,")
	s = strings.ReplaceAll(s, ";", "\\;")
	return s
}

func (c *Client) do(ctx context.Context, method, urlStr string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, urlStr, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.User, c.Password)
	if body != nil {
		kind := "application/xml"
		if method == http.MethodPut {
			if strings.HasSuffix(urlStr, ".vcf") {
				kind = "text/vcard"
			} else {
				kind = "text/calendar"
			}
		}
		req.Header.Set("Content-Type", kind)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, errors.New("dav: " + redact.Apply(err.Error(), []string{c.Password}))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("dav: server returned " + resp.Status + ": " + redact.Apply(string(raw), []string{c.Password}))
	}
	return raw, nil
}

func parseCards(s string) []Person {
	var out []Person
	blocks := strings.Split(s, "BEGIN:VCARD")
	for _, b := range blocks[1:] {
		p := Person{}
		for _, ln := range unfold(b) {
			k, v, ok := splitProp(ln)
			if !ok {
				continue
			}
			switch k {
			case "FN":
				p.Name = v
			case "UID":
				p.UID = v
			case "EMAIL":
				p.Email = v
			case "TEL":
				p.Phone = v
			}
		}
		if p.Name != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseEvents(s string) []Event {
	var out []Event
	blocks := strings.Split(s, "BEGIN:VEVENT")
	for _, b := range blocks[1:] {
		e := Event{}
		inAlarm := false
		for _, ln := range unfold(b) {
			if strings.HasPrefix(ln, "BEGIN:VALARM") {
				inAlarm = true
				continue
			}
			if strings.HasPrefix(ln, "END:VALARM") {
				inAlarm = false
				continue
			}
			k, v, ok := splitProp(ln)
			if !ok {
				continue
			}
			switch k {
			case "UID":
				e.UID = v
			case "SUMMARY":
				e.Title = v
			case "LOCATION":
				e.Location = v
			case "DTSTART":
				e.Start, _ = parseICSTime(v)
			case "DTEND":
				e.End, _ = parseICSTime(v)
			case "X-OPENDOT-ORIGIN":
				e.Origin = v
			case "TRIGGER":
				if inAlarm {
					e.Alarm = parseTrigger(v)
				}
			}
		}
		if e.Title != "" && !e.Start.IsZero() {
			out = append(out, e)
		}
	}
	return out
}

func unfold(s string) []string {
	s = strings.ReplaceAll(s, "\r\n ", "")
	s = strings.ReplaceAll(s, "\n ", "")
	return strings.Split(s, "\n")
}

func splitProp(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "END:") || strings.HasPrefix(line, "BEGIN:") {
		return "", "", false
	}
	i := strings.Index(line, ":")
	if i <= 0 {
		return "", "", false
	}
	key := strings.ToUpper(line[:i])
	if j := strings.Index(key, ";"); j >= 0 {
		key = key[:j]
	}
	return key, strings.TrimSpace(line[i+1:]), true
}

func parseICSTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("20060102T150405Z", v); err == nil {
		return t, nil
	}
	return time.Parse("20060102", v)
}

func parseTrigger(v string) time.Duration {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "-PT") || !strings.HasSuffix(v, "M") {
		return 0
	}
	n := 0
	for _, r := range v[3 : len(v)-1] {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return time.Duration(n) * time.Minute
}
