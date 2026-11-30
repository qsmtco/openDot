package turn

import "encoding/base64"

// chatMessage is one element of the chat-completions messages array.
// Content is either a string or a list of parts.
type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type inputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

type audioPart struct {
	Type       string     `json:"type"`
	InputAudio inputAudio `json:"input_audio"`
}

// messages builds the request. The final user message is text, then the
// utterance WAV, in that order.
func messages(c Context, wav []byte) []chatMessage {
	out := make([]chatMessage, 0, 2+len(c.History))
	out = append(out, chatMessage{Role: "system", Content: systemText(c)})
	for _, h := range c.History {
		out = append(out, chatMessage{Role: h.Role, Content: h.Text})
	}
	out = append(out, chatMessage{
		Role: "user",
		Content: []any{
			textPart{Type: "text", Text: "Reply in speech."},
			audioPart{Type: "input_audio", InputAudio: inputAudio{
				Data:   base64.StdEncoding.EncodeToString(wav),
				Format: "wav",
			}},
		},
	})
	return out
}
