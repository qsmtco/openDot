package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// CleanupInstruction is the system prompt for the transcript edit.
const CleanupInstruction = `Edit the transcript into the sentence the person said.
Restore punctuation and capitalisation.
Drop fillers and false starts: um, uh, er, like when it is only a filler.
Fix a word only when the surrounding words make one replacement obvious.
Keep names and numbers as spoken. Do not normalise a number unless every digit was spoken.
Do not add information. Do not answer. Do not summarise.
Reply with the edited sentence only.`

// Clean posts the raw transcript to the text model. Failure returns the raw
// string and quality raw.
func Clean(ctx context.Context, raw, endpoint, model, token string) (string, Quality) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	body, err := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": CleanupInstruction},
			{"role": "user", "content": raw},
		},
	})
	if err != nil {
		return raw, QualityRaw
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return raw, QualityRaw
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return raw, QualityRaw
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return raw, QualityRaw
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(b, &out) != nil || len(out.Choices) == 0 {
		return raw, QualityRaw
	}
	text, ok := out.Choices[0].Message.Content.(string)
	if !ok || text == "" {
		return raw, QualityRaw
	}
	return text, QualityClean
}
