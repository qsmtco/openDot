package memory

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

var factPatterns = []struct {
	re  *regexp.Regexp
	key string
}{
	{regexp.MustCompile(`(?i)^my name is (.+)$`), "name"},
	{regexp.MustCompile(`(?i)^i prefer (.+)$`), "preference"},
	{regexp.MustCompile(`(?i)^don't remind me about (.+)$`), "do-not-remind"},
	{regexp.MustCompile(`(?i)^do not remind me about (.+)$`), "do-not-remind"},
	{regexp.MustCompile(`(?i)^the shop opens at (.+)$`), "shop-hours"},
}

// MatchFact returns a fact when the cleaned sentence matches a v1 pattern.
func MatchFact(text string, now time.Time) (Fact, bool) {
	s := strings.TrimSpace(text)
	for _, p := range factPatterns {
		m := p.re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		val := strings.TrimFunc(m[1], func(r rune) bool {
			return unicode.IsPunct(r) || unicode.IsSpace(r)
		})
		val = trimRunes(val, maxFactLen)
		if val == "" {
			return Fact{}, false
		}
		return Fact{Key: p.key, Value: val, Updated: now}, true
	}
	return Fact{}, false
}

func (s *Store) putFact(f Fact) {
	for i := range s.file.Facts {
		if s.file.Facts[i].Key == f.Key {
			s.file.Facts[i] = f
			return
		}
	}
	s.file.Facts = append(s.file.Facts, f)
}
