# SPEC: ASD-STE100 — Playback writes bypass tinyalsa's SYNC_PTR (direct WRITEI_FRAMES ioctl)

**Date:** 2026-12-09 (date of the live on-device measurement quoted below)
**Author:** Spec writer (AlphaCoder), under steel-framed spec-writer instructions (`docs/specs/instructions/ASD-STE100-SPECWRITER-PROMPT.md`)
**Status:** Draft — for implementation
**Implements:** Task `docs/specs/instructions/ASD-STE100-SPEC-WRITER-TASK.md` (asd-ste100)
**Depends on:** `device/patches/gotinyalsa-arm-uint.patch` applied to the GoTinyAlsa submodule at pinned SHA `87dafa7032286031c63aa7ec95779b032d31f2b8`
**Target branch:** main (superproject); GoTinyAlsa submodule SHA does **not** move (see §2.0)

> Architecture compliance: there is no `ARCHITECTURE.md` in this tree (verified by search — see Discovery). The governing in-tree rules are the README's GoTinyAlsa section (`README.md` lines 142–149: pinned SHA, `device/go.mod` replace to `../GoTinyAlsa`, local `gotinyalsa-arm-uint.patch`, "Do not commit a new GoTinyAlsa SHA for that patch") and the device speaker's existing ownership of the ALSA write path (`device/internal/bindings/speaker/pcm_speaker.go`). This spec changes no ownership: the fix is inside the submodule's existing write helper, and the speaker-side config is restored, not redesigned.

---

