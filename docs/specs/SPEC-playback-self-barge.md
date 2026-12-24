# SPEC-playback-self-barge — suppress the barge gate while the speaker is playing

- Status: rev 2 (audit round 1 findings folded in: BUG #1-#6, card e19ac349)
- Authors: Supervisor
- Date: 2026-12-24
- Implements: the v0.1.15 field defect (feed card b36f61cc) — "repeatedly
  restates the same content and frequently fails to complete its thoughts"
- Touches: `device/internal/turn/listen.go`, `device/internal/turn/player.go`,
  `device/internal/turn/listen_test.go`,
  `device/internal/turn/testdata/mutations/` (R-5 header rewritten, R-11 new)

## 0. DISCOVERY — verified source facts

All citations verified against `origin/main` at `d3c4365` (v0.1.15) on
2026-12-24, and re-verified during the round-1 audit. This is a defect spec:
the defect was observed on the device, and every code fact below was read
from the shipped source.

### 0.1 The defect mechanism (measured and traced)

v0.1.15 moved the reply off the mic loop (`speak` spawns the turn goroutine,
`respond`/`Play` no longer block `runLoop`). The mic loop now drains batches
during the entire turn. `onBatch`'s `turnBusy` branch (`listen.go:264-278`)
pushes every batch's RMS/angle into the barge gate:

```go
if s.turnBusy.Load() {
    s.turnMu.Lock()
    pushed := s.hooks.Follow.Enabled && len(mono) > 0 && s.gate.Push(batchRMS(mono), angle, audioDuration(mono))
    s.turnMu.Unlock()
    if pushed { s.barge(mono); return }
    ...
}
```

During **playback** the Dot's own speaker audio bleeds into the mic. The
gate needs 300 ms of audio at or above `max(Noise*3, 0.02)` RMS with a
stable angle (`session/gate.go:16-18`). Speaker bleed at volume 127 satisfies
that; the beamformer's AEC (echo reference on Ch7/8,
`beamformer/beamformer.go:17-18`, `:443-446`) does not fully cancel it.
`barge()` then:

1. Cancels the reply mid-sentence (`playCancel`) — **"fails to complete its
   thoughts."**
2. Sets `capturing=true`; the capture records the reply's own TAIL; the
   endpoint closes on it; `feedCapture` (`listen.go:469-495`) hands the echo
   to `speak(utt)` — the model answers its own reply — **"repeatedly restates
   the same content."** (Repeatable up to `sessionMaxTurns=30`.)

### 0.2 Why v0.1.14 did not have this defect

In v0.1.14 `speak`/`respond`/`Play` ran synchronously on the loop goroutine:
`onBatch` was never called during playback. Batches queued during playback
were consumed only after `Play` returned and `holdEar` (`listen.go:212-219`)
had armed `replyDeaf` (700 ms, `player.go:39`). v0.1.14's `onBatch`
`playing`-branch gate push was unreachable in practice.

### 0.3 `playing` semantics — exact (rev-2 correction)

