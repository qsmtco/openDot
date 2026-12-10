// Package redact removes credentials from strings before they are logged.
package redact

import (
	"regexp"
	"strings"
)

var (
	bearer = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-+/=]+`)
	openAI = regexp.MustCompile(`sk-or-[A-Za-z0-9_\-]+`)
	query  = regexp.MustCompile(`(?i)([?&](?:access_token|token|key|password|auth)=)[^&\s]+`)
)

// Apply replaces known secrets and common credential shapes. Secrets shorter
// than 6 characters are ignored so a value like "yes" cannot punch holes in a sentence.
func Apply(s string, secrets []string) string {
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if len(sec) < 6 {
			continue
		}
		s = strings.ReplaceAll(s, sec, "***")
	}
	s = bearer.ReplaceAllString(s, "Bearer ***")
	s = openAI.ReplaceAllString(s, "***")
	s = query.ReplaceAllString(s, "${1}***")
	return s
}
