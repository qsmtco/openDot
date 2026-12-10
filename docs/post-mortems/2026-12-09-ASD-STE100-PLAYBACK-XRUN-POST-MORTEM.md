# ASD-STE100 Playback XRUN Post-Mortem

**Date:** 2026-12-09
**Supervisor:** Supervisor
**Builder:** AlphaCoder
**Auditor:** Debugger
**Commits:** 1 (46defc1)
**Phases:** 2 (Phase 0 revert; Phase 1 helper rewrite) + 2 fix rounds
**Total bugs found:** 21 in spec audits + 5 in code audits
**Process:** spec (4 revisions, 4 adversarial audit rounds) → phased build → code audit → fix → re-audit clean → deploy → verify

---

## 1. Code Quality Grade: A- (91/100)

### Justification

The final helper is small, provably terminates, and implements an invariant rather than a
procedure. The spec loop caught 21 defects before any code existed; the code audits caught 5
more; nothing reached the device unverified. The one CRITICAL that did reach the device
(EBADFD on first write) was a genuinely untestable-offline behaviour — the kernel's SETUP-state
rejection — found by deployment and fixed within one cycle.

| Category | Score | Notes |
|---|---|---|
| Correctness | 18/20 | First deploy had the EBADFD fresh-stream miss; fixed same-session |
| Architecture compliance | 10/10 | One file, raw ioctls, INVARIANT respected throughout |
| Test coverage | 8/10 | Host tests pass but exercise none of the ioctl path (inherent) |
| Documentation | 10/10 | Spec + history comments; #707 preserved as history |
| Maintainability | 9/10 | Dead tries++ on EBADF path (cosmetic); patch-shipping doubles the diff surface |
| DX | 8/10 | Host test needs a hand-built x86_64 libtinyalsa (recipe documented) |
| **Total** | **91/100** | A- |

Deducted points:
- 2 Correctness: EBADFD initial-state miss (found on device)
- 2 Test coverage: ioctl path untestable on host
- 1 Maintainability: patch-in-submodule shipping

---

## 2. What's Good About the Code

1. **The INVARIANT formulation:** "never cause SYNC_PTR to reach the kernel; never call any
   function that does" — a rule about a syscall, not a function list. `pcm_speaker`'s preamble
   documents both banned functions with citations (pcm.c:1174-1183, 1190-1193). This is why the
   fix survived: audit round 2 caught `pcm_start()` issuing the identical forbidden ioctl that
   `pcm_prepare()` does, and the invariant form made the extension trivial.
2. **Defence in depth on the buffer contract:** Go guards (`len==0`, `size<=0`, `size>len`)
   precede `&buffer[0]` (device.go:211-216); the C `count==0` reject retained. The Go guard
   exists because the audit *reproduced the panic* rather than reasoning about it.
3. **The audit-driven acceptance criteria:** criterion 4's final form (write-loop N≈1407 ⇒
   60,032ms window at 1.0×) was derived by simulating the actual `writeLoopMeter` code, and
   the device printed **1407** — first try. Criteria that name real, computed numbers do not
   need interpretation.

---

## 3. What's Bad About the Code

1. **The untestable gap:** nothing on the host exercises the ioctl path; the first real test
   was the device. The EBADFD-on-SETUP miss lived exactly in that gap. Evolution: a bench
   harness that opens the real ALSA loopback (pcm0p) on a lab box and asserts the state
   transitions (SETUP→PREPARED→RUNNING) end-to-end.
2. **Patch-on-submodule shipping:** the fix lives as an uncommitted patch against a pinned
   SHA, invisible to `git log`, requiring README instructions to reproduce. Evolution Tier 2:
   a `make patch-state` target that verifies the working tree equals HEAD+patches, so a
   partial application cannot ship silently.

---

## 4. Bugs Found During Audit

| # | Phase | Severity | Bug | Found by | Fixed by |
|---|---|---|---|---|---|
| 1 | spec r1 | CRIT | "Sources unreadable" premise false; G1-G5 gates deferred printable facts | Debugger | AlphaCoder (r2) |
| 2 | spec r1 | CRIT | Build command cannot link (no CGO_LDFLAGS/-ltinyalsa) | Debugger | AlphaCoder (r2) |
| 3-7 | spec r1 | HIGH | const discard; EBADFD vs EBADF; pcm_prepare re-poison; C.uint contract; -tags server | Debugger | AlphaCoder (r2) |
| 8-16 | spec r1 | MED/LOW | avail_min rationale; grep scope; check-2 inversion; EINTR bound; criterion-4 proxy; cgo prose; citations; edge cases; shipping | Debugger | AlphaCoder (r2-r4) |
| 17-19 | spec r2 | HIGH/MED | criterion-4 non-discriminator; patch scope; pcm_start ban | Debugger | AlphaCoder (r3) |
| 20-21 | spec r3 | LOW/MED | N off-by-one; submodule-init prerequisite | Debugger | AlphaCoder (r4) |
| 22 | code r1 | HIGH | Go caller panics on empty buffer before C guard runs | Debugger | AlphaCoder |
| 23 | code r1 | MED | Wasted PREPARE on final try; errno masking | Debugger | AlphaCoder |
| 24-25 | code r1 | LOW | Stale #707 comment; no EBADF branch | Debugger | AlphaCoder |
| 26 | deploy | CRIT | First WRITEI on SETUP stream returns EBADFD; loop died (red ring) | Supervisor (device) | AlphaCoder (fix 2) |

