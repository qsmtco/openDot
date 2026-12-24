// Package opendotcfg is the on-device settings file. The settings page and
// update_settings are the writers. The voice loop reads Current at the start
// of a turn. Secret fields stay in this file and are never logged.
package opendotcfg

import (
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
	"github.com/wilbowes/EchoMuse/internal/turn"
)

// Path is the on-device config file.
const Path = "/data/opendot/config.json"

// DefaultSystem is the settings-page system prompt.
const DefaultSystem = "You are a voice assistant on a small speaker. Be brief."

// DefaultInstructions is the tool-model answer text used when the
// instructions key is missing. An empty saved value sends nothing extra.
const DefaultInstructions = "You are a voice assistant. There is no screen. Keep answers short. Do not speak web addresses."

// File is the on-disk settings document.
type File struct {
	Version        int      `json:"version"`
	PinHash        string   `json:"pinHash,omitempty"`
	ToolEndpoint   string   `json:"toolEndpoint"`
	SpeechEndpoint string   `json:"speechEndpoint"`
	Model          string   `json:"model"`
	Token          string   `json:"token,omitempty"`
	Voice          string   `json:"voice"`
	DecisionModel  string   `json:"decisionModel,omitempty"`
	AckTask        string   `json:"ackTask"`
	AckLookup      string   `json:"ackLookup"`
	AckPrefetch    bool     `json:"ackPrefetch"`
	AckSideTalk    bool     `json:"ackSideTalk"`
	AckFastPath    bool     `json:"ackFastPath"`
	Instructions   string   `json:"instructions"`
	AssistantName  string   `json:"assistantName"`
	System         string   `json:"system"`
	Temperature    *float64 `json:"temperature,omitempty"`
	WakeModel      string   `json:"wakeModel"`
	MemoryOn       bool     `json:"memoryOn"`
	RecentTurns    int      `json:"recentTurns"`
	Volume         int      `json:"volume"`
	// V2 is the Version 2 tool settings. A file written before V2 leaves
	// this at the Defaults value because the overlay pointer stays nil.
	V2 V2 `json:"v2"`
}

// Defaults is a missing file: nothing is created until the first save.
// AckPrefetch, AckSideTalk and AckFastPath stay at their zero value, the
// same zero a bare turn.Config{} carries, so a fresh settings file and a
// test Config agree (SPEC §4).
func Defaults() File {
	return File{
		Version:        1,
		ToolEndpoint:   turn.DefaultEndpoint,
		SpeechEndpoint: turn.DefaultSpeechEndpoint,
		Model:          turn.DefaultModel,
		DecisionModel:  turn.AckTurboModel,
		AckTask:        turn.AckTaskPhrase,
		AckLookup:      turn.AckLookupPhrase,
		Instructions:   DefaultInstructions,
		System:         DefaultSystem,
		WakeModel:      turn.DefaultWake,
		MemoryOn:       true,
		RecentTurns:    16,
		Volume:         100,
		V2:             defaultV2(),
	}
}

type overlay struct {
	Version        *int     `json:"version"`
	PinHash        *string  `json:"pinHash"`
	ToolEndpoint   *string  `json:"toolEndpoint"`
	SpeechEndpoint *string  `json:"speechEndpoint"`
	Model          *string  `json:"model"`
	Token          *string  `json:"token"`
	Voice          *string  `json:"voice"`
	DecisionModel  *string  `json:"decisionModel"`
	AckTask        *string  `json:"ackTask"`
	AckLookup      *string  `json:"ackLookup"`
	AckPrefetch    *bool    `json:"ackPrefetch"`
	AckSideTalk    *bool    `json:"ackSideTalk"`
	AckFastPath    *bool    `json:"ackFastPath"`
	Instructions   *string  `json:"instructions"`
	AssistantName  *string  `json:"assistantName"`
	System         *string  `json:"system"`
	Temperature    *float64 `json:"temperature"`
	WakeModel      *string  `json:"wakeModel"`
	MemoryOn       *bool    `json:"memoryOn"`
	RecentTurns    *int     `json:"recentTurns"`
	Volume         *int     `json:"volume"`
	V2             *V2      `json:"v2"`
}

// Read returns defaults when path is missing. It does not create the file.
func Read(path string) File {
	f, _ := ReadOK(path)
	return f
}

// ReadOK is Read plus a success report: ok is true only when the file was
// read and unmarshalled. A missing or corrupt file returns ok=false with
// defaults, so callers that carry a last-good value (the CORE cap) can keep
// it instead of silently resetting to the default.
func ReadOK(path string) (File, bool) {
	f := Defaults()
	b, err := os.ReadFile(path)
	if err != nil {
		return f, false
	}
	var o overlay
	if json.Unmarshal(b, &o) != nil {
		return f, false
	}
	apply(&f, o)
	return f, true
}

