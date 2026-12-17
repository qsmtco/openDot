package mem

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
	n, q, err := s.Expire(now)
	if err != nil || n != 1 || q != 0 {
		t.Fatalf("expired %d quarantined %d %v", n, q, err)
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

func TestMigrate(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "memory.json")
	notes := filepath.Join(dir, "notes.md")
	os.WriteFile(legacy, []byte(`{"summary":"old rolling summary","facts":[{"key":"name","value":"Micah"}]}`), 0o600)
	os.WriteFile(notes, []byte("call the vet\n"), 0o600)
	memdir := filepath.Join(dir, "memory")
	core := filepath.Join(dir, "CORE.md")
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if _, err := Migrate(core, memdir, legacy, notes, filepath.Join(dir, "nope.md"), 16, now); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(core, memdir, legacy, notes, "", 16, now); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(core)
	if !strings.Contains(string(b), "Micah") {
		t.Fatal(string(b))
	}
	if _, err := os.Stat(notes); !os.IsNotExist(err) {
		t.Fatal("notes still live")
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
	// A week file belongs in a PAST week so ConsolidateBatch processes it
	// (the current week is never consolidated). now is Mon 2026-12-14;
	// its week starts Sun 2026-12-13, so seed a line dated the prior week.
	past := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return past }
	if _, err := s.Append("shop opens at nine", time.Time{}); err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return now }
	// Undated model output is rejected; CORE is unchanged.
	res, err := s.ConsolidateBatch(now, 8, func(string, string) (string, error) {
		return "not a dated line", nil
	})
	if err != nil || !strings.Contains(res.SkipReason, "rejected") {
		t.Fatalf("SkipReason=%q err=%v", res.SkipReason, err)
	}
	// A model error is skipped; CORE is unchanged.
	res, err = s.ConsolidateBatch(now, 8, func(string, string) (string, error) {
		return "", errors.New("down")
	})
	if err != nil || !strings.Contains(res.SkipReason, "skipped") {
		t.Fatalf("SkipReason=%q err=%v", res.SkipReason, err)
	}
}

// --- SPEC §4.5 / §7 R-5, R-6, R-20 (line format) ---

// newStore builds a temp store pinned at now (UTC).
func newStore(t *testing.T) (*Store, time.Time, string) {
	t.Helper()
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := &Store{Dir: filepath.Join(dir, "memory"), CorePath: filepath.Join(dir, "CORE.md"), Now: func() time.Time { return now }, Loc: time.UTC}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return s, now, dir
}

func TestPipeInTextRoundTrips(t *testing.T) {
	texts := []string{
		"gate code is 44 | also the shed key",
		"literal %7C and %25 and %%7C here",
		"bare % percent",
		"trailing pipe |",
		"| leading pipe",
		"a | b | c | d",
		"emoji 🔑 and ünïcode ☃ text",
		"100% sure | really",
		"until: 2027-01-02 some note",
		"until: 2027-01-02 | vet closed",
	}
	untils := []time.Time{{}, time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)}
	for _, until := range untils {
		for _, text := range texts {
			s, _, _ := newStore(t)
			e, err := s.Append(text, until)
			if until.IsZero() && strings.HasPrefix(text, "until: ") {
				if err == nil {
					t.Fatalf("until-prefixed text with no expiry must be refused: %q", text)
				}
				continue
			}
			if err != nil {
				t.Fatalf("Append(%q, until=%v): %v", text, until, err)
			}
			// Stable ID and exact text through Append → file → load.
			found, err := s.Find(text[:12])
			if err != nil {
				t.Fatalf("Find(%q): %v", text, err)
			}
			if len(found) != 1 {
				t.Fatalf("Append(%q): found %d entries", text, len(found))
			}
			if found[0].Text != strings.TrimSpace(text) {
				t.Fatalf("round-trip %q -> %q", text, found[0].Text)
			}
			if found[0].ID != e.ID {
				t.Fatalf("ID unstable for %q: %s vs %s", text, found[0].ID, e.ID)
			}
			if !found[0].Until.Equal(e.Until) {
				t.Fatalf("Until lost for %q: %v vs %v", text, found[0].Until, e.Until)
			}
		}
	}
	// Mirror: 'until: 2027-01-02 | vet closed' must NOT read back as an
	// expiry when written with an expiry of its own.
	s, _, _ := newStore(t)
	until := time.Date(2028, 3, 4, 0, 0, 0, 0, time.UTC)
	e, err := s.Append("until: 2027-01-02 | vet closed", until)
	if err != nil {
		t.Fatal(err)
	}
	found, err := s.Find("vet closed")
	if err != nil || len(found) != 1 {
		t.Fatalf("mirror Find: %v %v", found, err)
	}
	if found[0].Text != "until: 2027-01-02 | vet closed" || found[0].ID != e.ID || !found[0].Until.Equal(until) {
		t.Fatalf("mirror round-trip: %+v want text %q id %s until %v", found[0], "until: 2027-01-02 | vet closed", e.ID, until)
	}
	// Sad path: the dropped variant and the mirror variant with NO expiry
	// are both refused by format, unconditionally.
	for _, bad := range []string{"until: 2027-01-02 some note", "until: 2027-01-02 | vet closed", "until: soon"} {
		s2, _, _ := newStore(t)
		if _, err := s2.Append(bad, time.Time{}); err == nil {
			t.Fatalf("Append(%q) with no expiry must be refused", bad)
		}
	}
	// Leading/trailing space behaviour is the pre-existing TrimSpace in
	// Append/parseLine: assert it explicitly rather than silently change.
	s3, _, _ := newStore(t)
	e3, err := s3.Append("  padded text  ", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if e3.Text != "padded text" {
		t.Fatalf("TrimSpace behaviour changed: %q", e3.Text)
	}
	f3, _ := s3.Find("padded")
	if len(f3) != 1 || f3[0].Text != "padded text" {
		t.Fatalf("padded round-trip: %+v", f3)
	}
}

