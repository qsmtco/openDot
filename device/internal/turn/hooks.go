package turn

import (
	"context"
	"time"
)

// Decision is what the tool loop wants spoken. Say is the tool result or the
// answer, and it is sent to the speech model. Heard is what the person said,
// stored as the user turn. An empty Say does not play the voice model.
// After runs once that speech has finished.
type Decision struct {
	Say   string
	Heard string
	End   bool
	After func()
}

// Decider hears one utterance and may call tools. A nil Decider keeps the
// original one-request voice path.
type Decider interface {
	Decide(ctx context.Context, wav []byte) (Decision, error)
}

// FollowCfg is the follow-up window. Enabled false keeps wake-word turns.
// Live, when set, is read each time a window opens so a voice change applies
// without restarting the process.
type FollowCfg struct {
	Enabled  bool
	Timeout  time.Duration
	MaxAge   time.Duration
	MaxTurns int
	Say      func(ctx context.Context, text string) error
	Live     func() (timeout, maxAge time.Duration, maxTurns int)
}

// Hooks is the Version 2 seam. A zero value leaves the voice loop as it was.
type Hooks struct {
	Decide    Decider
	Follow    FollowCfg
	Announce  func() string
	OnClose   func(reason string)
	OnBarge   func()
	Prefetch  func(ctx context.Context, label string)
	TurnBegin func()
	// ToolBusy reports whether a tool call has started this turn. It is
	// consulted inside ackGate.claim under the gate's mutex, so a claim
	// never discards a call that already started (3.2/3.4). Nil means
	// "not busy".
	ToolBusy func() bool
}
