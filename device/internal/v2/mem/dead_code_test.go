package mem

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// R-9b (SPEC §4.4/§8): no v1 memory symbol survives in production code.
//
// (a) Walk production .go sources under device/ (excluding *_test.go)
//     and fail on any removed symbol. Matching is whole-word for bare
//     identifiers and qualified for the memory.* names. Bare "Sink" and
//     bare "LeftRecall" are NOT banned: turn.Sink is retained, and the
//     v2 transcript has no LeftRecall (verified by the qualified forms).
// (b) Assert device/internal/memory does not exist (the package is
//     deleted; cmd's import graph therefore cannot contain it).
//
// Exemptions, each deliberate:
//   - This test file itself (it lists the banned names): test files
//     are excluded from the walk, so this is automatic.
//   - device/internal/opendotcfg/file_test.go: the R-14 fixture
//     legitimately contains the removed JSON keys (transcribeUrl etc.)
//     in a legacy-config document. Also a _test.go file, excluded
//     automatically; named here so the exemption is explicit.
//
// Word-boundary matching avoids false positives from the word
// "Quality" as a substring of unrelated identifiers, but it has a
// known hole: a reintroduction under a prefixed/camel/lowercase
// variant (qualityScore, SummaryEveryN) would not match. The list
// therefore includes the plausible variants (lowercase "quality").
// Production audio code does not use the bare identifier in any case
// (verified: zero device/ Go hits outside this test).
//
// Lives in package mem rather than device/cmd because cmd does not
// build on a host without the Android bindings (build constraints),
// which would make the enforcement unrunnable in CI on such hosts.

var bannedSymbols = []string{
	"SummaryEvery", "summaryEvery",
	"CleanupOn", "cleanupOn",
	"CleanupURL", "cleanupUrl",
	"CleanupModel", "cleanupModel",
	"TranscribeURL", "transcribeUrl",
	"TranscribeModel", "transcribeModel",
	"TranscribeWarn", "transcribeWarn",
	"hostsDiffer",
	"memory.Sink", "memory.Assembler", "memory.Open",
	"MatchFact", "putFact",
	"Summarize", "PutSummary", "SummaryDue",
	"NoteClean",
	"factLines", "newestFacts", "assembledLen",
	"memory.TurnNote",
	"Quality", "QualityClean", "QualityRaw", "QualityMissing", "quality",
	"Streamlined",
	// Qualified method forms on the deleted v1 Store.
	"(*memory.Store).LeftRecall", "(*memory.Store).Turns",
	"(*memory.Store).Assemble", "(*memory.Store).Since",
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd() // device/internal/v2/mem
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", "..", ".."))
}

func TestNoV1MemorySymbolsRemain(t *testing.T) {
	root := moduleRoot(t)
	// (b) The v1 package directory must not exist.
	if _, err := os.Stat(filepath.Join(root, "internal", "memory")); !os.IsNotExist(err) {
		t.Fatalf("device/internal/memory still exists (stat err=%v); spec §4.6 requires deletion", err)
	}
	// (a) Walk production sources.
	patterns := make(map[string]*regexp.Regexp, len(bannedSymbols))
	for _, sym := range bannedSymbols {
		patterns[sym] = regexp.MustCompile(`\b` + regexp.QuoteMeta(sym) + `\b`)
	}
	var hits []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case ".git", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for sym, re := range patterns {
			if re.Match(b) {
				hits = append(hits, rel+": "+sym)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) > 0 {
		sort.Strings(hits)
		t.Fatalf("removed v1 symbols survive in production code (%d):\n%s", len(hits), strings.Join(hits, "\n"))
	}
}
