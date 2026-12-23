package setup

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/v2/phone"
)

// applyV2 copies a posted Version 2 form onto next. Secrets are kept when the
// field is left blank. Invalid values return an error and the caller does not save.
func applyV2(next *opendotcfg.File, form url.Values) error {
	on := func(name string) bool { return form.Get(name) == "1" }
	next.V2.AutoUpdate = on("autoUpdate")
	next.V2.WebSearchEnabled = on("webSearchEnabled")
	next.V2.MemoryConsolidation = on("memoryConsolidation")
	next.V2.MemorySearch = on("memorySearch")
	next.V2.SMSEnabled = on("smsEnabled")
	next.V2.SMSReceive = on("smsReceive")
	next.V2.VoIPEnabled = on("voipEnabled")
	next.V2.VoIPIncoming = on("voipIncoming")
	if eng := form.Get("webSearchEngine"); eng != "" {
		switch eng {
		case "auto", "native", "exa":
			next.V2.WebSearchEngine = eng
		default:
			return errString("Web search engine must be auto, native, or exa.")
		}
	}
	if err := setInt(&next.V2.FollowUpSeconds, form.Get("followUpSeconds"), 5, 60, "Follow-up timeout"); err != nil {
		return err
	}
	if err := setInt(&next.V2.SessionMaxSeconds, form.Get("sessionMaxSeconds"), 60, 3600, "Session length"); err != nil {
		return err
	}
	if err := setInt(&next.V2.SessionMaxTurns, form.Get("sessionMaxTurns"), 2, 100, "Session turns"); err != nil {
		return err
	}
	if err := setInt(&next.V2.WebSearchMaxResults, form.Get("webSearchMaxResults"), 1, 10, "Max results"); err != nil {
		return err
	}
	if err := setInt(&next.V2.CoreMaxTokens, form.Get("coreMaxTokens"), 1500, 2000, "Core cap"); err != nil {
		return err
	}
	if err := setInt(&next.V2.ReminderVolume, form.Get("reminderVolume"), 0, 127, "Reminder volume"); err != nil {
		return err
	}
	if err := setInt(&next.V2.ReminderRepeats, form.Get("reminderRepeats"), 0, 10, "Reminder repeats"); err != nil {
		return err
	}
	if err := setInt(&next.V2.ReminderSnooze, form.Get("reminderSnooze"), 1, 60, "Snooze"); err != nil {
		return err
	}
	if tz := strings.TrimSpace(form.Get("timezone")); tz != "" {
		if !strings.EqualFold(tz, "Local") {
			if _, err := time.LoadLocation(tz); err != nil {
				return errString("Timezone was not recognized.")
			}
		}
		next.V2.Timezone = tz
	}
	if model := strings.TrimSpace(form.Get("textModel")); model != "" {
		next.NoteModel(model)
		next.V2.TextModel = model
	}
	if voice := strings.TrimSpace(form.Get("voice")); voice != "" {
		next.NoteVoice(voice)
	}
	setText := func(dst *string, key string) {
		if v := strings.TrimSpace(form.Get(key)); v != "" {
			*dst = v
		}
	}
	// Clear-before-setText: setText only writes non-empty values, so a
	// clear must run first. Clearing after would destroy a just-typed
	// token and silently un-ready email.
	if form.Get("clearEmailPassword") == "1" {
		next.V2.EmailPassword = ""
	}
	if form.Get("clearQmailToken") == "1" {
		next.V2.QmailToken = ""
	}
	setText(&next.V2.EmailAddress, "emailAddress")
	setText(&next.V2.EmailPassword, "emailPassword")
	setText(&next.V2.EmailOAuth, "emailOAuth")
	setText(&next.V2.QmailURL, "qmailURL")
	setText(&next.V2.QmailToken, "qmailToken")
	setText(&next.V2.QmailMailbox, "qmailMailbox")
	setText(&next.V2.CardAccount, "cardAccount")
	setText(&next.V2.CardPassword, "cardPassword")
	setText(&next.V2.CardURL, "cardURL")
	setText(&next.V2.CalAccount, "calAccount")
	setText(&next.V2.CalPassword, "calPassword")
	setText(&next.V2.CalURL, "calURL")
	setText(&next.V2.CalCalendar, "calCalendar")
	setText(&next.V2.SMSAccount, "smsAccount")
	setText(&next.V2.SMSToken, "smsToken")
	setText(&next.V2.SMSFrom, "smsFrom")
	setText(&next.V2.VoIPAccount, "voipAccount")
	setText(&next.V2.VoIPToken, "voipToken")
	setText(&next.V2.VoIPFrom, "voipFrom")
	setText(&next.V2.WebhookBase, "webhookBase")
	if err := validateDAVURL("CardDAV URL", next.V2.CardURL); err != nil {
		return err
	}
	if err := validateDAVURL("CalDAV URL", next.V2.CalURL); err != nil {
		return err
	}
	if next.V2.SMSProvider == "" {
		next.V2.SMSProvider = "twilio"
	}
	if next.V2.VoIPProvider == "" {
		next.V2.VoIPProvider = "twilio"
	}
	if form.Get("smsProvider") != "" && form.Get("smsProvider") != "twilio" {
		return errString("The first phone provider is Twilio.")
	}
	if form.Get("voipProvider") != "" && form.Get("voipProvider") != "twilio" {
		return errString("The first phone provider is Twilio.")
	}
	return nil
}

func validateDAVURL(field, val string) error {
	if strings.TrimSpace(val) == "" {
		return nil
	}
	u, err := url.Parse(val)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errString(field + " must be a valid https URL.")
	}
	return nil
}

// testTwilio checks a filled-in Twilio group before it is saved.
// A group that is off is not tested and is not marked ready.
func testTwilio(ctx context.Context, f *opendotcfg.File) error {
	if f.V2.SMSEnabled {
		c := &phone.Client{Account: f.V2.SMSAccount, Token: f.V2.SMSToken, From: f.V2.SMSFrom}
		if err := c.Check(ctx); err != nil {
			f.V2.SMSTested = false
			return errString("Twilio texting did not accept those details.")
		}
		f.V2.SMSTested = true
	} else {
		f.V2.SMSTested = false
	}
	if f.V2.VoIPEnabled {
		c := &phone.Client{Account: f.V2.VoIPAccount, Token: f.V2.VoIPToken, From: f.V2.VoIPFrom}
		if err := c.Check(ctx); err != nil {
			f.V2.VoIPTested = false
			return errString("Twilio calling did not accept those details.")
		}
		f.V2.VoIPTested = true
	} else {
		f.V2.VoIPTested = false
	}
	return nil
}

func setInt(dst *int, raw string, lo, hi int, label string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return errString(label + " is out of range.")
	}
	*dst = n
	return nil
}
