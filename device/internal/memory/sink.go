package memory

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
)

// Settings is the provider config the sink reads at the start of a turn.
type Settings struct {
	Token           string
	MemoryOn        bool
	CleanupOn       bool
	TranscribeURL   string
	TranscribeModel string
	CleanupURL      string
	CleanupModel    string
	// Streamlined skips the rolling summary and the old fact extractor.
	// Version 2 memory_write is the only write path when this is set.
	Streamlined bool
}

// Sink implements turn.Sink. OnReplyStarted returns before transcription finishes.
type Sink struct {
	st  *Store
	cfg func() Settings

	cleanCh chan struct{}
	sumCh   chan struct{}

	mu          sync.Mutex
	userReady   bool
	userNoted   bool
	userText    string
	userQ       Quality
	answerText  string
	assistReady bool
	assistText  string
	hadAudio    bool
	written     bool

	// OnLeave is called with a turn that just fell outside the last
	// RecallTurns. The assistant text is the tool-model answer. A nil hook
	// skips the week-file note.
	OnLeave func(user, assistant string) error
	// OnFacts is called after accepted facts are stored. The server promotes
	// them into CORE.md. A nil hook leaves CORE.md unchanged.
	OnFacts func(facts []Fact)
}

// NewSink starts the single cleanup worker and the single summary worker.
func NewSink(st *Store, cfg func() Settings) *Sink {
	s := &Sink{
		st:      st,
		cfg:     cfg,
		cleanCh: make(chan struct{}, 1),
		sumCh:   make(chan struct{}, 1),
	}
	go s.sumLoop()
	return s
}

// NoteHeard stores what the person said. The tool loop calls it before playback.
// An empty WAV must not replace this with a Whisper transcript.
func (s *Sink) NoteHeard(text string) {
	if s.cfg != nil && !s.cfg().MemoryOn {
		return
	}
	text = strings.TrimSpace(text)
	// An empty note clears a line that never played. It must not look like
	// a heard sentence.
	s.mu.Lock()
	s.userText = text
	if text == "" {
		s.userQ = QualityMissing
	} else {
		s.userQ = QualityClean
	}
	s.userReady = true
	s.userNoted = true
	s.mu.Unlock()
}

// TurnNote is one week-file line for a turn that left the short store.
// An empty answer is not a note. The line has no newline and no " | ",
// so the week-file parser keeps it as one entry.
func TurnNote(user, assistant string) string {
	user = oneLine(user)
	assistant = oneLine(assistant)
	if assistant == "" {
		return ""
	}
	note := "Answer: " + assistant
	if user != "" {
		note = "Heard: " + user + ". " + note
	}
	return trimRunes(note, 500)
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, " | ", " / ")
	return strings.Join(strings.Fields(s), " ")
}

// NoteAnswer stores the tool model's answer text for the turn that is about
// to play. OnReplyFinished writes this text into memory.json. The speech
// audio has no transcript, so that transcript must not become the answer.
func (s *Sink) NoteAnswer(text string) {
	if s.cfg != nil && !s.cfg().MemoryOn {
		return
	}
	s.mu.Lock()
	s.answerText = strings.TrimSpace(text)
	s.mu.Unlock()
}

// OnReplyStarted copies a real user WAV and starts transcription. It does not
// wait on the network. Memory off returns before Transcribe. An empty WAV does
// not call Transcribe; NoteHeard already holds the user line.
func (s *Sink) OnReplyStarted(audioWAV []byte, _ string) {
	cfg := s.cfg()
	if !cfg.MemoryOn {
		return
	}
	if len(audioWAV) == 0 {
		s.mu.Lock()
		s.assistReady = false
		s.written = false
		s.hadAudio = false
		if !s.userNoted {
			s.userText = ""
			s.userQ = QualityMissing
			s.userReady = true
		}
		s.userNoted = false
		s.mu.Unlock()
		return
	}
	wav := append([]byte(nil), audioWAV...)
	s.mu.Lock()
	s.userReady = false
	s.userNoted = false
	s.assistReady = false
	s.written = false
	s.hadAudio = false
	s.mu.Unlock()
	go s.transcribe(wav, cfg)
}

