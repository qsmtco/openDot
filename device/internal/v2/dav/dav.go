// Package dav speaks a small slice of CardDAV and CalDAV.
package dav

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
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

// ErrAuth is returned only for HTTP 401. 403 is an ordinary error.
var ErrAuth = errors.New("dav: authentication failed")

// ErrEmptyQuery is returned for an empty/whitespace contact query.
var ErrEmptyQuery = errors.New("dav: empty name")

var (
	errIncomplete  = errors.New("dav: account is incomplete")
	errBadURL      = errors.New("dav: server url")
	errBadPassword = errors.New("dav: password contains a newline")
)

// redactPw redacts c.Password at any length (redact.Apply skips secrets <6 chars).
// Trade-off ACCEPTED: a 1-char/common-substring password mangles error text (security over diagnosability).
func (c *Client) redactPw(s string) string {
	s = redact.Apply(s, []string{c.Password})
	if c.Password != "" {
		s = strings.ReplaceAll(s, c.Password, "***")
	}
	return s
}

var defaultHTTP = &http.Client{Timeout: 15 * time.Second}

// DefaultClient returns the shared timeout client. It MUST NOT be mutated
// (callers set Timeout only on their own clients).
func DefaultClient() *http.Client { return defaultHTTP }

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return DefaultClient()
}

// ValidateBase parses raw and requires https with a non-empty host and no userinfo.
func ValidateBase(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w is invalid", errBadURL)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%w must use https", errBadURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w must not contain credentials", errBadURL)
	}
	return nil
}

func (c *Client) ready() error {
	if strings.TrimSpace(c.Base) == "" || strings.TrimSpace(c.User) == "" || strings.TrimSpace(c.Password) == "" {
		return errIncomplete
	}
	if strings.ContainsAny(c.Password, "\r\n") {
		return errBadPassword
	}
	if err := ValidateBase(c.Base); err != nil {
		return err
	}
	return nil
}

