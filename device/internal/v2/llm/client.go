// Package llm calls OpenRouter for tool-calling, embeddings, and web search.
// It never writes the API token into an error or a log line.
package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wilbowes/EchoMuse/internal/v2/redact"
)

const defaultChat = "https://openrouter.ai/api/v1/chat/completions"

// Client is one OpenRouter key. Endpoint defaults to the chat-completions URL.
type Client struct {
	Endpoint string
	Token    string
	HTTP     *http.Client

	// ReasoningEffort, when non-empty, is sent as reasoning.effort on every
	// Chat and Hear request. Empty sends nothing, which is the provider
	// default (unbounded thinking). Measured on this account: 3516
	// reasoning tokens / 8.86 s default vs 90 / 1.09 s at "minimal".
	ReasoningEffort string

	// MaxTokens, when > 0, is sent as max_tokens on every Chat and Hear
	// request. Zero sends nothing. It is a ceiling on the whole completion
	// (reasoning + answer), so a value that is too low truncates the answer;
	// it is a safety net, not the primary control.
	MaxTokens int

	// Timeout, when > 0, bounds one post. Zero keeps the caller's ctx as
	// the only deadline.
	Timeout time.Duration
}

// ErrHearTimeout reports that a post exceeded Client.Timeout. Exported
// because Runtime.Decide, in another package, classifies it distinctly
// from a caller-side cancel.
var ErrHearTimeout = errors.New("llm: request timed out")

// Tool is one function the text model may call.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// Call is one tool call from the model.
type Call struct {
	ID   string
	Name string
	Args string
}

// Message is a chat message. ToolID is set on a tool result.
type Message struct {
	Role    string
	Content string
	Calls   []Call
	ToolID  string
	Name    string
}

// Citation is a url_citation annotation.
type Citation struct {
	URL   string
	Title string
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) endpoint() string {
	if c.Endpoint != "" {
		return c.Endpoint
	}
	return defaultChat
}

