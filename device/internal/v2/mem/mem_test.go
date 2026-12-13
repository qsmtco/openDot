package mem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPromoteReplacesFactAndIgnoresWeekMarker(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	marker := s.WeekFile(now) + ".consolidated"
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.corePath()); !os.IsNotExist(err) {
		t.Fatal("empty promote created CORE.md")
	}
	if err := s.Promote([]Entry{{Date: now, Text: "name: Jason", Core: true}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote([]Entry{{Date: now, Text: "name: Micah", Core: true}, {Date: now, Text: "preference: tea", Core: true}}); err != nil {
		t.Fatal(err)
	}
	core := s.CoreText()
	if !strings.Contains(core, "name: Micah") || strings.Contains(core, "name: Jason") || !strings.Contains(core, "preference: tea") {
		t.Fatalf("core %q", core)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}

func TestAppendSearchAndCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), MaxTok: 20, Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := s.Append("", time.Time{}); err == nil {
		t.Fatal("empty")
	}
	if _, err := s.Append("a\nb", time.Time{}); err == nil {
		t.Fatal("newline")
	}
	if _, err := s.Append("Toolcat needs oil before winter", time.Time{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if _, err := s.Append("the weather was nice", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(context.Background(), "toolcat", 5)
	if err != nil || len(hits) == 0 || !strings.Contains(hits[0].Text, "Toolcat") {
		t.Fatalf("%v %v", hits, err)
	}
	if _, err := s.Search(context.Background(), "  ", 5); err == nil {
		t.Fatal("blank query")
	}
	// Newest-first would put the weather line first. BM25 must not.
	if strings.Contains(hits[0].Text, "weather") {
		t.Fatal("newest won")
	}
	long := strings.Repeat("alpha fact. ", 40)
	if err := s.Promote([]Entry{{Date: now, Text: long, Core: true}}); err != nil {
		t.Fatal(err)
	}
	if Tokens(s.CoreText()) > s.maxTok() {
		t.Fatalf("cap %d", Tokens(s.CoreText()))
	}
}

func TestReplaceDeleteConfirmTargetAndExpire(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	e, err := s.Append("gate code is 1234", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(""); err == nil {
		t.Fatal("blank delete")
	}
	if err := s.Delete("missing"); err == nil {
		t.Fatal("missing")
	}
	found, err := s.Find("gate")
	if err != nil || len(found) != 1 || found[0].ID != e.ID {
		t.Fatalf("%+v %v", found, err)
	}
	if _, err := s.Replace(e.ID, "gate code is 5678"); err != nil {
		t.Fatal(err)
	}
	found, _ = s.Find("1234")
	if len(found) != 0 {
		t.Fatal("old text remained")
	}
	until := now.AddDate(0, 0, -1)
	if _, err := s.Append("trip is over", until); err != nil {
		t.Fatal(err)
	}
	n, err := s.Expire(now)
	if err != nil || n != 1 {
		t.Fatalf("expired %d %v", n, err)
	}
}

func TestVectorBeatsKeywordMiss(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	s.Embed = embedFunc(func(text string) ([]float32, error) {
		if strings.Contains(strings.ToLower(text), "golf") || strings.Contains(strings.ToLower(text), "vehicle") {
			return []float32{1, 0}, nil
		}
		return []float32{0, 1}, nil
	})
	if _, err := s.Append("my golf is in the shop", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("bought milk today", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(context.Background(), "vehicle", 2)
	if err != nil || len(hits) == 0 || !strings.Contains(hits[0].Text, "golf") {
		t.Fatalf("%v %v", hits, err)
	}
}

func TestSearchSeesANoteWrittenAfterTheIndex(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := s.Append("the toolcat needs oil", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Search(context.Background(), "toolcat", 3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("amanda gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(context.Background(), "amanda", 3)
	if err != nil || len(hits) == 0 || !strings.Contains(hits[0].Text, "amanda") {
		t.Fatalf("%v %v", hits, err)
	}
}

func TestSearchEmbedDoesNotHoldTheLock(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := s.Append("the toolcat needs oil", time.Time{}); err != nil {
		t.Fatal(err)
	}
	s.Embed = embedFunc(func(string) ([]float32, error) {
		done := make(chan struct{})
		go func() {
			_, _ = s.Append("a side note about the shop", time.Time{})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("append blocked while embedding")
		}
		return nil, errors.New("offline")
	})
	if _, err := s.Search(context.Background(), "toolcat", 3); err != nil {
		t.Fatal(err)
	}
}

func TestEmbedFailureStillSearches(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), Loc: time.UTC, Now: func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }}
	s.Embed = embedFunc(func(string) ([]float32, error) { return nil, errors.New("offline") })
	if _, err := s.Append("amanda gate", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(context.Background(), "amanda", 3)
	if err != nil || len(hits) != 1 {
		t.Fatalf("%v %v", hits, err)
	}
}

func TestMigrateAndSessionNote(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "memory.json")
	notes := filepath.Join(dir, "notes.md")
	os.WriteFile(legacy, []byte(`{"summary":"old rolling summary","facts":[{"key":"name","value":"Micah"}]}`), 0o600)
	os.WriteFile(notes, []byte("call the vet\n"), 0o600)
	memdir := filepath.Join(dir, "memory")
	core := filepath.Join(dir, "CORE.md")
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if err := Migrate(core, memdir, legacy, notes, filepath.Join(dir, "nope.md"), now); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(core, memdir, legacy, notes, "", now); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(core)
	if !strings.Contains(string(b), "Micah") {
		t.Fatal(string(b))
	}
	if _, err := os.Stat(notes); !os.IsNotExist(err) {
		t.Fatal("notes still live")
	}
	s := &Store{Dir: memdir, CorePath: core, Now: func() time.Time { return now }, Loc: time.UTC}
	if err := s.SessionNote([]string{"talked about the shop", "left the list on the counter"}); err != nil {
		t.Fatal(err)
	}
	week := filepath.Join(memdir, WeekStart(now).Format("2006-01-02")+".md")
	body, _ := os.ReadFile(week)
	if !strings.Contains(string(body), "session:") || strings.Contains(string(body), "raw transcript") {
		t.Fatal(string(body))
	}
	if _, err := os.Stat(filepath.Join(memdir, "transcripts")); !os.IsNotExist(err) {
		t.Fatal("transcript buffer")
	}
}

func TestConsolidateRejectsOverCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 14, 0, 30, 0, 0, time.UTC)
	s := &Store{Dir: dir, CorePath: filepath.Join(dir, "CORE.md"), MaxTok: 30, Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := s.Append("keep this fact about the shop", time.Time{}); err != nil {
		t.Fatal(err)
	}
	note, err := s.Consolidate(now, func(string, string) (string, error) {
		return "not a dated line", nil
	})
	if err != nil || !strings.Contains(note, "rejected") {
		t.Fatalf("%q %v", note, err)
	}
	note, err = s.Consolidate(now, func(string, string) (string, error) {
		return "", errors.New("down")
	})
	if err != nil || !strings.Contains(note, "skipped") {
		t.Fatalf("%q %v", note, err)
	}
}

type embedFunc func(string) ([]float32, error)

func (f embedFunc) Embed(_ context.Context, text string) ([]float32, error) { return f(text) }
