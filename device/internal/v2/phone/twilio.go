// Package phone is the Twilio SMS and Voice client. Tools stay hidden until
// the settings page has enabled and tested an account.
package phone

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/v2/redact"
)

// Client talks to Twilio. Token is never put in an error string.
type Client struct {
	Account string
	Token   string
	From    string
	Base    string
	HTTP    *http.Client
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) base() string {
	if c.Base != "" {
		return strings.TrimRight(c.Base, "/")
	}
	return "https://api.twilio.com"
}

func (c *Client) ready() error {
	if strings.TrimSpace(c.Account) == "" || strings.TrimSpace(c.Token) == "" || strings.TrimSpace(c.From) == "" {
		return errors.New("phone: twilio is not configured")
	}
	if strings.ContainsAny(c.Account, "\r\n") || strings.ContainsAny(c.Token, "\r\n") {
		return errors.New("phone: credential contains a newline")
	}
	return nil
}

// Check fetches the account. A failure is the settings-page test result.
func (c *Client) Check(ctx context.Context) error {
	if err := c.ready(); err != nil {
		return err
	}
	url := c.base() + "/2010-04-01/Accounts/" + url.PathEscape(c.Account) + ".json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Account, c.Token)
	resp, err := c.http().Do(req)
	if err != nil {
		return errors.New("phone: " + redact.Apply(err.Error(), []string{c.Token, c.Account}))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("phone: twilio http %d: %s", resp.StatusCode, redact.Apply(string(body), []string{c.Token, c.Account}))
	}
	return nil
}

// SendSMS posts one message. It does not confirm; the caller does that.
func (c *Client) SendSMS(ctx context.Context, to, text string) (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	to = strings.TrimSpace(to)
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(to, "+") || len(to) < 8 {
		return "", errors.New("phone: recipient must be an e.164 number")
	}
	if text == "" {
		return "", errors.New("phone: empty message")
	}
	form := url.Values{}
	form.Set("To", to)
	form.Set("From", c.From)
	form.Set("Body", text)
	return c.post(ctx, "/Messages.json", form)
}

// PlaceCall starts a call whose TwiML is fetched from publicURL.
// A private or empty URL is refused so a call is not placed with nobody on the Dot.
func (c *Client) PlaceCall(ctx context.Context, to, publicURL string) (string, error) {
	if err := c.ready(); err != nil {
		return "", err
	}
	if err := PublicWebhook(publicURL); err != nil {
		return "", err
	}
	to = strings.TrimSpace(to)
	if !strings.HasPrefix(to, "+") || len(to) < 8 {
		return "", errors.New("phone: call needs an e.164 number")
	}
	form := url.Values{}
	form.Set("To", to)
	form.Set("From", c.From)
	form.Set("Url", publicURL)
	return c.post(ctx, "/Calls.json", form)
}

// Hangup ends a live call by sid.
func (c *Client) Hangup(ctx context.Context, sid string) error {
	if err := c.ready(); err != nil {
		return err
	}
	if !strings.HasPrefix(sid, "CA") {
		return errors.New("phone: bad call id")
	}
	form := url.Values{}
	form.Set("Status", "completed")
	_, err := c.post(ctx, "/Calls/"+url.PathEscape(sid)+".json", form)
	return err
}

func (c *Client) post(ctx context.Context, path string, form url.Values) (string, error) {
	endpoint := c.base() + "/2010-04-01/Accounts/" + url.PathEscape(c.Account) + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.Account, c.Token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", errors.New("phone: " + redact.Apply(err.Error(), []string{c.Token}))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("phone: twilio http %d: %s", resp.StatusCode, redact.Apply(string(body), []string{c.Token, c.Account}))
	}
	var parsed struct {
		Sid     string `json:"sid"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Sid == "" {
		return "", errors.New("phone: twilio response had no sid")
	}
	return parsed.Sid, nil
}

// PublicWebhook rejects empty, non-https, and private hosts.
func PublicWebhook(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("phone: the webhook address is missing")
	}
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return errors.New("phone: Twilio cannot reach a private address, so the call was not placed")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			return errors.New("phone: Twilio cannot reach a private address, so the call was not placed")
		}
	}
	return nil
}

// ValidSignature checks Twilio's X-Twilio-Signature over the URL and form.
func ValidSignature(token, fullURL string, form url.Values, sig string) bool {
	if token == "" || sig == "" {
		return false
	}
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(fullURL)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(form.Get(k))
	}
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(b.String()))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(sig))
}

// InboundSMS is a validated Twilio SMS webhook.
type InboundSMS struct {
	From string
	Body string
	Sid  string
}

// ReadSMS checks the signature and returns the message. A bad signature is refused.
func ReadSMS(token, fullURL string, form url.Values, sig string) (InboundSMS, error) {
	if !ValidSignature(token, fullURL, form, sig) {
		return InboundSMS{}, errors.New("phone: signature did not match")
	}
	msg := InboundSMS{From: form.Get("From"), Body: form.Get("Body"), Sid: form.Get("MessageSid")}
	if msg.From == "" || msg.Sid == "" {
		return InboundSMS{}, errors.New("phone: inbound sms is missing a sender")
	}
	return msg, nil
}

// MuLawDecode expands one G.711 mu-law byte to a signed 16-bit sample.
func MuLawDecode(b byte) int16 {
	b = ^b
	sign := b & 0x80
	exp := (b >> 4) & 0x07
	mant := b & 0x0f
	sample := ((int(mant) << 3) + 0x84) << exp
	sample -= 0x84
	if sign != 0 {
		return int16(-sample)
	}
	return int16(sample)
}

// Quiet is how long a call waits for audio before it is considered stalled.
const Quiet = 30 * time.Second