// UNUSED except tests (rev 4.2). Do NOT wire to production: unauthenticated well-known probe, accepts http origins, no timeout, unredacted NewRequest errors. iCloud rejects this path (401 / empty principal) — see docs/spec-icloud-contacts.md.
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
		return nil, ErrEmptyQuery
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
	fields := strings.Fields(p.Name)
	family := fields[len(fields)-1]
	given := strings.Join(fields[:len(fields)-1], " ")
	// iCloud 403s ("VCARD parse error") without PRODID/REV/N; live-probed 201 with them.
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nPRODID:-//openDot//EN\r\nREV:" + time.Now().UTC().Format("20060102T150405Z") + "\r\nUID:" + escape(p.UID) + "\r\nN:" + escape(family) + ";" + escape(given) + ";;;\r\nFN:" + escape(p.Name) + "\r\n"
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
	q := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="` +
		start.UTC().Format("20060102T150405Z") + `" end="` + end.UTC().Format("20060102T150405Z") + `"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	raw, err := c.doDepth(ctx, "REPORT", c.Base, []byte(q), "1")
	if err != nil {
		return nil, err
	}
	all := parseEvents(string(raw))
	var out []Event
	for _, e := range all {
		if !e.End.IsZero() && !e.End.After(e.Start) {
			e.End = time.Time{}
		}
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
	// Bare CR is a line terminator to strict parsers; strip it like LF.
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, ",", "\\,")
	s = strings.ReplaceAll(s, ";", "\\;")
	return s
}

// propfind does an authenticated PROPFIND with no redirects. 3xx at any
// step is an error (the iCloud chain needs no redirects); 401 wraps ErrAuth.
func (c *Client) propfind(ctx context.Context, urlStr, body, depth string) ([]byte, error) {
	noredirect := *c.http()
	noredirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", urlStr, strings.NewReader(body))
	if err != nil {
		return nil, errors.New("dav: " + c.redactPw(err.Error()))
	}
	req.SetBasicAuth(c.User, c.Password)
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	req.Header.Set("Depth", depth)
	resp, err := noredirect.Do(req)
	if err != nil {
		return nil, errors.New("dav: " + c.redactPw(err.Error()))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: %s", ErrAuth, resp.Status)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := c.redactPw(absolute(urlStr, resp.Header.Get("Location")))
			return nil, errors.New("dav: server returned " + resp.Status + " (Location: " + loc + "): " + c.redactPw(string(raw)))
		}
		return nil, errors.New("dav: server returned " + resp.Status + ": " + c.redactPw(string(raw)))
	}
	return raw, nil
}

var resolveMemo sync.Map // string -> string. Concurrent misses duplicate probes; accepted (no singleflight).

func resolveKey(base, user string) string { return base + "|" + user }

// InvalidateResolve drops the memoised collection for base+user.
func InvalidateResolve(base, user string) { resolveMemo.Delete(resolveKey(base, user)) }

func resetResolveMemo() {
	resolveMemo.Range(func(k, _ any) bool { resolveMemo.Delete(k); return true })
}

// ResolveCollection walks root -> principal -> home-set -> collection.
// NO well-known, NO Discover call (rev 4.2, spike-proven chain).
func (c *Client) ResolveCollection(ctx context.Context) (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	u, err := url.Parse(c.Base)
	if err != nil {
		return "", err
	}
	if u.Path != "" && u.Path != "/" {
		return c.Base, nil
	}
	key := resolveKey(c.Base, c.User)
	if v, ok := resolveMemo.Load(key); ok {
		if s, ok := v.(string); ok {
			return s, nil
		}
	}
	resolved, err := c.resolveChain(ctx, u)
	if err != nil {
		if errors.Is(err, ErrAuth) {
			resolveMemo.Delete(key)
		}
		return "", err
	}
	resolveMemo.Store(key, resolved)
	return resolved, nil
}

// calResolveKey is the memo key for a CalDAV resolve: the CardDAV key plus
// "|cal|" and the wanted displayname, so the two never collide and a
// different wanted calendar resolves separately (spec §2.1 pinned key).
func calResolveKey(base, user, want string) string {
	return resolveKey(base, user) + "|cal|" + want
}

// InvalidateCalendarResolve drops every memoised calendar collection for
// base+user (any wanted displayname). The prefix ends in "|cal|", so the
// bare CardDAV key never matches.
func InvalidateCalendarResolve(base, user string) {
	prefix := resolveKey(base, user) + "|cal|"
	resolveMemo.Range(func(k, _ any) bool {
		if s, ok := k.(string); ok && strings.HasPrefix(s, prefix) {
			resolveMemo.Delete(k)
		}
		return true
	})
}

// CalendarCollection resolves the CalDAV calendar collection for c, using
// the configured displayname (want) when non-empty. It returns c.Base
// unchanged when c.Base already names a collection (a non-empty path other
// than "/"), and memoises the result under calResolveKey(c.Base, c.User,
// want) — the CONFIGURED base and user, before c.Base is replaced.
func (c *Client) CalendarCollection(ctx context.Context, want string) (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	u, err := url.Parse(c.Base)
	if err != nil {
		return "", err
	}
	if u.Path != "" && u.Path != "/" {
		return c.Base, nil
	}
	key := calResolveKey(c.Base, c.User, want)
	if v, ok := resolveMemo.Load(key); ok {
		if s, ok := v.(string); ok {
			return s, nil
		}
	}
	resolved, err := c.calendarChain(ctx, u, want)
	if err != nil {
		if errors.Is(err, ErrAuth) {
			resolveMemo.Delete(key)
		}
		return "", err
	}
	resolveMemo.Store(key, resolved)
	return resolved, nil
}

// calendarChain is the CalDAV twin of resolveChain: root PROPFIND ->
// current-user-principal -> calendar-home-set -> PROPFIND home depth 1 ->
// pick the calendar collection (spec §2.1 steps 4-7).
func (c *Client) calendarChain(ctx context.Context, u *url.URL, want string) (string, error) {
	origin := u.Scheme + "://" + u.Host
	// Step A principal.
	raw, err := c.propfind(ctx, origin+"/", propfind, "0")
	if err != nil {
		return "", err
	}
	var principalDoc struct {
		HREFs []string `xml:"response>propstat>prop>current-user-principal>href"`
	}
	if err := xml.Unmarshal(raw, &principalDoc); err != nil {
		return "", err
	}
	principalHref := ""
	for _, h := range principalDoc.HREFs {
		if t := strings.TrimSpace(h); t != "" {
			principalHref = t
			break
		}
	}
	if principalHref == "" {
		return "", errors.New("dav: no current-user-principal")
	}
	principalURL := absolute(origin, strings.TrimSpace(principalHref))
	// Step B home-set.
	homeBody := `<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><c:calendar-home-set/></d:prop></d:propfind>`
	raw, err = c.propfind(ctx, principalURL, homeBody, "0")
	if err != nil {
		return "", err
	}
	var homeSetDoc struct {
		HREFs []string `xml:"response>propstat>prop>calendar-home-set>href"`
	}
	if err := xml.Unmarshal(raw, &homeSetDoc); err != nil {
		return "", err
	}
	homeHref := ""
	for _, h := range homeSetDoc.HREFs {
		if t := strings.TrimSpace(h); t != "" {
			homeHref = t
			break
		}
	}
	if homeHref == "" {
		return "", errors.New("dav: no calendar-home-set")
	}
	homeSetURL := absolute(principalURL, strings.TrimSpace(homeHref))
	// Step C collections, with supported-calendar-component-set.
	collBody := `<d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:resourcetype/><d:displayname/><c:supported-calendar-component-set/></d:prop></d:propfind>`
	raw, err = c.propfind(ctx, homeSetURL, collBody, "1")
	if err != nil {
		return "", err
	}
	var collDoc collectionDoc
	if err := xml.Unmarshal(raw, &collDoc); err != nil {
		return "", err
	}
	// Pick: resourcetype contains "calendar" AND components contain
	// "VEVENT". The schedule inbox/outbox/notification carry no <calendar>
	// resourcetype; a VTODO-only calendar (Reminders) carries no VEVENT.
	has := func(xs []string, name string) bool {
		for _, x := range xs {
			if x == name {
				return true
			}
		}
		return false
	}
	var first string
	sawVevent := false
	for _, r := range collDoc.Responses {
		href := strings.TrimSpace(r.HREF)
		if href == "" {
			continue
		}
		if absolute(homeSetURL, href) == homeSetURL {
			continue
		}
		if !has(r.ResourceTypes, "calendar") || !has(r.Components, "VEVENT") {
			continue
		}
		resolved := absolute(homeSetURL, href)
		if want != "" {
			if r.DisplayName == want {
				return resolved, nil
			}
			continue
		}
		if !sawVevent {
			first = resolved
			sawVevent = true
		}
	}
	if want != "" {
		return "", errors.New("dav: no calendar named " + want)
	}
	if sawVevent {
		return first, nil
	}
	return "", errors.New("dav: no calendar collection")
}

func (c *Client) resolveChain(ctx context.Context, u *url.URL) (string, error) {
	origin := u.Scheme + "://" + u.Host
	// Step A principal.
	raw, err := c.propfind(ctx, origin+"/", propfind, "0")
	if err != nil {
		return "", err
	}
	var principalDoc struct {
		HREFs []string `xml:"response>propstat>prop>current-user-principal>href"`
	}
	if err := xml.Unmarshal(raw, &principalDoc); err != nil {
		return "", err
	}
	principalHref := ""
	for _, h := range principalDoc.HREFs {
		if t := strings.TrimSpace(h); t != "" {
			principalHref = t
			break
		}
	}
	if principalHref == "" {
		return "", errors.New("dav: no current-user-principal")
	}
	principalURL := absolute(origin, strings.TrimSpace(principalHref))
	// Step B home-set.
	homeBody := `<d:propfind xmlns:d="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><d:prop><card:addressbook-home-set/></d:prop></d:propfind>`
	raw, err = c.propfind(ctx, principalURL, homeBody, "0")
	if err != nil {
		return "", err
	}
	var homeSetDoc struct {
		HREFs []string `xml:"response>propstat>prop>addressbook-home-set>href"`
	}
	if err := xml.Unmarshal(raw, &homeSetDoc); err != nil {
		return "", err
	}
	homeHref := ""
	for _, h := range homeSetDoc.HREFs {
		if t := strings.TrimSpace(h); t != "" {
			homeHref = t
			break
		}
	}
	if homeHref == "" {
		return "", errors.New("dav: no addressbook-home-set")
	}
	homeSetURL := absolute(principalURL, strings.TrimSpace(homeHref))
	// Step C collections.
	collBody := `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:displayname/></d:prop></d:propfind>`
	raw, err = c.propfind(ctx, homeSetURL, collBody, "1")
	if err != nil {
		return "", err
	}
	var collDoc collectionDoc
	if err := xml.Unmarshal(raw, &collDoc); err != nil {
		return "", err
	}
	for _, r := range collDoc.Responses {
		href := strings.TrimSpace(r.HREF)
		if href == "" {
			continue
		}
		if absolute(homeSetURL, href) == homeSetURL {
			continue
		}
		for _, rt := range r.ResourceTypes {
			if rt == "addressbook" {
				return absolute(homeSetURL, href), nil
			}
		}
	}
	return "", errors.New("dav: no address book collection")
}