DISCOVERY:
- Read `docs/specs/instructions/ASD-STE100-SPECWRITER-PROMPT.md` (steel-framed prompt, in full): Rules 1–10 incl. mandatory discovery block (Rule 1), traced code paths (Rule 2), verified signatures (Rule 3), enumerated exceptions (Rule 4), verified key structures (Rule 5), return-value handling (Rule 6), no "should work" samples (Rule 7), files-not-changed list (Rule 8), self-audit (Rule 9), four completion checks (Rule 10); SPEC template §§1–9 used below.
- Read `docs/specs/instructions/ASD-STE100-SPEC-WRITER-TASK.md`: root cause, agreed fix design, Phase 0 revert list, acceptance criteria, out-of-scope list, build/deploy facts — all device/source facts in §§1, 5, 6 are copied from it and flagged `SUPERVISOR-VERIFIED`.
- Read `device/internal/bindings/speaker/pcm_speaker.go` lines 1–110, 330–410, 556–715, 735–784: `periodSize=2048`; hardware tier `alsaPeriodSize=2048`, `alsaPeriodCount=4`, `alsaBufferFrames=8192` (lines 42–44); ALSA config at lines 345–354 is `StartThreshold: alsaPeriodSize` (2048), `StopThreshold: alsaBufferFrames` (8192), `SilenceThreshold: alsaBufferFrames` (8192), `Channels: 2`, `SampleRate: 48000`, `Format: PCM_FORMAT_S16_LE` — i.e. this tree already matches the pre-experiment state Phase 0 must restore; `silenceLoop()` (line 568) paces itself on `p.pump(out)` (line 684) and **exits the loop on pump error** (lines 684–687, `deadCh` closed on exit); `pump()` (lines 741–753) writes one mixed period in hardware-period pieces via `p.session.Pump(out[off:end])`, chunk `alsaPeriodSize*4` bytes stereo S16, returning the first error; completion log line `[speaker] %s stream complete … (periods=%d underruns=%d …)` at lines 769–772 (acceptance criterion 4 reads this); `session *tinyalsa.AudioSession` (line 85).
- Read `device/internal/bindings/speaker/pcmstatus.go` (whole): `statusPath(card, device)` formats `/proc/asound/card%d/pcm%dp/sub0/status` — the exact file acceptance criteria 1–2 read; `pcmDelay()` parses `state: RUNNING` + `delay:` from it. No `hwParamsPath` symbol exists in this worktree.
- Read `device/internal/bindings/speaker/writeloop_bench.go` (whole): bench-only `writeLoopMeter`; period duration computed as `float64(periodSize)*1000/48000` ms = 42.67ms at 2048 frames/48kHz (line 40) — the "periods × 42.67ms" yardstick in acceptance criterion 4. No `requestedRing` symbol exists in this worktree.
- Read `device/patches/gotinyalsa-arm-uint.patch` (whole): changes `internal/tinyapi/pcm.go` threshold assignments from `C.ulong(...)` to `C.uint(...)` for `start_threshold`, `stop_threshold`, `silence_threshold`. This change MUST survive Phase 0 (task + README lines 142–146).
- Read `README.md` lines 135–160 and `.gitmodules`: GoTinyAlsa submodule pinned at `87dafa7032286031c63aa7ec95779b032d31f2b8`, `device/go.mod` replaces `github.com/Binozo/GoTinyAlsa` with `../GoTinyAlsa`; tinyalsa v2.0.0 is cloned/built outside the NDK sysroot and statically linked (`libtinyalsa.a`); "Do not commit a new GoTinyAlsa SHA for that patch, and do not push `wilbowes/GoTinyAlsa`" (line 149).
- Searched this worktree for `em_pcm_write_whole`, `pcm_get_poll_fd`, `pcm_bytes_to_frames`, `SetAvailMin`, `KernelAvailMin`, `alsaring`, `probe_resample`, `hwParamsPath`, `requestedRing`, `openRing`: **zero matches outside the task file**. `device/internal/bindings/speaker/` contains no `alsaring.go`/`alsaring_test.go`; `device/internal/turn/` contains no `probe_resample_test.go`.
- **Discovery correction [AUDITOR-VERIFIED] (Bug #1/#14):** the spec-writer worktree had `GoTinyAlsa/` as an **uninitialised submodule directory (empty)**, but the submodule/headers are NOT unreadable in principle: the main worktree (`$REPO_ROOT`) has `GoTinyAlsa/` populated, and `$TINYALSA_DIR` holds the full tinyalsa v2.0.0 source + headers + `build-armv7a/libtinyalsa.a`. This sandbox cannot read those paths, so every such fact below is copied from the audit marked `[AUDITOR-VERIFIED]` and the former builder gates G1–G5 are deleted (facts now stated, §2.1). Line citations for `pcm_speaker.go` in this spec are stated as `HEAD:<file>:<line>` where they refer to shipped HEAD: the spec-writer worktree is HEAD MINUS the voice-headroom block (it lacks `applyVoiceHeadroom` at HEAD:`pcm_speaker.go:581-584`, a shipped HEAD feature). Phase 0 does **NOT** remove the headroom pad — it reverts `pcm_speaker.go` TO HEAD, which restores it [AUDITOR-VERIFIED].
- Architecture owner: `device/internal/bindings/speaker` (PcmSpeaker/silenceLoop) owns playback pacing and ALSA config; the GoTinyAlsa submodule (`internal/tinyapi`) owns the C write helper `em_pcm_write_whole` — SUPERVISOR-VERIFIED (task) that this helper exists there and is the only file the fix touches.
- Existing patterns: speaker-side pattern is "pump errors are fatal to the loop, never swallowed" (pcm_speaker.go:684–687); submodule pattern is "local arm fix carried as an uncommitted patch at a pinned SHA" (README:149, `gotinyalsa-arm-uint.patch`). The fix copies both.

> **A spec is a contract. If it has a bug, the implementer will ship that bug. Verify everything.** (steel-framed prompt)
>
> Every fact below is either (a) verified in-tree during Discovery (file:line cited), (b) flagged `SUPERVISOR-VERIFIED` and copied from the task, or (c) flagged `[AUDITOR-VERIFIED]` and copied from the adversarial audit, which verified it against the real tinyalsa v2.0.0 / GoTinyAlsa / NDK sources in the main worktree (this sandbox cannot read those sources; the facts are pasted exactly, not re-derived). The former builder gates G1–G5 are deleted — the facts they gated on are now stated in §2.1. Rule 7: the C algorithm in §2.1 is stated as steps + errno table against the auditor-verified current function body (HEAD:`device.go:21-28`).

---

## 1. Overview

### 1.1 Problem (SUPERVISOR-VERIFIED — copied from task)

> ROOT CAASD (proven): The daemon's voice playback streams sit in XRUN with the DAC not running, because every deployed server binary (server_a..server_e, and any build of this tree) statically links tinyalsa v2.0.0 (libtinyalsa.a built from $TINYALSA_DIR), NOT Amazon's /system/lib/libtinyalsa.so. Verified by readelf -d on the binaries: NEEDED entries are libm.so, libdl.so, liblog.so, libc.so only; nm shows pcm_state/pcm_write in .text.
> Mechanism: on this 32-bit ARM kernel (3.18.19, CONFIG_ARM) ALSA rejects status/control mmap with -ENXIO, so pcm_hw_mmap_status() falls back to a zeroed calloc sync_ptr block. tinyalsa v2.0.0's pcm_write -> pcm_generic_transfer (src/pcm.c:1628) calls pcm_state() (src/pcm.c:1405) on EVERY transfer, which issues SNDRV_PCM_IOCTL_SYNC_PTR with flags=0 — pushing the zeroed userspace control block (appl_ptr=0, avail_min=0) into the kernel, overwriting the kernel's appl_ptr and avail_min. Write #1 starts DMA; write #2 (~1ms later) rewinds kernel appl_ptr to 0, so avail = hw_ptr(48) + buffer(8192) - 0 = 8240 >= stop_threshold(8192) -> STATE_XRUN (-EPIPE); pcm_generic_transfer silently does pcm_prepare + retries (unless PCM_NORESTART), so writes never block (~76.5/s = 3.26x realtime), daemon telemetry says underruns=0, and the reply plays as sparse fragments = the garbled warble. Live proof: /proc/asound/card0/pcm23p/sub0/status shows state: XRUN, hw_ptr: 48, appl_ptr: 0, avail: 8240, avail_max: 8848 (measured 2026-12-09).
> tinyplay works because it links Amazon's /system/lib/libtinyalsa.so, whose pcm_write issues only SNDRV_PCM_IOCTL_WRITEI_FRAMES without the SYNC_PTR; live tinyplay sw_params show avail_min: 1, state RUNNING. Mic capture works because HTimestamp() calls pcm_avail_update() (SYNC_PTR with APPL|AVAIL_MIN) before each pcm_read, keeping the pointers sane.

Consequence, in-tree verified: the speaker loop paces on ALSA writes (`pcm_speaker.go:556–559` — "ALSA blocks in Pump at realtime rate, so there is no timer anywhere"). The SYNC_PTR bug breaks exactly that pacing assumption: writes return immediately at ~3.26× realtime, so periods are consumed as fragments instead of being clocked out by the DAC.

### 1.2 Solution summary

Rewrite `em_pcm_write_whole` in `GoTinyAlsa/internal/tinyapi/device.go` **only**, so it issues `SNDRV_PCM_IOCTL_WRITEI_FRAMES` directly on the pcm fd — never `pcm_write`, never any `SYNC_PTR` — preserving the existing signal-blocking behaviour. Phase 0 first reverts the uncommitted supervisor experiments so the tree builds from the known pre-experiment state (HEAD + arm-uint patch) plus this one fix. No threshold, period, resampler, or mic-path change.

### 1.3 Scope

| In scope | Out of scope (SUPERVISOR-VERIFIED, task) |
|---|---|
| Phase 0: revert uncommitted experiments (listed §2.0), delete untracked experiment/probe files | The 2010-clock bug (ntpd applet missing) — `docs/rs03qr-bringup.md` §10, separate fix |
| Phase 1: rewrite `em_pcm_write_whole` in `GoTinyAlsa/internal/tinyapi/device.go` (§2.1), cgo preamble includes if needed | The silero SIGBUS issue — already fixed and documented |
| Device verification per §6 criteria 1–5 | Any change to period size/count, thresholds, resampler, headroom pad (applied 2026-12-05, in HEAD), or the mic path |
| Host tests `device/internal/bindings/speaker/`, `device/internal/turn/` still pass (§5) | Committing a new GoTinyAlsa submodule SHA (README rule — see §2.0 critical note) |

Architecture principles that apply: (1) single fix site — the speaker loop and its config stay untouched post-revert; (2) "pump error is fatal and logged, never swallowed" (in-tree, `pcm_speaker.go:684–687`); (3) submodule stays at the pinned SHA with local changes only.

---

## 2. Changes by File

### 2.0 Phase 0 — prerequisite revert (before any fix code)

SUPERVISOR-VERIFIED (task): the working tree in the implementation checkout carries uncommitted supervisor experiments. **In this spec-writer worktree those experiments are already absent** (Discovery: no `SetAvailMin`/`KernelAvailMin`/`alsaring*`/`probe_resample*` symbols or files). Phase 0 is therefore executed in whichever checkout implements this spec, and is a **no-op where already satisfied** — the builder must inspect before reverting, never blindly `git checkout` over work that is already correct.

Revert target (SUPERVISOR-VERIFIED): **HEAD (git) + `device/patches/gotinyalsa-arm-uint.patch` applied to the GoTinyAlsa submodule** — how the tree ships (README:144–147).

| File | Phase 0 action (SUPERVISOR-VERIFIED list) |
|---|---|
| `device/internal/bindings/speaker/pcm_speaker.go` | Revert experiments A/B/C wiring (`openRing`/`openSession`/`SetAvailMin`) to HEAD. Post-revert config must read `StartThreshold: alsaPeriodSize`, `StopThreshold: alsaBufferFrames`, `SilenceThreshold: alsaBufferFrames` — verified present in this worktree at lines 345–354. |
| `device/internal/bindings/speaker/pcmstatus.go` | Revert `hwParamsPath` addition to HEAD. (`statusPath`/`pcmFree`/`pcmOwner`/`pcmDelay` stay — verified in-tree.) |
| `device/internal/bindings/speaker/writeloop_bench.go` | Revert `requestedRing` use to HEAD. (Bench meter + 42.67ms formula stay.) |
| `device/internal/bindings/speaker/alsaring.go`, `alsaring_test.go` | **DELETE** (untracked experiment files; their ringGeometry/threshold logic reverts with them). Already absent here. |
| `device/internal/turn/probe_resample_test.go` | **DELETE** (untracked supervisor probe). Already absent here. |
| `GoTinyAlsa/internal/tinyapi/pcm.go` + `GoTinyAlsa/pkg/pcm/config.go` | Revert `KernelAvailMin` field + forwarding to HEAD, **then re-apply `device/patches/gotinyalsa-arm-uint.patch`** — the `C.ulong`→`C.uint` threshold change MUST be preserved (patch read in Discovery; README:142). |
| `GoTinyAlsa/internal/tinyapi/device.go` | Revert `SetAvailMin` + `em_pcm_set_avail_min` additions to HEAD + patch state. Phase 1 then edits this file. |
| `GoTinyAlsa/pkg/tinyalsa/audiosession.go` | Revert `SetAvailMin` passthrough to HEAD. |

**CRITICAL (SUPERVISOR-VERIFIED + README:149):** the GoTinyAlsa submodule must stay at `87dafa7032286031c63aa7ec95779b032d31f2b8` with local changes only; **NEVER commit a new submodule SHA**.

**Shipping resolution [AUDITOR-VERIFIED] (Bug #16 — replaces the former "open question"; supervisor ratifies):** Phase 1's `device.go` change ships as a **SECOND patch file, `device/patches/gotinyalsa-writei-frames.patch`, applied AFTER `gotinyalsa-arm-uint.patch`** per the README's existing pattern; the submodule SHA does **not** move. This spec's "device.go ONLY" constraint refers to the code change surface in Phase 1.

The Phase 1 patch MUST be generated SCOPED to the one file [AUDITOR-VERIFIED] (NEW-2):
```
git -C GoTinyAlsa diff -- internal/tinyapi/device.go \
    > device/patches/gotinyalsa-writei-frames.patch
```
An UNSCOPED `git diff` also captures the arm-uint patch's hunks (that patch is uncommitted) and FAILS to apply on top of `gotinyalsa-arm-uint.patch` [AUDITOR-VERIFIED: "patch failed: internal/tinyapi/pcm.go:96"]. Scoped generation applies cleanly. Verify: `git -C GoTinyAlsa apply --check ../device/patches/gotinyalsa-writei-frames.patch` (run from the superproject root; `git -C` changes the cwd, so a RELATIVE patch path must be prefixed with `../` to reach the superproject's `device/patches/`; an absolute path also works) from a clean HEAD+arm-uint tree, and confirm the patch mentions ONLY `internal/tinyapi/device.go`. [AUDITOR-VERIFIED: "can't open patch ... No such file or directory" for the un-prefixed relative form; the `../`-prefixed form works, exit 0.]

Note: The README's documented form (`README.md:146`, "git -C GoTinyAlsa apply device/patches/gotinyalsa-arm-uint.patch") has the same path defect and must be fixed to the `../`-prefixed form as a follow-up; this spec uses the corrected form. (The README is NOT edited under this spec — flag only.)

Phase 0 verification (all must pass before Phase 1) — scoped to the **pre-Phase-1 expected shipping state (HEAD + arm-uint patch applied)** [AUDITOR-VERIFIED] (Bug #10, corrected in revision 2: the arm-uint patch is a WORKING-TREE change, so `git diff` vs HEAD shows its hunks — HEAD has `C.ulong`; that is expected and correct, NOT leftover experiment debris. The former revision-1 wording was INVERTED and could not pass):
0. **Prerequisite — the submodule must be initialised before ANY check below** [AUDITOR-VERIFIED]:
   `git submodule update --init GoTinyAlsa`
   `git -C GoTinyAlsa rev-parse HEAD` — must print `87dafa7032286031c63aa7ec95779b032d31f2b8`
   (Without this, `git -C GoTinyAlsa rev-parse HEAD` prints the SUPERPROJECT's HEAD — `8c55e7d...` — and check 3's submodule grep exits 2 with "No such file or directory" instead of 1 with no matches. Both look like passes to a careless eye.)
1. `git -C GoTinyAlsa rev-parse HEAD` == `87dafa7032286031c63aa7ec95779b032d31f2b8` (meaningful only after check 0).
2. After Phase 0, the submodule working tree must equal:
     - `internal/tinyapi/pcm.go` : HEAD's file + the arm-uint patch ONLY (the three threshold lines are `C.uint`; the `KernelAvailMin`/`avail_min` lines are ABSENT)
     - `pkg/pcm/config.go` : identical to HEAD (no `KernelAvailMin`)
     - `pkg/tinyalsa/audiosession.go` : identical to HEAD (no `SetAvailMin`)
     - `internal/tinyapi/device.go` : identical to HEAD (no `SetAvailMin` / `em_pcm_set_avail_min`)
   Verify by CONTENT, not by diff-vs-HEAD semantics confusion:
     `git -C GoTinyAlsa diff -- internal/tinyapi/pcm.go` — MUST show exactly the three `C.ulong`->`C.uint` threshold hunks
     `git -C GoTinyAlsa diff -- pkg/pcm/config.go pkg/tinyalsa/audiosession.go` — MUST be EMPTY
     `git -C GoTinyAlsa diff -- internal/tinyapi/device.go` — MUST be EMPTY at Phase 0 (non-empty only after Phase 1)
   The arm-uint patch is a WORKING-TREE change, so `git diff` vs HEAD shows it. That is expected and correct; it is NOT leftover experiment debris. [AUDITOR-VERIFIED reproduction of a perfect Phase 0 (clone at 87dafa70 + arm-uint patch + experiments reverted): `git diff --stat` shows "internal/tinyapi/pcm.go | 6 +++---" with exactly the three hunks, and `config.go` / `audiosession.go` / `device.go` show NO DIFF AT ALL.] (Pre-Phase-1 scope per Bug #16; after Phase 1, `device.go`'s diff becomes non-empty with the function-rewrite hunks — see §5 step 5.)
3. Scoped grep over the WORKING TREE (plain `grep -r`, NOT `git grep` — `git grep` searches tracked files only and would MISS a leftover UNTRACKED `alsaring.go`, exactly a file Phase 0 must delete; after the `pcm_speaker.go` revert no tracked file references its symbols, so the leftover would be silently dead code compiling into the speaker package) [AUDITOR-VERIFIED]:
   `grep -rnE "SetAvailMin|KernelAvailMin|em_pcm_set_avail_min|hwParamsPath|requestedRing|alsaring|probe_resample" device/ GoTinyAlsa/ --exclude-dir=.git`
   plus, for the submodule (also working-tree):
   `grep -rnE "SetAvailMin|KernelAvailMin|em_pcm_set_avail_min" GoTinyAlsa/internal GoTinyAlsa/pkg`
   Both must return ZERO matches. (Scope is `device/` + `GoTinyAlsa/` only — local scratch dirs and `docs/specs/instructions/` are records/transcripts excluded by design, per Bug #9.)
4. The untracked experiment files are GONE (and no other untracked file was removed):
   `git status --porcelain --untracked-files=all` — no `alsaring*`/`probe_resample*`
   `test ! -e device/internal/bindings/speaker/alsaring.go`
   `test ! -e device/internal/bindings/speaker/alsaring_test.go`
   `test ! -e device/internal/turn/probe_resample_test.go`

### 2.1 Phase 1 — the fix: `GoTinyAlsa/internal/tinyapi/device.go` ONLY

SUPERVISOR-VERIFIED design (task, reproduced exactly): rewrite `em_pcm_write_whole` so it issues `SNDRV_PCM_IOCTL_WRITEI_FRAMES` directly on the pcm fd, with signal blocking preserved, `struct snd_xferi` setup, up-to-3-tries retry policy, and the same 0/negative return contract.

#### Resolved facts (former gates G1–G5 — resolved by audit, gates deleted) [AUDITOR-VERIFIED]

The earlier draft gated G1–G5 on the builder because it claimed the submodule/headers "could not be read here". That premise was false (Discovery correction): the main worktree has `GoTinyAlsa/` populated and `$TINYALSA_DIR` is readable there. The auditor resolved every gate; the facts are pasted here verbatim:

- **G1 resolved — fd accessors:** both accessors exist and are exported (`nm -g libtinyalsa.a` shows `T pcm_get_file_descriptor`, `T pcm_get_poll_fd`). `pcm_get_file_descriptor` is const-qualified, declared `pcm.h:312`; `pcm_get_poll_fd` at `pcm.h:350`. Use `pcm_get_file_descriptor` (already used by the existing helper set).
- **G2 resolved — conversion + ioctl/struct:** `pcm_bytes_to_frames(const struct pcm *, unsigned int)` at `pcm.h:324`. `struct snd_xferi` at NDK `sound/asound.h:397-401`: fields are `snd_pcm_sframes_t result` (SIGNED), `void __user *buf`, `snd_pcm_uframes_t frames` (UNSIGNED). `SNDRV_PCM_IOCTL_WRITEI_FRAMES = _IOW('A',0x50,struct snd_xferi)` (`asound.h:481`); `SNDRV_PCM_IOCTL_PREPARE = _IO('A',0x40)` (`asound.h:471`).
- **G3 resolved — current body:** the current body is `device.go:21-28`, a 6-line `pcm_write` wrapper with the signal block. Preserve its `sigfillset`/`pthread_sigmask` block verbatim (EchoMuse #707: a signal mid-WRITEI truncates the write silently).
- **G4 resolved — headers:** all three headers resolve and `asound.h` compiles cleanly under `armv7a-linux-androideabi22-clang` with the tinyalsa include path. Add the missing `<linux/types.h>` note (`__user` depends on it via `linux/compiler.h:15`).
- **G5 resolved — Go call chain:** `AudioSession.Pump -> PcmDevice.WriteFrames -> em_pcm_write_whole`; non-zero return -> `errors.New("couldn't write frames: ...")` at `device.go:155-162`.

> **INVARIANT [AUDITOR-VERIFIED] (Bug #5 / NEW-3 — the recovery path must not re-introduce the bug):** the helper must never cause `SNDRV_PCM_IOCTL_SYNC_PTR` to reach the kernel, and must never call any tinyalsa function that does. That bans BOTH `pcm_prepare()` (`pcm.c:1174-1183 -> pcm_sync_ptr(APPL|AVAIL_MIN)`, which pushes the ZEROED control block into the kernel, `pcm.c:596-620` — the exact corruption being fixed) AND `pcm_start()` (`pcm.c:1190-1193 -> pcm_sync_ptr(pcm, 0)` — the identical forbidden corruption). Use raw ioctls only: `SNDRV_PCM_IOCTL_PREPARE` (`_IO('A',0x40)`).
>
> Stream-state note: after raw PREPARE the stream is PREPARED, not RUNNING. The retry's `WRITEI_FRAMES` must be relied upon to auto-start it — the kernel starts the stream when queued frames reach `start_threshold`. This holds ONLY because `StartThreshold == alsaPeriodSize == 2048` and `pump()` writes 2048-frame chunks (`pcm_speaker.go:746`). Do NOT add an explicit `SNDRV_PCM_IOCTL_START` ioctl: it is not needed, and its tinyalsa wrapper (`pcm_start()`) re-introduces the `SYNC_PTR`.

#### Algorithm (state precisely; implement against the resolved facts above)

1. **Block signals first**, using the function's existing block (preserved verbatim, G3/`device.go:21-28`): `sigfillset` + `pthread_sigmask(SIG_BLOCK, …)`, saving the previous mask. The mask stays blocked across the whole ioctl sequence and is **restored on every exit path** (success, handled retry, and failure) before returning. Note (Bug #11): `pthread_sigmask`'s return is today **not checked** — state this in the implementation; #707's protection is void if that call fails, so the check must be added (or its absence explicitly recorded). The fix does not silently swallow a mask failure.
2. **Reject empty input before touching the buffer** (Bug #6/#15): if `count == 0`, fail (return negative) **before** dereferencing `&buffer[0]`. `WriteFrames` does `unsafe.Pointer(&buffer[0])` with no length check — a zero-length `Pump` panics today; the helper (or the Go caller) must reject `count==0` before touching the buffer. (This corrects the earlier draft's false "no Go panics" claim.)
3. **Resolve the fd** via `pcm_get_file_descriptor` (G1, const-qualified, `pcm.h:312`) on the pcm handle, once, before the loop. If it reports failure (-1), fail immediately with a negative return; never ioctl on an invalid fd.
4. **Build the transfer**: `frames = pcm_bytes_to_frames(pcm, count)` (`pcm.h:324`, `pcm_bytes_to_frames(const struct pcm *, unsigned int)`); `struct snd_xferi xfer` with field types stated verbatim (Bug #3): `snd_pcm_sframes_t result` (SIGNED), `void __user *buf`, `snd_pcm_uframes_t frames` (UNSIGNED) (`asound.h:397-401`). The exact assignment is `xfer.buf = (void *)(uintptr_t)data;` — a plain `xfer.buf = data` does not compile clean (assigning `void*` from `const void*` discards qualifiers). `xfer.frames = frames`, `xfer.result = 0`. Reset `xfer.result = 0` before **every** attempt. **Compile gate:** the rewritten file must compile clean under `armv7a-linux-androideabi22-clang -Wall`.
5. **Up to 3 tries that consume a try**, per attempt:
   - `rc = ioctl(fd, SNDRV_PCM_IOCTL_WRITEI_FRAMES, &xfer)` where `SNDRV_PCM_IOCTL_WRITEI_FRAMES = _IOW('A',0x50,struct snd_xferi)` (`asound.h:481`).
   - `rc == 0`: **success iff `frames > 0 && xfer.result == frames`** → restore mask, return 0. `xfer.result != frames` on a 0 return is a failure (partial write; also `frames==0` must FAIL, not vacuously succeed — §8) → restore mask, return negative. `xfer.result > frames` is likewise failure (§8). Never report success on a short write.
   - `rc < 0`, capture `errno` immediately:
     - `EINTR` → retry **without consuming a try**, but **bounded** (Bug #11): cap consecutive EINTRs (e.g. 16), then fail with `-EINTR`. The EINTR branch is unreachable while the mask is held (a blocked signal cannot interrupt a blocking syscall); it is retained only for the `pthread_sigmask`-failure case, and because it consumes no try it must be capped so it cannot spin forever (see §8).
     - `EPIPE` or `ESTRPIPE` → issue the raw `SNDRV_PCM_IOCTL_PREPARE` ioctl (`_IO('A',0x40)`, `asound.h:471`) on the fd — **never** `pcm_prepare()` (INVARIANT above) — then retry (this attempt consumed a try). **Spec decision:** if the PREPARE ioctl itself fails, stop and return negative (its errno) — do not loop blindly on a stream that cannot prepare.
     - `EBADF` (errno 9) → fd dead, PREPARE cannot recover it → **fail fast, no retry** (Bug #4 decision, stated here and in the errno table).
     - `EIO`, `ENODEV` → fail: restore mask, return negative (Bug #4/#15: `ENODEV` is what tinyalsa maps `PCM_STATE_DISCONNECTED` to, `pcm.c:1451`; device removed → negative → `silenceLoop` exits → speaker silent until restart — supervisor restart expectation, §8).
     - any other errno → fail: restore mask, return negative.
   - Tries exhausted (3 consumed attempts without success) → restore mask, return negative (last errno).
6. **Return contract (Bug #6 — end-to-end, with the cast stated):** the C helper must return **EXACTLY 0** on success — **NEVER `xfer.result` or the frame count** — because the Go caller casts the C `int` return to `C.uint` and treats ANY non-zero as error (`PcmDevice.WriteFrames`, `device.go:155-162`: non-zero → `errors.New("couldn't write frames: ...")` [AUDITOR-VERIFIED]). A positive return (e.g. a frame count) is therefore reported as "couldn't write frames" and the speaker dies on the first period. Negative on every failure; `0` iff the full `frames > 0` were written. No partial-success return. (Rule 6: `session.Pump` → `PcmSpeaker.pump` → `silenceLoop` propagates the first error, logs it and exits; nothing may swallow a negative return.)

#### Exceptions / errno enumeration (Rule 4)

**[DEPLOY-VERIFIED AMENDMENT (2026-12-09)]:** While pre-deploy spec review initially treated `EBADFD` (77) as plugin-only, on-device deployment proved the kernel returns `-EBADFD` on the very first `SNDRV_PCM_IOCTL_WRITEI_FRAMES` of a freshly opened substream in `SNDRV_PCM_STATE_SETUP` (the old `pcm_write` masked this by calling `pcm_prepare` internally). The shipped `device/patches/gotinyalsa-writei-frames.patch` therefore handles `EPIPE || ESTRPIPE || EBADFD` via raw `SNDRV_PCM_IOCTL_PREPARE` + retry; `EBADF` (9, bad file descriptor) remains fail-fast.

| errno from WRITEI_FRAMES ioctl | Behaviour |
|---|---|
| (rc == 0, `frames > 0 && result == frames`) | Success, return exactly 0 |
| (rc == 0, `result != frames`, or `frames == 0`, or `result > frames`) | Failure (partial / vacuous / over-write) — return negative |
| `EINTR` | Retry, try not consumed, **capped** (e.g. 16 consecutive, then fail `-EINTR`); unreachable while mask held except `pthread_sigmask` failure (Bug #11) |
| `EPIPE` / `ESTRPIPE` / `EBADFD` (77) | Raw `SNDRV_PCM_IOCTL_PREPARE`, then retry (try consumed); PREPARE failure → return negative. Raw PREPARE is chosen BECAUSE it skips `pcm_sync_ptr` — `pcm_prepare()` would push the zeroed control block back into the kernel (Bug #5 row). `EBADFD` handles initial `SNDRV_PCM_STATE_SETUP` -> `PREPARED` |
| `EBADF` (9) | fd dead — PREPARE cannot recover it → fail fast, no retry, return negative |
| `EIO` | Return negative immediately |
| `ENODEV` | Return negative immediately (device removed; tinyalsa maps `PCM_STATE_DISCONNECTED`→`ENODEV`, `pcm.c:1451`) |
| anything else | Return negative immediately |

Other exceptions at this layer (§8, Bug #15 — the earlier "no other exceptions exist" claim was false): empty/zero-length buffer (reject `count==0` before `&buffer[0]`); `frames==0` (must FAIL, not vacuous success — success test is `frames > 0 && xfer.result == frames`); non-frame-aligned `count` (`pcm_bytes_to_frames` truncates, remainder silently dropped — state accepted; the existing caller always passes whole stereo periods); `ENODEV` (device removed → negative → `silenceLoop` exits → speaker silent until restart, supervisor restart expectation); `xfer.result > frames` (treat as failure). Go-side, `WriteFrames`' unchecked `unsafe.Pointer(&buffer[0])` panics on a zero-length `Pump` unless the `count==0` reject above lands first.

#### Key structures (Rule 5)

No dict/tuple keys are involved. The one structure is `struct snd_xferi` at NDK `sound/asound.h:397-401` [AUDITOR-VERIFIED]: `snd_pcm_sframes_t result` (SIGNED), `void __user *buf`, `snd_pcm_uframes_t frames` (UNSIGNED). The config-side values are in-tree verified: `StartThreshold=2048`, `StopThreshold=8192`, `SilenceThreshold=8192` (`pcmstatus.go` path is purely observational). Note on `avail_min` (Bug #8): `avail_min: 2048` in §6 is **not set by this fix and not set by any config field** — tinyalsa HARDCODES `sparams.avail_min = config->period_size` at `pcm.c:499`, ignoring `struct pcm_config::avail_min` entirely, so `avail_min` 2048 is set at open from `period_size` 2048. Criterion 1 therefore checks that the fix stops CLOBBERING it (the pre-fix `SYNC_PTR` zeroes it), not that the fix sets it. `struct pcm_config::avail_min` is dead in this tinyalsa version, so the `KernelAvailMin` field Phase 0 removes was never load-bearing.

#### Imports / cgo preamble

In `device.go`'s cgo preamble only, add: `#include <errno.h>`, `#include <sound/asound.h>`, `#include <sys/ioctl.h>`, plus `<linux/types.h>` — the missing note (Bug #1/G4): `__user` depends on `<linux/types.h>` via `linux/compiler.h:15` [AUDITOR-VERIFIED]. All three headers resolve and `asound.h` compiles cleanly under `armv7a-linux-androideabi22-clang` with the tinyalsa include path (G4 resolved).

**cgo preamble convention — load-bearing, stated explicitly (Bug #13):** prose inside the preamble must use DOUBLE slash (`// // text`) and code SINGLE (`// code;`). cgo strips one `//`; a single-slash prose line is compiled as C and fails with a misleading error ("unknown type name"). Probe-verified [AUDITOR-VERIFIED]: double-slash prose builds clean, single-slash prose fails.

Line-count estimate: one function rewritten (~40–70 lines changed), plus ≤4 include lines. Risk: **high** — it is the only behavioural change, it is in the audio clock path, and its correctness is only observable on-device (§6).

### 2.2 Files NOT changed (Rule 8)

**Files NOT changed** (already correct / explicitly out of scope):
- `device/internal/bindings/speaker/pcm_speaker.go` beyond Phase 0 revert — config verified correct in-tree (lines 345–354): `StartThreshold: alsaPeriodSize`, `StopThreshold/SilenceThreshold: alsaBufferFrames` (8192, the "whole-buffer silence threshold" the task restores).
- `device/internal/bindings/speaker/pcmstatus.go` beyond Phase 0 revert — `statusPath`/`pcmDelay` are the observation path for §6.
- `device/internal/bindings/speaker/writeloop_bench.go` beyond Phase 0 revert — bench meter is the 42.67ms yardstick for criterion 4.
- `device/internal/bindings/speaker/stream.go`, `mix.go`, response-gain/outchain volumes, resampler, headroom pad — mic path and all mixing untouched (task out-of-scope).
- `device/patches/gotinyalsa-arm-uint.patch` — unchanged; it is re-applied, not edited. (Per Bug #16 resolution, a SECOND patch file `device/patches/gotinyalsa-writei-frames.patch` is added carrying the Phase 1 diff, applied after it; that is creation of a new patch file, not a change to any code file beyond `device.go`.)
- The mic/capture path everywhere — SUPERVISOR-VERIFIED it already works (`pcm_avail_update` before `pcm_read`), and the fix touches playback only.

---

## 3. Data Flow

Traced in-tree (Go side) + SUPERVISOR-VERIFIED / [AUDITOR-VERIFIED] (submodule side). `pcm_speaker.go` line citations are HEAD lines (`HEAD:pcm_speaker.go:<line>`) per Bug #14 — the spec-writer worktree lacks the headroom block at HEAD:581-584, so its line numbers drift from HEAD by that block:

1. `PcmSpeaker.silenceLoop()` (HEAD:`pcm_speaker.go:568`) mixes one period, then calls `p.pump(out)` (HEAD:684). Pump error → log `silenceLoop: pump error: %v` and loop exit (HEAD:684–687).
2. `pump()` (HEAD:741–753) splits the period into `alsaPeriodSize*4`-byte stereo-S16 chunks and calls `p.session.Pump(chunk)` per chunk, returning the first error. Period = 2048 frames @ 48kHz = **42.67ms** (formula in-tree at `writeloop_bench.go:40`).
3. `AudioSession.Pump -> PcmDevice.WriteFrames -> em_pcm_write_whole` [AUDITOR-VERIFIED] (G5 resolved); non-zero return → `errors.New("couldn't write frames: ...")` at `device.go:155-162` (Go caller casts the C `int` to `C.uint`, ANY non-zero is error — §2.1 step 6).
4. **Before fix:** `em_pcm_write_whole` → tinyalsa `pcm_write` → `pcm_generic_transfer` → `pcm_state()` issues `SYNC_PTR` with the zeroed control block on **every** transfer → kernel `appl_ptr` rewound to 0, `avail_min` zeroed → XRUN → silent prepare+retry at ~76.5 writes/s (3.26× realtime). DAC never runs.
5. **After fix:** `em_pcm_write_whole` issues `SNDRV_PCM_IOCTL_WRITEI_FRAMES` directly (signals blocked, #707) → kernel clocks frames out at realtime → `Pump` blocks until written → silenceLoop paces at 1.0×, pointers advance monotonically (≈9,600 frames per 200ms at 48,000 fps — §6 criterion 2).

---

## 4. File Change Summary

| File | Change type | Lines (est.) | Risk |
|---|---|---|---|
| `GoTinyAlsa/internal/tinyapi/device.go` | Rewrite `em_pcm_write_whole` (+ preamble includes); shipped as new `device/patches/gotinyalsa-writei-frames.patch` (Bug #16) | ~40–70 changed | **High** — sole behavioural change; device-only verification |
| `device/internal/bindings/speaker/pcm_speaker.go` | Phase 0 revert to HEAD | varies (experiment removal) | Low — restores verified config |
| `device/internal/bindings/speaker/pcmstatus.go` | Phase 0 revert (`hwParamsPath`) | small | Low |
| `device/internal/bindings/speaker/writeloop_bench.go` | Phase 0 revert (`requestedRing`) | small | Low |
| `device/internal/bindings/speaker/alsaring.go` + `alsaring_test.go` | DELETE (untracked) | — | Low |
| `device/internal/turn/probe_resample_test.go` | DELETE (untracked) | — | Low |
| `GoTinyAlsa/internal/tinyapi/pcm.go` + `pkg/pcm/config.go` | Phase 0 revert `KernelAvailMin`, re-apply arm-uint patch | small | **Medium** — losing the `C.uint` patch breaks the arm build |
| `GoTinyAlsa/internal/tinyapi/device.go` (Phase 0 part) | Revert `SetAvailMin`/`em_pcm_set_avail_min` before Phase 1 edit | small | Low |
| `GoTinyAlsa/pkg/tinyalsa/audiosession.go` | Phase 0 revert `SetAvailMin` passthrough | small | Low |

---

## 5. Implementation Order

SUPERVISOR-VERIFIED build/deploy facts (task, copied exactly): Go 1.26 at `~/.local/go/bin/go` (not on PATH). NDK r21e at `/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin`; `CC=armv7a-linux-androideabi22-clang`. tinyalsa: `$TINYALSA_DIR`, static archive at `build-armv7a/libtinyalsa.a`, headers at `include/`. `CGO_CFLAGS="-I$TA/include -Wno-deprecated-declarations -Wno-null-dereference"`. Build from `device/`: `GOOS=android GOARCH=arm GOARM=7 go build -tags server -o <out> ./cmd/`. Deploy: laptop `http.server` on <host-lan-ip>:8099, device busybox wget to /tmp, mv to `/data/local/bin/server_f` (or next slot), chmod 755, `ln -sfn` to `/data/local/bin/server`. Restart: `kill <pid>` (TERM, NEVER kill -9 mid-stream — it wedges the substream until power cycle).

**Build block corrected [AUDITOR-VERIFIED] (Bug #2 — CRITICAL):** the earlier copied build command CANNOT LINK ("cannot find -ltinyalsa", ~20 undefined refs) because it never put the archive on the link line. The verified form is:

```
TA=$TINYALSA_DIR
export CGO_LDFLAGS="-Wl,--hash-style=both -L$TA/build-armv7a -ltinyalsa"   # README.md:165 form
# archive: $TA/build-armv7a/libtinyalsa.a (50,630 bytes)
```
[AUDITOR-VERIFIED: with `CGO_LDFLAGS` the build succeeds, 16,216,100-byte binary.] `CGO_CFLAGS="-I$TA/include -Wno-deprecated-declarations -Wno-null-dereference"` remains as above. Host tests (Bug #7, corrected in revision 2): the earlier untagged command was vacuous (omitted `-tags server`, so `pcm_speaker.go` was EXCLUDED), and `-tags server` alone still cannot LINK on the host (see prerequisites below). The correct command is `cd device && go test -tags server ./internal/bindings/speaker/ ./internal/turn/` **with the host prerequisites below**. Additionally, criterion 4's `"write loop:"` telemetry lives in `writeloop_bench.go` which is `server && bench` — compiled OUT of release builds; if the `"write loop:"` line is required the binary must be built `-tags "server bench"`.

Host test prerequisites (linux/amd64 — NOT the arm cross-build; flags differ) [AUDITOR-VERIFIED]:
- GoTinyAlsa submodule initialised
- `CGO_CFLAGS="-I$TA/include -Wno-deprecated-declarations -Wno-null-dereference"`
- `CGO_LDFLAGS="-L<dir containing a HOST x86_64 libtinyalsa.a> -ltinyalsa"`
- NOTE [AUDITOR-VERIFIED]: `$TA/build-armv7a/libtinyalsa.a` is 32-bit ARM and `$TA/build/libtinyalsa.a` is aarch64 — NEITHER links on linux/amd64 ("skipping incompatible"). A host archive must be built from source: `cp $TA/include/tinyalsa/*.h $TA/src/ && cd $TA/src && make libtinyalsa.a CC=gcc` (tinyalsa's `src/limits.h` shadows the system `<limits.h>`; it needs `#include_next <limits.h>`). The auditor built such a host archive and the test passed: `go test -tags server ./internal/bindings/speaker/ -> ok 2.728s`.
- If no host archive can be built, state plainly that the speaker package cannot be host-tested — do NOT present a failing run as a baseline.

0. **Initialise the submodule (§2.0 check 0) and apply the arm-uint patch.** *Verify:* `git -C GoTinyAlsa rev-parse HEAD` prints `87dafa7032286031c63aa7ec95779b032d31f2b8` — without initialisation it silently prints the superproject HEAD (`8c55e7d...`) and check 3's submodule grep exits 2 (§2.0 check 0). This precondition also applies to step 4's patch generation/verification and step 6's cross-build — both need the submodule populated and patched.
1. **Phase 0 revert** (§2.0), then run its verification checks (check 0 prerequisite + checks 1–4). *Verify:* submodule SHA pinned; submodule diff = the §2.0 check-2 expected shipping-state diff; scoped grep sweep zero.
2. **Host tests (pre-fix baseline):** `cd device && go test -tags server ./internal/bindings/speaker/ ./internal/turn/` with the **host prerequisites above** (submodule initialised; `CGO_CFLAGS="-I$TA/include -Wno-deprecated-declarations -Wno-null-dereference"`; `CGO_LDFLAGS="-L<dir containing a HOST x86_64 libtinyalsa.a> -ltinyalsa"` — the ARM/aarch64 archives do NOT link on linux/amd64) — record actual output. *Verify:* all pass before touching C (later failures are then attributable to Phase 1, though Phase 1 is C-only and host tests do not exercise the ioctl path). Without `-tags server` this step is vacuous; without a host x86_64 archive it cannot link (Bug #7, revision 2) — if no host archive can be built, state plainly that the speaker package cannot be host-tested; do NOT present a failing run as a baseline.
3. **Resolved facts (§2.1)** — former gates G1–G5 are deleted; the auditor-verified facts (accessors `pcm.h:312`/`:350`, `pcm_bytes_to_frames` `pcm.h:324`, `snd_xferi` `asound.h:397-401`, ioctl numbers `asound.h:471`/`:481`, current body `device.go:21-28`, call chain `device.go:155-162`) are stated normatively in §2.1. *Verify:* the implementation reconciles against those facts (in particular the INVARIANT banning both `pcm_prepare()` and `pcm_start()`); no gate command needs re-running in this sandbox (unreadable here — §Rule 10 statement).
4. **Shipping check** (§2.0, resolved): Phase 1 ships as second patch `device/patches/gotinyalsa-writei-frames.patch` applied after the arm-uint patch; submodule SHA does not move. The patch MUST be generated SCOPED to the one file: `git -C GoTinyAlsa diff -- internal/tinyapi/device.go > device/patches/gotinyalsa-writei-frames.patch` (NEW-2 — an unscoped diff captures the arm-uint hunks and fails on top of patch 1). *Verify:* `git -C GoTinyAlsa apply --check ../device/patches/gotinyalsa-writei-frames.patch` (run from the superproject root; `git -C` changes the cwd, so a RELATIVE patch path must be prefixed with `../` to reach the superproject's `device/patches/`; an absolute path also works) from a clean HEAD+arm-uint tree passes; the patch mentions ONLY `internal/tinyapi/device.go`; both patches apply cleanly in order.
5. **Phase 1 edit:** rewrite `em_pcm_write_whole` per §2.1 algorithm; preamble includes (+ `<linux/types.h>` note). *Verify:* after Phase 1, `git -C GoTinyAlsa diff -- internal/tinyapi/pcm.go` still shows exactly the three threshold hunks, `config.go`/`audiosession.go` diffs still EMPTY, and `device.go`'s diff is now non-empty with ONLY the function-rewrite hunks (§2.0 check 2 scoped to pre-Phase-1, this step to post-Phase-1 — Bug #16 reconciliation so both can pass); the rewritten file compiles clean under `armv7a-linux-androideabi22-clang -Wall` (Bug #3 compile gate).
6. **Cross-build** armv7 binary with the corrected build block above (`CGO_LDFLAGS="-Wl,--hash-style=both -L$TA/build-armv7a -ltinyalsa"`, `TA=$TINYALSA_DIR`). **The acceptance binary checked against criterion 4 MUST be built with `-tags "server bench"`** — bench is MANDATORY for that binary, not optional (NEW-4): the `write loop:` line is `server && bench` (`writeloop_bench.go`), compiled out of release builds (`writeloop_release.go`), so criterion-4 evidence must come from a bench binary. A plain release binary may be deployed additionally, but it cannot satisfy criterion 4. *Verify:* build succeeds (auditor-verified form yields a 16,216,100-byte binary); binary lands in the next free server slot on the laptop side.
7. **Host tests again** (post-fix): same `-tags server` command as step 2. *Verify:* same pass set as baseline; paste actual output in the implementation report (Rule 10).
8. **Deploy + TERM restart** per facts above (never `kill -9`). *Verify:* daemon comes up, `[speaker]` init lines present, no pump-error loop.
9. **Device acceptance (§6)** criteria 1–4 read-only from `/proc/asound/card0/pcm23p/sub0` (+ dmesg, daemon log). *Verify:* 1–4 pass **before** criterion 5 (human listen).
10. **Human check** criterion 5: "Hey Jarvis" → clear speech.

---

## 6. Acceptance Criteria

SUPERVISOR-VERIFIED — copied exactly from the task. After build+deploy, on the device, READ-ONLY from /proc/asound/card0/pcm23p/sub0:

1. sw_params: avail_min: 2048 (non-zero), start_threshold: 2048, stop_threshold: 8192, silence_threshold: 8192.
2. status sampled 3x, 200ms apart: state: RUNNING on all 3; hw_ptr and appl_ptr both advance monotonically by ~9,600 frames per 200ms (48,000 frames/s); delay stays within 6144..8192; avail stays within 0..2048.
3. dmesg: a single +mtk_pcm_I2S0dl1_start() near startup, no ~13ms prepare/start thrash.
4. Daemon log: [speaker] voice stream complete lines; the write loop: line reports "over N periods" with N × 42.67ms ~= 60,000ms (the ~60s window) at 1.0x. PASS if N × 42.67ms is within ~1 period of 60,000ms (i.e. N in 1405..1408; the healthy value is N ~= 1407 — the counter reads (calls in the window) − 1 and the log fires at the FIRST elapsed >= 60,000ms, so the window is >= 60,000ms, never exactly 60,000ms [AUDITOR-VERIFIED]). FAIL if N × 42.67ms is anywhere near 3.26x the window (N ~= 4585 -> 195,627ms). The separation is ~3.26x, so a 1-period tolerance is ample. NOTE: the line does NOT print the window's elapsed ms — N is the only duration evidence in it. `max gap` in the same line is the WORST inter-write interval and is noisy — use it only as a secondary cross-check with a stated tolerance (e.g. < 2× period). REQUIRES a bench build: the line is `server && bench` (`writeloop_bench.go`), compiled out of release builds (`writeloop_release.go`). The binary checked against criterion 4 MUST be built with `-tags "server bench"`.
5. Final human check: say "Hey Jarvis" -> clear speech (not garbled, not silent).

Non-listening criteria 1-4 are machine-checkable and must pass BEFORE the human listens.

Notes (spec additions, not changes to the criteria): criterion 1's `avail_min: 2048` is observed, not set by this fix (§2.1, Bug #8: tinyalsa hardcodes `sparams.avail_min = config->period_size` at `pcm.c:499` at open; criterion 1 checks the fix stops CLOBBERING it — the pre-fix `SYNC_PTR` zeroes it — not that the fix sets it; `struct pcm_config::avail_min` is dead in this tinyalsa version, so the `KernelAvailMin` field Phase 0 removes was never load-bearing). Criterion 4 (NEW-4, revision 3; arithmetic corrected NEW-7, revision 4): the write-loop line prints "over %d periods" where %d is the iteration count of the ~60s window [AUDITOR-VERIFIED: `writeloop_bench.go:38`], so the discriminator is N × 42.67ms ~= 60,000ms with a ~1-period tolerance (PASS: N in 1405..1408; healthy N ~= 1407 — counter reads (calls in window) − 1, log fires at FIRST elapsed >= 60,000ms, so window is >= 60,000ms never ==; FAIL: N ~= 4585 -> 195,627ms). The line does NOT print the window's elapsed ms — N is the only duration evidence [AUDITOR-VERIFIED]. `max gap` is only a secondary cross-check (worst inter-write interval; one GC pause or WS stall inflates it in a healthy build) with tolerance < 2× period. Earlier forms (`underruns=0`, periods×42.67ms vs `recvSpanMs`, max-gap-as-primary) do not discriminate and are superseded — do not use them as criterion 4. (42.67ms/period is the in-tree formula, `writeloop_bench.go:40`; the "[speaker] %s stream complete" log format is in-tree verified at HEAD:`pcm_speaker.go:769–772`.) REQUIRES a bench build — `-tags "server bench"` is MANDATORY for the criterion-4 binary (§5 step 6).

---

## 7. Acceptance rows (SPEC-47)

Registered at spec-write time. These are **device acceptance checks**, not host test nodes — the ioctl path cannot execute on the host, and this spec does not invent a host test for it. "Mutation" = the Phase 1 diff that must be present for the row to pass (reverting it must fail the row).

| Row | Claim | Node | Mutation | Registered |
|---|---|---|---|---|
| R-1 | sw_params shows avail_min 2048, start 2048, stop 8192, silence 8192 | Device `/proc/asound/card0/pcm23p/sub0/sw_params` read | `em_pcm_write_whole` rewrite (§2.1) in `GoTinyAlsa/internal/tinyapi/device.go` | 2026-12-09 |
| R-2 | status RUNNING ×3, pointers advance ~9,600/200ms monotonically, delay 6144..8192, avail 0..2048 | Device `…/sub0/status` sampled 3×200ms | same | 2026-12-09 |
| R-3 | dmesg: single `mtk_pcm_I2S0dl1_start()` at startup, no ~13ms thrash | Device `dmesg` | same | 2026-12-09 |
| R-4 | Daemon log `[speaker] voice stream complete` lines; `write loop:` reports "over N periods" with N × 42.67ms ~= 60,000ms — PASS if within ~1 period (N in 1405..1408; healthy N ~= 1407, counter = calls − 1, window >= 60,000ms never == [AUDITOR-VERIFIED]); FAIL near 3.26x (N ~= 4585 -> 195,627ms) (NEW-4/NEW-7). The line does not print elapsed ms — N is the only duration evidence. `max gap` is a secondary cross-check only (tolerance < 2× period). REQUIRES `-tags "server bench"` binary (mandatory, §5 step 6) | Device daemon log / write-loop bench line (`writeloop_bench.go:38–40`) | same | 2026-12-09 |
| R-5 | "Hey Jarvis" → clear speech (human) | Human listener, after R-1..R-4 pass | same | 2026-12-09 |
| R-0 | Phase 0 complete: no experiment symbols/files remain; submodule at pinned SHA + arm-uint patch only | §2.0 check 0 (submodule initialised; `rev-parse` prints pinned SHA) + check 3 working-tree grep + `test ! -e` assertions + `git -C GoTinyAlsa diff` | Phase 0 reverts/deletes | 2026-12-09 |

---

## 8. Edge Cases

| Case | Expected behaviour |
|---|---|
| Signal arrives during WRITEI_FRAMES | Mask stays blocked across ioctl sequence (#707, preserved verbatim) → write not truncated; signal delivered after restore. EINTR (if it surfaces, e.g. mask failure) handled by capped retry-without-consuming-try (§2.1 step 5). |
| `EINTR` repeatedly (Bug #11) | Unreachable while the mask is held (a blocked signal cannot interrupt a blocking syscall); retained only for `pthread_sigmask`-failure. Because the branch consumes no try it is **bounded**: cap consecutive EINTRs (e.g. 16), then fail with `-EINTR`. `pthread_sigmask`'s return is today not checked — #707's protection is void if that call fails, so the check must be added/recorded (§2.1 step 1). |
| XRUN (`EPIPE`) mid-stream | Raw `SNDRV_PCM_IOCTL_PREPARE` (never `pcm_prepare()` or `pcm_start()` — INVARIANT, §2.1) then retry whole buffer (try consumed); the retry's WRITEI auto-starts the PREPARED stream because `StartThreshold == 2048 == pump()` chunk size (HEAD:`pcm_speaker.go:746`) — do NOT add an explicit START ioctl. PREPARE failure → negative return → `silenceLoop` logs pump error and exits (HEAD:684–687) rather than spinning. **Risk to watch on device:** if a partial transfer preceded the XRUN, reissuing the whole buffer could duplicate a tail — criterion R-2/R-5 are the detectors; escalate to supervisor if heard/seen, do not silently "fix" by advancing a partial offset (that would change the agreed design). |
| `EBADF` (9) (Bug #4) | fd dead — PREPARE cannot recover it → fail fast, no retry, negative return. (`EBADFD` never appears here: plugin-internal, unreachable on the hardware path.) |
| `ESTRPIPE` (suspended) | Same raw-PREPARE+retry path as EPIPE. |
| `EIO` | Return negative immediately (§2.1 errno table). |
| `ENODEV` (Bug #4/#15) | Device removed (tinyalsa maps `PCM_STATE_DISCONNECTED`→`ENODEV`, `pcm.c:1451`) → negative return → `silenceLoop` exits → speaker silent until restart. Supervisor restart expectation: restart the daemon (TERM) to recover; do not retry in-loop. |
| ioctl rc==0 but `xfer.result < frames` (short write) | Failure — return negative, never 0 (Rule 6). |
| ioctl rc==0 but `xfer.result > frames` (Bug #15) | Treat as failure — return negative, never 0. |
| `frames == 0` (Bug #15) | Must FAIL, not vacuously succeed: success test is `frames > 0 && xfer.result == frames`. |
| Empty / zero-length buffer (Bug #15) | Reject `count == 0` before touching the buffer — `WriteFrames` does `unsafe.Pointer(&buffer[0])` with no length check and a zero-length `Pump` panics today; the helper (or Go caller) must reject before `&buffer[0]` (§2.1 step 2). |
| count not a whole number of frames (Bug #15) | `pcm_bytes_to_frames` truncates; the remainder is silently dropped — accepted (existing caller always passes whole stereo periods, `pump()` chunks). State accepted; do not add rounding. |
| Daemon killed mid-stream during deploy | TERM only, never `kill -9` (SUPERVISOR-VERIFIED: kill -9 wedges the substream until power cycle). |
| Submodule updated/re-cloned between Phase 0 and build | Re-run §2.0 checks 1–2 (pinned SHA `87dafa7032286031c63aa7ec95779b032d31f2b8` + arm-uint patch) before building; a bare submodule silently loses both the patch and Phase 1. |

---

## 9. ARCHITECTURE.md Updates Required

None. There is no `ARCHITECTURE.md` in this tree (Discovery search: no such file; the steel-framed template's reference is generic). Do not create one under this spec. The in-tree governing text — `README.md` lines 142–149 (pinned SHA, arm-uint patch, no new SHA) — remains accurate after this change: per the Bug #16 resolution the shipping mechanism is a second patch file under `device/patches/` (`gotinyalsa-writei-frames.patch`, applied after `gotinyalsa-arm-uint.patch`) with no SHA move. One line in README §"Two source fixes…" area should be added at implementation time by whoever lands it (not required by this spec's code change).

---

## Spec self-audit (steel-framed Rule 9)

1. *Does every code sample actually work against the current codebase?* — No executable code samples are asserted as traced. The C algorithm is stated as numbered steps + errno table against the auditor-verified facts now in §2.1 (accessors `pcm.h:312`/`:350`; `pcm_bytes_to_frames` `pcm.h:324`; `snd_xferi` `asound.h:397-401` with signed `result`/unsigned `frames`; ioctl numbers `asound.h:471`/`:481`; current body `device.go:21-28`; call chain `device.go:155-162`); the exact assignment `xfer.buf = (void *)(uintptr_t)data;` and the `armv7a-linux-androideabi22-clang -Wall` compile-clean gate are stated (Bug #3). In-tree Go claims cite HEAD file:line (Bug #14 — spec-writer worktree drifts from HEAD by the headroom block at HEAD:581-584; Phase 0 reverts TO HEAD, restoring it, never removing it).
2. *All exception types caught?* — §2.1 errno table enumerates EINTR (capped; unreachable while mask held, Bug #11)/EPIPE/ESTRPIPE (raw PREPARE, never `pcm_prepare()` or `pcm_start()` — INVARIANT, Bug #5/NEW-3, with PREPARED→auto-start semantics stated)/EBADF fail-fast/EIO/ENODEV/other + short-write + `result > frames` + `frames==0` + empty-buffer reject + non-frame-aligned truncation (Bug #4/#15). `EBADFD` is stated unreachable (plugin-internal). Go side: the single `Pump` error path, with the `C.uint` cast contract (exactly 0 on success) stated end-to-end (Bug #6).
3. *Key structures verified?* — `snd_xferi` fields/types stated verbatim from `asound.h:397-401` [AUDITOR-VERIFIED]; config values in-tree verified; `avail_min` correctly treated as hardcoded-at-open (`pcm.c:499`), observed-not-set, with `pcm_config::avail_min` dead and `KernelAvailMin` never load-bearing (Bug #8).
4. *Data flow traced end-to-end?* — §3 traces silenceLoop → pump → `AudioSession.Pump -> PcmDevice.WriteFrames -> em_pcm_write_whole` [AUDITOR-VERIFIED], HEAD lines cited.
5. *Would an implementer following this spec exactly produce working code?* — Yes, subject to the stated compile gate and the corrected build block (§5, Bug #2: `CGO_LDFLAGS="-Wl,--hash-style=both -L$TA/build-armv7a -ltinyalsa"`); the design is unchanged from the audited-sound core (raw WRITEI_FRAMES, signal blocking, 0/negative contract, Phase 0 scope).

**Unresolved items:** (a) EPIPE-retry duplicate-tail risk (§8) — observed-or-cleared by R-2/R-5 on device; (b) criterion 4's `"write loop:"` line requires a `-tags "server bench"` build (§5/§6). No other item is open: G1–G5 are resolved facts, the §2.0 shipping question is resolved (Bug #16, second patch file, supervisor ratifies).

