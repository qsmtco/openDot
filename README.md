# openDot

openDot turns an Amazon Echo Dot 2nd Gen (**RS03QR**, codename `biscuit`, device type ID `A3S5BH2HU6VAYF`) into a standalone, owner-controlled voice speaker running [emOS](emos/README.md) and a single 32-bit ARM Go daemon (`server`).

- **No Amazon userspace:** Android `init`, `system_server`, `mediaserver`, Alexa, and OTA daemons never start.
- **No home server required:** No Home Assistant, no Python controller, and no cloud relay. The Dot scores wake words locally with ONNX Runtime (`openWakeWord` + `silero_vad`), streams spoken turns directly to your configured audio LLM endpoint ([OpenRouter](https://openrouter.ai/) `openai/gpt-audio` by default), and stores rolling conversation memory locally on `/data/opendot/memory.json`.
- **Phone-friendly onboarding:** Boots into an open setup hotspot (`openDot-XXXX` at `http://192.168.4.1/`) when no Wi-Fi is configured, hands off to your 2.4 GHz home Wi-Fi without rebooting, syncs its wall clock automatically, and serves PIN-protected settings at `http://<dot-lan-ip>/`.

Hardware bring-up notes and debugging history live in [docs/rs03qr-bringup.md](docs/rs03qr-bringup.md) and [emos/README.md](emos/README.md).

> **Security & recovery rules:** Keep your device's factory `boot_a_x.img` backup and `~/.android/adbkey` safe on your computer and **out of git**. Never commit API keys (`sk-or-...`), Wi-Fi credentials, or boot images.

---

## Prerequisites & Pinned Downloads

Build and flash commands assume an `x86_64` Linux host and a **data-capable micro-USB cable**.

| Component | Version / Pin | URL |
|---|---|---|
| Android platform-tools (`adb`, `fastboot`) | current Linux zip | https://dl.google.com/android/repository/platform-tools-latest-linux.zip |
| Android NDK | r21e (`21.4.7075529`) | https://dl.google.com/android/repository/android-ndk-r21e-linux-x86_64.zip |
| Go | `1.26.0` | https://go.dev/dl/go1.26.0.linux-amd64.tar.gz |
| `uv` (`uvx`) | Astral installer | https://docs.astral.sh/uv/ |
| `firebreak` | `uvx firebreak@latest` | https://github.com/bboe/firebreak |
| `wpa_supplicant` | `2.10` | https://w1.fi/releases/wpa_supplicant-2.10.tar.gz |
| `libnl-tiny` | `40493a655d8caa2ccf5206dde1e733abe2920432` | https://github.com/openwrt/libnl-tiny.git |
| `busybox` | Debian `busybox-static` `1.35.0-4+deb12u1+b1` (`armhf`) | https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb |
| Wake models | `openWakeWord` `v0.5.1` (7 `.onnx` files) | https://github.com/dscripka/openWakeWord/releases/tag/v0.5.1 |
| ONNX Runtime | `1.19.2` (`armeabi-v7a`) | https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar |
| `tinyalsa` | `v2.0.0` (`1c5fb68ced57d838f2b7ecd0c00bc1fefc9ab60d`) | https://github.com/tinyalsa/tinyalsa.git |
| `GoTinyAlsa` (submodule) | `87dafa7032286031c63aa7ec95779b032d31f2b8` + `device/patches/*.patch` | https://github.com/wilbowes/GoTinyAlsa |

SHA-256 pins verified by the build and check scripts:

```text
wpa_supplicant-2.10.tar.gz
20df7ae5154b3830355f8ab4269123a87affdea59fe74fe9292a91d0d7e17b2f

embedding_model.onnx (openWakeWord v0.5.1)
70d164290c1d095d1d4ee149bc5e00543250a7316b59f31d056cff7bd3075c1f

silero_vad.onnx as published (input to controller/tools/silero_typed.py — DO NOT install raw)
a35ebf52fd3ce5f1469b2a36158dba761bc47b973ea3382b3186ca15b1f5af28

silero_vad.onnx after controller/tools/silero_typed.py (install this file)
da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0
```

---

## Step 1 — Clone the Repository & Prepare Host Tools

1. Clone `openDot` with submodules:

```bash
git clone --recurse-submodules https://github.com/qsmtco/openDot.git
cd openDot
```

2. Install **Android NDK r21e** so its toolchain lives at `/opt/android/ndk/21.4.7075529` (the zip unpacks as `android-ndk-r21e`; move or symlink it so `/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi21-clang` and `armv7a-linux-androideabi22-clang` exist).
3. Install **Go 1.26.0** on `PATH` (or at `~/.local/go/bin/go`), **Android `platform-tools`** (`adb` and `fastboot` on `PATH` or `~/.local/platform-tools/`), and **`uv`**.
4. Install the USB `udev` rules from the [firebreak README](https://github.com/bboe/firebreak#install) (covering Amazon `1949`, fastboot `0bb4:0c01`, MediaTek bootrom `0e8d:0003`, preloader `0e8d:2000`, and Fire OS 6 `0e8d:201c`) and stop `ModemManager` so it does not grab MediaTek USB serial nodes:

```bash
sudo systemctl stop ModemManager || true
```

5. Create a working directory **outside** the git repo for device backups and downloaded blobs:

```bash
mkdir -p "$HOME/opendot-work/oww"
```

---

## Step 2 — Unlock the Echo Dot 2 (`RS03QR`) & Confirm Board ID

1. **Check the physical label** on the underside of the Echo Dot before plugging it in: it must say **Model No. `RS03QR`** (Echo Dot 2nd Gen, micro-USB power port). Do **not** register a fresh unit in the Alexa app or connect it to Wi-Fi before unlocking.
2. Run [firebreak](https://github.com/bboe/firebreak) to unlock the bootloader and install rooted Fire OS 6 (`NS6575/8349`) with amonet v2 and TWRP (`omni_biscuit`). Units still on older Fire OS 5 builds (such as `5.5.2.0`) require `--factory-reset`:

```bash
uvx firebreak@latest --verbose unlock --factory-reset
```

Follow `firebreak`'s prompts and confirm the erase when asked. For a full walkthrough of the bootrom unlock, see [docs/rooting.md](docs/rooting.md).

3. Once `firebreak` finishes and the Dot boots into rooted Fire OS 6 (`adb get-state` prints `device`), back up your host's ADB key outside git and run the `RS03QR` hardware identity gate:

```bash
cp ~/.android/adbkey ~/.android/adbkey.pub "$HOME/opendot-work/" 2>/dev/null || true
./emos/tools/require-biscuit-id.sh
```

`require-biscuit-id.sh` reads `/proc/idme/device_type_id` over `adb` and exits `0` **only** when the device reports `device_type_id=A3S5BH2HU6VAYF`. Any other Echo model prints `refuse flash` and exits `1`.

---

## Step 3 — Back Up the Stock Boot Partition

Read `mmcblk0p10` (`boot_a_x`) before writing anything to the device:

```bash
adb root
adb exec-out dd if=/dev/block/mmcblk0p10 > "$HOME/opendot-work/boot_a_x.img"
ls -lh "$HOME/opendot-work/boot_a_x.img"
```

Expect `16777317` bytes (~16 MB; `adb root` may prepend a short status line if not already root — run `adb root` first, wait a second, then run `adb exec-out dd ...` so `boot_a_x.img` starts with `ANDROID!`, `16777216` bytes). Verify the header:

```bash
head -c 8 "$HOME/opendot-work/boot_a_x.img"
# must print: ANDROID!
```

Keep `boot_a_x.img` permanently. `emos/build.sh` extracts your unit's kernel and DTBs from it, and writing `boot_a_x.img` back to `mmcblk0p10` restores Amazon's boot slot in ten seconds.

---

## Step 4 — Build All Userspace Payloads on the Host

Build `wpa_supplicant`, `busybox`, the wake-word bundle, and the `server` daemon **before** building the emOS image so `emos/build.sh` can also embed `emos/prebuilt/{wpa_supplicant,wpa_cli,busybox}` into the ramdisk (`/sbin/`).

### 4.1 Build static `wpa_supplicant` and `wpa_cli` (with `CONFIG_AP=y`)

Amazon's `/system/bin/wpa_supplicant` on Fire OS 6 requires Android Binder IPC and lacks `CONFIG_AP`. Build emOS's standalone static ARM32 `wpa_supplicant` and `wpa_cli`:

```bash
(cd emos/tools && ./build-wpa-supplicant.sh)
mkdir -p emos/prebuilt
cp emos/tools/build-wpa/out/wpa_supplicant emos/tools/build-wpa/out/wpa_cli emos/prebuilt/
```

*(If `build-wpa-supplicant.sh` already placed `wpa_supplicant` and `wpa_cli` in `emos/prebuilt/`, the `cp` is a no-op; verify `ls -l emos/prebuilt/wpa_supplicant emos/prebuilt/wpa_cli`.)*

### 4.2 Unpack static `armhf` `busybox`

Fire OS 6 ships `toybox` without `ip` or `udhcpc`. Extract Debian's static `armhf` `busybox`:

```bash
curl -fL -o "$HOME/opendot-work/busybox-static.deb" \
  https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb
dpkg-deb -x "$HOME/opendot-work/busybox-static.deb" "$HOME/opendot-work/busybox-deb"
cp "$HOME/opendot-work/busybox-deb/bin/busybox" emos/prebuilt/busybox
chmod 755 emos/prebuilt/busybox
```

### 4.3 Download & Rewrite the Wake-Word Assets (`silero_typed.py`)

Download the seven `openWakeWord` `v0.5.1` ONNX models and extract `jni/armeabi-v7a/libonnxruntime.so` from the ONNX Runtime `1.19.2` AAR:

```bash
OWW_DIR="$HOME/opendot-work/oww"
OWW_BASE="https://github.com/dscripka/openWakeWord/releases/download/v0.5.1"

for f in \
  melspectrogram.onnx \
  embedding_model.onnx \
  silero_vad.onnx \
  hey_jarvis_v0.1.onnx \
  alexa_v0.1.onnx \
  hey_mycroft_v0.1.onnx \
  hey_rhasspy_v0.1.onnx
do
  curl -fL -o "$OWW_DIR/$f" "$OWW_BASE/$f"
done

curl -fL -o "$HOME/opendot-work/onnxruntime-android-1.19.2.aar" \
  https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar
unzip -j "$HOME/opendot-work/onnxruntime-android-1.19.2.aar" \
  jni/armeabi-v7a/libonnxruntime.so -d "$OWW_DIR"
```

**Critical ARMv7 alignment rewrite:** As published upstream, `silero_vad.onnx` stores tensor weights in unaligned `raw_data` protobuf bytes, causing ONNX Runtime 1.19 on 32-bit ARM to crash with `SIGBUS` (`exit 135`) on the first wake word. Rewrite `silero_vad.onnx` into typed fields and run `check-oww-payload.sh`:

```bash
uv run --with onnx --with numpy python3 controller/tools/silero_typed.py \
  "$OWW_DIR/silero_vad.onnx" "$OWW_DIR/silero_vad.onnx"

sha256sum "$OWW_DIR/silero_vad.onnx"
# must equal: da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0

./emos/tools/check-oww-payload.sh "$OWW_DIR"
```

### 4.4 Build the 32-bit ARMv7 `server` Daemon

`GoTinyAlsa` is pinned at submodule commit `87dafa7032286031c63aa7ec95779b032d31f2b8` (never commit a new submodule SHA or push to `wilbowes/GoTinyAlsa`). Two local patches in `device/patches/` are required before building:

1. [`device/patches/gotinyalsa-arm-uint.patch`](device/patches/gotinyalsa-arm-uint.patch) — casts `pcm_config` `start_threshold`, `stop_threshold`, and `silence_threshold` to `C.uint` (`unsigned int` on 32-bit ARM NDK headers).
2. [`device/patches/gotinyalsa-writei-frames.patch`](device/patches/gotinyalsa-writei-frames.patch) — replaces `tinyalsa` v2.0.0's `pcm_write` call in `em_pcm_write_whole` with raw `SNDRV_PCM_IOCTL_WRITEI_FRAMES` + raw `SNDRV_PCM_IOCTL_PREPARE` on `EPIPE`/`ESTRPIPE`/`EBADFD` under `SIG_BLOCK`. (On Echo Dot 2's 32-bit 3.18.19 kernel, ALSA status/control `mmap` returns `-ENXIO`, so `tinyalsa` v2.0.0's `pcm_state()` pushes a zeroed `SNDRV_PCM_IOCTL_SYNC_PTR` struct on every write and drives playback into XRUN at ~3.26x realtime.)

Run the turnkey host build script from the repo root (it initialises `GoTinyAlsa`, applies both patches idempotently, clones/builds static `tinyalsa` `v2.0.0` `libtinyalsa.a`, compiles `device/build/server` with `-tags server` and `--hash-style=both`, and checks that `libtinyalsa.so` is not dynamically linked):

```bash
./device/scripts/build-armv7.sh
```

To include write-loop benchmark telemetry (`[speaker] write loop:` every 60s in `/tmp/server.log`), pass `EM_EXTRA_TAGS=bench`:

```bash
EM_EXTRA_TAGS=bench ./device/scripts/build-armv7.sh
```

`file device/build/server` reports `ELF 32-bit LSB shared object, ARM, EABI5 ... interpreter /system/bin/linker`.

---

## Step 5 — Build the Patched `emOS` Boot Image (`emos-boot-setup.img`)

Build the boot image in three steps from `emos/`:

1. Pack a first `emOS` image from your stock `boot_a_x.img` (automatically matching your kernel's 32-bit/64-bit architecture and bundling `emos/prebuilt/{wpa_supplicant,wpa_cli,busybox}` into `/sbin/`).
2. Apply [`emos/tools/patch-aaa-txdone.py`](emos/tools/patch-aaa-txdone.py) so MediaTek's P2P AP driver (`wlan_mt`) retains associated setup-AP stations when `aaaFsmRunEventTxDone` reports `TX_RESULT_MPDU_ERROR` (`status=3`); see [Association TX-done](#association-tx-done).
3. Repack `emOS` **using the patched `emos-boot-txdone.img` as the reference** (passing `boot_a_x.img` here would discard the kernel patch!):

```bash
cd emos
./build.sh "$HOME/opendot-work/boot_a_x.img" "$HOME/opendot-work/emos-boot.img"
python3 tools/patch-aaa-txdone.py "$HOME/opendot-work/emos-boot.img" "$HOME/opendot-work/emos-boot-txdone.img"
./build.sh "$HOME/opendot-work/emos-boot-txdone.img" "$HOME/opendot-work/emos-boot-setup.img"
cd ..
```

Leave `EMOS_SYSTEM_PART` unset (`init` defaults to `/dev/block/mmcblk0p13`, which is `system_a` on `biscuit`).

---

## Step 6 — Install `/data` Payloads & Flash `emos-boot-setup.img`

Boot into TWRP recovery (`omni_biscuit`) from rooted Fire OS (`adb reboot recovery`), or if already on `emOS` serial, run `/init recovery`. Once `adb devices` shows `recovery`, mount `/data` if not already mounted (`adb shell mount /data 2>/dev/null || true`) and push all persistent files and the boot image:

```bash
OWW_DIR="$HOME/opendot-work/oww"

adb shell mkdir -p /data/local/bin /data/local/etc/echomuse /data/local/share/echomuse/oww

adb push device/build/server /data/local/bin/server_a
adb shell ln -sfn server_a /data/local/bin/server
adb push controller/device_payloads/start_server.sh /data/local/bin/start_server.sh
adb push emos/prebuilt/wpa_supplicant emos/prebuilt/wpa_cli emos/prebuilt/busybox /data/local/bin/

# MANDATORY: adb push does not preserve +x, and init skips non-executable
# supplicants via access(X_OK), falling back to Amazon's broken /system binary.
adb shell chmod 755 \
  /data/local/bin/server_a \
  /data/local/bin/start_server.sh \
  /data/local/bin/wpa_supplicant \
  /data/local/bin/wpa_cli \
  /data/local/bin/busybox

adb push \
  "$OWW_DIR/melspectrogram.onnx" \
  "$OWW_DIR/embedding_model.onnx" \
  "$OWW_DIR/silero_vad.onnx" \
  "$OWW_DIR/hey_jarvis_v0.1.onnx" \
  "$OWW_DIR/alexa_v0.1.onnx" \
  "$OWW_DIR/hey_mycroft_v0.1.onnx" \
  "$OWW_DIR/hey_rhasspy_v0.1.onnx" \
  "$OWW_DIR/libonnxruntime.so" \
  /data/local/share/echomuse/oww/

# Flash emos-boot-setup.img to mmcblk0p10 and verify readback after dropping cache
adb push "$HOME/opendot-work/emos-boot-setup.img" /tmp/emos-boot-setup.img
IMG_BYTES=$(stat -c%s "$HOME/opendot-work/emos-boot-setup.img")
HOST_SHA=$(sha256sum "$HOME/opendot-work/emos-boot-setup.img" | awk '{print $1}')

adb shell "/data/local/bin/busybox dd if=/tmp/emos-boot-setup.img of=/dev/block/mmcblk0p10 bs=2048 conv=fsync && sync && echo 3 > /proc/sys/vm/drop_caches"
DEV_SHA=$(adb shell "/data/local/bin/busybox head -c $IMG_BYTES /dev/block/mmcblk0p10 | /data/local/bin/busybox sha256sum" | awk '{print $1}')
echo "host=$HOST_SHA device=$DEV_SHA"
test "$HOST_SHA" = "$DEV_SHA"

adb reboot
```

After reboot, `adb` disappears by design (`emOS` exposes a USB CDC-ACM root console `1949:2007` on `/dev/ttyACM0` at `115200` baud; unplug USB whenever you are ready to run on wall power).

---

## Step 7 — Onboarding: Wi-Fi, PIN, OpenRouter & First Voice Turn

### 7.1 Connect to the `openDot-XXXX` Setup Hotspot

On first boot with no `/data/emos/wpa.conf`, `init` finishes the boot ring animation, creates `/run/setup-mode` and `/run/daemon-go`, and starts `/data/local/bin/start_server.sh` -> `/data/local/bin/server`.

The daemon brings up `p2p0` (`0` -> `1` -> `S` on `/dev/wmtWifi`), starts an open 2.4 GHz AP on channel 6 (2437 MHz) named **`openDot-XXXX`** (the last four lowercase hex digits of `wlan0`'s MAC), assigns `192.168.4.1/24`, and serves DHCP (`192.168.4.10`–`192.168.4.50`) plus the Wi-Fi setup page on port 80:

1. On your phone or laptop, join the **`openDot-XXXX`** Wi-Fi network (open, no password).
2. Open **`http://192.168.4.1/`** in a browser (if a captive sheet does not open automatically, type the URL directly; DNS is intentionally not spoofed once off captive probes).
3. Tap your **2.4 GHz WPA2-PSK** (or open) home network, enter the passphrase, and tap **Join**. *(Note: the MT8163 combo radio supports 2.4 GHz WPA/WPA2-PSK and open networks, not 5 GHz-only or WPA3-SAE-only SSIDs.)*
4. The Dot tears down `openDot-XXXX`, writes `/data/emos/wpa.conf` (`0600`), and signals `init` via `/run/join-requested` to bring up `wlan0` + DHCP — **without rebooting**.
   - If the passphrase was wrong, `init` detects the handshake failure after ~45s and automatically brings `openDot-XXXX` back with your SSID pre-filled.
   - If the AP disappears before setup finishes (10-minute idle timeout), press the physical **Action (`•`)** button on top of the Dot to re-arm it.

### 7.2 Set Your Device PIN & Configure OpenRouter on `http://<dot-lan-ip>/`

1. Reconnect your phone or laptop to your home Wi-Fi and find the Dot's LAN IPv4 address (`<dot-lan-ip>`) from your router's DHCP client list (hostname `em-<serial>`) or, if still on USB, via:

```bash
python3 emos/tools/emconsole.py /dev/ttyACM0 'ip -4 addr show wlan0'
```

2. Open **`http://<dot-lan-ip>/`** in a browser.
3. **First visit — Set PIN:** Choose a 4–32 character PIN. Only a `bcrypt` hash (cost 10) is stored in `/data/opendot/config.json` (`0600`); session cookies live in RAM only.
4. **Provider settings:**
   - **Endpoint:** `https://openrouter.ai/api/v1/chat/completions` *(default)*
   - **Model:** `openai/gpt-audio` *(default; `openai/gpt-audio-mini` also supported)*
   - **API Token:** Paste your OpenRouter key (`sk-or-v1-...`). Once saved, the token is write-only in the UI (`Saved` placeholder) and never echoed in HTML, JSON, or logs.
   - **Voice / System Prompt / Wake Word / Volume:** Defaults are `alloy`, `hey_jarvis_v0.1` (options: `hey_jarvis_v0.1`, `alexa_v0.1`, `hey_mycroft_v0.1`, `hey_rhasspy_v0.1`), and volume `100` (`0`–`127`).
5. Tap **Save**. Settings apply immediately on the next wake word without restarting `server`.

### 7.3 Automatic Boot Clock Sync (TLS Readiness)

The Echo Dot 2 has no battery-backed RTC and boots reading `2010-01-01 00:00:00 UTC`. As soon as `wlan0` obtains an IPv4 address (both on cold boot and immediately after Setup AP -> LAN handoff), the daemon's `internal/clock` syncer steps `CLOCK_REALTIME` using standard SNTPv4 (`pool.ntp.org:123`) with an unencrypted HTTP `Date:` header fallback against the configured provider host (`http://openrouter.ai/` without following the HTTPS redirect before stepping the clock). Power cycles require zero USB intervention.

### 7.4 Speak a Turn & Use Physical Controls

- **Wake word or Action button:** Say **"Hey Jarvis"** (or press and release the **Action `•`** button), ask a question, and pause.
- **LED ring states:**
  - **Blue:** Listening (endpointing via `silero_vad` / RMS; 5s no-speech timeout, 600ms end-of-speech silence, 20s cap)
  - **Amber:** Thinking (streaming audio request in flight)
  - **Green:** Speaking (24 kHz PCM16 reply upsampled to 48 kHz stereo ALSA output)
  - **Red (2s flash):** Missing/invalid token, network/TLS error, or model returned text without audio
  - **Solid Red:** Hardware/software microphone mute active
- **Buttons:** Volume **`+` / `-`** steps loudness locally; **Mute** blocks wake/button capture; wakes during active playback are ignored (no barge-in).
- **Local memory:** After playback starts, a background goroutine transcribes your utterance (`openai/whisper-large-v3-turbo`), cleans filler words (`google/gemini-2.5-flash-lite`), extracts household facts, refreshes a rolling summary every 10 clean turns, and persists everything atomically to `/data/opendot/memory.json` (export, import, or clear any time from `http://<dot-lan-ip>/`).

---

## Step 8 — Updating `server` Over LAN (A/B Slots)

`/data/local/bin/start_server.sh` manages A/B binary slots (`server_a` and `server_b`) via the `/data/local/bin/server` symlink and automatically rolls back to the previous slot if a new binary exits in under 15 seconds three times in a row.

To deploy a newly built `device/build/server` from your workstation while USB serial is attached:

```bash
# Terminal 1 (workstation): serve device/build/ temporarily on LAN
python3 -m http.server 8099 --directory device/build

# Terminal 2 (workstation -> Dot over USB serial): stage into inactive slot and send SIGTERM
python3 emos/tools/emconsole.py /dev/ttyACM0 \
  'CUR=$(readlink /data/local/bin/server); if [ "$CUR" = "server_a" ]; then NEXT=server_b; else NEXT=server_a; fi; \
   /sbin/busybox wget -O /data/local/bin/$NEXT.tmp http://<workstation-lan-ip>:8099/server && \
   chmod 755 /data/local/bin/$NEXT.tmp && \
   mv /data/local/bin/$NEXT.tmp /data/local/bin/$NEXT && \
   ln -sfn $NEXT /data/local/bin/server && \
   PID=$(ps | awk "/\/data\/local\/bin\/server$/ {print \$1}"); kill $PID'
```

> **Never `kill -9` a running `server` mid-stream:** `SIGTERM` (`kill $PID`) lets `server` mute the DAC and cleanly close the MediaTek I2S playback substream (`PcmSpeaker.Close()`). `SIGKILL` leaves the kernel substream wedged until a power cycle.

---

## Step 9 — Diagnostics, Technical Reference & Recovery

### USB Serial Console (`emconsole.py`)

`emOS` exposes an unauthenticated root shell on `/dev/ttyACM0` (`115200` baud) unless a console password was set at `/data/local/etc/echomuse/console.pw`. Always use [`emos/tools/emconsole.py`](emos/tools/emconsole.py) (or `stty raw -echo` before opening `/dev/ttyACM0` interactively — default terminal `ECHO` feeds the prompt back into `/system/bin/sh`):

```bash
python3 emos/tools/emconsole.py --list
python3 emos/tools/emconsole.py /dev/ttyACM0 'uname -a' 'date -u' 'ps'
```

Note that `/system/bin/reboot` fails under `emOS` (no Android property service). Use `/data/local/bin/busybox reboot` for a normal reboot, or `/init recovery` to reboot into TWRP (`omni_biscuit`).

### Audio & ALSA Playback Health Check

While `server` is running, verify the MediaTek I2S playback substream (`card0/pcm23p/sub0`) is healthy and clocking at 1.0x realtime (`48,000` frames/s, zero `SYNC_PTR` XRUN clobber):

```bash
python3 emos/tools/emconsole.py /dev/ttyACM0 \
  'cat /proc/asound/card0/pcm23p/sub0/hw_params' \
  'cat /proc/asound/card0/pcm23p/sub0/sw_params' \
  'cat /proc/asound/card0/pcm23p/sub0/status; sleep 1; cat /proc/asound/card0/pcm23p/sub0/status'
```

Expected healthy values:
- `hw_params`: `format: S16_LE`, `channels: 2`, `rate: 48000`, `period_size: 2048`, `buffer_size: 8192`
- `sw_params`: `avail_min: 2048`, `start_threshold: 2048`, `stop_threshold: 8192`, `silence_threshold: 8192`
- `status`: `state: RUNNING`, `delay` between `6144` and `8192`, `avail` between `0` and `2048`, and both `hw_ptr` and `appl_ptr` advancing by ~`48000` frames per second.
- If `supervisor.log` (`/data/local/etc/echomuse/supervisor.log`) shows `code=135` right after a wake word, `/data/local/share/echomuse/oww/silero_vad.onnx` was pushed without running `controller/tools/silero_typed.py` (check `sha256sum`: must be `da5e8a9c...`, not `a35ebf52...`).

### Association TX-done Kernel Patch

`wlan_mt` is built into Fire OS 6's `3.18.19-gecb8cb46060-dirty` kernel (`CONFIG_MTK_COMBO_WIFI=y`). On the P2P AP path (`p2p0`), `aaaFsmRunEventTxDone` (`AAA_STATE_SEND_ASSOC2`) deletes a newly associated client station if the association-response ACK comes back as `TX_RESULT_MPDU_ERROR` (`status=3`), stranding DHCP/ARP even when the phone accepted the association response.

[`emos/patches/aaa-txdone-mpdu-error.patch`](emos/patches/aaa-txdone-mpdu-error.patch) documents the source-level fix, and [`emos/tools/patch-aaa-txdone.py`](emos/tools/patch-aaa-txdone.py) patches the nine verified ARM32 instruction words directly in the uncompressed kernel (`356aa0b09434a236387defa983193478e207670f0e8fb5b1c72599319bb024a6` -> `209425b5ff47485e9be8fd53b9046d9ea7258bb3117d75d97a70119bf0f6cdc5`, refusing any non-matching kernel image).

### Recovery

- **Enter TWRP from `emOS`:** Run `/init recovery` on `/dev/ttyACM0`, or unplug power, hold **Mute** (or **Volume `+`**), and plug USB back in while holding until the ring changes.
- **Recover `emOS` boot:** From TWRP, `dd` `emos-boot-setup.img` onto `/dev/block/mmcblk0p10` with `conv=fsync`.
- **Return to stock Fire OS:** From TWRP, write your saved `boot_a_x.img` back to `/dev/block/mmcblk0p10` (`busybox dd if=boot_a_x.img of=/dev/block/mmcblk0p10 bs=2048 conv=fsync`).

---

## Running Host Tests & Checks

```bash
# 1. Verify GoTinyAlsa submodule patches apply idempotently
./device/scripts/apply-patches.sh
./device/scripts/apply-patches.sh --check

# 2. Run all host-runnable Go unit tests & AST guards
(cd device && go test ./internal/... ./pkg/... ./tools/...)

# 3. Run emOS C init checks, boot-ring simulator, and em-wifi shell checks
(cd emos/init && for f in *check.c; do cc -O2 -o "/tmp/${f%.c}" "$f" && "/tmp/${f%.c}"; done)
(cd emos/init && cc -O2 -o /tmp/ringsim ringsim.c -lm && /tmp/ringsim --check)
sh emos/device/em-wifi-check.sh
```

---

## License

openDot is [MIT](LICENSE). It is forked from [EchoMuse](https://github.com/wilbowes/EchoMuse) by Wil Bowes (MIT). Upstream license notices and bundled third-party licenses in [NOTICE.md](NOTICE.md) stay with this repository.

openDot is not affiliated with Amazon, EchoMuse, OpenRouter, or Meta.