// collectionDoc: the '*' wildcard child match is unproven in Go's
// encoding/xml for nested slice fields, so ResourceTypes uses a custom
// UnmarshalXML collecting resourcetype child local names (spec §2.2 fallback).
// Components carries the supported-calendar-component-set names (CalDAV
// resolve, SPEC-caldav-collection-resolve §2.1 step 6).
type collectionDoc struct {
	Responses []struct {
		HREF          string
		ResourceTypes []string
		DisplayName   string
		Components    []string
	} `xml:"response"`
}

func (d *collectionDoc) UnmarshalXML(dec *xml.Decoder, start xml.StartElement) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "response" {
				if err := dec.Skip(); err != nil {
					return err
				}
				continue
			}
			href, rts, dn, comps, err := decodeResponse(dec)
			if err != nil {
				return err
			}
			d.Responses = append(d.Responses, struct {
				HREF          string
				ResourceTypes []string
				DisplayName   string
				Components    []string
			}{HREF: href, ResourceTypes: rts, DisplayName: dn, Components: comps})
		case xml.EndElement:
			if t.Name.Local == start.Name.Local {
				return nil
			}
		}
	}
}

func decodeResponse(dec *xml.Decoder) (string, []string, string, []string, error) {
	var href, dn string
	var rts, comps []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return href, rts, dn, comps, err
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "response" {
				return href, rts, dn, comps, nil
			}
			continue
		}
		switch el.Name.Local {
		case "href":
			var v string
			if err := dec.DecodeElement(&v, &el); err != nil {
				return href, rts, dn, comps, err
			}
			href = v
		case "propstat":
			r2, d2, c2, err := decodePropstat(dec)
			if err != nil {
				return href, rts, dn, comps, err
			}
			rts = append(rts, r2...)
			comps = append(comps, c2...)
			if d2 != "" {
				dn = d2
			}
		default:
			if err := dec.Skip(); err != nil {
				return href, rts, dn, comps, err
			}
		}
	}
}