// Chat posts one non-streaming completion. An HTTP 200 body with an error
// object is returned as an error. The token is redacted from that error.
func (c *Client) Chat(ctx context.Context, model string, msgs []Message, tools []Tool) (Message, error) {
	if strings.TrimSpace(c.Token) == "" {
		return Message{}, errors.New("llm: no token")
	}
	if strings.TrimSpace(model) == "" {
		return Message{}, errors.New("llm: no model")
	}
	if strings.Contains(model, ":online") {
		return Message{}, errors.New("llm: the model slug must not include :online")
	}
	payload := map[string]any{
		"model":    model,
		"messages": encode(msgs),
	}
	if len(tools) > 0 {
		payload["tools"] = encodeTools(tools)
	}
	c.addReasoningTo(payload)
	var parsed struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Choices []struct {
			Message struct {
				Role      string `json:"role"`
				Content   any    `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments any    `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := c.post(ctx, c.endpoint(), payload, &parsed); err != nil {
		return Message{}, err
	}
	if len(parsed.Choices) == 0 {
		return Message{}, errors.New("llm: empty completion")
	}
	msg := parsed.Choices[0].Message
	out := Message{Role: msg.Role, Content: contentString(msg.Content)}
	for _, tc := range msg.ToolCalls {
		args := ""
		switch v := tc.Function.Arguments.(type) {
		case string:
			args = v
		default:
			b, _ := json.Marshal(v)
			args = string(b)
		}
		if tc.Function.Name == "" {
			return Message{}, errors.New("llm: tool call is missing a name")
		}
		out.Calls = append(out.Calls, Call{ID: tc.ID, Name: tc.Function.Name, Args: args})
	}
	return out, nil
}

// Hear posts one non-streaming completion whose user turn is a WAV plus a
// short instruction. The model returns text and may call tools. It does not
// return audio: modalities and the audio-output block are not sent.
// Content is the model's message text. Calls are the tool calls. Those are
// different fields. The caller must not treat Content as both the heard line
// and the spoken answer.
func (c *Client) Hear(ctx context.Context, model, system string, history []Message, wav []byte, tools []Tool) (Message, error) {
	if strings.TrimSpace(c.Token) == "" {
		return Message{}, errors.New("llm: no token")
	}
	if strings.TrimSpace(model) == "" {
		return Message{}, errors.New("llm: no model")
	}
	if strings.Contains(model, ":online") {
		return Message{}, errors.New("llm: the model slug must not include :online")
	}
	msgs := make([]any, 0, 2+len(history))
	if strings.TrimSpace(system) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	msgs = append(msgs, encode(history)...)
	msgs = append(msgs, map[string]any{
		"role": "user",
		"content": []any{
			map[string]string{
				"type": "text",
				"text": "Listen to the audio. Call a tool when the person asks for that action. Reply with a JSON object and nothing else: {\"heard\":\"what they said\",\"answer\":\"what to say when you do not call a tool\"}. heard is never the reply. When you call a tool, leave answer empty.",
			},
			map[string]any{
				"type": "input_audio",
				"input_audio": map[string]string{
					"data":   base64.StdEncoding.EncodeToString(wav),
					"format": "wav",
				},
			},
		},
	})
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
	}
	if len(tools) > 0 {
		payload["tools"] = encodeTools(tools)
	}
	c.addReasoningTo(payload)
	var parsed struct {
		Choices []struct {
			Message struct {
				Role      string `json:"role"`
				Content   any    `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments any    `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := c.post(ctx, c.endpoint(), payload, &parsed); err != nil {
		return Message{}, err
	}
	if len(parsed.Choices) == 0 {
		return Message{}, errors.New("llm: empty completion")
	}
	msg := parsed.Choices[0].Message
	out := Message{Role: msg.Role, Content: contentString(msg.Content)}
	for _, tc := range msg.ToolCalls {
		args := ""
		switch v := tc.Function.Arguments.(type) {
		case string:
			args = v
		default:
			b, _ := json.Marshal(v)
			args = string(b)
		}
		if tc.Function.Name == "" {
			return Message{}, errors.New("llm: tool call is missing a name")
		}
		out.Calls = append(out.Calls, Call{ID: tc.ID, Name: tc.Function.Name, Args: args})
	}
	return out, nil
}

// Embed requests Titan (or the given model) vectors. Failure is returned so
// the caller can keep the keyword leg.
func (c *Client) Embed(ctx context.Context, model, text string) ([]float32, error) {
	if strings.TrimSpace(c.Token) == "" {
		return nil, errors.New("llm: no token")
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("llm: empty embed text")
	}
	if model == "" {
		model = "amazon/titan-embed-text-v2"
	}
	url := strings.TrimSuffix(c.endpoint(), "/chat/completions") + "/embeddings"
	var parsed struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := c.post(ctx, url, map[string]any{"model": model, "input": text}, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Data) == 0 || len(parsed.Data[0].Embedding) == 0 {
		return nil, errors.New("llm: embedding response was empty")
	}
	return parsed.Data[0].Embedding, nil
}

// Web runs one search through the OpenRouter web plugin. The model slug is
// not given an :online suffix. engine is auto, native, or exa.
func (c *Client) Web(ctx context.Context, model, query, engine string, max int) (string, []Citation, error) {
	if strings.TrimSpace(c.Token) == "" {
		return "", nil, errors.New("llm: no token")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return "", nil, errors.New("llm: empty search")
	}
	if strings.Contains(model, ":online") {
		return "", nil, errors.New("llm: web search does not use the :online suffix")
	}
	switch engine {
	case "", "auto", "native", "exa":
	default:
		return "", nil, fmt.Errorf("llm: web engine %q is not auto, native, or exa", engine)
	}
	if max <= 0 {
		max = 5
	}
	if max > 10 {
		max = 10
	}
	plugin := map[string]any{"id": "web", "max_results": max}
	if engine == "native" || engine == "exa" {
		plugin["engine"] = engine
	}
	// The answer is spoken aloud with no screen: pin it to one short
	// plain sentence so citations/Markdown never reach the speaker.
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": "You are answering for a voice speaker with no screen. Answer in ONE short spoken sentence, at most 25 words. Answer only what was asked. Do not give street addresses, URLs, source citations, or Markdown. Use plain words and digits only."},
			{"role": "user", "content": query},
		},
		"plugins": []any{plugin},
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content     any `json:"content"`
				Annotations []struct {
					Type  string `json:"type"`
					URL   string `json:"url"`
					Title string `json:"title"`
					Cite  struct {
						URL   string `json:"url"`
						Title string `json:"title"`
					} `json:"url_citation"`
				} `json:"annotations"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := c.post(ctx, c.endpoint(), payload, &parsed); err != nil {
		return "", nil, err
	}
	if len(parsed.Choices) == 0 {
		return "", nil, errors.New("llm: search returned nothing")
	}
	msg := parsed.Choices[0].Message
	var cites []Citation
	for _, a := range msg.Annotations {
		u, title := a.URL, a.Title
		if a.Cite.URL != "" {
			u, title = a.Cite.URL, a.Cite.Title
		}
		if u == "" {
			continue
		}
		cites = append(cites, Citation{URL: u, Title: title})
	}
	text := strings.TrimSpace(contentString(msg.Content))
	if text == "" {
		return "", cites, errors.New("llm: search returned no answer")
	}
	return text, cites, nil
}

func (c *Client) post(ctx context.Context, url string, payload any, dest any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// postCtx is the caller's ctx, or the derived timeout ctx when a
	// Timeout is set. The sentinel must cover the whole request
	// lifecycle, not just Do: a non-streaming completion sends headers
	// fast and its BODY slowly, and the model thinking this timeout
	// bounds is exactly a slow body. Both error exits classify.
	var postCtx context.Context = ctx
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		postCtx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(postCtx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.http().Do(req)
	if err != nil {
		return c.classify(ctx, postCtx, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return c.classify(ctx, postCtx, err) // the slow-body case lands here
	}
	snippet := string(body)
	if len(snippet) > 240 {
		snippet = snippet[:240]
	}
	snippet = redact.Apply(snippet, []string{c.Token})
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return errors.New("llm: bad token")
		}
		return fmt.Errorf("llm: http %d: %s", resp.StatusCode, snippet)
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("llm: response: %s", snippet)
	}
	var env struct {
		Error *struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil && env.Error != nil && (env.Error.Message != "" || env.Error.Code != nil) {
		return fmt.Errorf("llm: %s", redact.Apply(env.Error.Message, []string{c.Token}))
	}
	return nil
}

// classify maps a transport error to ErrHearTimeout when the post's own
// deadline fired and the CALLER's ctx is still live — the caller's cancel
// is classified by the caller, not here.
func (c *Client) classify(caller, derived context.Context, err error) error {
	if derived.Err() != nil && caller.Err() == nil {
		return ErrHearTimeout
	}
	return errors.New("llm: " + redact.Apply(err.Error(), []string{c.Token}))
}

// addReasoningTo adds the optional reasoning/max_tokens keys to a Chat or
// Hear payload. Embed and Web do not call this: their payloads stay
// byte-identical to before. Empty effort sends NOTHING — the provider
// default is unbounded thinking, but the zero-value Client (the test seam)
// must not grow a key its assertions never expected. reasoning must only
// ever be {"effort": <string>}: reasoning:{"enabled":false} measures as
// HTTP 400 on this account.
func (c *Client) addReasoningTo(payload map[string]any) {
	if e := strings.TrimSpace(c.ReasoningEffort); e != "" {
		payload["reasoning"] = map[string]any{"effort": e}
	}
	if c.MaxTokens > 0 {
		payload["max_tokens"] = c.MaxTokens
	}
}

func encode(msgs []Message) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		item := map[string]any{"role": m.Role}
		if m.Role == "tool" {
			item["tool_call_id"] = m.ToolID
			item["content"] = m.Content
			out = append(out, item)
			continue
		}
		item["content"] = m.Content
		if len(m.Calls) > 0 {
			var calls []any
			for _, c := range m.Calls {
				calls = append(calls, map[string]any{
					"id":   c.ID,
					"type": "function",
					"function": map[string]any{
						"name":      c.Name,
						"arguments": c.Args,
					},
				})
			}
			item["tool_calls"] = calls
		}
		out = append(out, item)
	}
	return out
}

func encodeTools(tools []Tool) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  json.RawMessage(params),
			},
		})
	}
	return out
}

func contentString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}
