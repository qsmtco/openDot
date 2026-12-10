package phone

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
)

func TestSendAndRedactAndPrivateCall(t *testing.T) {
	const token = "twilio-auth-token-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "AC123" || pass != token {
			t.Fatal("auth")
		}
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/2010-04-01/Accounts/AC123/Messages.json" {
			if !strings.Contains(string(body), "To=%2B15551212") {
				t.Fatalf("form %s", body)
			}
			io.WriteString(w, `{"sid":"SM123"}`)
			return
		}
		w.WriteHeader(500)
		io.WriteString(w, "nope "+token)
	}))
	defer srv.Close()
	c := &Client{Account: "AC123", Token: token, From: "+15550000", Base: srv.URL, HTTP: srv.Client()}
	sid, err := c.SendSMS(context.Background(), "+15551212", "late")
	if err != nil || sid != "SM123" {
		t.Fatal(sid, err)
	}
	if _, err := c.SendSMS(context.Background(), "mom", "hi"); err == nil {
		t.Fatal("name accepted as a number")
	}
	if _, err := c.SendSMS(context.Background(), "+15551212", ""); err == nil {
		t.Fatal("empty")
	}
	_, err = c.post(context.Background(), "/Missing.json", url.Values{"To": {"+15551212"}})
	if err == nil || strings.Contains(err.Error(), token) {
		t.Fatal(err)
	}
	if err := PublicWebhook("http://192.168.1.20/voice"); err == nil {
		t.Fatal("private address accepted")
	}
	if err := PublicWebhook(""); err == nil {
		t.Fatal("empty")
	}
	c.Base = "http://127.0.0.1"
	if _, err := c.PlaceCall(context.Background(), "+15551212", "http://10.0.0.5/voice"); err == nil {
		t.Fatal("placed a call twilio cannot reach")
	}
}

func TestSignatureAndMuLaw(t *testing.T) {
	form := url.Values{"From": {"+1555"}, "Body": {"hi"}, "MessageSid": {"SM1"}}
	if _, err := ReadSMS("token-value-xx", "https://example.com/sms", form, "nope"); err == nil {
		t.Fatal("bad signature")
	}
	sig := signature("token-value-xx", "https://example.com/sms", form)
	msg, err := ReadSMS("token-value-xx", "https://example.com/sms", form, sig)
	if err != nil || msg.Body != "hi" || msg.Sid != "SM1" {
		t.Fatal(msg, err)
	}
	if MuLawDecode(0xff) == 0 && MuLawDecode(0x00) == 0 {
		t.Fatal("mulaw")
	}
}

func signature(token, rawURL string, form url.Values) string {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(rawURL)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(form.Get(k))
	}
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