func decodePropstat(dec *xml.Decoder) ([]string, string, []string, error) {
	var rts, comps []string
	var dn string
	for {
		tok, err := dec.Token()
		if err != nil {
			return rts, dn, comps, err
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "propstat" {
				return rts, dn, comps, nil
			}
			continue
		}
		if el.Name.Local != "prop" {
			if err := dec.Skip(); err != nil {
				return rts, dn, comps, err
			}
			continue
		}
		r2, d2, c2, err := decodeProp(dec)
		if err != nil {
			return rts, dn, comps, err
		}
		rts = append(rts, r2...)
		comps = append(comps, c2...)
		if d2 != "" {
			dn = d2
		}
	}
}

func decodeProp(dec *xml.Decoder) ([]string, string, []string, error) {
	var rts, comps []string
	var dn string
	for {
		tok, err := dec.Token()
		if err != nil {
			return rts, dn, comps, err
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "prop" {
				return rts, dn, comps, nil
			}
			continue
		}
		switch el.Name.Local {
		case "resourcetype":
			r2, err := decodeResourceType(dec)
			if err != nil {
				return rts, dn, comps, err
			}
			rts = append(rts, r2...)
		case "displayname":
			var v string
			if err := dec.DecodeElement(&v, &el); err != nil {
				return rts, dn, comps, err
			}
			dn = v
		case "supported-calendar-component-set":
			c2, err := decodeCompSet(dec)
			if err != nil {
				return rts, dn, comps, err
			}
			comps = append(comps, c2...)
		default:
			if err := dec.Skip(); err != nil {
				return rts, dn, comps, err
			}
		}
	}
}

