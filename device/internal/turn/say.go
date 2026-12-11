package turn

import "context"

// Say speaks a short line when the voice loop is idle. A busy session returns
// false so the caller can try again instead of talking over a reply.
func Say(ctx context.Context, text string) bool {
	s := current.Load()
	if s == nil || text == "" || s.playing.Load() || s.capturing.Load() {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	s.sayFixed(text)
	return true
}
