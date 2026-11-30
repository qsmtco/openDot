package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// SummaryInstruction asks for a bounded summary and a fact list.
const SummaryInstruction = `You rewrite a running summary of a household voice assistant's memory.
You receive the previous summary and the exchanges since that summary.
Write a new summary of at most 1200 characters.
Then list facts that should still be true, as JSON.
Reply with only a JSON object: {"summary":"...","facts":[{"key":"...","value":"..."}]}
Do not include a fact you cannot point at in the summary or the exchanges.
At most 32 facts. Values at most 200 characters.`

// Summarize posts the previous summary and recent exchanges. On failure the
// caller must leave Since unchanged.
func Summarize(ctx context.Context, prev string, turns []Exchange, endpoint, model, token string) (string, []Fact, error) {
	var b strings.Builder
	b.WriteString(prev)
	b.WriteString("\n")
	for _, ex := range turns {
		if ex.UserQ == QualityMissing && ex.User == "" {
			continue
		}
		b.WriteString("User: ")
		b.WriteString(ex.User)
		b.WriteString("\nAssistant: ")
		b.WriteString(ex.Assistant)
		b.WriteString("\n")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": SummaryInstruction},
			{"role": "user", "content": b.String()},
		},
	})
	if err != nil {
		return "", nil, err
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", nil, errStatus(resp.StatusCode)
	}
	var wrap struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &wrap) != nil || len(wrap.Choices) == 0 {
		return "", nil, errStatus(200)
	}
	var parsed struct {
		Summary string `json:"summary"`
		Facts   []Fact `json:"facts"`
	}
	if json.Unmarshal([]byte(wrap.Choices[0].Message.Content), &parsed) != nil {
		return "", nil, errStatus(200)
	}
	return parsed.Summary, parsed.Facts, nil
}

type statusErr int

func (s statusErr) Error() string { return "summary status" }

func errStatus(code int) error { return statusErr(code) }
