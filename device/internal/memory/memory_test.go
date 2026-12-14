package memory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenMissingAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing file was created")
	}
	if err := s.Append(Exchange{At: time.Now(), User: "hi", UserQ: QualityClean, Assistant: "hello", AssistQ: QualityClean}); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Turns()
	if len(got) != 1 || got[0].User != "hi" || got[0].Assistant != "hello" {
		t.Fatalf("%+v", got)
	}
	if s2.Since() != 1 {
		t.Fatalf("since %d", s2.Since())
	}
}

func TestCorruptJSONIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("corrupt file opened")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "{" {
		t.Fatalf("overwritten %q", b)
	}
}

func TestClearAndImportVersion(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	_ = s.Append(Exchange{User: "a", UserQ: QualityClean, Assistant: "b", AssistQ: QualityClean})
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	b, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	var f File
	if json.Unmarshal(b, &f) != nil || f.Version != 1 || len(f.Turns) != 0 {
		t.Fatalf("%s", b)
	}
	if strings.Contains(string(b), "token") {
		t.Fatal("export has token")
	}
	if err := s.Import([]byte(`{"version":2}`)); err == nil {
		t.Fatal("version 2 accepted")
	}
	if len(s.Turns()) != 0 {
		t.Fatal("failed import changed the store")
	}
}

func TestCapKeepsNewest(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	big := strings.Repeat("x", 20000)
	for i := 0; i < 100; i++ {
		if err := s.Append(Exchange{User: big, UserQ: QualityRaw, Assistant: big, AssistQ: QualityClean}); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(s.path)
	if len(b) > maxBytes {
		t.Fatalf("size %d", len(b))
	}
	turns := s.Turns()
	if len(turns) == 0 || turns[len(turns)-1].User != big {
		t.Fatal("newest turn dropped")
	}
}

func TestAssembleWindowAndMemoryOff(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	for i := 0; i < 20; i++ {
		_ = s.Append(Exchange{User: "u", UserQ: QualityClean, Assistant: "a", AssistQ: QualityClean})
	}
	ctx := s.Assemble("sys", true, 16)
	if len(ctx.History) != 32 {
		t.Fatalf("history %d", len(ctx.History))
	}
	off := s.Assemble("sys", false, 16)
	if len(off.History) != 0 || off.System != "sys" {
		t.Fatalf("%+v", off)
	}
	if len(s.Turns()) != 20 {
		t.Fatal("memory off deleted turns")
	}
}

func TestTranscribe(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 && r.URL.Path == "/retry" {
			w.WriteHeader(500)
			return
		}
		if r.URL.Path == "/empty" {
			w.Write([]byte(`{"text":""}`))
			return
		}
		if r.URL.Path == "/denied" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"text":"hello"}`))
	}))
	defer srv.Close()
	old := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = old }()

	got, err := Transcribe(context.Background(), []byte("wav"), srv.URL+"/ok", "m", "tok")
	if err != nil || got != "hello" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Transcribe(context.Background(), nil, srv.URL+"/empty", "m", "tok"); err == nil {
		t.Fatal("empty text accepted")
	}
	hits = 0
	got, err = Transcribe(context.Background(), nil, srv.URL+"/retry", "m", "tok")
	if err != nil || got != "hello" || hits != 2 {
		t.Fatalf("retry got %q err %v hits %d", got, err, hits)
	}
	hits = 0
	if _, err := Transcribe(context.Background(), nil, srv.URL+"/denied", "m", "tok"); err == nil || hits != 1 {
		t.Fatalf("401 retried hits %d err %v", hits, err)
	}
}

func TestCleanupFixtures(t *testing.T) {
	if !strings.Contains(CleanupInstruction, "Do not answer") {
		t.Fatal("prompt")
	}
	rows := [][2]string{
		{"um the shop opens at eleven", "The shop opens at eleven."},
		{"my name is uh Micah", "My name is Micah."},
		{"set a timer for 5 minutes no wait ten", "Set a timer for ten minutes."},
		{"what's the weather tomorrow", "What's the weather tomorrow?"},
	}
	for _, row := range rows {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), row[0]) {
				t.Errorf("raw missing %s", row[0])
			}
			if strings.Contains(string(body), `"modalities"`) || strings.Contains(string(body), `"stream"`) {
				t.Error("cleanup sent audio fields")
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + row[1] + `"}}]}`))
		}))
		old := httpClient
		httpClient = srv.Client()
		got, q := Clean(context.Background(), row[0], srv.URL, "m", "t")
		httpClient = old
		srv.Close()
		if q != QualityClean || got != row[1] {
			t.Fatalf("%q %s", got, q)
		}
		s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
		if err := s.Append(Exchange{User: got, UserQ: q, Assistant: "ok", AssistQ: QualityClean}); err != nil {
			t.Fatal(err)
		}
		if s.Turns()[0].User != row[1] || s.Turns()[0].UserQ != QualityClean {
			t.Fatalf("%+v", s.Turns()[0])
		}
	}
}