// AssistantNameText is the name sent with CORE. A blank name adds no line.
// tooLong is true when the name was longer than 80 runes. The returned name
// is one line and at most 80 runes.
func AssistantNameText(s string) (name string, tooLong bool) {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]), true
	}
	return s, false
}

// InstructionText is the answer text for one tool-model turn. A browser
// textarea posts CRLF. Blank, after trimming, sends nothing extra.
func InstructionText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func trimmed(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func apply(f *File, o overlay) {
	if o.Version != nil {
		f.Version = *o.Version
	}
	if o.PinHash != nil {
		f.PinHash = *o.PinHash
	}
	// A saved file that only has the old "endpoint" key leaves both addresses
	// at their defaults. The tool request stays on chat completions, so a
	// speech URL stored in that old field is not where the chat body is posted.
	if v := trimmed(o.ToolEndpoint); v != "" {
		f.ToolEndpoint = v
	}
	if v := trimmed(o.SpeechEndpoint); v != "" {
		f.SpeechEndpoint = v
	}
	if o.Model != nil {
		f.Model = *o.Model
	}
	if o.Token != nil {
		f.Token = *o.Token
	}
	if o.Voice != nil {
		f.Voice = *o.Voice
	}
	if o.DecisionModel != nil {
		f.DecisionModel = strings.TrimSpace(*o.DecisionModel)
	}
	if o.AckTask != nil {
		f.AckTask = strings.TrimSpace(*o.AckTask)
	}
	if o.AckLookup != nil {
		f.AckLookup = strings.TrimSpace(*o.AckLookup)
	}
	if o.AckPrefetch != nil {
		f.AckPrefetch = *o.AckPrefetch
	}
	if o.AckSideTalk != nil {
		f.AckSideTalk = *o.AckSideTalk
	}
	if o.AckFastPath != nil {
		f.AckFastPath = *o.AckFastPath
	}
	if o.Instructions != nil {
		f.Instructions = InstructionText(*o.Instructions)
	}
	if o.AssistantName != nil {
		f.AssistantName, _ = AssistantNameText(*o.AssistantName)
	}
	if o.System != nil {
		f.System = *o.System
	}
	if o.Temperature != nil {
		f.Temperature = o.Temperature
	}
	if o.WakeModel != nil {
		f.WakeModel = *o.WakeModel
	}
	if o.MemoryOn != nil {
		f.MemoryOn = *o.MemoryOn
	}
	if o.RecentTurns != nil {
		f.RecentTurns = *o.RecentTurns
	}
	if o.Volume != nil {
		f.Volume = *o.Volume
	}
	if o.V2 != nil {
		f.V2 = *o.V2
		// A v2 block written before these keys existed must not read as
		// "explicitly off": apply replaces the whole block, so an absent
		// key arrives here as a zero value. Backfill the defaults. The
		// cost, stated: a user who genuinely wants reasoningEffort "" or
		// hearTimeoutSeconds 0 cannot express it in the file — the zero
		// value is indistinguishable from an absent key under a wholesale
		// replace (the trade Timezone already makes).
		if strings.TrimSpace(f.V2.ReasoningEffort) == "" {
			f.V2.ReasoningEffort = defaultV2().ReasoningEffort
		}
		if f.V2.HearTimeoutSeconds == 0 {
			f.V2.HearTimeoutSeconds = defaultV2().HearTimeoutSeconds
		}
		if f.V2.HearMaxTokens == 0 {
			f.V2.HearMaxTokens = defaultV2().HearMaxTokens
		}
	}
}

// Save writes path atomically at mode 0600. The parent directory is created
// by atomicfile.
func Save(path string, f File) error {
	if f.Version == 0 {
		f.Version = 1
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return atomicfile.Write(path, b, 0o600)
}

// Current reads Path for the voice loop.
func Current() turn.Config { return Load(Path) }

// Load reads path into the voice-loop config. A missing file uses defaults.
func Load(path string) turn.Config {
	return Read(path).AsTurn()
}

// AsTurn is the subset the turn loop reads.
func (f File) AsTurn() turn.Config {
	return turn.Config{
		ToolEndpoint:   f.ToolEndpoint,
		SpeechEndpoint: f.SpeechEndpoint,
		Model:          f.Model,
		Token:          f.Token,
		Voice:          f.Voice,
		DecisionModel:  f.DecisionModel,
		AckTask:        f.AckTask,
		AckLookup:      f.AckLookup,
		AckPrefetch:    f.AckPrefetch,
		AckSideTalk:    f.AckSideTalk,
		AckFastPath:    f.AckFastPath,
		System:         f.System,
		Temperature:    f.Temperature,
		WakeModel:      f.WakeModel,
		MemoryOn:       f.MemoryOn,
	}
}

// VolumeAt is the saved level, or 100 when the file or the field is absent.
func VolumeAt(path string) int {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 100
	}
	v := Read(path).Volume
	if v < 0 {
		return 0
	}
	if v > 127 {
		return 127
	}
	return v
}

// Volume reads Path.
func Volume() int { return VolumeAt(Path) }
