// Package session is the follow-up state machine. The timer runs only in
// FollowUp. Silence, a button press, and a conversational exit all return to
// Idle and cancel an unanswered confirmation.
package session

import "time"

// State is one row of the follow-up table.
type State int

const (
	Idle State = iota
	Listening
	Processing
	Speaking
	FollowUp
)

func (s State) String() string {
	switch s {
	case Idle:
		return "idle"
	case Listening:
		return "listening"
	case Processing:
		return "processing"
	case Speaking:
		return "speaking"
	case FollowUp:
		return "follow-up"
	default:
		return "unknown"
	}
}

// Reason explains a transition into Idle.
type Reason string

const (
	ReasonSilence Reason = "silence"
	ReasonButton  Reason = "button"
	ReasonExit    Reason = "exit"
	ReasonCap     Reason = "cap"
)

// CapLine is spoken when the safety cap closes a session, after the current answer.
const CapLine = "I'll stop listening there — say ‘Hey Coco’ if you need me again"

// ListeningLine is spoken when the wake word arrives with no request.
const ListeningLine = "I'm listening"

// Machine is the session. The zero value is Idle. Now, when set, replaces time.Now.
type Machine struct {
	State      State
	Started    time.Time
	Turns      int
	Deadline   time.Time
	Timeout    time.Duration
	MaxAge     time.Duration
	MaxTurns   int
	Pending    bool
	Now        func() time.Time
	lastSpeech time.Time
}

func (m *Machine) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Machine) timeout() time.Duration {
	if m.Timeout <= 0 {
		return 10 * time.Second
	}
	return m.Timeout
}

func (m *Machine) maxAge() time.Duration {
	if m.MaxAge <= 0 {
		return 10 * time.Minute
	}
	return m.MaxAge
}

func (m *Machine) maxTurns() int {
	if m.MaxTurns <= 0 {
		return 30
	}
	return m.MaxTurns
}

// TimerRunning is true only while the Dot is waiting for a next turn.
func (m *Machine) TimerRunning() bool { return m.State == FollowUp }

// Dim is the last three seconds of the follow-up window.
func (m *Machine) Dim() bool {
	if m.State != FollowUp || m.Deadline.IsZero() {
		return false
	}
	return m.Deadline.Sub(m.now()) <= 3*time.Second
}

// OpenFollow waits for the next turn without counting one. Wake-only uses it.
func (m *Machine) OpenFollow() {
	if m.State == Idle {
		m.Started = m.now()
		m.Turns = 0
	}
	m.State = FollowUp
	m.Deadline = m.now().Add(m.timeout())
}

// Wake opens a session. hasRequest is false when the wake word arrived alone.
func (m *Machine) Wake(hasRequest bool) (greet string) {
	if m.State == Idle {
		m.Started = m.now()
		m.Turns = 0
	}
	m.State = Listening
	m.Deadline = time.Time{}
	if !hasRequest {
		return ListeningLine
	}
	return ""
}

// UtteranceEnded moves Listening to Processing. The timer is not started.
func (m *Machine) UtteranceEnded() error {
	if m.State != Listening {
		return errState(m.State, "utterance")
	}
	m.State = Processing
	m.Deadline = time.Time{}
	return nil
}

// AnswerReady moves Processing to Speaking.
func (m *Machine) AnswerReady() error {
	if m.State != Processing {
		return errState(m.State, "answer")
	}
	m.State = Speaking
	return nil
}

// BargeIn stops playback and returns to Listening. It is not a new wake.
func (m *Machine) BargeIn() error {
	if m.State != Speaking && m.State != FollowUp {
		return errState(m.State, "barge")
	}
	m.State = Listening
	m.Deadline = time.Time{}
	return nil
}

// PlaybackDone leaves Speaking. A cap closes the session with CapLine.
// A conversational exit stays closed. Otherwise the follow-up window opens.
func (m *Machine) PlaybackDone(exit bool) (line string, closed bool, reason Reason) {
	if m.State != Speaking {
		return "", false, ""
	}
	m.Turns++
	if exit {
		m.idle()
		return "", true, ReasonExit
	}
	if m.capped() {
		m.idle()
		return CapLine, true, ReasonCap
	}
	m.State = FollowUp
	m.Deadline = m.now().Add(m.timeout())
	return "", false, ""
}

func (m *Machine) capped() bool {
	if m.Turns >= m.maxTurns() {
		return true
	}
	if m.Started.IsZero() {
		return false
	}
	return m.now().Sub(m.Started) >= m.maxAge()
}

// Heard cancels the follow-up timer and starts the next turn.
func (m *Machine) Heard() error {
	if m.State != FollowUp {
		return errState(m.State, "heard")
	}
	m.State = Listening
	m.Deadline = time.Time{}
	m.lastSpeech = m.now()
	return nil
}

// Tick closes the session when the follow-up deadline has passed.
// An unanswered confirmation is cancelled. Other states do not time out.
func (m *Machine) Tick() (closed bool, cancelled bool) {
	if m.State != FollowUp {
		return false, false
	}
	if m.now().Before(m.Deadline) {
		return false, false
	}
	cancelled = m.Pending
	m.Pending = false
	m.idle()
	return true, cancelled
}

// Button ends the session from any open state and cancels a pending confirmation.
func (m *Machine) Button() (closed bool, cancelled bool) {
	if m.State == Idle {
		return false, false
	}
	cancelled = m.Pending
	m.Pending = false
	m.idle()
	return true, cancelled
}

func (m *Machine) idle() {
	m.State = Idle
	m.Deadline = time.Time{}
	m.Started = time.Time{}
	m.Turns = 0
}

type stateErr struct {
	from State
	op   string
}

func (e stateErr) Error() string { return "session: " + e.op + " in " + e.from.String() }

func errState(from State, op string) error { return stateErr{from: from, op: op} }
