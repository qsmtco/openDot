package opendotcfg

import (
	"strings"
	"time"
)

// V2 is the Version 2 block of the settings file. Zero values are real once
// the block has been saved; Defaults fills the block for a file that has none.
type V2 struct {
	TextModel           string   `json:"textModel"`
	AutoUpdate          bool     `json:"autoUpdate"`
	WeeklyDOW           int      `json:"weeklyDOW"`
	WeeklyHour          int      `json:"weeklyHour"`
	WeeklyMinute        int      `json:"weeklyMinute"`
	FollowUpSeconds     int      `json:"followUpSeconds"`
	SessionMaxSeconds   int      `json:"sessionMaxSeconds"`
	SessionMaxTurns     int      `json:"sessionMaxTurns"`
	WebSearchEnabled    bool     `json:"webSearchEnabled"`
	WebSearchEngine     string   `json:"webSearchEngine"`
	WebSearchMaxResults int      `json:"webSearchMaxResults"`
	MemoryConsolidation bool     `json:"memoryConsolidation"`
	MemorySearch        bool     `json:"memorySearch"`
	EmbeddingModel      string   `json:"embeddingModel"`
	CoreMaxTokens       int      `json:"coreMaxTokens"`
	Timezone            string   `json:"timezone"`
	ReminderVolume      int      `json:"reminderVolume"`
	ReminderRepeats     int      `json:"reminderRepeats"`
	ReminderInterval    int      `json:"reminderInterval"`
	ReminderSnooze      int      `json:"reminderSnooze"`
	EmailAddress        string   `json:"emailAddress,omitempty"`
	EmailPassword       string   `json:"emailPassword,omitempty"`
	EmailOAuth          string   `json:"emailOAuth,omitempty"`
	IMAPHost            string   `json:"imapHost,omitempty"`
	IMAPPort            int      `json:"imapPort,omitempty"`
	IMAPTLS             bool     `json:"imapTLS"`
	SMTPHost            string   `json:"smtpHost,omitempty"`
	SMTPPort            int      `json:"smtpPort,omitempty"`
	SMTPTLS             bool     `json:"smtpTLS"`
	QmailURL            string   `json:"qmailURL,omitempty"`
	QmailToken          string   `json:"qmailToken,omitempty"`
	QmailMailbox        string   `json:"qmailMailbox,omitempty"`
	CardAccount         string   `json:"cardAccount,omitempty"`
	CardPassword        string   `json:"cardPassword,omitempty"`
	CardURL             string   `json:"cardURL,omitempty"`
	CalAccount          string   `json:"calAccount,omitempty"`
	CalPassword         string   `json:"calPassword,omitempty"`
	CalURL              string   `json:"calURL,omitempty"`
	CalCalendar         string   `json:"calCalendar,omitempty"`
	SMSEnabled          bool     `json:"smsEnabled"`
	SMSProvider         string   `json:"smsProvider,omitempty"`
	SMSAccount          string   `json:"smsAccount,omitempty"`
	SMSToken            string   `json:"smsToken,omitempty"`
	SMSFrom             string   `json:"smsFrom,omitempty"`
	SMSReceive          bool     `json:"smsReceive"`
	SMSTested           bool     `json:"smsTested"`
	VoIPEnabled         bool     `json:"voipEnabled"`
	VoIPProvider        string   `json:"voipProvider,omitempty"`
	VoIPAccount         string   `json:"voipAccount,omitempty"`
	VoIPToken           string   `json:"voipToken,omitempty"`
	VoIPFrom            string   `json:"voipFrom,omitempty"`
	VoIPIncoming        bool     `json:"voipIncoming"`
	VoIPTested          bool     `json:"voipTested"`
	WebhookBase         string   `json:"webhookBase,omitempty"`
	AllowedModels       []string `json:"allowedModels,omitempty"`
	AllowedVoices       []string `json:"allowedVoices,omitempty"`

	// ReasoningEffort bounds the tool model's thinking. "minimal" is the
	// measured default (8.86 s -> 1.09 s). "" means "send nothing".
	ReasoningEffort string `json:"reasoningEffort"`
	// HearTimeoutSeconds bounds one tool-model request. 0 means "no timeout".
	HearTimeoutSeconds int `json:"hearTimeoutSeconds"`
	// HearMaxTokens caps one tool-model completion (reasoning + answer).
	// 0 means "send nothing" — the default, because a wrong ceiling
	// truncates the answer and reasoning.effort already does the work.
	HearMaxTokens int `json:"hearMaxTokens"`
}

// DefaultTextModel is the audio model that hears the person and calls tools.
// The speech model is turn.DefaultModel. Muse Ember is a settings trial, not this default.
const DefaultTextModel = "google/gemini-3.7-flash"

// DefaultEmbedModel is Titan Embed V2 on OpenRouter. Text search does not
// require it; embeddings use this slug when a vector is requested.
const DefaultEmbedModel = "amazon/titan-embed-text-v2"

