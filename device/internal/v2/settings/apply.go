// Package settings plans and commits voice changes to the allowlisted keys.
package settings

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
)

// Change is one validated voice edit. Confirm means it must not be written
// until the person says yes.
type Change struct {
	Key      string
	Value    string
	Confirm  bool
	Readback string
}

// Plan validates a voice change. Unknown keys, secrets, and Wi-Fi are refused.
func Plan(f opendotcfg.File, key, value string) (Change, error) {
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" {
		return Change{}, fmt.Errorf("settings: missing key")
	}
	if refused(key) {
		return Change{}, fmt.Errorf("settings: %s can only be changed on the settings page", key)
	}
	switch key {
	case "volume":
		n, err := boundedInt(value, 0, 127)
		if err != nil {
			return Change{}, err
		}
		return Change{Key: key, Value: strconv.Itoa(n), Readback: fmt.Sprintf("Volume is now %d", n)}, nil
	case "reminder_volume":
		n, err := boundedInt(value, 0, 127)
		if err != nil {
			return Change{}, err
		}
		return Change{Key: key, Value: strconv.Itoa(n), Readback: fmt.Sprintf("Reminder volume is now %d", n)}, nil
	case "reminder_repeats":
		n, err := boundedInt(value, 0, 10)
		if err != nil {
			return Change{}, err
		}
		return Change{Key: key, Value: strconv.Itoa(n), Readback: fmt.Sprintf("Reminders repeat %d times", n)}, nil
	case "follow_up_timeout_seconds":
		n, err := boundedInt(value, 5, 60)
		if err != nil {
			return Change{}, err
		}
		return Change{Key: key, Value: strconv.Itoa(n), Readback: fmt.Sprintf("Follow-up timeout is now %d seconds", n)}, nil
	case "web_search_enabled", "memory_search_enabled", "memory_consolidation", "auto_update":
		on, err := parseBool(value)
		if err != nil {
			return Change{}, err
		}
		ch := Change{Key: key, Value: strconv.FormatBool(on), Readback: fmt.Sprintf("%s is now %s", key, onOff(on))}
		if !on && (key == "auto_update" || key == "memory_search_enabled" || key == "memory_consolidation") {
			ch.Confirm = true
			ch.Readback = fmt.Sprintf("Turn %s off?", strings.ReplaceAll(key, "_", " "))
		}
		return ch, nil
	case "web_search_engine":
		switch value {
		case "auto", "native", "exa":
		default:
			return Change{}, fmt.Errorf("settings: engine must be auto, native, or exa")
		}
		return Change{Key: key, Value: value, Readback: "Web search engine is now " + value}, nil
	case "voice":
		if !f.VoiceAllowed(value) {
			return Change{}, fmt.Errorf("settings: voice %q is not in the configured list", value)
		}
		return Change{Key: key, Value: value, Readback: "Voice is now " + value}, nil
	case "model", "text_model":
		if !f.ModelAllowed(value) {
			return Change{}, fmt.Errorf("settings: model %q is not in the configured list", value)
		}
		return Change{Key: key, Value: value, Confirm: true, Readback: fmt.Sprintf("Change %s to %s?", strings.ReplaceAll(key, "_", " "), value)}, nil
	case "assistant_name":
		name, err := cleanAssistantName(value)
		if err != nil {
			return Change{}, err
		}
		read := "Name cleared."
		if name != "" {
			read = "Name is now " + name + "."
		}
		return Change{Key: key, Value: name, Readback: read}, nil
	default:
		return Change{}, fmt.Errorf("settings: %s can only be changed on the settings page", key)
	}
}

func cleanAssistantName(value string) (string, error) {
	name, tooLong := opendotcfg.AssistantNameText(value)
	if tooLong {
		return "", fmt.Errorf("settings: assistant_name is too long")
	}
	return name, nil
}

func refused(key string) bool {
	switch key {
	case "token", "api_token", "endpoint", "wifi", "wifi_password", "psk",
		"email_password", "email_app_password", "email_oauth",
		"carddav_app_password", "caldav_app_password",
		"sms_api_key", "sms_account_sid", "voip_api_key", "voip_account_sid",
		"sms_enabled", "voip_enabled", "pin":
		return true
	default:
		return false
	}
}

func parseBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no":
		return false, nil
	default:
		return false, fmt.Errorf("settings: %q is not on or off", v)
	}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func boundedInt(v string, lo, hi int) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("settings: %q is not a number", v)
	}
	if n < lo || n > hi {
		return 0, fmt.Errorf("settings: %d is outside %d to %d", n, lo, hi)
	}
	return n, nil
}

// Commit applies a change that Plan already accepted. It does not re-ask.
func Commit(f opendotcfg.File, ch Change) (opendotcfg.File, error) {
	again, err := Plan(f, ch.Key, ch.Value)
	if err != nil {
		return f, err
	}
	if again.Value != ch.Value {
		return f, fmt.Errorf("settings: value changed")
	}
	switch ch.Key {
	case "volume":
		n, _ := strconv.Atoi(ch.Value)
		f.Volume = n
	case "reminder_volume":
		n, _ := strconv.Atoi(ch.Value)
		f.V2.ReminderVolume = n
	case "reminder_repeats":
		n, _ := strconv.Atoi(ch.Value)
		f.V2.ReminderRepeats = n
	case "follow_up_timeout_seconds":
		n, _ := strconv.Atoi(ch.Value)
		f.V2.FollowUpSeconds = n
	case "web_search_enabled":
		f.V2.WebSearchEnabled, _ = strconv.ParseBool(ch.Value)
	case "memory_search_enabled":
		f.V2.MemorySearch, _ = strconv.ParseBool(ch.Value)
	case "memory_consolidation":
		f.V2.MemoryConsolidation, _ = strconv.ParseBool(ch.Value)
	case "auto_update":
		f.V2.AutoUpdate, _ = strconv.ParseBool(ch.Value)
	case "web_search_engine":
		f.V2.WebSearchEngine = ch.Value
	case "voice":
		f.Voice = ch.Value
	case "assistant_name":
		f.AssistantName = ch.Value
	case "model":
		f.Model = ch.Value
	case "text_model":
		f.V2.TextModel = ch.Value
	default:
		return f, fmt.Errorf("settings: cannot write %s", ch.Key)
	}
	return f, nil
}

// Audit is the weekly-log line. It never includes a secret value.
func Audit(date, key, old, new string) string {
	return date + " | settings | " + key + " | " + old + " → " + new
}
