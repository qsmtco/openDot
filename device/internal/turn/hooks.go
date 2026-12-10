package turn

import (
	"context"
	"time"
)

// Decision is what the tool loop wants spoken. An empty Say means the voice
// model's own reply should play. After runs once that speech has finished.
type Decision struct {
	Say   string
	End   bool
	After func()
}

// Decider evaluates one utterance. The voice model does not call tools.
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
	Decide   Decider
	Follow   FollowCfg
	Announce func() string
	OnClose  func(reason string)
	OnBarge  func()
}