`s.playing` is set to true by the first successful `pumpOne`
(`player.go:169`) and cleared at four sites (`player.go:85`, `:99`, `:111`,
`:120`) — **but all four clears run BEFORE the deferred `clock.wait()`**
(`player.go:59-64`), which sleeps out the audio still queued in the speaker.
So there is a **tail window** — up to several seconds for a long reply —
where `playing=false`, the speaker is still audible, and the gate is live.
The round-1 audit's BUG #2: the spec's original claim ("exposure ≈
scheduling delay only") was false. **Rev 2 moves the clear into the defer,
after `wait`** (§2.2), closing the tail window.

### 0.4 The second gate-push site (rev-2 addition)

`feedFollow` (`respond.go:203-227`) pushes the SAME gate from the FollowUp
branch — reached when `sm.State == FollowUp`, which is true while
`afterSpeak`'s `sayFixed` line (greeting/goodbye fallback) plays at the end
of a session. `onBatch` routes to `feedFollow` BEFORE the `turnBusy`
branch (`listen.go:258-262`), so the `turnBusy` guard alone would not
protect that path. `feedFollow` needs its own playing guard (§2.3).

### 0.5 Branch 279 is LIVE, not dead (rev-2 correction)

The round-1 audit's BUG #1: `beginWakeGreet` (`listen.go:368+`) plays the
greet clip with `turnBusy=false`, `playing=true`; batches during a greet
reach the `playing` branch at `listen.go:279-283` and are dropped. Removing
it would route greet-clip batches to the wake/button branch → `begin()` could
re-fire mid-greet. **The branch is KEPT** (decision pinned; no implementer
discretion).

## 1. Problem statement

While the speaker plays audio, the barge gate must not be fed — by the
`turnBusy` branch, by `feedFollow`, or through the tail window after the
last period is pumped. Otherwise the Dot barges into its own reply and then
converses with its own echo.

## 2. The change

### 2.1 `onBatch` — gate suppression while playing (turnBusy branch)

In `device/internal/turn/listen.go`, the `turnBusy` branch (lines 264-278)
gains a playing guard **before** the gate push:

```go
if s.turnBusy.Load() {
    if s.playing.Load() {
        // The speaker is emitting: reply or ack clip. Feeding the gate now
        // is how the Dot barges into its own voice (v0.1.15 field defect,
        // feed card b36f61cc): speaker bleed crosses the gate floor, cancels
        // the reply mid-sentence, and the barge capture then records the
        // reply's tail and answers it. Barge during Decide (playing=false)
        // is untouched below.
        s.wake.Store(false)
        s.button.Store(false)
        return
    }
    // (existing gate push, unchanged)
```

The `playing` branch at `listen.go:279-283` is **kept unchanged** — it is
live for greet/sayFixed-clip paths where `turnBusy` is false (§0.5).

### 2.2 `Play` — clear `playing` after the audio has drained (player.go)

The four inline `playing.Store(false)` sites (`player.go:85`, `:99`,
`:111`, `:120`) are **removed**; the flag is cleared in the existing
defer, AFTER `clock.wait`:

```go
defer func() {
    clock.wait(ctx, &hadAudio)
    playing.Store(false) // after the queued audio drained — the speaker is
                         // silent now; clearing earlier reopens the tail
                         // window (audit r1 BUG #2)
    if !closed && ctx.Err() != nil {
        spk.EndStream() // release Flush's discard-until-EOS
    }
}()
```

Notes:
- The `errNoAudio` return (`player.go:115-117`) never set `playing`; the
  defer's unconditional clear is safe because the flag was false on entry
  (the previous Play's defer cleared it) — and `playing` is
  caller-supplied (`&s.playing`) and single-owner per Play.
- `wait` itself no-ops when `!hadAudio` (`player.go:146-148`), so the
  no-audio path clears instantly.
- `Busy()` (`listen.go:80`) reads `capturing || playing` — it stays true
  through the tail, which now matches the audible truth.
- Barge semantics unchanged: `barge()` cancels `turnCtx`, `wait` returns on
  `ctx.Done()` immediately, the defer clears `playing` right after — the
  barge's capture opens with the speaker already flushed.

### 2.3 `feedFollow` — same playing guard (respond.go)

At the head of `feedFollow` (`respond.go:203`), before the
`followBuf`/gate work:

```go
if s.playing.Load() {
    return // a sayFixed line is playing; its bleed must not open a capture
}
```

`playing` is an atomic read outside `turnMu` — same pattern as `onBatch`'s
branch order. This keeps the guard total across both gate-push sites.

### 2.4 Echo exposure windows (analysis — no further code)

1. **Tail window:** CLOSED by §2.2 (`playing` now covers the drain).
2. **Post-holdEar:** `replyDeaf` (700 ms) arms in `holdEar` after the defer
   completes; the speaker has been silent for the whole drain, so there is
   no residual echo to capture. Exposure ≈ scheduling delay only.
3. **Legitimate-barge tail capture:** a REAL user barge in the final
   ~200 ms of playback records a reply fragment in the capture. Accepted:
   the user chose to interrupt; the model hears its own tail plus the user
   and historically handles this. If it proves annoying, a capture-side
   pre-roll trim is a follow-up (out of scope).
4. **Ack clips:** suppressed by §2.1 during playback; after the clip,
   `playing=false`, `turnBusy=true` — the gate is live, which is correct
   (a real interrupt during a lookup still works).

### 2.5 Files not changed

`ack.go`, `gate.go`, `provider.go`, `respond.go` (except §2.3's guard),
`opendotcfg`, `setup`, `runtime`: byte-identical. Barge-during-Decide, the
streaming resampler, and the timeout machinery are untouched.

## 3. Tests

### 3.1 New node: `TestOnBatchDuringPlayingDoesNotBarge`

`listen_test.go`. Via `replyTestSession` (parked Decide, `turnBusy=true`,
no ack clip): set `s.playing.Store(true)`; feed the loud-audio loop (30 ×
`onBatch(loudMono(20))`, 15 ms apart). Assert: `capturing` stays false,
`turnGen` unchanged, wake/button cleared. Then `s.playing.Store(false)` and
repeat the loop: the barge MUST fire (`capturing` true, `turnGen` bumped).
One node, both directions.

### 3.2 New node: `TestPlayingCoversTheDrainTail` (R-12)

`player_test.go`. A `blockingSpeaker`-style speaker that records
`playing` at `PumpPeriod` return and at a deferred probe: pump two periods,
have the clock's `wait` park (a wait hook or a slow period), and assert
`playing` is still true while audio is queued — the audit's BUG #2
regression pin. Concrete shape: a test speaker whose `PumpPeriod` enqueues
and never blocks, plus a `Play` with a body long enough that `wait` sleeps
≥50 ms; assert `playing.Load()` is true on a probe goroutine during the
sleep, and false only after `Play` returns. The implementer may use the
existing `memSpeaker`/`blockingSpeaker` idioms.

### 3.3 Re-shaped `TestBargeDuringReplyOpensCapture` (R-5)

Barge moves to the Decide phase (`playing=false`): `go s.speak(...)` →
parked Decide → onBatch loop fires barge → release → the stale-skip
discriminator (`deafUntil` zero, `capturing` true) as today. The
`blockingSpeaker` machinery is dropped unless the implementer needs it for
the mutant kill. **R-5 registry header rewritten** (audit BUG #6): the node
now barges during Decide; the mutant (inline speak) still kills — mutant's
inline `holdEar` arms `deafUntil` inside the node's read window. Regenerate
`R-5.diff` only if the anchor moved (it should not: the mutant targets
`speak`'s launch line, untouched by rev 2).

### 3.4 New registered mutation: `R-11.diff` (audit BUG #5)

Mutant: delete the playing guard in `onBatch`'s `turnBusy` branch (restore
the bare gate push). Node: `TestOnBatchDuringPlayingDoesNotBarge` — the
playing-phase assertions fail under the mutant (barge fires, capturing
true). Registered at
`device/internal/turn/testdata/mutations/R-11.diff` with the house prose
header.

### 3.5 Existing tests that must keep passing

`TestWakeWhilePlayingIsIgnored`, `TestBargeDuringDecideNoRace` (R-6),
`TestBargedTurnSkipsTeardown` (R-7), `TestHeyGenPCMPlaysAtThePlayerRate`,
`TestCancelledPlayStillEndsStream` (R-9), `TestPlayReturnsOnCancelledCtx`
(R-8). Note for R-9/R-8: §2.2 reorders `playing` clears relative to
`EndStream` — their assertions are about `EndStream` and ctx-return, not
`playing`; verify and update only if they pin the old clear order.

## 4. Scope

| File | Change |
|---|---|
| `device/internal/turn/listen.go` | +8/−0: playing guard in the turnBusy branch (§2.1); branch 279 kept |
| `device/internal/turn/player.go` | +3/−5: defer clears `playing` after `wait` (§2.2) |
| `device/internal/turn/respond.go` | +4/−0: feedFollow playing guard (§2.3) |
| `device/internal/turn/listen_test.go` | §3.1 node; §3.3 re-shape |
| `device/internal/turn/player_test.go` | §3.2 node |
| `device/internal/turn/testdata/mutations/R-5.diff` | header rewrite only |
| `device/internal/turn/testdata/mutations/R-11.diff` | NEW (§3.4) |

## 5. Acceptance

- R-11 (new): `TestOnBatchDuringPlayingDoesNotBarge` passes on the fixed
  tree; `R-11.diff` mutant makes it fail.
- R-12 (new): `TestPlayingCoversTheDrainTail` passes fixed; the mutant
  that restores an inline `playing.Store(false)` (before `wait`) makes it
  fail — register as `R-12.diff`.
- R-5 (re-shaped): passes fixed; inline-speak mutant kills.
- R-6/R-7/R-8/R-9: unchanged, must keep passing (R-8/R-9 re-verified
  against §2.2's reorder).
- Full `internal/turn` package passes; `-race` clean; gofmt clean.

## 6. Out of scope, with the tradeoff stated

- **Real-voice barge during playback is now impossible** (any phase). This
  restores v0.1.14 behaviour exactly and cures the self-barge defect; the
  cost is that a user cannot shout down a long reply — they must wait for
  it to finish or press the button (button-press close still works:
  `Trigger` → `closeButton` does not consult `playing`). A raised
  gate-floor variant that admits real speech but rejects AEC residual can
  return as a follow-up once the on-device AEC residual profile is
  measured.
- Capture-side pre-roll trim for legitimate-barge tail capture (§2.4.3).
- The `playCancel` CAS-ification LOW from the v0.1.15 audit.