func defaultV2() V2 {
	return V2{
		TextModel:           DefaultTextModel,
		AutoUpdate:          true,
		WeeklyDOW:           int(time.Sunday),
		WeeklyHour:          3,
		WeeklyMinute:        0,
		FollowUpSeconds:     10,
		SessionMaxSeconds:   600,
		SessionMaxTurns:     30,
		WebSearchEnabled:    true,
		WebSearchEngine:     "auto",
		WebSearchMaxResults: 5,
		MemoryConsolidation: true,
		MemorySearch:        true,
		EmbeddingModel:      DefaultEmbedModel,
		CoreMaxTokens:       2000,
		Timezone:            "Local",
		ReminderVolume:      100,
		ReminderRepeats:     3,
		ReminderInterval:    60,
		ReminderSnooze:      5,
		IMAPPort:            993,
		IMAPTLS:             true,
		SMTPPort:            587,
		SMTPTLS:             true,
		SMSProvider:         "twilio",
		VoIPProvider:        "twilio",
		AllowedModels:       []string{"openai/gpt-audio", "openai/gpt-audio-mini", DefaultTextModel},
		AllowedVoices:       []string{"alloy", "ash", "ballad", "coral", "echo", "sage", "shimmer", "verse"},

		ReasoningEffort:    "minimal",
		HearTimeoutSeconds: 25,
		HearMaxTokens:      0,
	}
}

// Secrets lists credential values currently stored. Callers redact logs with
// this list. Short or empty values are omitted so they cannot blank ordinary words.
func (f File) Secrets() []string {
	raw := []string{
		f.Token, f.V2.EmailPassword, f.V2.EmailOAuth, f.V2.CardPassword,
		f.V2.CalPassword, f.V2.SMSToken, f.V2.VoIPToken, f.V2.QmailToken,
	}
	var out []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if len(s) < 6 {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Zone is the Dot's timezone. "Local" and an empty value use time.Local.
// An unknown name is an error so a settings write can reject it.
func (f File) Zone() (*time.Location, error) {
	z := strings.TrimSpace(f.V2.Timezone)
	if z == "" || strings.EqualFold(z, "Local") {
		return time.Local, nil
	}
	return time.LoadLocation(z)
}

// FollowTimeout is the follow-up window. A non-positive stored value uses 10 seconds.
func (f File) FollowTimeout() time.Duration {
	n := f.V2.FollowUpSeconds
	if n <= 0 {
		n = 10
	}
	return time.Duration(n) * time.Second
}

// SessionMaxAge is the safety cap. A non-positive value uses 10 minutes.
func (f File) SessionMaxAge() time.Duration {
	n := f.V2.SessionMaxSeconds
	if n <= 0 {
		n = 600
	}
	return time.Duration(n) * time.Second
}

// SessionTurnCap is the turn safety cap. A non-positive value uses 30.
func (f File) SessionTurnCap() int {
	if f.V2.SessionMaxTurns <= 0 {
		return 30
	}
	return f.V2.SessionMaxTurns
}

// ModelAllowed reports whether a voice or text model is on the configured list.
func (f File) ModelAllowed(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, m := range f.modelList() {
		if m == name {
			return true
		}
	}
	return false
}

func (f File) modelList() []string {
	if len(f.V2.AllowedModels) > 0 {
		return f.V2.AllowedModels
	}
	return defaultV2().AllowedModels
}

// VoiceAllowed reports whether a voice is on the configured list.
func (f File) VoiceAllowed(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, v := range f.voiceList() {
		if v == name {
			return true
		}
	}
	return false
}

func (f File) voiceList() []string {
	if len(f.V2.AllowedVoices) > 0 {
		return f.V2.AllowedVoices
	}
	return defaultV2().AllowedVoices
}

// NoteModel adds a model the settings page has saved. Voice changes cannot grow the list.
func (f *File) NoteModel(name string) {
	name = strings.TrimSpace(name)
	if name == "" || f.ModelAllowed(name) {
		return
	}
	f.V2.AllowedModels = append(append([]string(nil), f.modelList()...), name)
}

// NoteVoice adds a voice the settings page has saved.
func (f *File) NoteVoice(name string) {
	name = strings.TrimSpace(name)
	if name == "" || f.VoiceAllowed(name) {
		return
	}
	f.V2.AllowedVoices = append(append([]string(nil), f.voiceList()...), name)
}

// SMSReady is true only when Twilio texting is enabled, tested, and complete.
func (f File) SMSReady() bool {
	v := f.V2
	return v.SMSEnabled && v.SMSTested && v.SMSProvider == "twilio" &&
		strings.TrimSpace(v.SMSAccount) != "" && strings.TrimSpace(v.SMSToken) != "" &&
		strings.TrimSpace(v.SMSFrom) != ""
}

// VoIPReady is true only when Twilio calling is enabled, tested, and complete.
func (f File) VoIPReady() bool {
	v := f.V2
	return v.VoIPEnabled && v.VoIPTested && v.VoIPProvider == "twilio" &&
		strings.TrimSpace(v.VoIPAccount) != "" && strings.TrimSpace(v.VoIPToken) != "" &&
		strings.TrimSpace(v.VoIPFrom) != ""
}

// EmailReady is true when the qmail triple is set: base URL, agent
// token, and the real mailbox. The From identity is server-side (the
// mailbox), so no address field is required.
func (f File) EmailReady() bool {
	v := f.V2
	return strings.TrimSpace(v.QmailURL) != "" &&
		strings.TrimSpace(v.QmailToken) != "" &&
		strings.TrimSpace(v.QmailMailbox) != ""
}

// CardReady is true when CardDAV has an account, a secret, and a server URL.
func (f File) CardReady() bool {
	v := f.V2
	return strings.TrimSpace(v.CardAccount) != "" && strings.TrimSpace(v.CardPassword) != "" &&
		strings.TrimSpace(v.CardURL) != ""
}

// CalReady is true when CalDAV has an account, a secret, and a server URL.
func (f File) CalReady() bool {
	v := f.V2
	return strings.TrimSpace(v.CalAccount) != "" && strings.TrimSpace(v.CalPassword) != "" &&
		strings.TrimSpace(v.CalURL) != ""
}
