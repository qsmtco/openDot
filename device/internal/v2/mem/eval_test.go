package mem

import (
	"context"
	"fmt"
	gofmt "go/format"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// R-13 recall eval (SPEC §7): offline, deterministic, no network.
//
// Scorer: BM25-only (nil Embedder). Justification: Search's vector leg
// requires a saved Vec in the index; with a nil embedder no Vec exists,
// so scoring is pure BM25 + recency decay — no randomness, no network,
// no map-order dependence in scores (hits sort by score, then date, then
// load order for full ties — deterministic today; a load-order change
// shifts baselines rather than failing, so recapture then). A hash-stub
// embedder would exercise the 0.3/0.7 mixing, but its vectors are
// arbitrary; BM25-only is the honest baseline the relevance floor
// (Phase 2) will be measured against.
//
// Corpus: ~200 entries generated with a fixed seed into a temp store
// (CORE + week files), clock pinned. Questions are grouped by the five
// LongMemEval abilities — as a REGRESSION TRIPWIRE, not a capability
// measure: temporal and knowledge-update share a query shape here
// (topic [+ a dead 'latest' token], relevant = newest entry), so their
// baselines coincide; the harness detects scoring regressions, it does
// not certify five-ability fidelity. recall@5 / precision@5 per ability
// are asserted at-or-above the recorded baselines below. Run with
// EVAL_UPDATE=1 to rewrite the baseline constants from the measured
// values (capture once, then re-run clean; the supervisor owns the
// capture).
//
// Abstention is MEASURED, not asserted: Search's only filter is
// score <= 0, so unanswerable questions routinely return hits today.
// The failure rate is logged every run and expected to be high until
// the Phase 2 relevance floor lands; the test asserts only that the
// measurement is produced (rate in [0,1]).

type ability string

const (
	abilityExtraction  ability = "extraction"
	abilityMultiSess   ability = "multi-session"
	abilityTemporal    ability = "temporal"
	abilityKnowledgeUp ability = "knowledge-update"
	abilityAbstention  ability = "abstention"
)

// Recorded baselines. TODO(supervisor): run `EVAL_UPDATE=1 go test
// ./internal/v2/mem/ -run TestRecallEvalBaseline` once to capture the
// real numbers, then re-run clean. Until then these are 0 (any measured
// value passes) — the harness still logs every ability's numbers.
var evalBaselines = map[ability]struct{ Recall, Precision float64 }{
	abilityExtraction:  {Recall: 0.3759, Precision: 1.0000},
	abilityMultiSess:   {Recall: 0.1713, Precision: 1.0000},
	abilityTemporal:    {Recall: 0.7500, Precision: 0.1500},
	abilityKnowledgeUp: {Recall: 0.7500, Precision: 0.1500},
}

// evalEntry is one corpus entry with the ability it feeds.
type evalEntry struct {
	Date  time.Time
	Text  string
	Core  bool
	Topic string // unique-ish topic word for question construction
}

// evalQuestion: relevant is the set of corpus texts that answer it.
type evalQuestion struct {
	Ability  ability
	Query    string
	Relevant []string // exact entry texts
	Unanswer bool     // abstention: no relevant entries exist
}

// buildCorpus generates ~200 deterministic entries across CORE and
// several week files. Seed is fixed; vocabulary is drawn from fixed
// word lists so BM25 behaviour is stable run-to-run.
func buildCorpus() []evalEntry {
	rng := rand.New(rand.NewSource(42))
	places := []string{"amanda gate", "shed key", "toolcat oil", "vet appointment", "biscuits recipe", "lamp switch", "roof leak", "library card", "bike chain", "garden hose", "front door", "kitchen tap"}
	verbs := []string{"needs", "is", "was", "has", "belongs to", "lives by", "costs", "opens at"}
	details := []string{"the brass one", "before winter", "on tuesdays", "under the mat", "at noon sharp", "after the rain", "near the stairs", "in the blue box"}
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	var entries []evalEntry
	for i := 0; i < 200; i++ {
		topic := places[rng.Intn(len(places))]
		text := fmt.Sprintf("%s %s %s %d", topic, verbs[rng.Intn(len(verbs))], details[rng.Intn(len(details))], i)
		day := now.AddDate(0, 0, -rng.Intn(60))
		entries = append(entries, evalEntry{Date: day, Text: text, Core: i%5 == 0, Topic: topic})
	}
	return entries
}

// buildQuestions constructs ~40 questions with known relevant sets.
// Extraction: single-fact lookup by topic. Multi-session: two facts
// sharing a topic across sessions. Temporal: topic + date-word query.
// Knowledge-update: the newest fact on a topic supersedes older ones
// (relevant = latest by date). Abstention: topics absent from corpus.
func buildQuestions(entries []evalEntry) []evalQuestion {
	byTopic := map[string][]evalEntry{}
	for _, e := range entries {
		byTopic[e.Topic] = append(byTopic[e.Topic], e)
	}
	// Deterministic topic order.
	topics := make([]string, 0, len(byTopic))
	for t := range byTopic {
		topics = append(topics, t)
	}
	sort.Strings(topics)

	var qs []evalQuestion
	// Extraction (8): query a topic + its distinctive detail word.
	for i := 0; i < 8 && i < len(topics); i++ {
		t := topics[i]
		es := byTopic[t]
		qs = append(qs, evalQuestion{Ability: abilityExtraction, Query: t, Relevant: textsOf(es)})
	}
	// Multi-session (8): query spans two topics; relevant = both topics' facts.
	for i := 0; i < 8 && i+1 < len(topics); i += 2 {
		a, b := topics[i], topics[i+1]
		qs = append(qs, evalQuestion{
			Ability:  abilityMultiSess,
			Query:    a + " " + b,
			Relevant: append(textsOf(byTopic[a]), textsOf(byTopic[b])...),
		})
	}
	// Temporal (8): query topic; relevant = facts on/before a cutoff —
	// the newest fact for the topic is the answer-bearing one.
	for i := 0; i < 8 && i < len(topics); i++ {
		t := topics[i]
		es := append([]evalEntry(nil), byTopic[t]...)
		sort.Slice(es, func(a, b int) bool { return es[a].Date.After(es[b].Date) })
		qs = append(qs, evalQuestion{Ability: abilityTemporal, Query: t + " latest", Relevant: []string{es[0].Text}})
	}
	// Knowledge-update (8): relevant = newest fact only (superseded older
	// facts on the same topic are wrong answers).
	for i := 0; i < 8 && i < len(topics); i++ {
		t := topics[i]
		es := append([]evalEntry(nil), byTopic[t]...)
		sort.Slice(es, func(a, b int) bool { return es[a].Date.After(es[b].Date) })
		qs = append(qs, evalQuestion{Ability: abilityKnowledgeUp, Query: t, Relevant: []string{es[0].Text}})
	}
	// Abstention (8): in-vocabulary (topic, detail) pairs that NEVER
	// co-occur in any entry — genuinely unanswerable, but sharing real
	// vocabulary with the corpus, so BM25 scores are > 0 and hits ARE
	// returned today. That is the honest Phase-1 expectation: the
	// failure rate is measured (expected high until the Phase-2 floor
	// lands) and must be able to move. Out-of-vocabulary queries would
	// score exactly 0 and measure nothing. Verified at build time:
	// every chosen pair is asserted absent from every entry.
	{
		places := []string{"amanda gate", "shed key", "toolcat oil", "vet appointment", "biscuits recipe", "lamp switch", "roof leak", "library card", "bike chain", "garden hose", "front door", "kitchen tap"}
		details := []string{"the brass one", "before winter", "on tuesdays", "under the mat", "at noon sharp", "after the rain", "near the stairs", "in the blue box"}
		pairs := 0
		for _, topic := range places {
			for _, detail := range details {
				if pairs >= 8 {
					break
				}
				cooccurs := false
				for _, e := range entries {
					if strings.Contains(e.Text, topic) && strings.Contains(e.Text, detail) {
						cooccurs = true
						break
					}
				}
				if cooccurs {
					continue
				}
				qs = append(qs, evalQuestion{
					Ability:  abilityAbstention,
					Query:    topic + " " + detail,
					Unanswer: true,
				})
				pairs++
			}
			if pairs >= 8 {
				break
			}
		}
		if pairs < 8 {
			panic("eval corpus: fewer than 8 non-co-occurring abstention pairs")
		}
	}
	return qs
}

func textsOf(es []evalEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Text
	}
	sort.Strings(out)
	return out
}

