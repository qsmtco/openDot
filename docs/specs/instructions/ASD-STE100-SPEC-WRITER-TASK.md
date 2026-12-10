TASK: Write the implementation spec for asd-ste100 to docs/specs/SPEC-asd-ste100.md.

You are the spec writer. The implementation supervisor will phase and delegate this spec to a
builder afterward. The spec must be complete enough that the builder never has to guess.

Write the file docs/specs/SPEC-asd-ste100.md (name-spaced, non-colliding; the dir is empty today —
verified). Follow the SPEC template structure from your prompt. Fill every section with VERIFIED
facts; where you cannot verify something yourself (no device access), write "SUPERVISOR-VERIFIED:"
and copy the fact exactly as given below, flagged as such.

=== VERIFIED FACTS (all measured on the device or in source; take as given) ===

ROOT CAASD (proven): The daemon's voice playback streams sit in XRUN with the DAC not running,
because every deployed server binary (server_a..server_e, and any build of this tree) statically
links tinyalsa v2.0.0 (libtinyalsa.a built from /home/mushy/openDot-backups/tinyalsa-src), NOT
Amazon's /system/lib/libtinyalsa.so. Verified by readelf -d on the binaries: NEEDED entries are
libm.so, libdl.so, liblog.so, libc.so only; nm shows pcm_state/pcm_write in .text.
Mechanism: on this 32-bit ARM kernel (3.18.19, CONFIG_ARM) ALSA rejects status/control mmap with
-ENXIO, so pcm_hw_mmap_status() falls back to a zeroed calloc sync_ptr block. tinyalsa v2.0.0's
pcm_write -> pcm_generic_transfer (src/pcm.c:1628) calls pcm_state() (src/pcm.c:1405) on EVERY
transfer, which issues SNDRV_PCM_IOCTL_SYNC_PTR with flags=0 — pushing the zeroed userspace
control block (appl_ptr=0, avail_min=0) into the kernel, overwriting the kernel's appl_ptr and
avail_min. Write #1 starts DMA; write #2 (~1ms later) rewinds kernel appl_ptr to 0, so
avail = hw_ptr(48) + buffer(8192) - 0 = 8240 >= stop_threshold(8192) -> STATE_XRUN (-EPIPE);
pcm_generic_transfer silently does pcm_prepare + retries (unless PCM_NORESTART), so writes never
block (~76.5/s = 3.26x realtime), daemon telemetry says underruns=0, and the reply plays as sparse
fragments = the garbled warble. Live proof: /proc/asound/card0/pcm23p/sub0/status shows
state: XRUN, hw_ptr: 48, appl_ptr: 0, avail: 8240, avail_max: 8848 (measured 2026-12-09).
tinyplay works because it links Amazon's /system/lib/libtinyalsa.so, whose pcm_write issues only
SNDRV_PCM_IOCTL_WRITEI_FRAMES without the SYNC_PTR; live tinyplay sw_params show avail_min: 1,
state RUNNING. Mic capture works because HTimestamp() calls pcm_avail_update()
(SYNC_PTR with APPL|AVAIL_MIN) before each pcm_read, keeping the pointers sane.

=== THE FIX (design already agreed; spec must state it precisely) ===
Fix (minimal, in GoTinyAlsa/internal/tinyapi/device.go ONLY): rewrite em_pcm_write_whole so it
issues SNDRV_PCM_IOCTL_WRITEI_FRAMES directly on the pcm fd (via pcm_get_poll_fd(pcm) — verify the
actual accessor name in the vendored tinyalsa v2.0.0 headers at
/home/mushy/openDot-backups/tinyalsa-src/include/tinyalsa/pcm.h; pcm_get_file_descriptor also
exists; pick whichever is real and available), with:
- sigfillset/pthread_sigmask signal blocking preserved (this is EchoMuse #707: a signal mid-WRITEI
  truncates the write silently — keep it);
- a struct snd_xferi with buf, frames = pcm_bytes_to_frames(pcm, count), result = 0;
- up to 3 tries: on ioctl success, success iff xfer.result == frames; on errno EINTR retry without
  consuming a try; on EBADFD/EPIPE/ESTRPIPE issue SNDRV_PCM_IOCTL_PREPARE then retry; else fail;
