package mem

import "time"

// This file holds the legacy v1 JSON shapes Migrate reads (SPEC §4.6):
// File and Exchange-with-grading-removed, moved from internal/memory.
// Migrate reads the legacy file with os.ReadFile + json.Unmarshal
// directly; no read-only Open is needed. The legacy grading fields
// are simply not declared here, so unmarshal discards them (§4.5).

// legacyFile is the on-disk v1 document shape Migrate consumes.
type legacyFile struct {
	Version int          `json:"version"`
	Summary string       `json:"summary"`
	Since   int          `json:"since"`
	Facts   []legacyFact `json:"facts"`
	Turns   []legacyTurn `json:"turns"`
}

type legacyFact struct {
	Key     string    `json:"key"`
	Value   string    `json:"value"`
	Updated time.Time `json:"updated"`
}

// legacyTurn is one v1 exchange with grading fields dropped.
type legacyTurn struct {
	At        time.Time `json:"at"`
	User      string    `json:"user"`
	Assistant string    `json:"assistant"`
}

func (t legacyTurn) exchange() Exchange {
	return Exchange{At: t.At, User: t.User, Assistant: t.Assistant}
}
