// Package runtime is the Version 2 tool loop. The text model calls tools.
// The daemon validates them, confirms the ones that change something, and
// returns words for the voice model to speak.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wilbowes/EchoMuse/internal/memory"
	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/turn"
	"github.com/wilbowes/EchoMuse/internal/v2/dav"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/mem"
	"github.com/wilbowes/EchoMuse/internal/v2/phone"
	"github.com/wilbowes/EchoMuse/internal/v2/redact"
	"github.com/wilbowes/EchoMuse/internal/v2/remind"
	"github.com/wilbowes/EchoMuse/internal/v2/settings"
	"github.com/wilbowes/EchoMuse/internal/v2/update"
)

// Runtime wires the tool registry to the settings file and the stores.
type Runtime struct {
	ConfigPath string
	Mem        *mem.Store
	History    func() []turn.Turn
	Updates    *update.Client
	Remind     *remind.Book
	LLM        func(opendotcfg.File) *llm.Client
	MailSearch func(ctx context.Context, q string) ([]string, error)
	MailRead   func(ctx context.Context, q string) ([]string, error)
	MailSend   func(ctx context.Context, to, subject, body string) error
	Contacts   func(ctx context.Context, name string) ([]dav.Person, error)
	PutContact func(ctx context.Context, p dav.Person) error
	Events     func(ctx context.Context, start, end time.Time) ([]dav.Event, error)
	PutEvent   func(ctx context.Context, e dav.Event) error
	DelEvent   func(ctx context.Context, uid string) error
	Phone      *phone.Client
	AlertsPath string
	LogPath    string
	Now        func() time.Time
	Volume     func(int)

	mu          sync.Mutex
	alertMu     sync.Mutex
	pending     *staged
	thisTurn    bool
	after       func()
	interrupted bool
}

type staged struct {
	readback string
	run      func(context.Context) (string, error)
	after    func()
}

func (rt *Runtime) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

func (rt *Runtime) cfg() opendotcfg.File {
	if rt.ConfigPath == "" {
		return opendotcfg.Defaults()
	}
	return opendotcfg.Read(rt.ConfigPath)
}

// CancelPending drops an unanswered confirmation. Silence and the button call it.
func (rt *Runtime) CancelPending() {
	rt.mu.Lock()
	rt.pending = nil
	rt.mu.Unlock()
}

// Decide transcribes the turn, lets the text model call tools, and returns
// the words to speak. An empty Say means the voice model's own audio should play.
func (rt *Runtime) Decide(ctx context.Context, wav []byte) (turn.Decision, error) {
	cfg := rt.cfg()
	rt.mu.Lock()
	rt.thisTurn = false
	rt.after = nil
	interrupted := rt.interrupted
	rt.interrupted = false
	rt.mu.Unlock()
	transcript := ""
	if len(wav) > 0 && cfg.Token != "" {
		text, err := memory.Transcribe(ctx, wav, cfg.TranscribeURL, cfg.TranscribeModel, cfg.Token)
		if err != nil {
			rt.logTool("transcribe", "failed", false)
		} else if cfg.CleanupOn && text != "" {
			text, _ = memory.Clean(ctx, text, cfg.CleanupURL, cfg.CleanupModel, cfg.Token)
			transcript = text
		} else {
			transcript = text
		}
	}
	client := rt.client(cfg)
	if client == nil {
		return turn.Decision{}, nil
	}
	tools := rt.visible(cfg)
	msgs := rt.messages(cfg, transcript, interrupted)
	var spoken string
	var end bool
	used := false
	last := ""
	secrets := cfg.Secrets()
	for round := 0; round < 4; round++ {
		msg, err := client.Chat(ctx, cfg.V2.TextModel, msgs, tools)
		if err != nil {
			if round == 0 && !used {
				return turn.Decision{}, err
			}
			spoken = "That did not work."
			break
		}
		if len(msg.Calls) == 0 {
			spoken = strings.TrimSpace(msg.Content)
			break
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: msg.Content, Calls: msg.Calls})
		stop := false
		for _, call := range msg.Calls {
			used = true
			out, err := rt.exec(ctx, cfg, call)
			if err != nil {
				safe := redact.Apply(err.Error(), secrets)
				rt.logTool(call.Name, safe, false)
				last = safe
				msgs = append(msgs, llm.Message{Role: "tool", ToolID: call.ID, Content: safe})
				continue
			}
			rt.logTool(call.Name, out.log, out.ok)
			last = redact.Apply(out.text, secrets)
			if out.exact != "" {
				spoken = out.exact
				end = out.end
				stop = true
				break
			}
			if out.end {
				end = true
				spoken = out.text
				stop = true
				break
			}
			msgs = append(msgs, llm.Message{Role: "tool", ToolID: call.ID, Content: last})
		}
		if stop {
			break
		}
	}
	if spoken == "" && used {
		spoken = last
	}
	if spoken == "" && rt.pendingReadback() != "" {
		spoken = rt.pendingReadback()
	}
	spoken = redact.Apply(spoken, secrets)
	d := turn.Decision{Say: spoken, End: end}
	rt.mu.Lock()
	d.After = rt.after
	rt.mu.Unlock()
	if strings.Contains(spoken, update.ReflashConfirm) {
		d.Say = update.ReflashConfirm
	}
	return d, nil
}

