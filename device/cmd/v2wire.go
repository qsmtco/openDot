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

func mailAccount() (mail.Account, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.EmailReady() {
		return mail.Account{}, errors.New("email is not set up")
	}
	a := mail.Account{
		Address: f.V2.EmailAddress, Password: f.V2.EmailPassword, OAuth: f.V2.EmailOAuth,
		IMAPHost: f.V2.IMAPHost, IMAPPort: f.V2.IMAPPort, IMAPTLS: f.V2.IMAPTLS,
		SMTPHost: f.V2.SMTPHost, SMTPPort: f.V2.SMTPPort, SMTPTLS: f.V2.SMTPTLS,
	}
	if a.IMAPHost == "" || a.SMTPHost == "" {
		found, err := mail.Discover(context.Background(), nil, domainOf(a.Address))
		if err != nil && a.IMAPHost == "" {
			return mail.Account{}, err
		}
		if a.IMAPHost == "" {
			a.IMAPHost, a.IMAPPort, a.IMAPTLS = found.IMAPHost, found.IMAPPort, found.IMAPTLS
		}
		if a.SMTPHost == "" {
			a.SMTPHost, a.SMTPPort, a.SMTPTLS = found.SMTPHost, found.SMTPPort, found.SMTPTLS
		}
	}
	return a, nil
}

func domainOf(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		return addr[i+1:]
	}
	return ""
}

func listMail(ctx context.Context, q string, markSeen bool) ([]string, error) {
	a, err := mailAccount()
	if err != nil {
		return nil, err
	}
	var msgs []mail.Message
	if markSeen {
		msgs, err = mail.Read(ctx, a, q, 5)
	} else {
		msgs, err = mail.Search(ctx, a, q, 5)
	}
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, m := range msgs {
		lines = append(lines, m.From+" — "+m.Subject)
	}
	return lines, nil
}

func sendMail(ctx context.Context, to, subject, body string) error {
	a, err := mailAccount()
	if err != nil {
		return err
	}
	return mail.Send(ctx, a, to, subject, body)
}

func cardClient() (*dav.Client, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CardReady() {
		return nil, errors.New("contacts are not set up")
	}
	return &dav.Client{Base: f.V2.CardURL, User: f.V2.CardAccount, Password: f.V2.CardPassword}, nil
}

func calClient() (*dav.Client, error) {
	f := opendotcfg.Read(opendotcfg.Path)
	if !f.CalReady() {
		return nil, errors.New("calendar is not set up")
	}
	return &dav.Client{Base: f.V2.CalURL, User: f.V2.CalAccount, Password: f.V2.CalPassword}, nil
}

func searchContacts(ctx context.Context, name string) ([]dav.Person, error) {
	c, err := cardClient()
	if err != nil {
		return nil, err
	}
	people, err := c.SearchContacts(ctx, name)
	if err == nil {
		_ = writeJSON("/data/opendot/contacts-cache.json", people)
		return people, nil
	}
	var cached []dav.Person
	if readJSON("/data/opendot/contacts-cache.json", &cached) == nil && len(cached) > 0 {
		q := strings.ToLower(name)
		var out []dav.Person
		for _, p := range cached {
			if strings.Contains(strings.ToLower(p.Name), q) {
				out = append(out, p)
			}
		}
		return out, nil
	}
	return nil, err
}

func putContact(ctx context.Context, p dav.Person) error {
	c, err := cardClient()
	if err != nil {
		return err
	}
	return c.PutContact(ctx, p)
}

func listEvents(ctx context.Context, start, end time.Time) ([]dav.Event, error) {
	c, err := calClient()
	if err != nil {
		return nil, err
	}
	events, err := c.ListEvents(ctx, start, end)
	if err == nil {
		_ = writeJSON("/data/opendot/calendar-cache.json", events)
		return events, nil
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
	c, err := calClient()
	if err != nil {
		return err
	}
	return c.PutEvent(ctx, e)
}

func deleteEvent(ctx context.Context, uid string) error {
	c, err := calClient()
	if err != nil {
		return err
	}
	return c.DeleteEvent(ctx, uid)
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
