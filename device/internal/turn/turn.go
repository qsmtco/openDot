// Package turn is the on-device voice loop: wake, capture, one streaming
// audio request, and playback. The tool model and the speech model each
// have an address. Empty addresses take the defaults in applyDefaults.
package turn

import "strings"

const (
	// DefaultEndpoint is the tool-model address: OpenRouter chat completions.
	// It is a default, not the URL the client dials when config names another.
	DefaultEndpoint = "https://openrouter.ai/api/v1/chat/completions"
	// DefaultSpeechEndpoint is the speech-model address.
	DefaultSpeechEndpoint = "https://openrouter.ai/api/v1/audio/speech"
	DefaultModel          = "openai/gpt-audio"
	DefaultVoice          = "alloy"
	AckTurboModel         = "heygen/heygen-decision-1-turbo"
	AckTaskPhrase         = "I'm on it."
	AckLookupPhrase       = "Let me check."
	AckGreetPhrase        = "Hi, what can I do for you?"
	AckMemoryPhrase       = "Let me think."
	AckConfirmPhrase      = "Got it."
	AckThanksPhrase       = "You're welcome."
	AckByePhrase          = "Goodbye."
	DefaultWake           = "hey_jarvis_v0.1"
	DefaultWakeThr        = 0.5
	// DefaultSystem matches the settings spec. Duplicated so this package
	// does not import the settings HTTP server.
	DefaultSystem = "You are a voice assistant on a small speaker. Be brief."
)

// Context is the text the memory harness contributes. Empty fields are
// omitted from the system message.
type Context struct {
	System  string
	Summary string
	Facts   []string
	History []Turn
}

// Turn is one stored side of an exchange. Role is "user" or "assistant".
type Turn struct {
	Role string
	Text string
}

// Assembler is how memory contributes text. A nil Assembler means memory is
// off: the context's only field is System, from config, and History is empty.
type Assembler interface {
	Assemble() Context
}

// Sink is notified once playback has started, never before the first
// PumpPeriod returns nil. OnReplyStarted must return without waiting on the
// network. audioWAV includes the header and stays valid until the method
// returns. OnReplyFinished receives the transcript collected by then.
type Sink interface {
	OnReplyStarted(audioWAV []byte, replyTranscript string)
	OnReplyFinished(replyTranscript string, hadAudio bool)
	// NoteHeard records what the person said before playback. The tool loop
	// calls it when the audio model returns a heard line. An empty WAV passed
	// to OnReplyStarted must not replace this with a transcription.
	NoteHeard(text string)
	// NoteAnswer records the tool model's answer text. OnReplyFinished stores
	// this text instead of the speech-audio transcript when it is set.
	NoteAnswer(text string)
}

// Config is the provider and wake settings for one turn. Empty strings and a
// zero wake threshold take the defaults in applyDefaults. A nil Temperature
// omits the field. An empty Token does not open a connection.
// ToolEndpoint is the audio tool request. SpeechEndpoint is the speech poster.
type Config struct {
	ToolEndpoint   string
	SpeechEndpoint string
	Model          string
	Token          string
	Voice          string
	DecisionModel  string
	AckTask        string
	AckLookup      string
	System         string
	Temperature    *float64
	WakeModel      string
	WakeThr        float32
	MemoryOn       bool
	// AckPrefetch, AckSideTalk and AckFastPath are the decision-extension
	// switches. All false by default (applyDefaults needs no change); only
	// AckFastPath is consulted in phase 1, by ackSpecs.
	AckPrefetch bool
	AckSideTalk bool
	AckFastPath bool
}

// applyDefaults fills empty fields. Each address stays as given when the
// config named one. An empty address takes that model's default only.
func applyDefaults(c Config) Config {
	if strings.TrimSpace(c.ToolEndpoint) == "" {
		c.ToolEndpoint = DefaultEndpoint
	}
	if strings.TrimSpace(c.SpeechEndpoint) == "" {
		c.SpeechEndpoint = DefaultSpeechEndpoint
	}
	if c.Model == "" {
		c.Model = DefaultModel
	}
	if c.WakeModel == "" {
		c.WakeModel = DefaultWake
	}
	if c.WakeThr == 0 {
		c.WakeThr = DefaultWakeThr
	}
	if c.System == "" {
		c.System = DefaultSystem
	}
	return c
}

// contextFor loads memory at the start of a turn. Memory off, or no
// assembler, yields a context whose only field is the configured system prompt.
func contextFor(cfg Config, asm Assembler) Context {
	if asm == nil || !cfg.MemoryOn {
		return Context{System: cfg.System}
	}
	c := asm.Assemble()
	if c.System == "" {
		c.System = cfg.System
	}
	return c
}

// systemText is the single system message: prompt, then an optional summary,
// then optional facts. Sections are separated by a blank line.
func systemText(c Context) string {
	var b strings.Builder
	b.WriteString(c.System)
	if c.Summary != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Summary:\n")
		b.WriteString(c.Summary)
	}
	if len(c.Facts) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Facts:\n")
		for i, f := range c.Facts {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(f)
		}
	}
	return b.String()
}