type outcome struct {
	text  string
	exact string
	log   string
	ok    bool
	end   bool
}

func (rt *Runtime) exec(ctx context.Context, cfg opendotcfg.File, call llm.Call) (out outcome, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			rt.logTool(call.Name, "panicked", false)
			err = fmt.Errorf("tool %s failed", call.Name)
			out = outcome{}
		}
	}()
	switch call.Name {
	case "confirm_action":
		return rt.confirm(ctx, arg(call.Args, "yes"))
	case "end_session":
		line := strings.TrimSpace(arg(call.Args, "line"))
		if line == "" {
			line = "Anytime."
		}
		return outcome{text: line, exact: line, log: "end", ok: true, end: true}, nil
	case "self_update":
		return rt.selfUpdate(ctx)
	case "update_settings":
		return rt.updateSettings(cfg, arg(call.Args, "key"), arg(call.Args, "value"))
	case "undo_settings":
		return rt.undo()
	case "memory_search":
		return rt.memorySearch(ctx, arg(call.Args, "query"))
	case "memory_write":
		return rt.memoryWrite(arg(call.Args, "op"), arg(call.Args, "text"), arg(call.Args, "target"), arg(call.Args, "until"))
	case "web_search":
		return rt.web(ctx, cfg, arg(call.Args, "query"))
	case "read_email":
		return rt.readMail(ctx, arg(call.Args, "query"))
	case "search_email":
		return rt.searchMail(ctx, arg(call.Args, "query"))
	case "send_email":
		return rt.sendMail(arg(call.Args, "to"), arg(call.Args, "subject"), arg(call.Args, "body"))
	case "search_contacts", "get_contact":
		return rt.searchContacts(ctx, arg(call.Args, "name"))
	case "add_contact", "update_contact":
		return rt.addContact(arg(call.Args, "name"), arg(call.Args, "email"), arg(call.Args, "phone"))
	case "list_events":
		return rt.listEvents(ctx, cfg, arg(call.Args, "start"), arg(call.Args, "end"))
	case "create_event", "update_event":
		return rt.createEvent(arg(call.Args, "title"), arg(call.Args, "start"), arg(call.Args, "end"), arg(call.Args, "alarm_minutes"))
	case "delete_event":
		return rt.deleteEvent(arg(call.Args, "uid"), arg(call.Args, "title"))
	case "set_reminder":
		return rt.setReminder(cfg, arg(call.Args, "text"), arg(call.Args, "when"))
	case "list_reminders":
		return rt.listReminders()
	case "cancel_reminder":
		return rt.cancelReminder(arg(call.Args, "text"))
	case "send_sms":
		return rt.sendSMS(arg(call.Args, "to"), arg(call.Args, "body"))
	case "make_call":
		return rt.makeCall(cfg, arg(call.Args, "to"))
	default:
		return outcome{}, fmt.Errorf("unknown tool %s", call.Name)
	}
}