func TestRecallEvalBaseline(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := &Store{
		Dir:      filepath.Join(dir, "memory"),
		CorePath: filepath.Join(dir, "CORE.md"),
		Now:      func() time.Time { return now },
		Loc:      time.UTC,
		MaxTok:   100000, // no cap eviction during the eval
		// Embed nil: BM25-only scoring (see file header).
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := buildCorpus()
	if len(entries) < 190 {
		t.Fatalf("corpus too small: %d entries", len(entries))
	}
	// Write entries directly (deterministic dates), bypassing Append's
	// clock so week files land where the entry dates say.
	for _, e := range entries {
		if e.Core {
			p := s.corePath()
			f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			line, ferr := format(Entry{Date: e.Date, Text: e.Text, Core: true, File: p})
			if ferr != nil {
				t.Fatal(ferr)
			}
			fmt.Fprintln(f, line)
			f.Close()
		} else {
			p := s.weekPath(e.Date)
			if err := appendLine(p, mustFormat(e, p)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Ensure CORE header exists for load() parsing consistency.
	if b, err := os.ReadFile(s.corePath()); err != nil || !strings.HasPrefix(string(b), "#") {
		if err := os.WriteFile(s.corePath(), append([]byte("# Core\n"), b...), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	questions := buildQuestions(entries)
	if len(questions) < 35 {
		t.Fatalf("too few questions: %d", len(questions))
	}

	type agg struct {
		recallSum, precSum float64
		n                  int
		abstainFail        int
		abstainTotal       int
	}
	byAbility := map[ability]*agg{}
	for _, q := range questions {
		hits, err := s.Search(context.Background(), q.Query, 5)
		if err != nil {
			t.Fatalf("Search(%q): %v", q.Query, err)
		}
		a := byAbility[q.Ability]
		if a == nil {
			a = &agg{}
			byAbility[q.Ability] = a
		}
		if q.Unanswer {
			a.abstainTotal++
			if len(hits) > 0 {
				a.abstainFail++
			}
			continue
		}
		rel := map[string]bool{}
		for _, tx := range q.Relevant {
			rel[tx] = true
		}
		found := 0
		for _, h := range hits {
			if rel[h.Text] {
				found++
			}
		}
		recall := float64(found) / float64(len(q.Relevant))
		prec := 0.0
		if len(hits) > 0 {
			prec = float64(found) / float64(len(hits))
		}
		a.recallSum += recall
		a.precSum += prec
		a.n++
	}

	update := os.Getenv("EVAL_UPDATE") == "1"
	measured := map[ability]struct{ Recall, Precision float64 }{}
	for _, ab := range []ability{abilityExtraction, abilityMultiSess, abilityTemporal, abilityKnowledgeUp, abilityAbstention} {
		a := byAbility[ab]
		if a == nil {
			t.Fatalf("ability %s produced no questions", ab)
		}
		if ab == abilityAbstention {
			rate := 0.0
			if a.abstainTotal > 0 {
				rate = float64(a.abstainFail) / float64(a.abstainTotal)
			}
			// Measured, never asserted (Phase 2 relevance floor will fix).
			t.Logf("abstention failure rate %.2f (%d/%d unanswerable queries returned hits) — measured, not asserted",
				rate, a.abstainFail, a.abstainTotal)
			if rate < 0 || rate > 1 {
				t.Fatalf("abstention rate out of range: %v", rate)
			}
			continue
		}
		recall := a.recallSum / float64(a.n)
		prec := a.precSum / float64(a.n)
		measured[ab] = struct{ Recall, Precision float64 }{recall, prec}
		base := evalBaselines[ab]
		t.Logf("%s: recall@5=%.3f precision@5=%.3f (baseline %.3f/%.3f, n=%d)", ab, recall, prec, base.Recall, base.Precision, a.n)
		// Baselines are recorded at 4-decimal precision; allow that much
		// slack so a value that rounds to the baseline is not a regression.
		if recall+1e-4 < base.Recall || prec+1e-4 < base.Precision {
			if !update {
				t.Errorf("%s regressed below baseline: recall %.3f<%.3f or precision %.3f<%.3f", ab, recall, base.Recall, prec, base.Precision)
			}
		}
	}
	if update {
		if err := rewriteBaselines(measured); err != nil {
			t.Fatalf("EVAL_UPDATE rewrite: %v", err)
		}
	}
}

func mustFormat(e evalEntry, file string) string {
	line, err := format(Entry{Date: e.Date, Text: e.Text, File: file})
	if err != nil {
		panic(err)
	}
	return line
}

// rewriteBaselines replaces the evalBaselines literal in this file with
// the measured values, formatted. Only run under EVAL_UPDATE=1.
func rewriteBaselines(m map[ability]struct{ Recall, Precision float64 }) error {
	path := "eval_test.go"
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("var evalBaselines = map[ability]struct{ Recall, Precision float64 }{\n")
	for _, ab := range []ability{abilityExtraction, abilityMultiSess, abilityTemporal, abilityKnowledgeUp} {
		v := m[ab]
		fmt.Fprintf(&b, "\tability%s: {Recall: %.4f, Precision: %.4f},\n", titleAbility(ab), v.Recall, v.Precision)
	}
	b.WriteString("}\n")
	out := string(src)
	start := strings.Index(out, "var evalBaselines = map[ability]struct{ Recall, Precision float64 }{")
	if start < 0 {
		return fmt.Errorf("baseline block not found")
	}
	end := strings.Index(out[start:], "\n}\n")
	if end < 0 {
		return fmt.Errorf("baseline block end not found")
	}
	end += start + len("\n}\n")
	formatted, err := gofmt.Source([]byte(b.String()))
	if err != nil {
		return err
	}
	out = out[:start] + string(formatted) + out[end:]
	return os.WriteFile(path, []byte(out), 0o644)
}

func titleAbility(a ability) string {
	switch a {
	case abilityExtraction:
		return "Extraction"
	case abilityMultiSess:
		return "MultiSess"
	case abilityTemporal:
		return "Temporal"
	case abilityKnowledgeUp:
		return "KnowledgeUp"
	}
	return string(a)
}
