package update

import "time"

// NextCheck is the next weekly instant strictly after now, in loc.
// The default the daemon uses is Sunday 03:00 local. hour and minute are the clock time.
func NextCheck(now time.Time, loc *time.Location, weekday time.Weekday, hour, minute int) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if hour < 0 || hour > 23 {
		hour = 3
	}
	if minute < 0 || minute > 59 {
		minute = 0
	}
	t := now.In(loc)
	y, m, d := t.Date()
	candidate := time.Date(y, m, d, hour, minute, 0, 0, loc)
	for i := 0; i < 8; i++ {
		if candidate.Weekday() == weekday && candidate.After(t) {
			return candidate
		}
		next := candidate.AddDate(0, 0, 1)
		candidate = time.Date(next.Year(), next.Month(), next.Day(), hour, minute, 0, 0, loc)
	}
	return candidate
}

// LastDue is the most recent weekly instant at or before now.
func LastDue(now time.Time, loc *time.Location, weekday time.Weekday, hour, minute int) time.Time {
	if loc == nil {
		loc = time.Local
	}
	if hour < 0 || hour > 23 {
		hour = 3
	}
	if minute < 0 || minute > 59 {
		minute = 0
	}
	t := now.In(loc)
	y, m, d := t.Date()
	candidate := time.Date(y, m, d, hour, minute, 0, 0, loc)
	for i := 0; i < 8; i++ {
		if candidate.Weekday() == weekday && !candidate.After(t) {
			return candidate
		}
		prev := candidate.AddDate(0, 0, -1)
		candidate = time.Date(prev.Year(), prev.Month(), prev.Day(), hour, minute, 0, 0, loc)
	}
	return candidate
}