func (rt *Runtime) visible(cfg opendotcfg.File) []llm.Tool {
	names := []string{"confirm_action", "end_session", "self_update", "update_settings", "undo_settings", "memory_search", "memory_write", "web_search", "read_email", "search_email", "send_email", "search_contacts", "get_contact", "add_contact", "update_contact", "list_events", "create_event", "update_event", "delete_event", "set_reminder", "list_reminders", "cancel_reminder"}
	if cfg.SMSReady() {
		names = append(names, "send_sms")
	}
	if cfg.VoIPReady() {
		names = append(names, "make_call")
	}
	var out []llm.Tool
	for _, n := range names {
		out = append(out, llm.Tool{Name: n, Description: n, Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"text":{"type":"string"},"key":{"type":"string"},"value":{"type":"string"},"yes":{"type":"string"},"line":{"type":"string"},"op":{"type":"string"},"target":{"type":"string"},"until":{"type":"string"},"to":{"type":"string"},"subject":{"type":"string"},"body":{"type":"string"},"name":{"type":"string"},"email":{"type":"string"},"phone":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"title":{"type":"string"},"uid":{"type":"string"},"when":{"type":"string"},"alarm_minutes":{"type":"string"}},"additionalProperties":false}`)})
	}
	return out
}

func (rt *Runtime) messages(cfg opendotcfg.File, transcript string, interrupted bool) []llm.Message {
	var b strings.Builder
	b.WriteString("You are the tool caller for a voice assistant. Call a tool only when the transcript asks for that action. If none is needed, reply with no tool. Never claim an action happened unless a tool result says it did. Confirmations are a later turn: do not call confirm_action in the same breath as the action. To end the session, call end_session. Do not speak URLs; name the site only if the person asks where something came from.")
	if rt.Mem != nil {
		if core := rt.Mem.CoreText(); core != "" {
			b.WriteString("\n\nCORE:\n")
			b.WriteString(core)
		}
	}
	if interrupted {
		b.WriteString("\n\nThe previous reply was interrupted and was not fully heard.")
	}
	rt.mu.Lock()
	if rt.pending != nil {
		b.WriteString("\n\nWaiting for a yes or no to: ")
		b.WriteString(rt.pending.readback)
	}
	rt.mu.Unlock()
	msgs := []llm.Message{{Role: "system", Content: b.String()}}
	if rt.History != nil {
		for _, h := range rt.History() {
			if h.Role == "user" || h.Role == "assistant" {
				msgs = append(msgs, llm.Message{Role: h.Role, Content: h.Text})
			}
		}
	}
	if strings.TrimSpace(transcript) == "" {
		transcript = "(no transcript)"
	}
	msgs = append(msgs, llm.Message{Role: "user", Content: transcript})
	return msgs
}

func (rt *Runtime) client(cfg opendotcfg.File) *llm.Client {
	if rt.LLM != nil {
		return rt.LLM(cfg)
	}
	if cfg.Token == "" {
		return nil
	}
	return &llm.Client{Token: cfg.Token, Endpoint: cfg.Endpoint}
}

func (rt *Runtime) stage(readback string, run func(context.Context) (string, error), after func()) outcome {
	rt.mu.Lock()
	rt.pending = &staged{readback: readback, run: run, after: after}
	rt.thisTurn = true
	rt.mu.Unlock()
	return outcome{text: readback, exact: readback, log: "waiting", ok: true}
}

func (rt *Runtime) pendingReadback() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.pending == nil {
		return ""
	}
	return rt.pending.readback
}

func (rt *Runtime) confirm(ctx context.Context, yes string) (outcome, error) {
	on, err := yesNo(yes)
	if err != nil {
		return outcome{}, err
	}
	rt.mu.Lock()
	if rt.thisTurn {
		rt.mu.Unlock()
		return outcome{}, errors.New("wait for the person to answer")
	}
	p := rt.pending
	rt.pending = nil
	rt.mu.Unlock()
	if p == nil {
		return outcome{}, errors.New("nothing is waiting for confirmation")
	}
	if !on {
		return outcome{text: "Cancelled. Nothing was changed.", exact: "Cancelled. Nothing was changed.", log: "cancelled", ok: true}, nil
	}
	text, err := p.run(ctx)
	if err != nil {
		if strings.TrimSpace(text) == "" {
			text = "That did not work."
		}
		return outcome{text: text, exact: text, log: err.Error(), ok: false}, nil
	}
	if p.after != nil {
		rt.mu.Lock()
		rt.after = p.after
		rt.mu.Unlock()
	}
	return outcome{text: text, exact: text, log: "confirmed", ok: true}, nil
}

func (rt *Runtime) selfUpdate(ctx context.Context) (outcome, error) {
	if rt.Updates == nil {
		return outcome{}, errors.New("update is not available")
	}
	res, err := rt.Updates.Manual(ctx)
	if err != nil {
		return outcome{text: "The update failed.", exact: "The update failed.", log: err.Error(), ok: false}, nil
	}
	if res.Staged {
		return rt.stage(update.ReflashConfirm, func(context.Context) (string, error) {
			rt.mu.Lock()
			rt.after = func() {
				if err := rt.Updates.CommitReflash(context.Background()); err != nil {
					_ = turn.Say(context.Background(), update.ReflashRollback)
					return
				}
				if rt.Updates.Reboot != nil {
					_ = rt.Updates.Reboot()
				}
			}
			rt.mu.Unlock()
			return update.ReflashQuiet, nil
		}, nil), nil
	}
	if res.NeedsRestart {
		rt.mu.Lock()
		rt.after = func() {
			_ = rt.Updates.TakeAnnounce()
			_ = rt.Updates.FinishDaemon()
		}
		rt.mu.Unlock()
	}
	return outcome{text: res.Say, exact: res.Say, log: res.Action, ok: true}, nil
}

func (rt *Runtime) updateSettings(cfg opendotcfg.File, key, value string) (outcome, error) {
	ch, err := settings.Plan(cfg, key, value)
	if err != nil {
		return outcome{text: err.Error(), log: "refused", ok: false}, err
	}
	apply := func(context.Context) (string, error) {
		cur := rt.cfg()
		old := currentValue(cur, ch.Key)
		next, err := settings.Commit(cur, ch)
		if err != nil {
			return err.Error(), err
		}
		_ = Backup(rt.ConfigPath)
		if err := opendotcfg.Save(rt.ConfigPath, next); err != nil {
			return "I could not save that.", err
		}
		if ch.Key == "volume" && rt.Volume != nil {
			rt.Volume(next.Volume)
		}
		if rt.Mem != nil {
			_ = rt.Mem.AuditLine(settings.Audit(rt.now().Format("2006-01-02"), ch.Key, old, ch.Value))
		}
		return ch.Readback, nil
	}
	if ch.Confirm {
		return rt.stage(ch.Readback, apply, nil), nil
	}
	text, err := apply(context.Background())
	if err != nil {
		return outcome{text: text, log: "failed", ok: false}, err
	}
	return outcome{text: text, exact: text, log: ch.Key, ok: true}, nil
}

func (rt *Runtime) undo() (outcome, error) {
	bak := rt.ConfigPath + ".bak"
	b, err := os.ReadFile(bak)
	if err != nil {
		return outcome{}, errors.New("there is nothing to undo")
	}
	cur, err := os.ReadFile(rt.ConfigPath)
	if err != nil {
		return outcome{}, err
	}
	if err := os.WriteFile(rt.ConfigPath, b, 0o600); err != nil {
		return outcome{}, err
	}
	_ = os.WriteFile(bak, cur, 0o600)
	return outcome{text: "Undone.", exact: "Undone.", log: "undo", ok: true}, nil
}

func (rt *Runtime) memorySearch(ctx context.Context, q string) (outcome, error) {
	cfg := rt.cfg()
	if !cfg.V2.MemorySearch {
		return outcome{}, errors.New("memory search is off")
	}
	if rt.Mem == nil {
		return outcome{}, errors.New("memory is not available")
	}
	hits, err := rt.Mem.Search(ctx, q, 5)
	if err != nil {
		return outcome{}, err
	}
	if len(hits) == 0 {
		return outcome{text: "I don't have anything remembered about that.", exact: "I don't have anything remembered about that.", log: "none", ok: true}, nil
	}
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "%s (%s): %s\n", h.Date.Format("2006-01-02"), h.File, h.Text)
	}
	return outcome{text: b.String(), log: "hits", ok: true}, nil
}

func (rt *Runtime) memoryWrite(op, text, target, until string) (outcome, error) {
	if rt.Mem == nil {
		return outcome{}, errors.New("memory is not available")
	}
	var u time.Time
	if until != "" {
		var err error
		u, err = time.Parse("2006-01-02", until)
		if err != nil {
			return outcome{}, errors.New("until must be YYYY-MM-DD")
		}
	}
	switch op {
	case "", "append":
		e, err := rt.Mem.Append(text, u)
		if err != nil {
			return outcome{}, err
		}
		return outcome{text: "Saved: " + e.Text, exact: "Got it. I'll remember " + e.Text + ".", log: "append", ok: true}, nil
	case "replace", "delete":
		if target == "" {
			return outcome{}, errors.New("which entry should change")
		}
		found, err := rt.Mem.Find(target)
		if err != nil {
			return outcome{}, err
		}
		if len(found) == 0 {
			return outcome{}, errors.New("I don't have anything remembered about that")
		}
		if len(found) > 1 {
			var b strings.Builder
			b.WriteString("Which one? ")
			for i, e := range found {
				if i > 0 {
					b.WriteString(" or ")
				}
				b.WriteString(e.Text)
			}
			return outcome{text: b.String(), exact: b.String(), log: "ask", ok: true}, nil
		}
		id := found[0].ID
		read := "Forget this: " + found[0].Text + "?"
		run := func(context.Context) (string, error) {
			if err := rt.Mem.Delete(id); err != nil {
				return "I could not forget that.", err
			}
			return "Forgotten.", nil
		}
		if op == "replace" {
			read = "Replace \"" + found[0].Text + "\" with \"" + text + "\"?"
			run = func(context.Context) (string, error) {
				if _, err := rt.Mem.Replace(id, text); err != nil {
					return "I could not change that.", err
				}
				return "Updated.", nil
			}
		}
		return rt.stage(read, run, nil), nil
	default:
		return outcome{}, errors.New("memory op must be append, replace, or delete")
	}
}

func (rt *Runtime) web(ctx context.Context, cfg opendotcfg.File, q string) (outcome, error) {
	if !cfg.V2.WebSearchEnabled {
		return outcome{}, errors.New("web search is off")
	}
	client := rt.client(cfg)
	if client == nil {
		return outcome{}, errors.New("web search has no key")
	}
	text, cites, err := client.Web(ctx, cfg.V2.TextModel, q, cfg.V2.WebSearchEngine, cfg.V2.WebSearchMaxResults)
	if err != nil {
		return outcome{text: "I couldn't find that.", exact: "I couldn't find that.", log: err.Error(), ok: false}, nil
	}
	var b strings.Builder
	b.WriteString(text)
	for _, c := range cites {
		fmt.Fprintf(&b, "\nSource: %s %s", c.Title, c.URL)
	}
	return outcome{text: b.String(), log: "search", ok: true}, nil
}

func (rt *Runtime) readMail(ctx context.Context, q string) (outcome, error) {
	if rt.MailRead != nil {
		return rt.mailResult(ctx, q, rt.MailRead)
	}
	return rt.searchMail(ctx, q)
}

func (rt *Runtime) searchMail(ctx context.Context, q string) (outcome, error) {
	return rt.mailResult(ctx, q, rt.MailSearch)
}

func (rt *Runtime) mailResult(ctx context.Context, q string, fn func(context.Context, string) ([]string, error)) (outcome, error) {
	if fn == nil {
		return outcome{}, errors.New("email is not set up")
	}
	lines, err := fn(ctx, q)
	if err != nil {
		return outcome{text: "I could not reach the mailbox.", exact: "I could not reach the mailbox.", log: err.Error(), ok: false}, nil
	}
	if len(lines) == 0 {
		return outcome{text: "No matching email.", exact: "No matching email.", log: "none", ok: true}, nil
	}
	return outcome{text: strings.Join(lines, "\n"), log: "read", ok: true}, nil
}

func (rt *Runtime) sendMail(to, subject, body string) (outcome, error) {
	if rt.MailSend == nil {
		return outcome{}, errors.New("email is not set up")
	}
	if !strings.Contains(to, "@") {
		return outcome{}, errors.New("that is not an email address; look up the contact first")
	}
	read := "Email " + to + ", subject " + subject + ". " + body + ". Send it?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if err := rt.MailSend(ctx, to, subject, body); err != nil {
			return "The email was not sent.", err
		}
		return "Sent.", nil
	}, nil), nil
}

func (rt *Runtime) searchContacts(ctx context.Context, name string) (outcome, error) {
	if rt.Contacts == nil {
		return outcome{}, errors.New("contacts are not set up")
	}
	people, err := rt.Contacts(ctx, name)
	if err != nil {
		return outcome{text: "I cannot reach the address book.", exact: "I cannot reach the address book.", log: err.Error(), ok: false}, nil
	}
	if len(people) == 0 {
		return outcome{text: "I don't have a contact by that name.", exact: "I don't have a contact by that name.", log: "none", ok: true}, nil
	}
	if len(people) > 1 {
		var b strings.Builder
		b.WriteString("Which one? ")
		for i, p := range people {
			if i > 0 {
				b.WriteString(" or ")
			}
			b.WriteString(p.Name)
			if p.Email != "" {
				b.WriteString(" (" + p.Email + ")")
			}
		}
		return outcome{text: b.String(), exact: b.String(), log: "ask", ok: true}, nil
	}
	p := people[0]
	return outcome{text: p.Name + " " + p.Email + " " + p.Phone, log: "one", ok: true}, nil
}

func (rt *Runtime) addContact(name, email, number string) (outcome, error) {
	if rt.PutContact == nil {
		return outcome{}, errors.New("contacts are not set up")
	}
	if strings.TrimSpace(name) == "" {
		return outcome{}, errors.New("a contact needs a name")
	}
	read := "Add " + name
	if email != "" {
		read += ", email " + email
	}
	if number != "" {
		read += ", number " + number
	}
	read += "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		err := rt.PutContact(ctx, dav.Person{UID: slug(name), Name: name, Email: email, Phone: number})
		if err != nil {
			return "I could not save the contact.", err
		}
		return "Saved " + name + ".", nil
	}, nil), nil
}

func (rt *Runtime) listEvents(ctx context.Context, cfg opendotcfg.File, start, end string) (outcome, error) {
	if rt.Events == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	loc, err := cfg.Zone()
	if err != nil {
		loc = time.Local
	}
	s, e, err := rangeOrToday(rt.now(), loc, start, end)
	if err != nil {
		return outcome{}, err
	}
	events, err := rt.Events(ctx, s, e)
	if err != nil {
		return outcome{text: "I cannot reach the calendar.", exact: "I cannot reach the calendar.", log: err.Error(), ok: false}, nil
	}
	if len(events) == 0 {
		return outcome{text: "Nothing on then.", exact: "Nothing on then.", log: "none", ok: true}, nil
	}
	var b strings.Builder
	for _, ev := range events {
		fmt.Fprintf(&b, "%s %s", ev.Start.In(loc).Format("Mon 3:04 PM"), ev.Title)
		if ev.Location != "" {
			b.WriteString(" at " + ev.Location)
		}
		b.WriteByte('\n')
	}
	return outcome{text: b.String(), log: "list", ok: true}, nil
}

func (rt *Runtime) createEvent(title, start, end, alarm string) (outcome, error) {
	if rt.PutEvent == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(start) == "" {
		return outcome{}, errors.New("an event needs a title and a start")
	}
	st, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return outcome{}, errors.New("start must be an RFC3339 time")
	}
	var en time.Time
	if end != "" {
		en, err = time.Parse(time.RFC3339, end)
		if err != nil {
			return outcome{}, errors.New("end must be an RFC3339 time")
		}
	}
	mins := 0
	if alarm != "" {
		fmt.Sscanf(alarm, "%d", &mins)
		if mins < 0 {
			return outcome{}, errors.New("alarm minutes cannot be negative")
		}
	}
	read := title + " at " + st.Format("Monday 3:04 PM")
	if mins > 0 {
		read += fmt.Sprintf(", remind %d minutes before", mins)
	}
	read += "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		uid := slug(title + st.Format(time.RFC3339))
		ev := dav.Event{UID: uid, Title: title, Start: st, End: en, Origin: "dot", Alarm: time.Duration(mins) * time.Minute}
		if err := rt.PutEvent(ctx, ev); err != nil {
			return "I could not save the event.", err
		}
		if mins > 0 {
			rt.noteAlert(uid, title, st.Add(-ev.Alarm))
		}
		return "Saved " + title + ".", nil
	}, nil), nil
}

func (rt *Runtime) deleteEvent(uid, title string) (outcome, error) {
	if rt.DelEvent == nil {
		return outcome{}, errors.New("calendar is not set up")
	}
	if uid == "" {
		return outcome{}, errors.New("which event should be deleted")
	}
	label := title
	if label == "" {
		label = uid
	}
	return rt.stage("Delete "+label+"?", func(ctx context.Context) (string, error) {
		if err := rt.DelEvent(ctx, uid); err != nil {
			return "I could not delete that.", err
		}
		return "Deleted " + label + ".", nil
	}, nil), nil
}

func (rt *Runtime) setReminder(cfg opendotcfg.File, text, when string) (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return outcome{}, errors.New("when must be an RFC3339 time")
	}
	every := time.Duration(cfg.V2.ReminderInterval) * time.Second
	if every <= 0 {
		every = time.Minute
	}
	item, err := rt.Remind.Add(text, at, cfg.V2.ReminderRepeats, every)
	if err != nil {
		return outcome{}, err
	}
	return outcome{text: "Reminder set: " + item.Text, exact: "I'll remind you: " + item.Text + ".", log: "set", ok: true}, nil
}

func (rt *Runtime) listReminders() (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	items, err := rt.Remind.List()
	if err != nil {
		return outcome{}, err
	}
	if len(items) == 0 {
		return outcome{text: "No reminders.", exact: "No reminders.", log: "none", ok: true}, nil
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "%s at %s\n", it.Text, it.At.Format(time.RFC3339))
	}
	return outcome{text: b.String(), log: "list", ok: true}, nil
}

func (rt *Runtime) cancelReminder(text string) (outcome, error) {
	if rt.Remind == nil {
		return outcome{}, errors.New("reminders are not available")
	}
	it, err := rt.Remind.Cancel(text)
	if err != nil {
		return outcome{text: err.Error(), log: "failed", ok: false}, err
	}
	return outcome{text: "Cancelled " + it.Text, exact: "Cancelled " + it.Text + ".", log: "cancel", ok: true}, nil
}

func (rt *Runtime) sendSMS(to, body string) (outcome, error) {
	cfg := rt.cfg()
	client := rt.Phone
	if client == nil && cfg.SMSReady() {
		client = &phone.Client{Account: cfg.V2.SMSAccount, Token: cfg.V2.SMSToken, From: cfg.V2.SMSFrom}
	}
	if client == nil || !cfg.SMSReady() {
		return outcome{}, errors.New("texting is not set up")
	}
	read := "Text " + to + ": " + body + ". Send it?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if _, err := client.SendSMS(ctx, to, body); err != nil {
			return "The text was not sent.", err
		}
		return "Text sent.", nil
	}, nil), nil
}

func (rt *Runtime) makeCall(cfg opendotcfg.File, to string) (outcome, error) {
	client := rt.Phone
	if client == nil && cfg.VoIPReady() {
		client = &phone.Client{Account: cfg.V2.VoIPAccount, Token: cfg.V2.VoIPToken, From: cfg.V2.VoIPFrom}
	}
	if client == nil || !cfg.VoIPReady() {
		return outcome{}, errors.New("calling is not set up")
	}
	if err := phone.PublicWebhook(cfg.V2.WebhookBase); err != nil {
		return outcome{text: err.Error(), exact: err.Error(), log: "refused", ok: false}, nil
	}
	read := "Call " + to + "?"
	return rt.stage(read, func(ctx context.Context) (string, error) {
		if _, err := client.PlaceCall(ctx, to, cfg.V2.WebhookBase); err != nil {
			return "The call was not placed.", err
		}
		return "Calling.", nil
	}, nil), nil
}

func (rt *Runtime) noteAlert(uid, title string, at time.Time) {
	if rt.AlertsPath == "" {
		return
	}
	rt.alertMu.Lock()
	defer rt.alertMu.Unlock()
	all := rt.readAlerts()
	all = append(all, alert{UID: uid, Title: title, At: at})
	rt.writeAlerts(all)
}

// DueAlerts returns reminders the Dot itself created whose time has come.
// Events created elsewhere are not spoken.
func (rt *Runtime) DueAlerts(now time.Time) []string {
	rt.alertMu.Lock()
	defer rt.alertMu.Unlock()
	all := rt.readAlerts()
	var said []string
	changed := false
	for i := range all {
		if all[i].Spoken || all[i].At.After(now) {
			continue
		}
		all[i].Spoken = true
		changed = true
		said = append(said, all[i].Title)
	}
	if changed {
		rt.writeAlerts(all)
	}
	return said
}

type alert struct {
	UID    string    `json:"uid"`
	Title  string    `json:"title"`
	At     time.Time `json:"at"`
	Spoken bool      `json:"spoken"`
}

func (rt *Runtime) readAlerts() []alert {
	if rt.AlertsPath == "" {
		return nil
	}
	b, err := os.ReadFile(rt.AlertsPath)
	if err != nil {
		return nil
	}
	var all []alert
	_ = json.Unmarshal(b, &all)
	return all
}

func (rt *Runtime) writeAlerts(all []alert) {
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(rt.AlertsPath, append(raw, '\n'), 0o600)
}

func (rt *Runtime) logTool(name, summary string, ok bool) {
	if rt.LogPath == "" {
		return
	}
	summary = redact.Apply(summary, rt.cfg().Secrets())
	line := fmt.Sprintf("{\"at\":%q,\"tool\":%q,\"ok\":%t,\"summary\":%q}\n", rt.now().Format(time.RFC3339), name, ok, summary)
	f, err := os.OpenFile(rt.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

// MarkInterrupted records that the user did not hear the rest of a reply.
func (rt *Runtime) MarkInterrupted() {
	rt.mu.Lock()
	rt.interrupted = true
	rt.mu.Unlock()
}

func arg(raw, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%g", v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func yesNo(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "1", "y":
		return true, nil
	case "no", "false", "0", "n":
		return false, nil
	default:
		return false, errors.New("yes or no")
	}
}

func currentValue(f opendotcfg.File, key string) string {
	switch key {
	case "volume":
		return fmt.Sprintf("%d", f.Volume)
	case "auto_update":
		return fmt.Sprintf("%t", f.V2.AutoUpdate)
	case "model":
		return f.Model
	case "text_model":
		return f.V2.TextModel
	case "voice":
		return f.Voice
	default:
		return ""
	}
}

func rangeOrToday(now time.Time, loc *time.Location, start, end string) (time.Time, time.Time, error) {
	if start == "" {
		day := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
		return day, day.Add(24 * time.Hour), nil
	}
	s, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("start must be an RFC3339 time")
	}
	if end == "" {
		return s, s.Add(24 * time.Hour), nil
	}
	e, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("end must be an RFC3339 time")
	}
	return s, e, nil
}

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "item"
	}
	out := b.String()
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// Backup copies the settings file before a voice write when a path is set.
func Backup(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".bak", b, 0o600)
}