Spec bugs dominated (21) and were all caught before code. The one CRITICAL that shipped
(#26) was found by the only tester that could: the device.

### Bug patterns

| Pattern | Count | Description |
|---|---|---|
| `verify-the-claim` | 12 | Spec asserted something a 1-minute command would have checked |
| `proxy-metric` | 3 | Acceptance criteria measured something other than the bug |
| `caller-contract` | 2 | C contract stated without tracing the Go caller |
| `kernel-state` | 1 | Error handled as recovery when it was initial state |

---

## 5. Process: What Worked

1. **Adversarial audit on every turn (the loop's §3.1a rule):** 4 spec rounds + 2 code rounds;
   every finding was verified empirically by the auditor (built binaries, ran greps, simulated
   the meter) before being reported. Not one finding was speculation.
2. **Worktree isolation per agent:** each agent got its own worktree + instruction files copied
   in. AlphaCoder has no shell — the split (it writes, I execute) worked because the spec
   spelled out every command with expected output.
3. **The `talk` tool for human-in-the-loop timing:** every listening test was announced
   vocally; zero missed tests from the human being elsewhere.

---

## 6. Process: What Didn't Work

1. **Cross-tree file sharing by copy:** gitignored scratch files in the main checkout are invisible to isolated worktrees; two delegation rounds were burned discovering this. Lesson: instruction files go INTO the target worktree, or the delegation references repo-relative paths that exist there.
2. **Test-rig self-sabotage:** my own experiments (kill -9 wedging the substream, a vanished
   WAV, a Ctrl-C mid-play, a muted amp) produced three false "broken" results and one
   wasted evening. Lesson: before any A/B on the device, verify preconditions in one block
   (file exists, substream closed, amp unmuted) — cheap insurance.

---

## 7. What the Code Actually Does (End-User Impact)

1. **Voice replies are clear speech.** Say the wake word → blue ring → speak → yellow ring →
   the Dot answers in a natural voice at natural speed. Code path: turn → Play → pump →
   session.Pump → WriteFrames → em_pcm_write_whole (raw WRITEI) → kernel consumes at 48,000
   frames/s (device-verified: write loop over 1407 periods = 60,032ms; appl/hw advancing in
   lockstep; owner reports clear audio, first time, 2026-12-10).
2. **Startup no longer kills the speaker.** The first write on a fresh stream (kernel SETUP
   state) takes raw-PREPARE+retry — the stream reaches RUNNING within milliseconds of Ready
   (was: speaker loop dead at boot, every turn a red ring).

---

## 8. Pre-Existing Issues Flagged (Not Caused by This Implementation)

1. **Clock resets to 2010 on every boot** (no ntpd applet in busybox; no controller to set it).
   Verified pre-existing on HEAD; documented in docs/rs03qr-bringup.md §10. *(Resolved in follow-up clean sweep via `device/internal/clock/sync.go`.)*
2. **README.md:146 patch path defect** (`git -C GoTinyAlsa apply device/patches/...` cannot
   resolve; needs `../`). Auditor-verified pre-existing. *(Resolved in follow-up clean sweep via `device/scripts/apply-patches.sh` and updated README/bringup docs.)*
3. **ReadFrames has the same unchecked `&buffer[0]`** WriteFrames had (GoTinyAlsa
   pkg/tinyalsa/audio.go). Latent, no caller passes empty. Follow-up.

---

## 9. Evolution Suggestions (Tier 2+)

| Suggestion | Effort | Impact |
|---|---|---|
| Durable clock fix (init.c HTTP-Date fallback) | 1 day | Kills the 2010-TLS failure mode for every future boot |
| ALSA loopback bench test on a host box | 2 days | Exercises the ioctl path pre-deploy; would have caught EBADFD |
| `make patch-state` verification target | 2 hrs | Guards the two-patch shipping against partial application |
| Upstream the GoTinyAlsa fix (respecting the no-push rule: as a PR from the fork) | 1 day | Removes the local-patch maintenance burden |

---

## 10. Lessons Learned / Process Rules to Carry Forward

1. **Kernel error numbers are state-dependent, not global.** The same errno (EBADFD) was
   correctly called "unreachable" for one code path and was the load-bearing failure on
   another. Trigger: any errno branch. Action: ask "which STATE does the kernel have to be in
   for this write to be the FIRST write?"
2. **Acceptance criteria must be simulated, not estimated.** Trigger: any criterion expressed
   as arithmetic on log output. Action: transcribe the logging code and simulate before
   publishing the number.

---

## 11. Sign-off

- [x] Code committed (46defc1) — push pending PM confirmation
- [x] All verification run: build, -Werror compile, host tests, both-patch apply-check, on-device criteria 1-4, human listening test
- [x] Captain notified (this post-mortem + summary)
- [ ] Tier 2+ backlog updated (clock fix is the top item)
