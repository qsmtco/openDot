package turn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	v2session "github.com/wilbowes/EchoMuse/internal/v2/session"
)

type fixedDecider struct{ d Decision }

func (f fixedDecider) Decide(context.Context, []byte) (Decision, error) { return f.d, nil }

func TestSpeechFailureDoesNotRunAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()
	ran := false
	s := &session{
		ctx: context.Background(),
		spk: &memSpeaker{},
		cfg: func() Config {
			return Config{SpeechEndpoint: srv.URL, Token: "tok", Model: "m"}
		},
		hooks: Hooks{Decide: fixedDecider{Decision{
			Say:   "I am about to reflash, I will go quiet for a minute.",
			After: func() { ran = true },
		}}},
	}
	s.respond(applyDefaults(s.cfg()), WAV([]byte{1, 2, 3, 4}))
	if ran {
		t.Fatal("after ran even though the warning was not spoken")
	}
}

type errDecider struct{}

func (errDecider) Decide(context.Context, []byte) (Decision, error) {
	return Decision{}, errors.New("llm: http 404")
}

func TestToolErrorDoesNotPlayVoice(t *testing.T) {
	spk := &memSpeaker{}
	s := &session{
		ctx: context.Background(),
		spk: spk,
		cfg: func() Config { return Config{Token: "tok", Model: "speech"} },
		hooks: Hooks{
			Decide: errDecider{},
			Follow: FollowCfg{Enabled: true},
		},
	}
	s.sm.State = v2session.Processing
	if s.respond(applyDefaults(s.cfg()), WAV([]byte{1, 2})) {
		t.Fatal("closed the session")
	}
	if spk.calls.Load() != 0 {
		t.Fatal("speaker played")
	}
	if s.sm.State != v2session.Speaking {
		t.Fatalf("state %s", s.sm.State)
	}
}

type armEnd struct{ s *session }

func (a armEnd) Decide(context.Context, []byte) (Decision, error) {
	a.s.endReq.Store(true)
	return Decision{Say: "do not say this", Heard: "hi"}, nil
}

func TestButtonSkipsSpeech(t *testing.T) {
	spk := &memSpeaker{}
	s := &session{
		ctx: context.Background(),
		spk: spk,
		cfg: func() Config { return Config{Token: "tok", Model: "speech"} },
	}
	s.hooks.Decide = armEnd{s: s}
	if !s.respond(applyDefaults(s.cfg()), WAV([]byte{1})) {
		t.Fatal("button did not end")
	}
	if spk.calls.Load() != 0 {
		t.Fatal("button still played")
	}
}
