package runtime

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/wilbowes/EchoMuse/internal/opendotcfg"
	"github.com/wilbowes/EchoMuse/internal/turn"
	"github.com/wilbowes/EchoMuse/internal/v2/llm"
	"github.com/wilbowes/EchoMuse/internal/v2/update"
)

// sayLine speaks one fired reminder line. Tests replace it (the
// fireReminders invalidation test returns true without a voice session).
// Same seam idiom as openWake/newVAD in turn's listen.go.
var sayLine = turn.Say

// Start runs the weekly update check, Sunday memory rollover, reminder
// timers, and the daemon boot check. It returns when ctx is cancelled.
// audioOK and networkOK are the boot-check probes. Nil probes fail the check
// closed rather than declaring the boot healthy.
func (rt *Runtime) Start(ctx context.Context, audioOK, networkOK func() bool) {
	go rt.weeklyLoop(ctx)
	go rt.reminderLoop(ctx)
	go rt.bootLoop(ctx, audioOK, networkOK)
	go func() {
		if rt.Mem == nil {
			return
		}
		if err := rt.Mem.Rebuild(ctx); err != nil {
			log.Printf("[mem] rebuild index: %v", err)
		}
	}()
}

func (rt *Runtime) weeklyLoop(ctx context.Context) {
	for {
		checkErr := rt.maybeWeekly(ctx)
		rt.maybeRollover()
		cfg := rt.cfg()
		loc, err := cfg.Zone()
		if err != nil {
			loc = time.Local
		}
		next := update.NextCheck(rt.now(), loc, time.Weekday(cfg.V2.WeeklyDOW), cfg.V2.WeeklyHour, cfg.V2.WeeklyMinute)
		wait := retryDelay(checkErr != nil, time.Until(next))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// retryDelay is how long to sleep after a weekly check. A failed check is
// tried again in 15 minutes instead of waiting until the next Sunday.
func retryDelay(failed bool, untilNext time.Duration) time.Duration {
	if failed && (untilNext > 15*time.Minute || untilNext < 0) {
		return 15 * time.Minute
	}
	if untilNext < time.Second {
		return time.Second
	}
	return untilNext
}

func (rt *Runtime) maybeWeekly(ctx context.Context) error {
	if rt.Updates == nil {
		return nil
	}
	cfg := rt.cfg()
	loc, err := cfg.Zone()
	if err != nil {
		loc = time.Local
	}
	due := update.LastDue(rt.now(), loc, time.Weekday(cfg.V2.WeeklyDOW), cfg.V2.WeeklyHour, cfg.V2.WeeklyMinute)
	stamp := rt.stampPath()
	if stamp != "" {
		if info, err := os.Stat(stamp); err == nil && !info.ModTime().Before(due) {
			return nil
		}
	}
	if !cfg.V2.AutoUpdate {
		return nil
	}
	if _, err := rt.Updates.Weekly(ctx, true); err != nil {
		return err
	}
	if stamp != "" {
		_ = os.WriteFile(stamp, []byte(due.Format(time.RFC3339)+"\n"), 0o600)
	}
	return nil
}

func (rt *Runtime) stampPath() string {
	if rt.ConfigPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(rt.ConfigPath), "update-last")
}

func (rt *Runtime) maybeRollover() {
	if rt.Mem == nil {
		return
	}
	// Memory off means no week creation, no Expire, no model rewrite
	// (§3 truth table) — the gate is on the effective config, and it
	// runs before the cap push so an off device is completely dormant.
	if !rt.cfg().MemoryOn {
		return
	}
	// One cap read per rollover, not per fit under the store lock; only a
	// successfully-read config pushes (last-good otherwise).
	if cfgOK, ok := opendotcfg.ReadOK(rt.ConfigPath); ok {
		rt.Mem.SetMaxTok(cfgOK.V2.CoreMaxTokens)
	}
	now := rt.now()
	if err := rt.Mem.EnsureWeek(now); err != nil {
		return
	}
	// Catch-up (§4.5): ConsolidateBatch iterates unprocessed PAST week
	// files oldest-first with a marker per week file, capped at 8 per
	// run — a boot on Wednesday consolidates the missed Sunday's week,
	// not the current one. The skip/reject reason is logged here at
	// log.Printf level (Consolidate reporting), not only in an audit line.
	res, err := rt.Mem.ConsolidateBatch(now, 8, rt.consolidate)
	if err != nil {
		log.Printf("[mem] consolidation: %v", err)
		return
	}
	if res.SkipReason != "" {
		log.Printf("[mem] consolidation: %s", res.SkipReason)
	}
	if res.Quarantined > 0 {
		log.Printf("[mem] consolidation: quarantined %d unreadable line(s)", res.Quarantined)
	}
	if res.WeeksSkipped > 0 {
		log.Printf("[mem] consolidation: %d week(s) deferred to next run (batch cap)", res.WeeksSkipped)
	}
}

func (rt *Runtime) consolidate(core, week string) (string, error) {
	cfg := rt.cfg()
	if !cfg.V2.MemoryConsolidation {
		return "", errNoConsolidate
	}
	client := rt.client(cfg)
	if client == nil {
		return "", errNoConsolidate
	}
	msg, err := client.Chat(context.Background(), cfg.V2.TextModel, []llm.Message{
		{Role: "system", Content: "Rewrite CORE.md as dated lines, newest facts only, under the cap. Reply with the lines only."},
		{Role: "user", Content: core + "\n\n" + week},
	}, nil)
	if err != nil {
		return "", err
	}
	return msg.Content, nil
}

var errNoConsolidate = errString("consolidation off")

type errString string

func (e errString) Error() string { return string(e) }

func (rt *Runtime) reminderLoop(ctx context.Context) {
	if rt.Remind != nil {
		if missed, err := rt.Remind.Boot(rt.now()); err == nil {
			for _, it := range missed {
				_ = turn.Say(ctx, "While I was off: "+it.Text)
			}
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			rt.fireReminders(ctx)
			for _, title := range rt.DueAlerts(rt.now()) {
				_ = turn.Say(ctx, title)
			}
		}
	}
}

func (rt *Runtime) fireReminders(ctx context.Context) {
	if rt.Remind == nil {
		return
	}
	items, err := rt.Remind.List()
	if err != nil {
		return
	}
	now := rt.now()
	for _, it := range items {
		if it.At.After(now) {
			continue
		}
		if !sayLine(ctx, it.Text) {
			continue
		}
		_, _ = rt.Remind.Cancel(it.ID)
		if it.Left > 0 && it.Every > 0 {
			_, _ = rt.Remind.Add(it.Text, now.Add(it.Every), it.Left-1, it.Every)
		}
		rt.invalidatePrefetch()
	}
}

func (rt *Runtime) bootLoop(ctx context.Context, audioOK, networkOK func() bool) {
	if rt.Updates == nil {
		return
	}
	deadline := time.NewTimer(3 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		audio := audioOK != nil && audioOK()
		network := networkOK != nil && networkOK()
		if audio && network {
			_, rolled, err := rt.Updates.BootCheck(update.Health{DaemonUp: true, AudioOK: true, NetworkOK: true})
			if err == nil && rolled && rt.Updates.Restart != nil {
				rt.Updates.Restart("rollback")
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			_, rolled, err := rt.Updates.BootCheck(update.Health{DaemonUp: true, AudioOK: audio, NetworkOK: network})
			if err == nil && rolled && rt.Updates.Restart != nil {
				rt.Updates.Restart("rollback")
			}
			return
		case <-tick.C:
		}
	}
}