func TestSummaryGarbageKeepsSince(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	_ = s.Append(Exchange{User: "one", UserQ: QualityClean, Assistant: "a", AssistQ: QualityClean})
	before := s.Since()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"content":"not json"}}]}`))
	}))
	defer srv.Close()
	old := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = old }()
	if _, _, err := Summarize(context.Background(), "old", s.Turns(), srv.URL, "m", "t"); err == nil {
		t.Fatal("garbage accepted")
	}
	if s.Since() != before {
		t.Fatalf("since %d", s.Since())
	}
}

func TestSinkDoesNotWaitForSTT(t *testing.T) {
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-hold
		if strings.Contains(r.URL.Path, "audio") || r.URL.Path == "/stt" {
			w.Write([]byte(`{"text":"hello there"}`))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"Hello there."}}]}`))
	}))
	defer srv.Close()
	old := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = old }()

	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings {
		return Settings{
			Token: "t", MemoryOn: true, CleanupOn: true,
			TranscribeURL: srv.URL + "/stt", TranscribeModel: "whisper",
			CleanupURL: srv.URL + "/clean", CleanupModel: "lite",
		}
	})
	done := make(chan struct{})
	go func() {
		sink.OnReplyStarted([]byte("RIFFwav"), "")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnReplyStarted blocked on the handler")
	}
	close(hold)
	sink.OnReplyFinished("Sure.", true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(s.Turns()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := s.Turns()
	if len(got) != 1 || got[0].User != "Hello there." || got[0].Assistant != "Sure." || got[0].UserQ != QualityClean {
		t.Fatalf("%+v", got)
	}
}

func TestSinkSkipsTranscribeWithoutAudio(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("empty wav was transcribed")
	}))
	defer srv.Close()
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings {
		return Settings{Token: "t", MemoryOn: true, TranscribeURL: srv.URL, TranscribeModel: "whisper"}
	})
	sink.NoteHeard("look up the shop")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("Open at nine.", true)
	got := s.Turns()
	if len(got) != 1 || got[0].User != "look up the shop" || got[0].Assistant != "Open at nine." {
		t.Fatalf("%+v", got)
	}
}

func TestAnswerTextReplacesEmptySpeechTranscript(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	sink.NoteHeard("look up the shop")
	sink.NoteAnswer("The number is 555-0100.")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	got := s.Turns()
	if len(got) != 1 || got[0].User != "look up the shop" || got[0].Assistant != "The number is 555-0100." {
		t.Fatalf("%+v", got)
	}
	if got[0].AssistQ != QualityClean {
		t.Fatalf("quality %s", got[0].AssistQ)
	}
}

func TestFailedPlaybackDropsTheNotedAnswer(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	sink.NoteHeard("look up the shop")
	sink.NoteAnswer("The number is 555-0100.")
	sink.OnReplyFinished("", false)
	sink.NoteHeard("next question")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	got := s.Turns()
	if len(got) != 1 || got[0].User != "next question" || got[0].Assistant != "" {
		t.Fatalf("%+v", got)
	}
}

func TestEmptySpeechTranscriptIsNotTheAnswer(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	sink.NoteHeard("hello")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	got := s.Turns()
	if len(got) != 1 || got[0].Assistant != "" || got[0].AssistQ != QualityMissing {
		t.Fatalf("%+v", got)
	}
}

func stored(t *testing.T, s *Store) File {
	t.Helper()
	b, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	var f File
	if json.Unmarshal(b, &f) != nil {
		t.Fatal("export")
	}
	return f
}

func TestHeardNameIsStoredAndPromoted(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	var got []Fact
	sink.OnFacts = func(facts []Fact) {
		got = append(got, facts...)
	}
	sink.NoteHeard("My name is Micah.")
	sink.NoteAnswer("Hello Micah.")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	facts := stored(t, s).Facts
	if len(facts) != 1 || facts[0].Key != "name" || facts[0].Value != "Micah" {
		t.Fatalf("facts %+v", facts)
	}
	if len(got) != 1 || got[0].Value != "Micah" {
		t.Fatalf("promoted %+v", got)
	}
	if stored(t, s).Summary != "" {
		t.Fatal("one turn summarized")
	}
}

