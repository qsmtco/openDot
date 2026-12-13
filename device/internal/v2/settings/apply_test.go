package settings

import (
	"strings"
	"testing"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
)

func TestAllowlist(t *testing.T) {
	f := opendotcfg.Defaults()
	ch, err := Plan(f, "volume", "40")
	if err != nil || ch.Confirm {
		t.Fatal(err, ch)
	}
	f, err = Commit(f, ch)
	if err != nil || f.Volume != 40 {
		t.Fatal(err, f.Volume)
	}
	if _, err := Plan(f, "volume", "nope"); err == nil {
		t.Fatal("bad volume")
	}
	if _, err := Plan(f, "volume", "400"); err == nil {
		t.Fatal("range")
	}
	if _, err := Plan(f, "token", "sk-or-v1-secret"); err == nil {
		t.Fatal("token")
	}
	if _, err := Plan(f, "wifi_password", "hunter2hunter2"); err == nil {
		t.Fatal("wifi")
	}
	if _, err := Plan(f, "sms_api_key", "secretsecret"); err == nil {
		t.Fatal("sms")
	}
	off, err := Plan(f, "auto_update", "off")
	if err != nil || !off.Confirm {
		t.Fatal(err, off)
	}
	on, err := Plan(f, "auto_update", "on")
	if err != nil || on.Confirm {
		t.Fatal(on, err)
	}
	if _, err := Plan(f, "voice", "not-a-voice"); err == nil {
		t.Fatal("free voice")
	}
	voice, err := Plan(f, "voice", "coral")
	if err != nil || voice.Confirm {
		t.Fatal(err, voice)
	}
	model, err := Plan(f, "model", "openai/gpt-audio-mini")
	if err != nil || !model.Confirm {
		t.Fatal(err, model)
	}
	if _, err := Plan(f, "model", "made-up/slug"); err == nil {
		t.Fatal("free model")
	}
	if _, err := Plan(f, "web_search_engine", "google"); err == nil {
		t.Fatal("engine")
	}
	named, err := Plan(f, "assistant_name", "  Ada  ")
	if err != nil || named.Confirm || named.Value != "Ada" || named.Readback != "Name is now Ada." {
		t.Fatal(err, named)
	}
	f, err = Commit(f, named)
	if err != nil || f.AssistantName != "Ada" {
		t.Fatal(err, f.AssistantName)
	}
	cleared, err := Plan(f, "assistant_name", " ")
	if err != nil || cleared.Value != "" || cleared.Readback != "Name cleared." {
		t.Fatal(err, cleared)
	}
	flat, err := Plan(f, "assistant_name", "Ada\nLovelace")
	if err != nil || flat.Value != "Ada Lovelace" {
		t.Fatal(err, flat)
	}
	if _, err := Plan(f, "assistant_name", strings.Repeat("a", 81)); err == nil {
		t.Fatal("long name")
	}
	line := Audit("2026-12-10", "volume", "100", "40")
	if strings.Contains(line, "sk-or") || !strings.Contains(line, "volume") {
		t.Fatal(line)
	}
}
