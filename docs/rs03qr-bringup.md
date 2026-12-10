# Bring up an Echo Dot 2nd Gen (RS03QR)

This is the path that took one sealed Echo Dot 2nd Gen (RS03QR, codename
`biscuit`) from Amazon software to the openDot setup AP on emOS. The device
type id is `A3S5BH2HU6VAYF`. The kernel that is running is Fire OS 6's 32-bit
ARM build, `Linux version 3.18.19-gecb8cb46060-dirty`.

Keep the factory boot image on the computer that did the flash. It is the
recovery image. Do not commit it, and do not commit `adb` keys or Wi-Fi
passwords.

The model check in [require-biscuit-id.sh](../emos/tools/require-biscuit-id.sh)
is already on `main` ([pull request 8](https://github.com/qsmtco/openDot/pull/8)).

## Software to download

| Piece | Version | URL |
|---|---|---|
| Android platform-tools (`adb`, `fastboot`) | current Linux zip | https://dl.google.com/android/repository/platform-tools-latest-linux.zip |
| Android NDK | r21e (`21.4.7075529`) | https://dl.google.com/android/repository/android-ndk-r21e-linux-x86_64.zip |
| Go | 1.26.0 | https://go.dev/dl/go1.26.0.linux-amd64.tar.gz |
| firebreak | current `uvx firebreak@latest` | https://github.com/bboe/firebreak |
| uv | Astral installer | https://docs.astral.sh/uv/ |
| wpa_supplicant | 2.10 | https://w1.fi/releases/wpa_supplicant-2.10.tar.gz |
| libnl-tiny | commit `40493a655d8caa2ccf5206dde1e733abe2920432` | https://github.com/openwrt/libnl-tiny.git |
| busybox | Debian `busybox-static` 1.35.0-4+deb12u1+b1, armhf | https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb |
| Wake models | openWakeWord release v0.5.1, via openwakeword 0.6.0 | listed below |
| ONNX Runtime | 1.19.2, `armeabi-v7a` | https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar |
| tinyalsa | v2.0.0 (`1c5fb68ced57d838f2b7ecd0c00bc1fefc9ab60d`) | https://github.com/tinyalsa/tinyalsa.git |
| GoTinyAlsa | `87dafa7032286031c63aa7ec95779b032d31f2b8` | https://github.com/wilbowes/GoTinyAlsa |

Install the NDK so this compiler exists:

```
/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi21-clang
```

The daemon build uses the same NDK's `armv7a-linux-androideabi22-clang`.
`wpa_supplicant` and the emOS init use the API 21 compiler, which is what
[build-wpa-supplicant.sh](../emos/tools/build-wpa-supplicant.sh) uses.
That script pins the 2.10 tarball.

The eight wake files, from
https://github.com/dscripka/openWakeWord/releases/download/v0.5.1/ :

- `silero_vad.onnx`
- `embedding_model.onnx`
- `melspectrogram.onnx`
- `hey_jarvis_v0.1.onnx`
- `alexa_v0.1.onnx`
- `hey_mycroft_v0.1.onnx`
- `hey_rhasspy_v0.1.onnx`

`openwakeword==0.6.0` `download_models()` fetches the feature models and the
classifiers from those release assets (the `.onnx` name beside each `.tflite`
URL). `libonnxruntime.so` is `jni/armeabi-v7a/libonnxruntime.so` inside the
AAR above. They land on the device at
`/data/local/share/echomuse/oww/`.

## 1. Host tools, unlock, and model check

Install `adb` and `fastboot` (Android platform-tools), and `uv` so that
`uvx` exists. Install the udev rules from the firebreak README (Amazon
`1949`, fastboot `0bb4:0c01`, bootrom `0e8d:0003`, Fire OS 6 `0e8d:201c`,
and the matching tty nodes) and stop ModemManager.

Confirm the physical bottom label reads Model No. `RS03QR` before plugging
in USB (a data cable is required; the Dot enumerates briefly as MediaTek
MT65xx Preloader `0e8d:2000`). The unit used here shipped on Fire OS
5.5.2.0. firebreak will not migrate that build, so the unlock that ran was
a factory reset:

```
uvx firebreak@latest --verbose unlock --factory-reset
```

That left Fire OS 6.5.7.5 (`NS6575/8349`) with root `adb`. `su` is not
installed. Use `adb root`, then `adb shell`. Back up `~/.android/adbkey`
on the host before going further. Do not commit the key.

With `adb` in state `device`, verify `/proc/idme/device_type_id`:

```
emos/tools/require-biscuit-id.sh
```

It accepts only `A3S5BH2HU6VAYF`.

## 3. Back up the boot partition and write emOS

`mmcblk0p10` is the boot partition. Read it before writing anything:

```
adb root
adb exec-out dd if=/dev/block/mmcblk0p10 > boot_a_x.img
```

`build.sh` reuses the kernel and DTBs from its reference and builds a
static init for that kernel. It does not compile a kernel and it does not
apply the TX-done change. This unit's kernel is 32-bit ARM, so the init is
32-bit. Leave `EMOS_SYSTEM_PART` unset. The default system partition is
`mmcblk0p13`.

From `emos/`:

```
./build.sh /path/to/boot_a_x.img /path/to/emos-boot.img
python3 tools/patch-aaa-txdone.py /path/to/emos-boot.img /path/to/emos-boot-txdone.img
./build.sh /path/to/emos-boot-txdone.img /path/to/emos-boot-setup.img
```

The third build has to use the patched image as its reference. Using
`boot_a_x.img` there throws the kernel change away.

The first write, from the rooted Fire OS shell, can be `emos-boot.img`.
There is no `su`. It is enough to reach the serial console. Write only
`mmcblk0p10`:

```
adb push emos-boot.img /tmp/emos-boot.img
adb shell dd if=/tmp/emos-boot.img of=/dev/block/mmcblk0p10
adb reboot
```

emOS enumerates as USB serial (`1949:2007`, product `emOS`) on
`/dev/ttyACM0`, 115200. `adb` is gone until `/init recovery`. The serial
tool often times out on that command because the device has already left.
TWRP comes back as `omni_biscuit`.

The image that stays is `emos-boot-setup.img`, written from recovery after
the daemon, `wpa_supplicant`, busybox, and the wake files are on `/data`.
`/data` is not reachable from the emOS serial shell. On the device,
`reboot` is missing and `/system/bin/reboot` talks to Android's property
service. Use `/data/local/bin/busybox reboot`.

```
busybox dd if=emos-boot-setup.img of=/dev/block/mmcblk0p10 conv=fsync
```

The partition is larger than the file. Hash the first `stat -c%s` bytes of
`mmcblk0p10` and compare them to the file. This unit's
`emos-boot-setup.img` is 6993920 bytes, sha256
`b66b83c8261c309b4cc9bd8cf4002e2c2e281334255a4519ae2ffa2fce0bd26c`.
`emos-boot-txdone.img` is the same kernel with the earlier ramdisk, sha256
`49c83c2ceca3f8fc720c28ecb605702c47b5adaae9c3c09c89a94090a8433cbc`.

If the serial console does not come back, unplug power, hold mute or
volume-up, and apply power still holding it. That is TWRP. `dd`
`emos-boot-txdone.img` or `emos-boot.img` back onto `mmcblk0p10`. Do not
write `boot_a_x.img` to recover an emOS boot. A console stuck at `>` wants
Ctrl-C. None of the boot images belong in git. `boot_a_x.img` is written
back only to return to Amazon's boot.

## 4. Build the daemon

The binary is 32-bit ARM, dynamically linked against `/system/bin/linker`.
Build it from the repo root with
[build-armv7.sh](../device/scripts/build-armv7.sh), which initialises the
`GoTinyAlsa` submodule, idempotently applies both patches via
[apply-patches.sh](../device/scripts/apply-patches.sh), builds static
`tinyalsa` v2.0.0 (`libtinyalsa.a`), and compiles `device/build/server`
with Go 1.26.0 (`-tags server` and `--hash-style=both`):

```
./device/scripts/build-armv7.sh
```

Or run each step by hand from the repo root:

```
git submodule update --init GoTinyAlsa
git -C GoTinyAlsa apply ../device/patches/gotinyalsa-arm-uint.patch
git -C GoTinyAlsa apply ../device/patches/gotinyalsa-writei-frames.patch
git clone --branch v2.0.0 https://github.com/tinyalsa/tinyalsa.git
NDK=/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin
make -C tinyalsa/src CC=$NDK/armv7a-linux-androideabi22-clang AR=$NDK/llvm-ar libtinyalsa.a
```

Both patches are required and must stay uncommitted on the pinned
`GoTinyAlsa` SHA (`87dafa7032286031c63aa7ec95779b032d31f2b8`):
- [gotinyalsa-arm-uint.patch](../device/patches/gotinyalsa-arm-uint.patch):
  on 32-bit ARM NDK headers, `pcm_config` threshold fields are `unsigned int`
  (`C.uint`), whereas upstream assigns `C.ulong`.
- [gotinyalsa-writei-frames.patch](../device/patches/gotinyalsa-writei-frames.patch):
  replaces `pcm_write` in `em_pcm_write_whole` with raw
  `SNDRV_PCM_IOCTL_WRITEI_FRAMES` + raw `SNDRV_PCM_IOCTL_PREPARE` on
  `EPIPE`/`ESTRPIPE`/`EBADFD` under `SIG_BLOCK`, bypassing `tinyalsa`
  v2.0.0's broken `SYNC_PTR` call (see §10 below).

```
cd device
export CC=$NDK/armv7a-linux-androideabi22-clang
export CGO_ENABLED=1
export CGO_CFLAGS="-I../tinyalsa/include -Wno-deprecated-declarations -Wno-null-dereference"
export CGO_LDFLAGS="-Wl,--hash-style=both -L../tinyalsa/src -ltinyalsa"
GOOS=android GOARCH=arm GOARM=7 go build -tags server -o build/server ./cmd/
```

Those `-I` and `-L` paths assume `tinyalsa/` is at the repo root. The
archive is linked in. The binary does not need `libtinyalsa.so` at
runtime. `file server` reports a 32-bit ARM shared object (Go 1.26 emits
a PIE) with interpreter `/system/bin/linker`.

`device/cmd/server.go` no longer declares the unused `boardReport`. That
variable does not compile. The fix is in this tree.

Copy the binary to `/data/local/bin/server_a` and point
`/data/local/bin/server` at it. Copy
[start_server.sh](../controller/device_payloads/start_server.sh) to
`/data/local/bin/start_server.sh`. Push both from TWRP with `adb`; the
emOS console is a serial shell, not `adb`.

## 5. wpa_supplicant

Build it with
[build-wpa-supplicant.sh](../emos/tools/build-wpa-supplicant.sh), run from
`emos/tools`. The script downloads hostap 2.10, checks the pin in the
README, clones libnl-tiny at the commit in the table, and builds a static
ARM32 `wpa_supplicant` and `wpa_cli` with `CONFIG_AP=y`. Put
`wpa_supplicant` at `/data/local/bin/wpa_supplicant`. The daemon looks
there before `/sbin`. A copy in `/sbin` disappears on reboot because
`/sbin` is the ramdisk. `/system/bin/wpa_supplicant` is Amazon's and is
not built with `CONFIG_AP`.

## 6. Wake models

Put the eight files from the table above in
`/data/local/share/echomuse/oww/`. As openWakeWord publishes
`silero_vad.onnx`, ONNX Runtime 1.19 on this 32-bit ARM takes SIGBUS
inside `CreateSession`.
[silero_typed.py](../controller/tools/silero_typed.py) rewrites every
tensor into its typed field. Install that rewritten file under the same
name before a turn opens the speech gate. The hashes are in the README.

## 7. busybox

emOS toybox has no `ip`. Take the static `busybox` out of the Debian
armhf package above and install it at `/data/local/bin/busybox`. The
daemon uses `/sbin/ip` when that file exists, and otherwise
`/data/local/bin/busybox ip`. `/sbin` is ramdisk, so a link made there
has to be made again after each reboot until the image carries it.

## 8. Setup AP

`wlan0` cannot be an access point. The station wiphy does not advertise
AP. Writing `0`, then `1`, then `S` to `/dev/wmtWifi` resets the combo and
creates `p2p0`. `S` and `P` both create that interface. The access point
that answers is `wpa_supplicant` with `CONFIG_AP=y`, after `S`.

init's `firewall()` sets `INPUT` to `DROP` and then inserts
`iptables -I INPUT 1 -i p2p0 -j ACCEPT`. The whole interface is accepted.
TCP 80 is the page and UDP 67 is DHCP; accepting only TCP 80 would drop
the lease. ICMP was already allowed, which is why ping worked before the
page did.

It also inserts `iptables -I INPUT 1 -i wlan0 -p tcp --dport 80 -j ACCEPT`,
for the same page on the station side. Without it, a Dot that HAS joined the
LAN still refuses the page: on 2026-12-04 the laptop's `curl` sat at HTTP 000
against a socket `netstat` showed as `:::80 LISTEN`, while ping answered in
3-6ms both ways. Port 80 only — the rest of wlan0's inbound traffic stays
dropped. `emos/init/fwcheck.c` pins both rules.

After a power loss, init enters setup mode when no station is saved and
creates `/run/setup-mode`. The daemon then runs the radio sequence with no
manual commands. When `/run/setup-mode` exists, the daemon writes
`/run/setup-ap.conf` (`ap_scan=2`, open `mode=2`, frequency 2437), and
starts `wpa_supplicant -i p2p0 -D nl80211 -c /run/setup-ap.conf -B`. It
puts `192.168.4.1/24` on `p2p0` and brings `lo` up. The SSID is `openDot-`
plus the last four hex digits of the MAC. This unit is `openDot-cea6`.

The daemon listens on UDP 67 and offers `192.168.4.10` through
`192.168.4.50`. Offers and acknowledgements for a client still at
`0.0.0.0` go to `192.168.4.255:68`. The limited broadcast
`255.255.255.255` has no route after `192.168.4.1/24` is added, so those
replies never leave the Dot. The page is `http://192.168.4.1/`.

A saved station that never gets an address still falls into setup after
36 turns of the 5-second loop, 180 seconds. That boot brings the hotspot
up with no manual commands. `wlan0` has no carrier and no address during
the wait, which is the station attempt failing.

`lo` already has `127.0.0.1/8`. It has to be up, or a connection to
`192.168.4.1` stays `SYN_SENT`. `net.ipv6.bindv6only` must be `0`. The
listener may show up as the IPv6 wildcard in `/proc/net/tcp6` and still
accept IPv4.

## 9. Association-response TX-done

`wlan_mt` is built into this kernel (`CONFIG_MTK_COMBO_WIFI=y`). The P2P
wiphy has no `add_station`. A client becomes a driver station in
`p2pRunEventAAAComplete()`, which runs before the association response is
sent and moves the record to `STA_STATE_3`. The AP program is told only afterwards,
and only when the association-response TX-done status is success
(`aaaFsmRunEventTxDone` calls `p2pRunEventAAASuccess`). Any other firmware
status calls `p2pRunEventAAATxFail` and deletes that record.

The association response is sent with `HIF_TX_HDR_NEED_ACK`. The firmware
status is the ACK result. Status 3 is `TX_RESULT_MPDU_ERROR`: the frame
was not acknowledged. The peer can still have accepted the response. The
driver then deletes the station, ARP never resolves, and the only frames
that reach `p2pHardStartXmit` are 42-byte ARP frames.

The image on this unit treats success and `TX_RESULT_MPDU_ERROR` the same
for a P2P station whose association status was already success: it keeps
the station and indicates it. Life timeout, RTS error, aging timeout,
flush, and dropped-in-driver still delete it. That image is what is
running. ICMP and the setup page now work with `wpa_supplicant` after `S`,
and it is not yet known whether this kernel change is still required on
that path. The source form of that change is
[aaa-txdone-mpdu-error.patch](../emos/patches/aaa-txdone-mpdu-error.patch).

The public bboe tree does not contain commit `ecb8cb46060`, so the patch
file cannot be applied to published source.
[patch-aaa-txdone.py](../emos/tools/patch-aaa-txdone.py) writes the nine
measured instruction words into the uncompressed kernel and pads the gzip
stream back to its original length. Run on `emos-boot.img`, it reproduces
`emos-boot-txdone.img` byte for byte. The uncompressed kernel sha256 is
`356aa0b09434a236387defa983193478e207670f0e8fb5b1c72599319bb024a6` before
the words and
`209425b5ff47485e9be8fd53b9046d9ea7258bb3117d75d97a70119bf0f6cdc5` after.
The tool stops when the words are neither value: a different Fire OS build
is not this kernel. A later rebuild from matching source should apply the
patch file. Do not replace this kernel with an unrelated tree.

## 10. Three faults found on a working unit (2026-12-05 .. 2026-12-09)

All three show up only after the setup page, the join, and the wake word
work. Each looks like a different bug than it is.

### 10.1 The boot clock starts in 2010 (fixed in `device/internal/clock/sync.go`)

A Dot on emOS boots reading `2010-01-01 00:00:00 UTC`. `/dev/rtc0` exists
but has no battery-backed time, and `hwclock` reads 2010 too. Upstream
EchoMuse relied on a controller to step the clock over its link
(`internal/clock`), while `init.c` tries `busybox ntpd -n -p <gateway>`,
which exits 127 under Debian `busybox-static` (v1.35.0 has no `ntpd`
applet) and does not help when the home router serves no NTP. Without a
clock step, every TLS dial to OpenRouter fails with
`x509: certificate has expired or is not yet valid`.

**Fix in tree:** `device/internal/clock/sync.go` (`clock.RunBootSync` +
`clock.EnsureSynced`) runs inside the Go daemon (which carries its own
`/etc/resolv.conf` DNS resolver). As soon as `/run/setup-mode` is cleared
and `wlan0` has an IPv4 address — both on cold boot and after Setup AP ->
LAN handoff — it queries SNTPv4 (`pool.ntp.org:123`), falls back to the
unencrypted HTTP `Date:` response header from `http://<endpoint-host>/`
without following redirects into HTTPS, and steps `CLOCK_REALTIME` via
`clock.Step` without disturbing Go's monotonic clock.

Manual serial-console fallback for offline diagnostics (`wget -S --spider`
segfaults this busybox build; use `--server-response -O /dev/null`):

```
/sbin/busybox wget -q -O /dev/null --server-response http://openrouter.ai/ 2>&1 \
  | /sbin/busybox grep -i '^ *Date:'
/sbin/busybox date -u -s 'YYYY-MM-DD hh:mm:ss'
```

### 10.2 The stock silero file crashes the daemon on the first wake word

The speech gate loads `silero_vad.onnx` through ONNX Runtime 1.19. As
openWakeWord publishes it, that load takes SIGBUS on this 32-bit ARM and
kills the daemon outright — no log line, just exit 135, and the
supervisor restarts it. The pop you hear from the speaker at that moment
is the playback stream being cut, not a response.

The rewritten file (see `## 6. Wake models`, `check-oww-payload.sh`, and
the README hashes) does not crash. Verify the file by hash, not by name:

```
sha256sum /data/local/share/echomuse/oww/silero_vad.onnx
# want: da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0
```

If it reads `a35ebf52...` it is the stock published file and the next
wake word will kill the daemon (`code=135` in
`/data/local/etc/echomuse/supervisor.log`).

### 10.3 Garbled 3.26x playback XRUN from `tinyalsa` v2.0.0 `SYNC_PTR` (fixed in `gotinyalsa-writei-frames.patch`)

On Echo Dot 2's 32-bit ARM kernel (`3.18.19`), ALSA rejects status/control
`mmap` with `-ENXIO`, leaving `tinyalsa` v2.0.0's userspace
`snd_pcm_sync_ptr` struct calloc-zeroed. `pcm_write` -> `pcm_state()`
issues `SNDRV_PCM_IOCTL_SYNC_PTR` with `flags=0` on every write, pushing
`appl_ptr=0` and `avail_min=0` back into the kernel, tripping XRUN at
~3.26x realtime, and playing spoken replies as garbled warble.

[gotinyalsa-writei-frames.patch](../device/patches/gotinyalsa-writei-frames.patch)
rewrites `em_pcm_write_whole` to issue raw `SNDRV_PCM_IOCTL_WRITEI_FRAMES`
and raw `SNDRV_PCM_IOCTL_PREPARE` on `EPIPE`/`ESTRPIPE`/`EBADFD` under
`SIG_BLOCK` (note: the first write on a freshly opened stream in
`SNDRV_PCM_STATE_SETUP` returns `-EBADFD`, which raw `PREPARE` transitions
to `PREPARED` before the retry `WRITEI_FRAMES` auto-starts DMA at
`start_threshold = 2048`). Verify on device via
`/proc/asound/card0/pcm23p/sub0/{sw_params,status}`: `avail_min: 2048`,
`state: RUNNING`, and `hw_ptr`/`appl_ptr` advancing at `48000` frames/s.
