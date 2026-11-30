package turn

import (
	"bufio"
	"encoding/base64"
	"io"
	"strings"
)

func jsonAudio(pcm []byte, transcript string) *decoder {
	payload := `{"choices":[{"message":{"audio":{"data":"` +
		base64.StdEncoding.EncodeToString(pcm) + `","transcript":"` + transcript + `"}}}]}`
	return &decoder{
		body: io.NopCloser(strings.NewReader(payload)),
		br:   bufio.NewReader(strings.NewReader(payload)),
		kind: kindJSON,
	}
}
