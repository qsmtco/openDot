package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/v2/dav"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/mail"
	"github.com/wilbowes/EchoMuse/internal/v2/mailfmt"
	"github.com/wilbowes/EchoMuse/internal/v2/runtime"
)

func wireTools(rt *runtime.Runtime) {
	rt.MailSearch = func(ctx context.Context, q string) ([]string, error) { return listMail(ctx, q, false) }
	rt.MailRead = func(ctx context.Context, q string) ([]string, error) { return listMail(ctx, q, true) }
	rt.MailSend = sendMail
	rt.Contacts = searchContacts
	rt.PutContact = putContact
	rt.Events = listEvents
	rt.PutEvent = putEvent
	rt.DelEvent = deleteEvent
	if rt.Mem != nil {
		rt.Mem.Embed = titanEmbed{}
	}
}

// mailAccount builds the qmail account from the config and resolves the
// device zone used to render mail dates. The From identity is
// server-side (the mailbox), so no address field is sent.
func mailAccount() (mail.Account, *time.Location, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.EmailReady() {
		return mail.Account{}, nil, errors.New("email is not set up")
	}
	loc, err := f.Zone()
	if err != nil || loc == nil {
		loc = time.Local
	}
	a := mail.Account{
		BaseURL: f.V2.QmailURL,
		Token:   f.V2.QmailToken,
		Mailbox: f.V2.QmailMailbox,
	}
	return a, loc, nil
}

func listMail(ctx context.Context, q string, markSeen bool) ([]string, error) {
	a, loc, err := mailAccount()
	if err != nil {
		return nil, err
	}
	var msgs []mail.Message
	if markSeen {
		msgs, err = mail.Read(ctx, a, q, 5)
	} else {
		msgs, err = mail.Search(ctx, a, q, 5)
	}
	// A partial read keeps the bodies it fetched: the lines are returned
	// with the error so the runtime can speak them (§2.4.3).
	lines := mailfmt.Lines(msgs, markSeen, loc)
	if err != nil {
		return lines, err
	}
	return lines, nil
}

func sendMail(ctx context.Context, to, subject, body string) error {
	a, _, err := mailAccount()
	if err != nil {
		return err
	}
	return mail.Send(ctx, a, to, subject, body)
}

func cardClient(ctx context.Context) (*dav.Client, string, string, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CardReady() {
		return nil, "", "", errors.New("contacts are not set up")
	}
	if err := dav.ValidateBase(f.V2.CardURL); err != nil {
		return nil, "", "", err
	}
	c := &dav.Client{Base: f.V2.CardURL, User: f.V2.CardAccount, Password: f.V2.CardPassword, HTTP: dav.DefaultClient()}
	resolved, err := c.ResolveCollection(ctx)
	if err != nil {
		return nil, "", "", err
	}
	c.Base = resolved
	return c, f.V2.CardURL, f.V2.CardAccount, nil
}

func calClient(ctx context.Context) (*dav.Client, string, string, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CalReady() {
		return nil, "", "", errors.New("calendar is not set up")
	}
	if err := dav.ValidateBase(f.V2.CalURL); err != nil {
		return nil, "", "", err
	}
	c := &dav.Client{Base: f.V2.CalURL, User: f.V2.CalAccount, Password: f.V2.CalPassword, HTTP: dav.DefaultClient()}
	resolved, err := c.CalendarCollection(ctx, f.V2.CalCalendar)
	if err != nil {
		return nil, "", "", err
	}
	c.Base = resolved
	return c, f.V2.CalURL, f.V2.CalAccount, nil
}

func searchContacts(ctx context.Context, name string) ([]dav.Person, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CardReady() {
		return nil, errors.New("contacts are not set up")
	}
	if err := dav.ValidateBase(f.V2.CardURL); err != nil {
		return nil, err
	}
	c := &dav.Client{Base: f.V2.CardURL, User: f.V2.CardAccount, Password: f.V2.CardPassword, HTTP: dav.DefaultClient()}
	return dav.SearchWithCache(ctx, c, name, "/data/opendot/contacts-cache.json")
}

func putContact(ctx context.Context, p dav.Person) error {
	c, base, user, err := cardClient(ctx)
	if err != nil {
		return err
	}
	if err := c.PutContact(ctx, p); err != nil {
		if errors.Is(err, dav.ErrAuth) {
			dav.InvalidateResolve(base, user)
		}
		return err
	}
	return nil
}

func listEvents(ctx context.Context, start, end time.Time) ([]dav.Event, error) {
	c, base, user, err := calClient(ctx)
	if err != nil {
		return nil, err
	}
	events, err := c.ListEvents(ctx, start, end)
	if err == nil {
		_ = writeJSON("/data/opendot/calendar-cache.json", events)
		return events, nil
	}
	if errors.Is(err, dav.ErrAuth) {
		dav.InvalidateCalendarResolve(base, user)
		return nil, err
	}
	var cached []dav.Event
	if readJSON("/data/opendot/calendar-cache.json", &cached) == nil {
		var out []dav.Event
		for _, e := range cached {
			if e.End.IsZero() {
				e.End = e.Start.Add(time.Hour)
			}
			if e.Start.Before(end) && e.End.After(start) {
				out = append(out, e)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, err
}

func putEvent(ctx context.Context, e dav.Event) error {
	c, base, user, err := calClient(ctx)
	if err != nil {
		return err
	}
	if err := c.PutEvent(ctx, e); err != nil {
		if errors.Is(err, dav.ErrAuth) {
			dav.InvalidateCalendarResolve(base, user)
		}
		return err
	}
	return nil
}

func deleteEvent(ctx context.Context, uid string) error {
	c, base, user, err := calClient(ctx)
	if err != nil {
		return err
	}
	if err := c.DeleteEvent(ctx, uid); err != nil {
		if errors.Is(err, dav.ErrAuth) {
			dav.InvalidateCalendarResolve(base, user)
		}
		return err
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(b, '\n'), 0o600)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type titanEmbed struct{}

func (titanEmbed) Embed(ctx context.Context, text string) ([]float32, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if f.Token == "" {
		return nil, errors.New("offline")
	}
	model := f.V2.EmbeddingModel
	if model == "" {
		model = opendotcfg.DefaultEmbedModel
	}
	return (&llm.Client{Token: f.Token, Endpoint: strings.TrimSpace(f.ToolEndpoint)}).Embed(ctx, model, text)
}