- returns 0 on full write, negative on failure (same contract as today).
- cgo preamble needs #include <errno.h>, <sound/asound.h>, <sys/ioctl.h> (verify each header
  actually resolves under the NDK sysroot at
/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/sysroot/usr/include/sound/asound.h).

=== PREREQUISITE REVERT (Phase 0 of the implementation) ===
The working tree currently carries UNCOMMITTED supervisor experiments that must be reverted first
(restoring StopThreshold: 8192 and the whole-buffer silence threshold — the pre-experiment state):
- device/internal/bindings/speaker/pcm_speaker.go (openRing/openSession/SetAvailMin wiring added
  by experiments A/B/C)
- device/internal/bindings/speaker/pcmstatus.go (hwParamsPath added)
- device/internal/bindings/speaker/writeloop_bench.go (requestedRing use)
- device/internal/bindings/speaker/alsaring.go + alsaring_test.go (new untracked files from
  experiments — DELETE them; their ringGeometry/threshold logic reverts with the files)
- device/internal/turn/probe_resample_test.go (untracked supervisor probe — DELETE)
- GoTinyAlsa/internal/tinyapi/pcm.go + pkg/pcm/config.go (KernelAvailMin field + forwarding —
  revert to HEAD; the C.ulong->C.uint change from gotinyalsa-arm-uint.patch MUST be preserved)
- GoTinyAlsa/internal/tinyapi/device.go (SetAvailMin + em_pcm_set_avail_min additions — revert
  to HEAD + patch state)
- GoTinyAlsa/pkg/tinyalsa/audiosession.go (SetAvailMin passthrough — revert)
The revert target is HEAD (git) + device/patches/gotinyalsa-arm-uint.patch applied to the
GoTinyAlsa submodule (which is how the tree ships). CRITICAL: the GoTinyAlsa submodule must stay
at its pinned SHA 87dafa7032286031c63aa7ec95779b032d31f2b8 with the patch applied locally; NEVER
commit a new submodule SHA (README rule).

=== ACCEPTANCE CRITERIA (the spec's verification section — copy exactly) ===
After build+deploy, on the device, READ-ONLY from /proc/asound/card0/pcm23p/sub0:
1. sw_params: avail_min: 2048 (non-zero), start_threshold: 2048, stop_threshold: 8192,
   silence_threshold: 8192.
2. status sampled 3x, 200ms apart: state: RUNNING on all 3; hw_ptr and appl_ptr both advance
   monotonically by ~9,600 frames per 200ms (48,000 frames/s); delay stays within 6144..8192;
   avail stays within 0..2048.
3. dmesg: a single +mtk_pcm_I2S0dl1_start() near startup, no ~13ms prepare/start thrash.
4. Daemon log: [speaker] voice stream complete lines; write loop reports periods * 42.67ms
   matching wall clock at 1.0x (NOT 3.2x).
5. Final human check: say "Hey Jarvis" -> clear speech (not garbled, not silent).
Non-listening criteria 1-4 are machine-checkable and must pass BEFORE the human listens.

=== OUT OF SCOPE ===
- The 2010-clock bug (ntpd applet missing) — documented in docs/rs03qr-bringup.md §10, separate fix.
- The silero SIGBUS issue — already fixed and documented.
- Any change to period size/count, thresholds, resampler, headroom pad (applied 2026-12-05, in
  HEAD), or the mic path.

=== BUILD/DEPLOY FACTS (for the spec's implementation-order section) ===
Go 1.26 at ~/.local/go/bin/go (not on PATH). NDK r21e at
/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin; CC=armv7a-linux-androideabi22-clang.
tinyalsa: /home/mushy/openDot-backups/tinyalsa-src, static archive at build-armv7a/libtinyalsa.a,
headers at include/. CGO_CFLAGS="-I$TA/include -Wno-deprecated-declarations -Wno-null-dereference".
Build from device/: GOOS=android GOARCH=arm GOARM=7 go build -tags server -o <out> ./cmd/
Deploy: laptop http.server on 192.168.1.225:8099, device busybox wget to /tmp, mv to
/data/local/bin/server_f (or next slot), chmod 755, ln -sfn to /data/local/bin/server.
Restart: kill <pid> (TERM, NEVER kill -9 mid-stream — it wedges the substream until power cycle).
Host tests: cd device && go test ./internal/bindings/speaker/ ./internal/turn/ (Go on PATH needed).
