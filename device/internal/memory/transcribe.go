package memory

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Transcribe posts a WAV to the speech-to-text endpoint. It retries once
// on a transport error, 429, or 5xx. 400 and 401 are not retried.
func Transcribe(ctx context.Context, wav []byte, endpoint, model, token string) (string, error) {
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		text, status, err := transcribeOnce(ctx, wav, endpoint, model, token)
		if err == nil && status == 0 {
			return text, nil
		}
		last = err
		if status == 429 || (status >= 500 && status <= 599) || (err != nil && status == 0) {
			continue
		}
		return "", err
	}
	return "", last
}

func transcribeOnce(ctx context.Context, wav []byte, endpoint, model, token string) (string, int, error) {
	body, err := json.Marshal(map[string]any{
		"model": model,
		"input_audio": map[string]string{
			"data":   base64.StdEncoding.EncodeToString(wav),
			"format": "wav",
		},
	})
	if err != nil {
		return "", 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", resp.StatusCode, fmt.Errorf("transcribe: http %d", resp.StatusCode)
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", resp.StatusCode, err
	}
	if out.Text == "" {
		return "", resp.StatusCode, fmt.Errorf("empty transcript")
	}
	return out.Text, 0, nil
}

var httpClient = http.DefaultClient
