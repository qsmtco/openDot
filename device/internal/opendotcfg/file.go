// Package opendotcfg reads the voice loop's config file. The settings
// server is what writes it. A missing file uses defaults and is not created.
package opendotcfg

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/wilbowes/EchoMuse/internal/turn"
)

// Path is the on-device config file.
const Path = "/data/opendot/config.json"

type file struct {
	Endpoint    string   `json:"endpoint"`
	Model       string   `json:"model"`
	Token       string   `json:"token,omitempty"`
	Voice       string   `json:"voice"`
	System      string   `json:"system"`
	Temperature *float64 `json:"temperature,omitempty"`
	WakeModel   string   `json:"wakeModel"`
	MemoryOn    *bool    `json:"memoryOn,omitempty"`
	Volume      *int     `json:"volume,omitempty"`
}

// Current reads Path and returns the voice config. Empty fields take the
// voice loop's defaults when the caller applies them; this function leaves
// empty strings empty except MemoryOn, which defaults on.
func Current() turn.Config { return Load(Path) }

// Load reads path. A missing file is the default config, not an error.
func Load(path string) turn.Config {
	cfg := turn.Config{MemoryOn: true}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg
		}
		return cfg
	}
	var f file
	if json.Unmarshal(b, &f) != nil {
		return cfg
	}
	cfg.Endpoint = f.Endpoint
	cfg.Model = f.Model
	cfg.Token = f.Token
	cfg.Voice = f.Voice
	cfg.System = f.System
	cfg.Temperature = f.Temperature
	cfg.WakeModel = f.WakeModel
	if f.MemoryOn != nil {
		cfg.MemoryOn = *f.MemoryOn
	}
	return cfg
}

// Volume is the saved playback level, or 100 when the file or the field is
// absent. The voice spec seeds the speaker with this, or with volumeBoot
// when the file has no level.
func Volume() int { return VolumeAt(Path) }

// VolumeAt is Volume for an explicit path.
func VolumeAt(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 100
	}
	var f file
	if json.Unmarshal(b, &f) != nil || f.Volume == nil {
		return 100
	}
	v := *f.Volume
	if v < 0 {
		return 0
	}
	if v > 127 {
		return 127
	}
	return v
}
