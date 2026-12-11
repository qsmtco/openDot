// Package mail reads over IMAP and sends over SMTP on the user's own account.
package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Account is one mailbox. Password and OAuth are never logged by this package.
type Account struct {
	Address  string
	Password string
	OAuth    string
	IMAPHost string
	IMAPPort int
	IMAPTLS  bool
	SMTPHost string
	SMTPPort int
	SMTPTLS  bool
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Message is a fetched mail header plus a short body.
type Message struct {
	UID     string
	From    string
	Subject string
	Date    string
	Body    string
}

func (a Account) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if a.Dial != nil {
		return a.Dial(ctx, network, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

func (a Account) validate() error {
	if strings.TrimSpace(a.Address) == "" || !strings.Contains(a.Address, "@") {
		return errors.New("mail: address is missing")
	}
	if strings.TrimSpace(a.Password) == "" && strings.TrimSpace(a.OAuth) == "" {
		return errors.New("mail: password or oauth token is missing")
	}
	if strings.ContainsAny(a.Password, "\r\n") || strings.ContainsAny(a.OAuth, "\r\n") {
		return errors.New("mail: credential contains a newline")
	}
	if a.IMAPHost == "" || a.SMTPHost == "" {
		return errors.New("mail: server host is missing")
	}
	if strings.Contains(a.IMAPHost, " ") || strings.Contains(a.SMTPHost, " ") {
		return errors.New("mail: server host is not a hostname")
	}
	return nil
}

// Check logs in to IMAP and authenticates to SMTP. It does not save settings.
func Check(ctx context.Context, a Account) error {
	if err := a.validate(); err != nil {
		return err
	}
	c, err := a.imap(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.login(a); err != nil {
		return err
	}
	if _, err := c.cmd("SELECT INBOX"); err != nil {
		return err
	}
	return smtpAuth(ctx, a)
}

// Search returns matching messages. It uses BODY.PEEK so a search does not mark mail seen.
func Search(ctx context.Context, a Account, query string, n int) ([]Message, error) {
	return fetchQuery(ctx, a, query, n, false)
}

// Read is Search that then marks each returned message seen.
func Read(ctx context.Context, a Account, query string, n int) ([]Message, error) {
	return fetchQuery(ctx, a, query, n, true)
}

func fetchQuery(ctx context.Context, a Account, query string, n int, markSeen bool) ([]Message, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("mail: empty search")
	}
	if strings.ContainsAny(query, "\r\n\"") {
		return nil, errors.New("mail: search contains a character IMAP cannot quote")
	}
	if n <= 0 {
		n = 5
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	c, err := a.imap(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.login(a); err != nil {
		return nil, err
	}
	if _, err := c.cmd("SELECT INBOX"); err != nil {
		return nil, err
	}
	lines, err := c.cmd("SEARCH TEXT " + quoteMust(query))
	if err != nil {
		return nil, err
	}
	ids := searchIDs(lines)
	if len(ids) > n {
		ids = ids[len(ids)-n:]
	}
	var out []Message
	for _, id := range ids {
		msg, err := c.fetch(id)
		if err != nil {
			return nil, err
		}
		if markSeen {
			if _, err := c.cmd("STORE " + id + " +FLAGS (\\Seen)"); err != nil {
				return nil, err
			}
		}
		out = append(out, msg)
	}
	return out, nil
}

// Send delivers one message and appends it to Sent. The caller has already confirmed.
func Send(ctx context.Context, a Account, to, subject, body string) error {
	if err := a.validate(); err != nil {
		return err
	}
	to = strings.TrimSpace(to)
	if !strings.Contains(to, "@") || strings.ContainsAny(to, "\r\n") {
		return errors.New("mail: recipient is not an email address")
	}
	subject = strings.TrimSpace(subject)
	if subject == "" || strings.ContainsAny(subject, "\r\n") {
		return errors.New("mail: subject must be one line")
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("mail: empty body")
	}
	msg := []byte("From: " + a.Address + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\n\r\n" + body + "\r\n")
	if err := smtpSend(ctx, a, to, msg); err != nil {
		return err
	}
	c, err := a.imap(ctx)
	if err != nil {
		return fmt.Errorf("mail: sent, but Sent folder was not updated: %w", err)
	}
	defer c.Close()
	if err := c.login(a); err != nil {
		return fmt.Errorf("mail: sent, but Sent folder was not updated: %w", err)
	}
	if err := c.append("Sent", msg); err != nil {
		return fmt.Errorf("mail: sent, but Sent folder was not updated: %w", err)
	}
	return nil
}

func quoteMust(s string) string {
	return `"` + s + `"`
}

func searchIDs(lines []string) []string {
	var ids []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if !strings.Contains(ln, "SEARCH") {
			continue
		}
		fields := strings.Fields(ln)
		for _, f := range fields {
			if _, err := strconv.Atoi(f); err == nil {
				ids = append(ids, f)
			}
		}
	}
	return ids
}

type imap struct {
	c   net.Conn
	r   *bufio.Reader
	n   int
	ctx context.Context
}

func (a Account) imap(ctx context.Context) (*imap, error) {
	port := a.IMAPPort
	if port == 0 {
		port = 993
	}
	addr := net.JoinHostPort(a.IMAPHost, strconv.Itoa(port))
	conn, err := a.dial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if a.IMAPTLS {
		conn = tls.Client(conn, &tls.Config{ServerName: a.IMAPHost, MinVersion: tls.VersionTLS12})
	}
	im := &imap{c: conn, r: bufio.NewReader(conn), ctx: ctx}
	if _, err := im.readUntil(""); err != nil {
		conn.Close()
		return nil, err
	}
	return im, nil
}

func (im *imap) Close() error { return im.c.Close() }

func (im *imap) login(a Account) error {
	if strings.TrimSpace(a.OAuth) != "" {
		raw := "user=" + a.Address + "\x01auth=Bearer " + a.OAuth + "\x01\x01"
		_, err := im.cmd("AUTHENTICATE XOAUTH2 " + base64.StdEncoding.EncodeToString([]byte(raw)))
		return err
	}
	user, err := quote(a.Address)
	if err != nil {
		return err
	}
	pass, err := quote(a.Password)
	if err != nil {
		return err
	}
	_, err = im.cmd("LOGIN " + user + " " + pass)
	return err
}

func quote(s string) (string, error) {
	if strings.ContainsAny(s, "\r\n") {
		return "", errors.New("mail: credential contains a newline")
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`, nil
}

func (im *imap) cmd(command string) ([]string, error) {
	im.n++
	tag := fmt.Sprintf("a%03d", im.n)
	if _, err := io.WriteString(im.c, tag+" "+command+"\r\n"); err != nil {
		return nil, err
	}
	return im.readUntil(tag)
}

func (im *imap) readUntil(tag string) ([]string, error) {
	deadline, _ := im.ctx.Deadline()
	if deadline.IsZero() {
		deadline = time.Now().Add(20 * time.Second)
	}
	_ = im.c.SetDeadline(deadline)
	var lines []string
	for {
		line, err := im.r.ReadString('\n')
		if err != nil {
			return lines, err
		}
		if n := literalSize(line); n >= 0 {
			if n > 1<<20 {
				return lines, errors.New("mail: response is too large")
			}
			buf := make([]byte, n)
			if _, err := io.ReadFull(im.r, buf); err != nil {
				return lines, err
			}
			lines = append(lines, strings.TrimRight(line, "\r\n"))
			text := strings.ReplaceAll(string(buf), "\r\n", "\n")
			for _, part := range strings.Split(text, "\n") {
				if part != "" {
					lines = append(lines, part)
				}
			}
			continue
		}
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		if tag == "" {
			return lines, nil
		}
		if strings.HasPrefix(line, tag+" ") {
			if strings.Contains(line, " OK") {
				return lines, nil
			}
			return lines, errors.New("mail: " + stripTag(line))
		}
	}
}

// literalSize is the IMAP {n} octet count when it ends a protocol line.
// A negative result means the line is ordinary text.
func literalSize(line string) int {
	trim := strings.TrimRight(line, "\r\n")
	if trim == "" || (trim[0] != '*' && trim[0] != '+') {
		return -1
	}
	if !strings.HasSuffix(trim, "}") {
		return -1
	}
	start := strings.LastIndex(trim, "{")
	if start < 0 || start+1 >= len(trim)-1 {
		return -1
	}
	n, err := strconv.Atoi(trim[start+1 : len(trim)-1])
	if err != nil || n < 0 {
		return -1
	}
	return n
}

func protocolLine(ln string) bool {
	if ln == "" || strings.HasPrefix(ln, "*") || strings.HasPrefix(ln, ")") {
		return true
	}
	if ln[0] != 'a' {
		return false
	}
	i := 1
	for i < len(ln) && ln[i] >= '0' && ln[i] <= '9' {
		i++
	}
	return i > 1 && i < len(ln) && ln[i] == ' '
}

func stripTag(line string) string {
	if i := strings.Index(line, " "); i >= 0 {
		return line[i+1:]
	}
	return "command failed"
}

func (im *imap) fetch(id string) (Message, error) {
	lines, err := im.cmd("FETCH " + id + " BODY.PEEK[HEADER.FIELDS (FROM SUBJECT DATE)]")
	if err != nil {
		return Message{}, err
	}
	msg := Message{UID: id}
	for _, ln := range lines {
		low := strings.ToLower(ln)
		switch {
		case strings.HasPrefix(low, "from:"):
			msg.From = strings.TrimSpace(ln[5:])
		case strings.HasPrefix(low, "subject:"):
			msg.Subject = strings.TrimSpace(ln[8:])
		case strings.HasPrefix(low, "date:"):
			msg.Date = strings.TrimSpace(ln[5:])
		}
	}
	body, err := im.cmd("FETCH " + id + " BODY.PEEK[TEXT]<0.800>")
	if err != nil {
		return Message{}, err
	}
	var b strings.Builder
	for _, ln := range body {
		if protocolLine(ln) {
			continue
		}
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	msg.Body = strings.TrimSpace(b.String())
	return msg, nil
}

func (im *imap) append(mailbox string, msg []byte) error {
	im.n++
	tag := fmt.Sprintf("a%03d", im.n)
	head := fmt.Sprintf("%s APPEND %s (\\Seen) {%d}\r\n", tag, mailbox, len(msg))
	if _, err := io.WriteString(im.c, head); err != nil {
		return err
	}
	cont, err := im.r.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(cont, "+") {
		return errors.New("mail: server refused the sent-folder append")
	}
	if _, err := im.c.Write(msg); err != nil {
		return err
	}
	if _, err := io.WriteString(im.c, "\r\n"); err != nil {
		return err
	}
	_, err = im.readUntil(tag)
	return err
}

func smtpAuth(ctx context.Context, a Account) error {
	return smtpSend(ctx, a, "", nil)
}

func smtpSend(ctx context.Context, a Account, to string, msg []byte) error {
	port := a.SMTPPort
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(a.SMTPHost, strconv.Itoa(port))
	conn, err := a.dial(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	if port == 465 || (a.SMTPTLS && port == 465) {
		conn = tls.Client(conn, &tls.Config{ServerName: a.SMTPHost, MinVersion: tls.VersionTLS12})
	}
	client, err := smtp.NewClient(conn, a.SMTPHost)
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()
	if a.SMTPTLS && port != 465 {
		if err := client.StartTLS(&tls.Config{ServerName: a.SMTPHost, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	var auth smtp.Auth
	if a.OAuth != "" {
		auth = xoauth2{user: a.Address, token: a.OAuth}
	} else {
		auth = smtp.PlainAuth("", a.Address, a.Password, a.SMTPHost)
	}
	if err := client.Auth(auth); err != nil {
		return errors.New("mail: smtp login failed")
	}
	if msg == nil {
		return nil
	}
	if err := client.Mail(a.Address); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	return w.Close()
}

type xoauth2 struct{ user, token string }

func (x xoauth2) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("mail: oauth requires tls")
	}
	raw := "user=" + x.user + "\x01auth=Bearer " + x.token + "\x01\x01"
	return "XOAUTH2", []byte(raw), nil
}

func (x xoauth2) Next([]byte, bool) ([]byte, error) { return nil, nil }

// Discover asks Thunderbird autoconfig, then falls back to the usual host names.
func Discover(ctx context.Context, client *http.Client, domain string) (Account, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" || strings.ContainsAny(domain, " /@") {
		return Account{}, errors.New("mail: domain is not usable")
	}
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://autoconfig.thunderbird.net/v1.1/"+domain, nil)
	if err != nil {
		return Account{}, err
	}
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			var doc struct {
				In  []srv `xml:"emailProvider>incomingServer"`
				Out []srv `xml:"emailProvider>outgoingServer"`
			}
			if xml.NewDecoder(resp.Body).Decode(&doc) == nil {
				acct := Account{}
				for _, s := range doc.In {
					if s.Type == "imap" && s.Host != "" {
						acct.IMAPHost = s.Host
						acct.IMAPPort = s.Port
						acct.IMAPTLS = s.Socket == "SSL" || s.Socket == "STARTTLS"
					}
				}
				for _, s := range doc.Out {
					if s.Type == "smtp" && s.Host != "" {
						acct.SMTPHost = s.Host
						acct.SMTPPort = s.Port
						acct.SMTPTLS = s.Socket == "SSL" || s.Socket == "STARTTLS"
					}
				}
				if acct.IMAPHost != "" && acct.SMTPHost != "" {
					return acct, nil
				}
			}
		}
	}
	return Account{IMAPHost: "imap." + domain, IMAPPort: 993, IMAPTLS: true, SMTPHost: "smtp." + domain, SMTPPort: 587, SMTPTLS: true}, nil
}

type srv struct {
	Type   string `xml:"type,attr"`
	Host   string `xml:"hostname"`
	Port   int    `xml:"port"`
	Socket string `xml:"socketType"`
}