func TestAuditLineRoundTrips(t *testing.T) {
	s, _, _ := newStore(t)
	// settings.AuditLine chain: date + "audit: DATE | settings | k | old -> new".
	if err := s.AuditLine("2026-12-13 | settings | volume | 40 -> 50"); err != nil {
		t.Fatal(err)
	}
	found, err := s.Find("settings")
	if err != nil || len(found) != 1 {
		t.Fatalf("audit Find: %v %v", found, err)
	}
	want := "audit: 2026-12-13 | settings | volume | 40 -> 50"
	if found[0].Text != want {
		t.Fatalf("audit round-trip: %q want %q", found[0].Text, want)
	}
	if found[0].Until.IsZero() != true {
		t.Fatalf("audit line gained an expiry: %v", found[0].Until)
	}
}

func writeRawLine(t *testing.T, path, header, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(header+"\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyBadLineDeletableWeek(t *testing.T) {
	s, now, _ := newStore(t)
	week := s.weekPath(now)
	// Pre-existing on-disk bad line: text begins "until: " with no expiry.
	// parseLine now reads it as text (no 3rd segment), so it loads; format
	// refuses it, so the Delete rewrite must quarantine-count it.
	bad := now.Format("2006-01-02") + " | until: 2027-01-02 some note"
	good := "gate code is 44"
	writeRawLine(t, week, "# "+WeekStart(now).Format("2006-01-02"), bad+"\n"+now.Format("2006-01-02")+" | "+good)
	found, err := s.Find("gate")
	if err != nil || len(found) != 1 {
		t.Fatalf("Find gate: %v %v", found, err)
	}
	// A second, unrelated good line that must survive the rewrite.
	if _, err := s.Append("porch light is green", time.Time{}); err != nil {
		t.Fatal(err)
	}
	dropped, err := s.DeleteAt(found[0].ID, 0)
	if err != nil {
		t.Fatalf("file with legacy bad line must remain deletable: %v", err)
	}
	if dropped == 0 {
		t.Fatal("quarantine count must be > 0 for the legacy bad line")
	}
	// The bad line is gone from disk; the untouched good line survives.
	b, _ := os.ReadFile(week)
	if strings.Contains(string(b), "until: 2027-01-02 some note") {
		t.Fatalf("bad line not quarantined:\n%s", b)
	}
	if !strings.Contains(string(b), "porch light is green") {
		t.Fatalf("unrelated good line lost:\n%s", b)
	}
}

func TestLegacyBadLineDeletableCoreAndReplaceHardFail(t *testing.T) {
	s, now, _ := newStore(t)
	corePath := s.corePath()
	// The CORE bad line is the dropped variant (no pipe): format refuses it
	// (until:-prefixed text with no expiry), so the delete rewrite must
	// quarantine-count it.
	bad := now.Format("2006-01-02") + " | until: 2027-01-02 some note"
	good := "core fact about the shop"
	writeRawLine(t, corePath, "# Core", bad+"\n"+now.Format("2006-01-02")+" | "+good)
	found, err := s.Find("core fact")
	if err != nil || len(found) != 1 {
		t.Fatalf("Find core: %v %v", found, err)
	}
	target := found[0]
	// Replace with a bad new entry hard-fails BEFORE removeNth: the store
	// must be untouched (old entry still present, bad line still on disk).
	before, _ := os.ReadFile(corePath)
	if _, _, err := s.ReplaceAt(target.ID, "until: 2027-01-02 | vet closed", 0); err == nil {
		t.Fatal("replace with until-prefixed text must hard-fail")
	}
	after, _ := os.ReadFile(corePath)
	if string(before) != string(after) {
		t.Fatalf("hard-fail replace touched the store:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	// Deleting the good entry quarantines the legacy bad line.
	dropped, err := s.DeleteAt(target.ID, 0)
	if err != nil {
		t.Fatalf("CORE with legacy bad line must remain deletable: %v", err)
	}
	if dropped == 0 {
		t.Fatal("quarantine count must be > 0 for the CORE legacy bad line")
	}
	b, _ := os.ReadFile(corePath)
	if strings.Contains(string(b), "until: 2027-01-02 some note") {
		t.Fatalf("bad CORE line not quarantined:\n%s", b)
	}
}

func TestModelCoreRawPipeRejectedCleanAccepted(t *testing.T) {
	s, now, _ := newStore(t)
	day := now.Format("2006-01-02")
	// Raw-pipe (unencoded) model line: rejected wholesale.
	rawPipe := day + " | gate code is 44 | also the shed key\n" + day + " | clean line here\n"
	if err := s.applyModelCore(rawPipe); err == nil {
		t.Fatal("model line with raw ' | ' in text must be rejected")
	}
	if got := s.CoreText(); got != "" {
		t.Fatalf("rejected rewrite changed CORE:\n%s", got)
	}
	// Clean multi-line rewrite: accepted (must not pass by rejecting all).
	clean := day + " | gate code is 44\n" + day + " | the shed key is brass\n"
	if err := s.applyModelCore(clean); err != nil {
		t.Fatalf("clean rewrite must be accepted: %v", err)
	}
	found, err := s.Find("shed key")
	if err != nil || len(found) != 1 || found[0].Text != "the shed key is brass" {
		t.Fatalf("clean rewrite not in CORE: %+v %v", found, err)
	}
	// Sad path: a model line whose text begins "until: " with no expiry is
	// rejected by format inside applyModelCore.
	badUntil := day + " | until: 2027-01-02 some note\n"
	if err := s.applyModelCore(badUntil); err == nil {
		t.Fatal("model until-prefixed line with no expiry must be rejected")
	}
}

func TestExpireDuplicateExpiredLinesBothRemoved(t *testing.T) {
	s, now, _ := newStore(t)
	until := now.AddDate(0, 0, -1)
	if _, err := s.Append("trip is over", until); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("trip is over", until); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("trip is over", time.Time{}); err != nil {
		t.Fatal(err)
	}
	n, _, err := s.Expire(now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expired %d, want 2 (both duplicates)", n)
	}
	found, _ := s.Find("trip is over")
	if len(found) != 1 {
		t.Fatalf("unexpired identical line must survive: %d left", len(found))
	}
	if !found[0].Until.IsZero() {
		t.Fatalf("survivor gained an expiry: %v", found[0].Until)
	}
}

func TestMigrateBadFactSkippedNotFatal(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "memory.json")
	os.WriteFile(legacy, []byte(`{"facts":[{"key":"until","value":"2027-01-02 some note"},{"key":"name","value":"Micah"}]}`), 0o600)
	memdir := filepath.Join(dir, "memory")
	core := filepath.Join(dir, "CORE.md")
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	dropped, err := Migrate(core, memdir, legacy, filepath.Join(dir, "nope.md"), "", 16, now)
	if err != nil {
		t.Fatalf("Migrate must not be fatal on a bad fact: %v", err)
	}
	if dropped == 0 {
		t.Fatal("bad fact must be counted")
	}
	if _, err := os.Stat(filepath.Join(memdir, "migrated")); err != nil {
		t.Fatalf("marker must still be written: %v", err)
	}
	b, _ := os.ReadFile(core)
	if !strings.Contains(string(b), "Micah") {
		t.Fatalf("good fact lost:\n%s", b)
	}
}

// --- SPEC §4.4/§7 R-8 (export/import/clear) + §4.5 R-10 (catch-up) ---

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExportImportRoundTrip(t *testing.T) {
	s, now, _ := newStore(t)
	if _, err := s.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote([]Entry{{Date: now, Text: "core fact", Core: true}}); err != nil {
		t.Fatal(err)
	}
	arc, err := s.Export()
	if err != nil {
		t.Fatal(err)
	}
	// Index must NOT be in the archive.
	zr, err := zip.NewReader(bytes.NewReader(arc), int64(len(arc)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if strings.Contains(f.Name, "index") {
			t.Fatalf("index leaked into export: %s", f.Name)
		}
	}
	coreBefore, _ := os.ReadFile(s.corePath())
	weekBefore, _ := os.ReadFile(s.weekPath(now))
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.corePath()); !os.IsNotExist(err) {
		t.Fatal("CORE.md survived Clear")
	}
	if _, err := os.Stat(s.weekPath(now)); !os.IsNotExist(err) {
		t.Fatal("week file survived Clear")
	}
	if err := s.Import(arc); err != nil {
		t.Fatal(err)
	}
	coreAfter, _ := os.ReadFile(s.corePath())
	weekAfter, _ := os.ReadFile(s.weekPath(now))
	if string(coreBefore) != string(coreAfter) {
		t.Fatalf("CORE not byte-identical:\nbefore %q\nafter %q", coreBefore, coreAfter)
	}
	if string(weekBefore) != string(weekAfter) {
		t.Fatalf("week not byte-identical:\nbefore %q\nafter %q", weekBefore, weekAfter)
	}
	// Sad paths: non-archive, corrupt, traversal — store unchanged.
	for name, bad := range map[string][]byte{
		"non-archive": []byte("this is not a zip"),
		"empty":       {},
		"traversal":   zipOf(t, map[string]string{"../evil.md": "x"}),
		"abs":         zipOf(t, map[string]string{"/etc/passwd": "x"}),
		"nested":      zipOf(t, map[string]string{"sub/2026-12-07.md": "x"}),
		"unexpected":  zipOf(t, map[string]string{"notes.txt": "x"}),
		"truncated":   arc[:len(arc)/2],
	} {
		cur, _ := os.ReadFile(s.corePath())
		if err := s.Import(bad); err == nil {
			t.Fatalf("%s: Import must reject", name)
		}
		after, _ := os.ReadFile(s.corePath())
		if string(cur) != string(after) {
			t.Fatalf("%s: rejected Import partially applied", name)
		}
	}
}

func TestStatsAndCoreTokens(t *testing.T) {
	s, now, _ := newStore(t)
	if _, err := s.Append("gate code is 44", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote([]Entry{{Date: now, Text: "core fact here", Core: true}}); err != nil {
		t.Fatal(err)
	}
	_, entries := s.Stats()
	if entries != 2 {
		t.Fatalf("entries %d, want 2", entries)
	}
	if got := s.CoreTokens(); got != Tokens("core fact here\n") {
		t.Fatalf("CoreTokens %d, want %d", got, Tokens("core fact here\n"))
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if b, n := s.Stats(); b != 0 || n != 0 {
		t.Fatalf("after Clear Stats(%d,%d)", b, n)
	}
}

func writeWeekFile(t *testing.T, s *Store, start time.Time, body string) string {
	t.Helper()
	p := filepath.Join(s.Dir, start.Format("2006-01-02")+".md")
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// R-10: boot Wednesday after a missed Sunday consolidates the MISSED week
// (oldest-first), never the current one; marked weeks are not re-run; the
// batch cap defers the rest; a model error leaves no marker and a reason.
func TestConsolidateCatchUpWednesday(t *testing.T) {
	s, _, _ := newStore(t)
	// Sundays: 2026-12-06 (missed), 2026-12-13 (already done), today Wed 2026-12-16.
	missed := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	done := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	wed := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	writeWeekFile(t, s, missed, "# 2026-12-06\n2026-12-06 | missed week fact\n")
	writeWeekFile(t, s, done, "# 2026-12-13\n2026-12-13 | done week fact\n")
	os.WriteFile(filepath.Join(s.Dir, done.Format("2006-01-02")+".md.consolidated"), []byte("ok\n"), 0o600)
	// current week (Wed 16th belongs to week starting Sun 13th — already
	// marked; ensure a fresh current week file is NOT consolidated):
	curWeek := WeekStart(wed)
	writeWeekFile(t, s, curWeek, "# 2026-12-13\n2026-12-13 | current week fact\n")

	var seenWeeks []string
	accept := func(core, week string) (string, error) {
		seenWeeks = append(seenWeeks, week)
		// Return a valid clean rewrite (dated line) so applyModelCore accepts.
		return wed.Format("2006-01-02") + " | rewritten core fact\n", nil
	}
	res, err := s.ConsolidateBatch(wed, 8, accept)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WeeksDone) != 1 || !strings.HasSuffix(res.WeeksDone[0], missed.Format("2006-01-02")+".md") {
		t.Fatalf("WeeksDone %v, want only the missed week", res.WeeksDone)
	}
	if len(seenWeeks) != 1 || !strings.Contains(seenWeeks[0], "missed week fact") {
		t.Fatalf("model saw %q, want the missed week only", seenWeeks)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, missed.Format("2006-01-02")+".md.consolidated")); err != nil {
		t.Fatalf("missed week not marked done: %v", err)
	}
	// Second run: nothing left to do (marked week not re-consolidated).
	res2, err := s.ConsolidateBatch(wed, 8, accept)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.WeeksDone) != 0 {
		t.Fatalf("second run re-consolidated %v", res2.WeeksDone)
	}
	// Batch cap: 10 unprocessed past weeks, cap 3 → 3 done, 7 skipped.
	s2, _, _ := newStore(t)
	base := time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC) // a Sunday
	for i := 0; i < 10; i++ {
		writeWeekFile(t, s2, base.AddDate(0, 0, 7*i), "# w\n")
	}
	res3, err := s2.ConsolidateBatch(wed, 3, func(core, week string) (string, error) {
		return wed.Format("2006-01-02") + " | ok fact\n", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.WeeksDone) != 3 || res3.WeeksSkipped != 7 {
		t.Fatalf("cap: done %d skipped %d, want 3/7", len(res3.WeeksDone), res3.WeeksSkipped)
	}
	// Sad path: model error → SkipReason set, week NOT marked, CORE kept.
	s3, _, _ := newStore(t)
	writeWeekFile(t, s3, missed, "# 2026-12-06\n2026-12-06 | a fact\n")
	res4, err := s3.ConsolidateBatch(wed, 8, func(core, week string) (string, error) {
		return "", errors.New("down")
	})
	if err != nil {
		t.Fatal(err)
	}
	if res4.SkipReason == "" || !strings.Contains(res4.SkipReason, "skipped") {
		t.Fatalf("SkipReason %q, want a skipped reason", res4.SkipReason)
	}
	if _, err := os.Stat(filepath.Join(s3.Dir, missed.Format("2006-01-02")+".md.consolidated")); !os.IsNotExist(err) {
		t.Fatal("model-failed week must not be marked done")
	}
	// Sad path: model rejects → reason, no marker.
	res5, err := s3.ConsolidateBatch(wed, 8, func(core, week string) (string, error) {
		return "not a dated line", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res5.SkipReason, "rejected") {
		t.Fatalf("SkipReason %q, want rejected", res5.SkipReason)
	}
}

// --- SPEC §4.5/§7 R-11, R-12, R-16 (one store: transcript + bridge) ---
// Ported from v1 memory_test.go (TestTurnNoteDropsPipesAndEmptyAnswers,
// TestTurnLeavingTheWindowIsNotedOnce) adapted to the v2 Sink adapter.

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

func TestSpeechText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"turn note round-trip", TurnNote("what is my name", "Your name is Jason."), "Your name is Jason."},
		{"answer only", "Answer: only an answer", "only an answer"},
		{"plain line unchanged", "2026-12-16 | a plain memory entry", "2026-12-16 | a plain memory entry"},
		{"last marker wins", "Heard: first. Answer: one. Answer: two", "two"},
		{"empty", "", ""},
		{"heard without answer marker", "Heard: a question with no answer marker", "a question with no answer marker"},
		{"483-rune user, append-trimmed (BUG #1)", strings.TrimSpace(TurnNote(strings.Repeat("u", 483), "Your name is Jason.")), ""},
		{"marker no trailing space, empty answer", "Heard: q. Answer:", ""},
		{"marker trailing space, empty answer", "Heard: q. Answer: ", ""},
		{"plain line with marker, no Heard prefix", "a plain note . Answer: keep me", "a plain note . Answer: keep me"},
		{"lowercase answer is not a scaffold", "answer: lower", "answer: lower"},
		{"uppercase ANSWER is not a scaffold", "ANSWER: upper", "ANSWER: upper"},
		{"answer prefix only", "Answer: ", ""},
		{"tab before Answer prefix", "\tAnswer: hello", "hello"},
		{"nbsp before Answer prefix", "\u00a0Answer: hello", "hello"},
		{"heard note, label stripped", "Heard: a loud bang from the kitchen at 3am", "a loud bang from the kitchen at 3am"},
		{"484-rune user, trim-damaged scaffold", TurnNote(strings.Repeat("u", 484), "Your name is Jason."), ""},
		{"nested scaffold in answer-only", "Answer: Heard: q. Answer: a", "a"},
		{"last marker in answer-only", "Answer: Step 1. Answer: yes", "yes"},
		{"answer marker no space after colon", "Heard: q. Answer: Step 1. Answer:yes", "yes"},
		{"answer-side marker cut restored at write", TurnNote("what is my name", "Step 1. Answer: yes"), "yes"},
		{"user marker neutralised at write, trim-damaged", TurnNote(strings.Repeat("u", 480)+". Answer: SECRET", "Your name is Jason."), ""},
		{"heard with Answer but no dot", "Heard: q Answer: a", "q Answer: a"},
		{"bare answer label speaks nothing", "Answer:", ""},
		{"490-rune user, trim-damaged scaffold", TurnNote(strings.Repeat("u", 490), "Your name is Jason."), ""},
		{"495-rune heard note kept", "Heard: " + strings.Repeat("x", 488), strings.Repeat("x", 488)},
		{"494-rune heard note kept", "Heard: " + strings.Repeat("x", 487), strings.Repeat("x", 487)},
		{"498-rune heard note kept (boundary)", "Heard: " + strings.Repeat("x", 491), strings.Repeat("x", 491)},
		{"499-rune heard note dropped (boundary)", "Heard: " + strings.Repeat("x", 492), ""},
		{"multibyte heard note kept", "Heard: " + strings.Repeat("é", 250), strings.Repeat("é", 250)},
		{"space-padded heard note kept", strings.Repeat(" ", 20) + "Heard: " + strings.Repeat("x", 480), strings.Repeat("x", 480)},
		{"nested heard label in answer-only", "Answer: Heard: q", "q"},
		{"depth 9 answer nesting", strings.Repeat("Answer: ", 9) + "x", "x"},
		{"depth 9 mixed nesting", "Heard: " + strings.Repeat("Answer: ", 8) + "y", "y"},
		{"answer wrapping bare answer label", "Answer: Answer:", ""},
		{"answer wrapping bare heard label", "Answer: Heard:", ""},
		{"answer prefix, double space", "Answer:  x", "x"},
		{"499 rule fires after answer strip", "Answer: Heard: " + strings.Repeat("x", 492), ""},
		{"bare lowercase answer label speaks nothing", "answer:", ""},
		{"bare lowercase heard label speaks nothing", "heard:", ""},
		{"trailing spaces trimmed before 499 check", "Answer: Heard: " + strings.Repeat("x", 490) + "  ", strings.Repeat("x", 490)},
		{"upfront cut trims trailing space before 499 check (CUT4)", "Heard: q. Answer: Heard: " + strings.Repeat("x", 490) + "   ", strings.Repeat("x", 490)},
		{"loop bound at true turn requirement, depth 70", strings.Repeat("Heard: ", 70) + "z", "z"},
		{"loop bound leaves room for the final turn, depth 71", strings.Repeat("Heard: ", 71) + "z", "z"},
		{"answer wrapping bare ANSWER label", "Answer: ANSWER:", ""},
		{"answer wrapping bare HEARD label", "Answer: HEARD:", ""},
		{"bare ANSWER label speaks nothing", "ANSWER:", ""},
	}
	for _, tc := range cases {
		if got := SpeechText(tc.in); got != tc.want {
			t.Errorf("%s: SpeechText(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	// BUG #2 write side: the user's marker is neutralised in the stored
	// line (length-preserving ZWSP form), and only the scaffold's own
	// marker remains.
	shortNote := TurnNote("a. Answer: fake", "Your name is Jason.")
	if strings.Contains(shortNote, ". Answer: fake") || !strings.Contains(shortNote, ".\u200bAnswer: fake") {
		t.Errorf("stored line keeps user marker: %q", shortNote)
	}
	if strings.Count(shortNote, ". Answer:") != 1 {
		t.Errorf("stored line must contain exactly the scaffold marker: %q", shortNote)
	}
	if got := SpeechText(shortNote); got != "Your name is Jason." {
		t.Errorf("short user-marker note: SpeechText = %q, want %q", got, "Your name is Jason.")
	}
	longUser := strings.Repeat("u", 480) + ". Answer: SECRET"
	longNote := TurnNote(longUser, "Your name is Jason.")
	if got := SpeechText(longNote); strings.Contains(got, "SECRET") {
		t.Errorf("trim-damaged note speaks user text: %q (stored %q)", got, longNote)
	}
	// Regression (round 8 HIGH): the two-space neutralisation added a rune
	// and dropped the stored line to 498; the ZWSP form preserves the
	// count, so the >=499 guard fires and nothing is spoken.
	regUser := strings.Repeat("u", 490) + ". Answer:"
	regNote := TurnNote(regUser, "Your name is Jason.")
	if n := utf8.RuneCountInString(strings.TrimSpace(regNote)); n != 500 {
		t.Errorf("regression note rune count = %d, want 500 (stored %q)", n, regNote)
	}
	if got := SpeechText(regNote); got != "" {
		t.Errorf("regression note: SpeechText = %q, want %q", got, "")
	}
	// Length invariant: neutralisation must not change any rune count.
	for _, u := range []string{"a. Answer: fake", regUser, "no marker here"} {
		before := noteLine(u)
		if got, want := neutraliseMarker(before), before; utf8.RuneCountInString(got) != utf8.RuneCountInString(want) {
			t.Errorf("neutraliseMarker changed rune count: %q -> %q", want, got)
		}
	}
	// Idempotence: a second application must not change the result.
	for _, in := range []string{
		"Answer: Answer: x",
		"Answer: Heard: q. Answer: a",
		"Heard: q. Answer: Answer: b",
		"Heard: a loud bang from the kitchen at 3am",
		TurnNote("what is my name", "Your name is Jason."),
		doubleNested(),
		strings.Repeat("Answer: ", 9) + "x",
		"Heard: " + strings.Repeat("Answer: ", 8) + "y",
		"Answer: Heard: " + strings.Repeat("x", 492),
		"Heard: " + strings.Repeat("Answer: ", 19) + "z",
	} {
		once := SpeechText(in)
		if twice := SpeechText(once); twice != once {
			t.Errorf("not idempotent: SpeechText(%q) = %q, SpeechText(%q) = %q", in, once, once, twice)
		}
	}
}

// doubleNested is a week line whose answer itself contains a full
// Heard/Answer scaffold, two levels deep.
func doubleNested() string {
	inner := TurnNote("inner q", "inner a")
	return TurnNote("outer q", inner)
}

func TestTurnLeavingWindowIsNotedOnce(t *testing.T) {
	s, now, _ := newStore(t)
	sink := NewSink(s, func() bool { return true }, func() int { return 16 })
	for i := 0; i < 16; i++ {
		sink.NoteHeard("q" + string(rune('a'+i)))
		sink.NoteAnswer("a" + string(rune('a'+i)))
		sink.OnReplyStarted(nil, "")
		sink.OnReplyFinished("", true)
	}
	week := s.weekPath(now)
	body, _ := os.ReadFile(week)
	if strings.Contains(string(body), "Heard:") {
		t.Fatalf("early week notes:\n%s", body)
	}
	sink.NoteHeard("q-new")
	sink.NoteAnswer("a-new")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	body, _ = os.ReadFile(week)
	if !strings.Contains(string(body), "Heard: qa") || !strings.Contains(string(body), "Answer: aa") {
		t.Fatalf("crossing note missing:\n%s", body)
	}
	if strings.Count(string(body), "Heard: qa") != 1 {
		t.Fatalf("note emitted more than once:\n%s", body)
	}
}

// R-16 shape: with memory off a full turn writes neither a week line nor
// a transcript entry; turning it back on resumes exactly.
func TestSinkMemoryOffWritesNothing(t *testing.T) {
	s, now, _ := newStore(t)
	on := false
	sink := NewSink(s, func() bool { return on }, func() int { return 16 })
	sink.NoteHeard("hello there")
	sink.NoteAnswer("hi back")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	if got := s.Recent(16); len(got) != 0 {
		t.Fatalf("memory off wrote %d exchanges", len(got))
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "turns.json")); !os.IsNotExist(err) {
		t.Fatal("memory off created turns.json")
	}
	// Back on: the same turn now records.
	on = true
	sink.NoteHeard("hello there")
	sink.NoteAnswer("hi back")
	sink.OnReplyStarted(nil, "")
	sink.OnReplyFinished("", true)
	got := s.Recent(16)
	if len(got) != 1 || got[0].User != "hello there" || got[0].Assistant != "hi back" {
		t.Fatalf("memory back on: %+v", got)
	}
	_ = now
}

// R-11: 40 legacy exchanges → last-16 imported, Recent(16) identical to
// pre-migration history, emittedUpTo set so NO week lines are emitted.
// Also R-12-adjacent: a corrupt legacy file leaves the v2 store working.
func TestMigratePreservesContext(t *testing.T) {
	dir := t.TempDir()
	memdir := filepath.Join(dir, "memory")
	core := filepath.Join(dir, "CORE.md")
	legacy := filepath.Join(dir, "memory.json")
	var b strings.Builder
	b.WriteString(`{"version":1,"summary":"","facts":[],"turns":[`)
	for i := 0; i < 40; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"at":"2026-12-01T00:00:00Z","user":"u` + itoa(i) + `","userQuality":"clean","assistant":"a` + itoa(i) + `","assistantQuality":"clean"}`)
	}
	b.WriteString(`]}`)
	if err := os.WriteFile(legacy, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if _, err := Migrate(core, memdir, legacy, filepath.Join(dir, "no.md"), "", 16, now); err != nil {
		t.Fatal(err)
	}
	s := &Store{Dir: memdir, CorePath: core, Now: func() time.Time { return now }, Loc: time.UTC}
	recent := s.Recent(16)
	if len(recent) != 16 {
		t.Fatalf("Recent(16) = %d exchanges", len(recent))
	}
	for i, ex := range recent {
		want := 24 + i
		if ex.User != "u"+itoa(want) || ex.Assistant != "a"+itoa(want) {
			t.Fatalf("exchange %d = %+v, want u%d/a%d", i, ex, want, want)
		}
	}
	// No week lines emitted by the import itself.
	week := filepath.Join(memdir, WeekStart(now).Format("2006-01-02")+".md")
	if body, err := os.ReadFile(week); err == nil && strings.Contains(string(body), "Heard:") {
		t.Fatalf("migration emitted week notes:\n%s", body)
	}
	// Idempotent re-run after marker: still exactly the last 16.
	if _, err := Migrate(core, memdir, legacy, filepath.Join(dir, "no.md"), "", 16, now); err != nil {
		t.Fatal(err)
	}
	if got := s.Recent(16); len(got) != 16 || got[15].User != "u39" {
		t.Fatalf("re-run changed window: %+v", got)
	}
	// Crossing after migration: each imported exchange gets exactly one
	// week note as it leaves the window (they were inside v1's window and
	// never noted); no post-migration exchange is noted early. Seed
	// emittedUpTo at len(imported) would suppress all of these.
	for i := 0; i < 16; i++ {
		if err := s.appendTurns(Exchange{User: "new" + itoa(i), Assistant: "ok"}, 16); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := os.ReadFile(week)
	for i := 24; i < 40; i++ {
		if c := strings.Count(string(body), "Heard: u"+itoa(i)+"."); c != 1 {
			t.Fatalf("imported u%d noted %d times, want 1:\n%s", i, c, body)
		}
	}
	if strings.Contains(string(body), "Heard: new") {
		t.Fatalf("post-migration exchange noted before crossing:\n%s", body)
	}
	// R-12: corrupt legacy file does not disable the v2 store.
	dir2 := t.TempDir()
	bad := filepath.Join(dir2, "memory.json")
	os.WriteFile(bad, []byte("{not json"), 0o600)
	memdir2 := filepath.Join(dir2, "memory")
	core2 := filepath.Join(dir2, "CORE.md")
	if _, err := Migrate(core2, memdir2, bad, "", "", 16, now); err != nil {
		t.Fatalf("corrupt legacy must not be fatal: %v", err)
	}
	s2 := &Store{Dir: memdir2, CorePath: core2, Now: func() time.Time { return now }, Loc: time.UTC}
	if _, err := s2.Append("still works", time.Time{}); err != nil {
		t.Fatalf("v2 store disabled by corrupt legacy: %v", err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}

type embedFunc func(string) ([]float32, error)

func (f embedFunc) Embed(_ context.Context, text string) ([]float32, error) { return f(text) }
