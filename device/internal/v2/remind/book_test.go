package remind

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRejectsAndBootAndDuplicates(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	b := &Book{Path: filepath.Join(t.TempDir(), "reminders.json"), Now: func() time.Time { return now }}
	if _, err := b.Add("", now.Add(time.Hour), 1, time.Minute); err == nil {
		t.Fatal("empty")
	}
	if _, err := b.Add("past", now.Add(-time.Minute), 1, time.Minute); err == nil {
		t.Fatal("past")
	}
	if _, err := b.Add("smoker", now.Add(time.Hour), 3, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add("smoker later", now.Add(2*time.Hour), 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Cancel("smoker"); err == nil {
		t.Fatal("two matches were cancelled")
	}
	got, err := b.Cancel("later")
	if err != nil || got.Text != "smoker later" {
		t.Fatal(got, err)
	}
	missedPath := filepath.Join(t.TempDir(), "old.json")
	old := &Book{Path: missedPath, Now: func() time.Time { return now.Add(-time.Hour) }}
	if _, err := old.Add("check the smoker", now.Add(-30*time.Minute), 3, time.Minute); err != nil {
		t.Fatal(err)
	}
	old.Now = func() time.Time { return now }
	missed, err := old.Boot(now)
	if err != nil || len(missed) != 1 || missed[0].Text != "check the smoker" {
		t.Fatal(missed, err)
	}
	again, err := old.Boot(now)
	if err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
}
