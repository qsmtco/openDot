package mem

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

// Hit is one search result. Ranking is BM25, mixed with a Titan vector when one exists.
type Hit struct {
	ID    string
	Date  time.Time
	Text  string
	File  string
	Core  bool
	Score float64
}

type indexFile struct {
	Chunks []idxChunk `json:"chunks"`
}

type idxChunk struct {
	ID    string    `json:"id"`
	File  string    `json:"file"`
	Date  string    `json:"date"`
	Text  string    `json:"text"`
	Core  bool      `json:"core"`
	Vec   []float32 `json:"vec,omitempty"`
	Hits  int       `json:"hits"`
	Until string    `json:"until,omitempty"`
}

// Rebuild rewrites the index from the Markdown files. Embedding failures keep
// the keyword leg for that chunk.
func (s *Store) Rebuild(ctx context.Context) error {
	s.mu.Lock()
	all, err := s.load()
	prev := s.readIndex()
	embedder := s.Embed
	s.mu.Unlock()
	if err != nil {
		return err
	}
	hits := map[string]int{}
	vecs := map[string][]float32{}
	for _, c := range prev.Chunks {
		hits[c.ID] = c.Hits
		if len(c.Vec) > 0 {
			vecs[c.ID] = c.Vec
		}
	}
	var next indexFile
	for _, e := range all {
		ch := idxChunk{ID: e.ID, File: e.File, Date: e.Date.Format("2006-01-02"), Text: e.Text, Core: e.Core, Hits: hits[e.ID]}
		if !e.Until.IsZero() {
			ch.Until = e.Until.Format("2006-01-02")
		}
		if v, ok := vecs[e.ID]; ok {
			ch.Vec = v
		} else if embedder != nil {
			v, err := embedder.Embed(ctx, e.Text)
			if err == nil && len(v) > 0 {
				ch.Vec = v
			}
		}
		next.Chunks = append(next.Chunks, ch)
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	return atomicfile.Write(s.indexPath(), raw, 0o600)
}

func (s *Store) readIndex() indexFile {
	b, err := os.ReadFile(s.indexPath())
	if err != nil {
		return indexFile{}
	}
	var ix indexFile
	if json.Unmarshal(b, &ix) != nil {
		return indexFile{}
	}
	return ix
}

// Search ranks chunks by BM25. Log entries decay with a 60-day half-life.
// CORE.md does not decay. Vectors, when present, take 0.7 of the score.
func (s *Store) Search(ctx context.Context, query string, n int) ([]Hit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errEmpty("query")
	}
	if n <= 0 {
		n = 5
	}
	qtok := tokens(query)
	if len(qtok) == 0 {
		return nil, errEmpty("query")
	}
	s.mu.Lock()
	all, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	prev := s.readIndex()
	gen := s.gen
	embedder := s.Embed
	now := s.now()
	half := s.HalfLife
	s.mu.Unlock()
	saved := map[string]idxChunk{}
	for _, c := range prev.Chunks {
		saved[c.ID] = c
	}
	var ix indexFile
	for _, e := range all {
		ch := idxChunk{ID: e.ID, File: e.File, Date: e.Date.Format("2006-01-02"), Text: e.Text, Core: e.Core}
		if old, ok := saved[e.ID]; ok {
			ch.Vec = old.Vec
			ch.Hits = old.Hits
		}
		if !e.Until.IsZero() {
			ch.Until = e.Until.Format("2006-01-02")
		}
		ix.Chunks = append(ix.Chunks, ch)
	}
	df := map[string]int{}
	docs := make([][]string, len(ix.Chunks))
	var total int
	for i, c := range ix.Chunks {
		docs[i] = tokens(c.Text)
		total += len(docs[i])
		seen := map[string]bool{}
		for _, t := range docs[i] {
			if !seen[t] {
				df[t]++
				seen[t] = true
			}
		}
	}
	avg := 1.0
	if len(docs) > 0 {
		avg = float64(total) / float64(len(docs))
	}
	var qvec []float32
	if embedder != nil {
		if v, err := embedder.Embed(ctx, query); err == nil {
			qvec = v
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if half <= 0 {
		half = DefaultHalfLife
	}
	raw := make([]float64, len(ix.Chunks))
	cos := make([]float64, len(ix.Chunks))
	hasVec := false
	var maxBM float64
	N := float64(len(ix.Chunks))
	for i, c := range ix.Chunks {
		raw[i] = bm25(qtok, docs[i], df, N, avg)
		if raw[i] > maxBM {
			maxBM = raw[i]
		}
		if len(qvec) > 0 && len(c.Vec) == len(qvec) {
			cos[i] = cosine(qvec, c.Vec)
			hasVec = true
		}
	}
	var hits []Hit
	for i, c := range ix.Chunks {
		bm := 0.0
		if maxBM > 0 {
			bm = raw[i] / maxBM
		}
		score := bm
		if hasVec {
			score = 0.3*bm + 0.7*cos[i]
		}
		if !c.Core {
			when, err := time.Parse("2006-01-02", c.Date)
			if err == nil {
				age := now.Sub(when)
				if age > 0 {
					score *= math.Exp2(-float64(age) / float64(half))
				}
			}
		}
		if score <= 0 {
			continue
		}
		when, _ := time.Parse("2006-01-02", c.Date)
		hits = append(hits, Hit{ID: c.ID, Date: when, Text: c.Text, File: c.File, Core: c.Core, Score: score})
		ix.Chunks[i].Hits++
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score == hits[j].Score {
			return hits[i].Date.After(hits[j].Date)
		}
		return hits[i].Score > hits[j].Score
	})
	if len(hits) > n {
		hits = hits[:n]
	}
	if s.gen == gen {
		rawb, err := json.MarshalIndent(ix, "", "  ")
		if err == nil {
			if err := atomicfile.Write(s.indexPath(), append(rawb, '\n'), 0o600); err != nil {
				log.Printf("[mem] search: index write: %v", err)
			}
		}
	}
	return hits, nil
}

func errEmpty(what string) error { return &emptyErr{what} }

type emptyErr struct{ what string }

func (e *emptyErr) Error() string { return "mem: empty " + e.what }

func tokens(s string) []string {
	s = strings.ToLower(s)
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 1 {
			out = append(out, cur.String())
		}
		cur.Reset()
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return out
}

func bm25(q, doc []string, df map[string]int, n, avg float64) float64 {
	if len(doc) == 0 || n == 0 {
		return 0
	}
	tf := map[string]int{}
	for _, t := range doc {
		tf[t]++
	}
	const k1 = 1.2
	const b = 0.75
	dl := float64(len(doc))
	var score float64
	seen := map[string]bool{}
	for _, term := range q {
		if seen[term] {
			continue
		}
		seen[term] = true
		f := float64(tf[term])
		if f == 0 {
			continue
		}
		d := float64(df[term])
		idf := math.Log(1 + (n-d+0.5)/(d+0.5))
		score += idf * (f * (k1 + 1)) / (f + k1*(1-b+b*dl/avg))
	}
	return score
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
