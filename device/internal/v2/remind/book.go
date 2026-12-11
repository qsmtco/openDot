// Package remind stores one-shot timers outside the memory folder.
package remind

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wilbowes/EchoMuse/internal/atomicfile"
)

// Item is one reminder. Left is how many spoken repeats remain after the first.
type Item struct {
	ID    string        `json:"id"`
	Text  string        `json:"text"`
	At    time.Time     `json:"at"`
	Left  int           `json:"left"`
	Every time.Duration `json:"every"`
}

// Book is the JSON file of pending reminders.
type Book struct {
	mu   sync.Mutex
	Path string
	Now  func() time.Time
}

func (b *Book) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Add validates and stores a reminder.
func (b *Book) Add(text string, at time.Time, repeats int, every time.Duration) (Item, error) {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text, "\n\r") {
		return Item{}, errors.New("remind: text must be one non-empty line")
	}
	if at.IsZero() {
		return Item{}, errors.New("remind: missing time")
	}
	if at.Before(b.now()) {
		return Item{}, errors.New("remind: that time is in the past")
	}
	if repeats < 0 || repeats > 10 {
		return Item{}, errors.New("remind: repeats must be 0 to 10")
	}
	if every < 0 {
		return Item{}, errors.New("remind: bad interval")
	}
	item := Item{ID: newID(), Text: text, At: at, Left: repeats, Every: every}
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return Item{}, err
	}
	all = append(all, item)
	return item, b.write(all)
}

// List returns pending reminders, soonest first.
func (b *Book) List() ([]Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if all[j].At.Before(all[i].At) {
				all[i], all[j] = all[j], all[i]
			}
		}
	}
	return all, nil
}

// Cancel removes the one reminder whose text contains q. Two matches is an error.
func (b *Book) Cancel(q string) (Item, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return Item{}, errors.New("remind: say which reminder")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return Item{}, err
	}
	var hits []Item
	for _, it := range all {
		if strings.Contains(strings.ToLower(it.Text), q) || it.ID == q {
			hits = append(hits, it)
		}
	}
	if len(hits) == 0 {
		return Item{}, errors.New("remind: no reminder matches")
	}
	if len(hits) > 1 {
		return Item{}, errors.New("remind: more than one reminder matches")
	}
	var keep []Item
	for _, it := range all {
		if it.ID != hits[0].ID {
			keep = append(keep, it)
		}
	}
	return hits[0], b.write(keep)
}

// Due returns reminders that should speak now and reschedules repeats.
func (b *Book) Due(now time.Time) ([]Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return nil, err
	}
	var fired []Item
	var keep []Item
	for _, it := range all {
		if it.At.After(now) {
			keep = append(keep, it)
			continue
		}
		fired = append(fired, it)
		if it.Left > 0 && it.Every > 0 {
			it.Left--
			it.At = now.Add(it.Every)
			keep = append(keep, it)
		}
	}
	if err := b.write(keep); err != nil {
		return nil, err
	}
	return fired, nil
}

// Boot returns reminders whose time passed while the Dot was off, and clears them.
// They are spoken once and not repeated.
func (b *Book) Boot(now time.Time) ([]Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return nil, err
	}
	var missed, keep []Item
	for _, it := range all {
		if !it.At.After(now) {
			missed = append(missed, it)
			continue
		}
		keep = append(keep, it)
	}
	return missed, b.write(keep)
}

// Snooze moves the matching reminder by d. Two matches is an error.
func (b *Book) Snooze(q string, d time.Duration) (Item, error) {
	if d <= 0 {
		return Item{}, errors.New("remind: snooze needs a delay")
	}
	q = strings.ToLower(strings.TrimSpace(q))
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.read()
	if err != nil {
		return Item{}, err
	}
	n := -1
	count := 0
	for i, it := range all {
		if strings.Contains(strings.ToLower(it.Text), q) {
			count++
			n = i
		}
	}
	if count != 1 {
		return Item{}, errors.New("remind: snooze needs exactly one match")
	}
	all[n].At = b.now().Add(d)
	return all[n], b.write(all)
}

func (b *Book) read() ([]Item, error) {
	raw, err := os.ReadFile(b.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var all []Item
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	return all, nil
}

func (b *Book) write(all []Item) error {
	if all == nil {
		all = []Item{}
	}
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicfile.Write(b.Path, raw, 0o600)
}

func newID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
