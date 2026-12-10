package announce

// SpeakIPHoldMs is the minimum Action-button hold duration (2.0 seconds) that
// triggers an on-demand spoken IPv4 announcement instead of a voice turn.
const SpeakIPHoldMs int64 = 2000

// DotButtonAction classifies how the daemon should handle a physical Action
// (DotClick) button event.
type DotButtonAction int

const (
	DotActionIgnore DotButtonAction = iota
	DotActionRearmSetup
	DotActionStartTurn
	DotActionSpeakIP
)

// ClassifyDotButton decides the action for a DotClick event. Press-down events
// are ignored; in setup mode any release rearms the setup hotspot without
// speaking; on the LAN a >= 2s hold speaks the IP address while a normal tap
// starts a voice turn.
func ClassifyDotButton(down bool, heldMs int64, inSetup bool) DotButtonAction {
	if down {
		return DotActionIgnore
	}
	if inSetup {
		return DotActionRearmSetup
	}
	if heldMs >= SpeakIPHoldMs {
		return DotActionSpeakIP
	}
	return DotActionStartTurn
}