func (s *Sink) transcribe(wav []byte, cfg Settings) {
	text, err := Transcribe(context.Background(), wav, cfg.TranscribeURL, cfg.TranscribeModel, cfg.Token)
	q := QualityRaw
	if err != nil {
		log.Printf("[memory] transcribe: %v", err)
		text = ""
		q = QualityMissing
	}
	select {
	case s.cleanCh <- struct{}{}:
		s.finishUser(text, q, cfg, true)
	default:
		if err != nil {
			s.finishUser("", QualityMissing, cfg, false)
		} else {
			s.finishUser(text, QualityRaw, cfg, false)
		}
	}
}

func (s *Sink) finishUser(text string, q Quality, cfg Settings, viaWorker bool) {
	if viaWorker && q == QualityRaw && cfg.CleanupOn && text != "" {
		text, q = Clean(context.Background(), text, cfg.CleanupURL, cfg.CleanupModel, cfg.Token)
	}
	if q == QualityClean && !cfg.Streamlined {
		if f, ok := MatchFact(text, time.Now()); ok {
			s.st.mu.Lock()
			s.st.putFact(f)
			s.st.mu.Unlock()
		}
	}
	s.mu.Lock()
	s.userText = text
	s.userQ = q
	s.userReady = true
	ready := s.assistReady
	assist := s.assistText
	had := s.hadAudio
	s.mu.Unlock()
	if ready {
		s.write(text, q, assist, had)
	}
	if viaWorker {
		select {
		case <-s.cleanCh:
		default:
		}
	}
}

func (s *Sink) sumLoop() {
	for range s.sumCh {
		cfg := s.cfg()
		s.st.mu.Lock()
		prev := s.st.file.Summary
		turns := append([]Exchange(nil), s.st.file.Turns...)
		s.st.mu.Unlock()
		sum, facts, err := Summarize(context.Background(), prev, turns, cfg.CleanupURL, cfg.CleanupModel, cfg.Token)
		if err != nil {
			log.Printf("[memory] summary: %v", err)
			continue
		}
		if err := s.st.PutSummary(sum, facts); err != nil {
			log.Printf("[memory] summary write: %v", err)
			continue
		}
		if s.OnFacts != nil && len(facts) > 0 {
			s.OnFacts(append([]Fact(nil), facts...))
		}
	}
}

// OnReplyFinished stores the turn once both sides are known.
// A tool-model answer noted before playback replaces the speech transcript.
// hadAudio false writes nothing and drops the noted answer.
func (s *Sink) OnReplyFinished(replyTranscript string, hadAudio bool) {
	s.mu.Lock()
	answer := s.answerText
	s.answerText = ""
	s.mu.Unlock()
	if s.cfg != nil && !s.cfg().MemoryOn {
		return
	}
	if !hadAudio {
		return
	}
	if answer != "" {
		replyTranscript = answer
	}
	s.mu.Lock()
	s.assistText = replyTranscript
	s.assistReady = true
	s.hadAudio = true
	ready := s.userReady
	text, q := s.userText, s.userQ
	s.mu.Unlock()
	if ready {
		s.write(text, q, replyTranscript, true)
	}
}

func (s *Sink) write(user string, uq Quality, assistant string, had bool) {
	s.mu.Lock()
	if s.written || !had {
		s.mu.Unlock()
		return
	}
	s.written = true
	streamlined := s.cfg != nil && s.cfg().Streamlined
	s.mu.Unlock()
	aq := QualityMissing
	if assistant != "" {
		aq = QualityClean
	}
	var matched []Fact
	if !streamlined && uq == QualityClean {
		if f, ok := MatchFact(user, time.Now()); ok {
			s.st.mu.Lock()
			s.st.putFact(f)
			s.st.mu.Unlock()
			matched = []Fact{f}
		}
	}
	if err := s.st.Append(Exchange{
		At: time.Now(), User: user, UserQ: uq, Assistant: assistant, AssistQ: aq,
	}); err != nil {
		log.Printf("[memory] append: %v", err)
		return
	}
	if len(matched) > 0 && s.OnFacts != nil {
		s.OnFacts(matched)
	}
	if s.OnLeave != nil {
		if ex, ok := s.st.LeftRecall(); ok && strings.TrimSpace(ex.Assistant) != "" {
			if err := s.OnLeave(ex.User, ex.Assistant); err != nil {
				log.Printf("[memory] week note: %v", err)
			}
		}
	}
	if s.cfg != nil && !s.cfg().Streamlined && s.st.SummaryDue() {
		select {
		case s.sumCh <- struct{}{}:
		default:
			log.Printf("[memory] summary skipped; worker busy")
		}
	}
}