// decodeCompSet reads <comp name='...'> attribute values from a
// supported-calendar-component-set element until its end tag (spec §2.1
// step 6 body, verbatim).
func decodeCompSet(dec *xml.Decoder) ([]string, error) {
	var out []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return out, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "comp" {
				for _, a := range t.Attr {
					if a.Name.Local == "name" {
						out = append(out, a.Value)
					}
				}
			}
			if err := dec.Skip(); err != nil {
				return out, err
			}
		case xml.EndElement:
			if t.Name.Local == "supported-calendar-component-set" {
				return out, nil
			}
		}
	}
}

func decodeResourceType(dec *xml.Decoder) ([]string, error) {
	var rts []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return rts, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			// Local name only: collection/addressbook regardless of namespace.
			rts = append(rts, t.Name.Local)
			if err := dec.Skip(); err != nil {
				return rts, err
			}
		case xml.EndElement:
			if t.Name.Local == "resourcetype" {
				return rts, nil
			}
		}
	}
}

// SearchWithCache resolves, REPORTs, caches the (filtered) result, and falls
// back to cache only for non-auth, non-ready errors. A parsed empty cache
// returns (empty, nil): parsed-empty means existed-and-read.
func SearchWithCache(ctx context.Context, c *Client, query, cachePath string) ([]Person, error) {
	if strings.TrimSpace(query) == "" {
		return nil, ErrEmptyQuery
	}
	resolved, err := c.ResolveCollection(ctx)
	if err != nil {
		if errors.Is(err, ErrAuth) || errors.Is(err, errIncomplete) || errors.Is(err, errBadURL) || errors.Is(err, errBadPassword) {
			InvalidateResolve(c.Base, c.User)
			return nil, err
		}
		return cacheFallback(query, cachePath, err)
	}
	clone := *c
	clone.Base = resolved
	people, err := clone.SearchContacts(ctx, query)
	if err != nil {
		// Empty query is rejected by the pre-check and must never invalidate the memo.
		if errors.Is(err, ErrAuth) || errors.Is(err, errIncomplete) || errors.Is(err, errBadURL) || errors.Is(err, errBadPassword) || errors.Is(err, ErrEmptyQuery) {
			if !errors.Is(err, ErrEmptyQuery) {
				InvalidateResolve(c.Base, c.User)
			}
			return nil, err
		}
		return cacheFallback(query, cachePath, err)
	}
	if b, merr := json.Marshal(people); merr == nil {
		_ = atomicfile.Write(cachePath, append(b, '\n'), 0o600)
	}
	return people, nil
}

func cacheFallback(query, cachePath string, origErr error) ([]Person, error) {
	if strings.TrimSpace(query) == "" {
		return nil, origErr
	}
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, origErr
	}
	var cached []Person
	if err := json.Unmarshal(raw, &cached); err != nil {
		return nil, origErr
	}
	if cached == nil {
		cached = []Person{}
	}
	ql := strings.ToLower(strings.TrimSpace(query))
	var out []Person
	for _, p := range cached {
		if strings.Contains(strings.ToLower(p.Name), ql) || strings.Contains(strings.ToLower(p.Email), ql) {
			out = append(out, p)
		}
	}
	if out == nil {
		out = []Person{}
	}
	return out, nil
}