func TestStreamlinedSkipsFacts(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true, Streamlined: true} })
	var n int
	sink.OnFacts = func([]Fact) { n++ }
	sink.NoteHeard("My name is Micah.")
	sink.NoteAnswer("Hello.")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	if facts := stored(t, s).Facts; len(facts) != 0 || n != 0 {
		t.Fatalf("facts %v calls %d", facts, n)
	}
}

func TestSummaryWritesFactsWhenNotStreamlined(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("auth")
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"summary\":\"Talked.\",\"facts\":[{\"key\":\"name\",\"value\":\"Micah\"}]}"}}]}`))
	}))
	defer srv.Close()
	old := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = old }()

	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	for i := 0; i < 9; i++ {
		if err := s.Append(Exchange{User: "hello", UserQ: QualityClean, Assistant: "hi", AssistQ: QualityClean}); err != nil {
			t.Fatal(err)
		}
	}
	sink := NewSink(s, func() Settings {
		return Settings{MemoryOn: true, CleanupURL: srv.URL, CleanupModel: "m", Token: "t"}
	})
	promoted := make(chan []Fact, 1)
	sink.OnFacts = func(facts []Fact) {
		select {
		case promoted <- append([]Fact(nil), facts...):
		default:
		}
	}
	sink.NoteHeard("tenth")
	sink.NoteAnswer("yes")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	var got []Fact
	select {
	case got = <-promoted:
	case <-time.After(2 * time.Second):
		t.Fatal("summary did not promote facts")
	}
	doc := stored(t, s)
	if doc.Summary != "Talked." || s.Since() != 0 {
		t.Fatalf("summary %q since %d", doc.Summary, s.Since())
	}
	facts := doc.Facts
	if len(facts) != 1 || facts[0].Key != "name" || facts[0].Value != "Micah" {
		t.Fatalf("facts %+v", facts)
	}
	if len(got) != 1 || got[0].Value != "Micah" {
		t.Fatalf("promoted %+v", got)
	}
}

func TestTurnLeavingTheWindowIsNotedOnce(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	var notes []string
	sink.OnLeave = func(user, assistant string) error {
		notes = append(notes, TurnNote(user, assistant))
		return nil
	}
	for i := 0; i < RecallTurns; i++ {
		sink.NoteHeard("q" + string(rune('a'+i)))
		sink.NoteAnswer("a" + string(rune('a'+i)))
		sink.OnReplyStarted(nil, "")
		sink.OnReplyFinished("", true)
	}
	if len(notes) != 0 {
		t.Fatalf("early notes %v", notes)
	}
	sink.NoteHeard("q-new")
	sink.NoteAnswer("a-new")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	if len(notes) != 1 || !strings.Contains(notes[0], "qa") || !strings.Contains(notes[0], "aa") {
		t.Fatalf("%v", notes)
	}
	if strings.Contains(notes[0], "\n") || strings.Contains(notes[0], " | ") {
		t.Fatalf("note is not one week line: %q", notes[0])
	}
}

func TestEmptyAnswerDoesNotLeaveANote(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	sink := NewSink(s, func() Settings { return Settings{MemoryOn: true} })
	var notes int
	sink.OnLeave = func(string, string) error {
		notes++
		return nil
	}
	for i := 0; i < RecallTurns; i++ {
		sink.NoteHeard("only heard")
		sink.OnReplyStarted(nil, "")
		sink.OnReplyFinished("", true)
	}
	sink.NoteHeard("next")
	sink.NoteAnswer("saved")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	if notes != 0 {
		t.Fatalf("notes %d", notes)
	}
}

func TestTurnNoteDropsPipesAndEmptyAnswers(t *testing.T) {
	if TurnNote("heard", "") != "" {
		t.Fatal("empty answer")
	}
	got := TurnNote("who | they", "555\n0100")
	if strings.Contains(got, " | ") || strings.Contains(got, "\n") {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(got, "Heard: who / they") || !strings.Contains(got, "Answer: 555 0100") {
		t.Fatalf("%q", got)
	}
}

func TestFactPattern(t *testing.T) {
	f, ok := MatchFact("My name is Micah.", time.Unix(1, 0))
	if !ok || f.Key != "name" || f.Value != "Micah" {
		t.Fatalf("%+v %v", f, ok)
	}
}
