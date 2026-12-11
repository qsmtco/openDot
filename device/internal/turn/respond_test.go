package turn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
			return Config{Endpoint: srv.URL, Token: "tok", Model: "m"}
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