func (c *Client) do(ctx context.Context, method, urlStr string, body []byte) ([]byte, error) {
	return c.doDepth(ctx, method, urlStr, body, "")
}

func (c *Client) doDepth(ctx context.Context, method, urlStr string, body []byte, depth string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, urlStr, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("dav: " + c.redactPw(err.Error()))
	}
	req.SetBasicAuth(c.User, c.Password)
	if depth != "" {
		req.Header.Set("Depth", depth)
	}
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
		return nil, errors.New("dav: " + c.redactPw(err.Error()))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: %s: %s", ErrAuth, resp.Status, c.redactPw(string(raw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("dav: server returned " + resp.Status + ": " + c.redactPw(string(raw)))
	}
	return raw, nil
}

func parseCards(s string) []Person {
	var out []Person
	blocks := strings.Split(s, "BEGIN:VCARD")
	for _, b := range blocks[1:] {
		p := Person{}
		for _, ln := range unfold(b) {
			k, _, v, ok := splitProp(ln)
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

// alarmMask classifies each unfolded line of one VEVENT block.
// any[i] is true inside any VALARM (matched or not); gate[i] is true only
// inside a VALARM properly closed by an END:VALARM. An unterminated VALARM
// does not set gate, so it cannot swallow the event's own DTEND (rev 6).
func alarmMask(lines []string) (any, gate []bool) {
	any = make([]bool, len(lines))
	gate = make([]bool, len(lines))
	var open []int
	limit := len(lines)
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "END:VEVENT") {
			limit = i
			break
		}
		if strings.HasPrefix(ln, "BEGIN:VALARM") {
			open = append(open, i)
			any[i] = true
			continue
		}
		if strings.HasPrefix(ln, "END:VALARM") {
			any[i] = true
			if len(open) > 0 {
				bi := open[len(open)-1]
				open = open[:len(open)-1]
				for j := bi; j <= i; j++ {
					gate[j] = true
					any[j] = true
				}
			}
			continue
		}
		if len(open) > 0 {
			any[i] = true
		}
	}
	for _, bi := range open {
		for j := bi; j < limit; j++ {
			any[j] = true
		}
	}
	return any, gate
}

func parseEvents(s string) []Event {
	var out []Event
	blocks := strings.Split(s, "BEGIN:VEVENT")
	for _, b := range blocks[1:] {
		e := Event{}
		lines := unfold(b)
		anyAlarm, alarmGate := alarmMask(lines)

		// Pass 1: resolve the EVENT zone from the event's own DTSTART
		// (never from an alarm's DTSTART). A DTSTART inside a VALARM is
		// skipped, but the scan CONTINUES: the event may put its DTSTART
		// after the VALARM (rev 6).
		var evTZID string
		for i, ln := range lines {
			ln = strings.TrimSpace(ln)
			if strings.HasPrefix(ln, "END:VEVENT") {
				break
			}
			if alarmGate[i] {
				continue
			}
			k, params, _, ok := splitProp(ln)
			if ok && k == "DTSTART" {
				evTZID = params["TZID"]
				break
			}
		}
		evLoc := zoneOf(map[string]string{"TZID": evTZID}) // UTC when evTZID == ""

		// Pass 2: read the fields. A DTEND with no TZID inherits evLoc.
		for i, ln := range lines {
			ln = strings.TrimSpace(ln)
			if strings.HasPrefix(ln, "END:VEVENT") {
				break
			}
			if strings.HasPrefix(ln, "BEGIN:VALARM") || strings.HasPrefix(ln, "END:VALARM") {
				continue
			}
			k, params, v, ok := splitProp(ln)
			if !ok {
				continue
			}
			if k == "TRIGGER" {
				if anyAlarm[i] {
					e.Alarm = parseTrigger(v)
				}
				continue
			}
			if alarmGate[i] {
				continue // a TERMINATED alarm's SUMMARY/DTSTART/... must not touch the event
			}
			if anyAlarm[i] && k != "DTEND" {
				continue // an UNTERMINATED alarm is contaminated: only the event's DTEND escapes (rev 7)
			}
			switch k {
			case "UID":
				e.UID = v
			case "SUMMARY":
				e.Title = v
			case "LOCATION":
				e.Location = v
			case "DTSTART":
				e.Start, _ = parseICSTime(v, evLoc)
				e.TZ = evTZID
			case "DTEND":
				tz := params["TZID"]
				if tz == "" {
					tz = evTZID // floating DTEND -> the event's zone (RFC 5545 3.6.1)
				}
				e.End, _ = parseICSTime(v, zoneOf(map[string]string{"TZID": tz}))
			case "X-OPENDOT-ORIGIN":
				e.Origin = v
			}
		}
		if e.Title != "" && !e.Start.IsZero() {
			out = append(out, e)
		}
	}
	return out
}

func unfold(s string) []string {
	// REPORT bodies are raw XML: iCloud encodes the CR of each CRLF in
	// address-data/calendar-data as the &#13; character reference, so XML
	// line-ending normalization cannot lose it. That reference is text,
	// not whitespace — TrimSpace in splitProp cannot strip it, so it
	// survived into Person/Event values (cache JSON shows \u0026#13;).
	// Decode it here (a literal & in XML text arrives as &amp;, so &#13;
	// in this raw text unambiguously means CR), then unfold folding.
	s = strings.ReplaceAll(s, "&#13;", "\r")
	s = strings.ReplaceAll(s, "&#xD;", "\r")
	s = strings.ReplaceAll(s, "&#XD;", "\r")
	s = strings.ReplaceAll(s, "\r\n ", "")
	s = strings.ReplaceAll(s, "\r\n\t", "")
	s = strings.ReplaceAll(s, "\n ", "")
	s = strings.ReplaceAll(s, "\n\t", "")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return lines
}

func splitProp(line string) (string, map[string]string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "END:") || strings.HasPrefix(line, "BEGIN:") {
		return "", nil, "", false
	}
	i := strings.Index(line, ":")
	if i <= 0 {
		return "", nil, "", false
	}
	// Upper-case only the key and the param NAMES; keep param VALUES
	// verbatim (TZID=America/Los_Angeles must not become
	// AMERICA/LOS_ANGELES — time.LoadLocation is case-sensitive).
	head := line[:i]
	parts := strings.Split(head, ";")
	key := strings.ToUpper(parts[0])
	params := make(map[string]string)
	for _, p := range parts[1:] {
		name, val, found := strings.Cut(p, "=")
		if !found {
			continue
		}
		// RFC 5545 3.1: a param value containing ':' ';' ',' must be
		// in double quotes; strip them (TZID="America/Los_Angeles").
		val = strings.Trim(val, `"`)
		params[strings.ToUpper(name)] = val
	}
	// iCloud groups related props (item1.EMAIL, item2.ADR); the group
	// prefix is not part of the property name. Strip everything through
	// the last dot after the param cut — hyphens are untouched, so
	// X-AB-EMAIL is unchanged. Grouped ICS props (rare) now match too.
	if j := strings.LastIndex(key, "."); j >= 0 {
		key = key[j+1:]
	}
	if key == "" {
		return "", nil, "", false
	}
	return key, params, strings.TrimSpace(line[i+1:]), true
}

func zoneOf(params map[string]string) *time.Location {
	if tz := params["TZID"]; tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

func parseICSTime(v string, loc *time.Location) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse("20060102T150405Z", v); err == nil {
		return t, nil // absolute: the Z form
	}
	if loc == nil {
		loc = time.UTC // required: ParseInLocation panics on a nil *Location
	}
	if t, err := time.ParseInLocation("20060102T150405", v, loc); err == nil {
		return t, nil // floating with TZID (or UTC when no TZID)
	}
	return time.ParseInLocation("20060102", v, loc)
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
