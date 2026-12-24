<p align="center">
  <img src="device/internal/setup/static/logo.jpg" alt="openDot" width="210">
</p>

<h3 align="center">Give an Echo Dot 2 its own brain — and evict the cloud that came with it.</h3>

**openDot** turns a stock Amazon Echo Dot 2nd Gen (**Model `RS03QR`**, board codename `biscuit`, device type ID `A3S5BH2HU6VAYF`) into a standalone, self-contained AI voice puck.

Instead of booting Fire OS, `system_server`, Alexa, and a pile of background telemetry daemons, your Dot boots straight into **[emOS](emos/README.md)** — a tiny C `PID 1` — and a single 32-bit ARM Go daemon (`server`). The seven-mic ring, TI codec, and 12-LED light ring stay right where they belong; everything else gets out of the way:

- **Zero Amazon userspace:** Android `init`, `mediaserver`, Alexa, and OTA services never start.
- **Zero home server required:** No Home Assistant box, no Docker stack in a closet, and no middleman relay. Wake-word detection (`openWakeWord` + `silero_vad` via ONNX Runtime) runs locally on the Dot's Cortex-A53 cores; spoken turns stream directly over TLS to your own audio LLM key ([OpenRouter](https://openrouter.ai/) — tool model `google/gemini-3.7-flash` by default, speech model `openai/gpt-audio`); rolling conversation memory lives locally at `/data/opendot/memory.json`. Optional email, contacts, calendar, and texting/calling connect through your own accounts (qmail agent API, CardDAV, CalDAV, Twilio) — or not at all.
- **Phone-first onboarding:** On a fresh boot with no Wi-Fi configured, the Dot opens a 2.4 GHz setup hotspot (`openDot-XXXX` at `http://192.168.4.1/`), joins your home Wi-Fi without rebooting, advertises `http://opendot.local` (plus its unique `http://opendot-XXXX.local`) over mDNS, speaks its IPv4 address out loud on first join, steps its wall clock automatically, and serves a PIN-protected settings page.

Deep-dive bring-up notes and hardware post-mortems live in [`docs/rs03qr-bringup.md`](docs/rs03qr-bringup.md) and [`emos/README.md`](emos/README.md).

> **Keep backups & secrets off git:** Always store your factory `boot_a_x.img` dump and `~/.android/adbkey` outside the repository. Never commit API keys (`sk-or-...`), Wi-Fi passphrases, or partition images.

---

## How the Pieces Fit Together

1. **Boot (`mmcblk0p10` -> `emOS` `PID 1`):** Loads the stock Fire OS 6 `3.18.19` kernel (patched in-place for MediaTek P2P AP association ACKs), mounts `/system` read-only and `/data` read-write, drives the 12-LED ring (`is31fl3236`), supervises Wi-Fi + DHCP, and hands off to `/data/local/bin/start_server.sh`.
2. **Supervisor (`start_server.sh`):** Initialises the TLV320AIC3204/3101 mixer controls, manages A/B binary slots (`server_a` / `server_b` via `/data/local/bin/server`) with automatic 3-strike fast-exit rollback, and mutes the speaker amp cleanly whenever `server` stops.
3. **Daemon (`server`):**
   - If `/run/setup-mode` is present, brings up `openDot-XXXX` (`192.168.4.1/24`) with embedded DHCP + captive-portal HTTP setup.
   - Once `wlan0` holds a home-LAN IPv4 address, advertises `opendot.local` (probed with automatic conflict yield) and `opendot-XXXX.local` (`_http._tcp` port 80) over mDNS (`device/internal/mdns/`), announces its numeric IPv4 address offline on first setup join (`device/internal/announce/`), and syncs `CLOCK_REALTIME` via SNTPv4 (`pool.ntp.org:123`) or plain HTTP `Date:` header fallback (`device/internal/clock/sync.go`) so TLS works out of the box after every power outage.
   - Runs continuous 16 kHz capture -> local wake word -> endpointed WAV turn -> streaming OpenRouter audio completion -> 48 kHz stereo ALSA playback, plus background Whisper transcription and memory extraction.

---

## Prerequisites & Pinned Artifacts

All build and flash steps below run on an **`x86_64` Linux host** with a **data-capable micro-USB cable** (charge-only cables will never enumerate the MediaTek preloader).

| Component | Pinned Version | Download |
|---|---|---|
| Android platform-tools (`adb`, `fastboot`) | Current Linux zip | https://dl.google.com/android/repository/platform-tools-latest-linux.zip |
| Android NDK | `r21e` (`21.4.7075529`) | https://dl.google.com/android/repository/android-ndk-r21e-linux-x86_64.zip |
| Go | `1.26.0` | https://go.dev/dl/go1.26.0.linux-amd64.tar.gz |
| `uv` (`uvx`) | Astral installer | https://docs.astral.sh/uv/ |
| `firebreak` | `uvx firebreak@latest` | https://github.com/bboe/firebreak |
| `wpa_supplicant` | `2.10` | https://w1.fi/releases/wpa_supplicant-2.10.tar.gz |
| `libnl-tiny` | `40493a655d8caa2ccf5206dde1e733abe2920432` | https://github.com/openwrt/libnl-tiny.git |
| `busybox` | Debian `busybox-static` `1.35.0-4+deb12u1+b1` (`armhf`) | https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb |
| Wake-word models | `openWakeWord` `v0.5.1` (7 `.onnx` files) | https://github.com/dscripka/openWakeWord/releases/tag/v0.5.1 |
| ONNX Runtime | `1.19.2` (`armeabi-v7a`) | https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar |
| `tinyalsa` | `v2.0.0` (`1c5fb68ced57d838f2b7ecd0c00bc1fefc9ab60d`) | https://github.com/tinyalsa/tinyalsa.git |
| `GoTinyAlsa` (submodule) | `87dafa7032286031c63aa7ec95779b032d31f2b8` + `device/patches/*.patch` | https://github.com/wilbowes/GoTinyAlsa |

Reference SHA-256 digests enforced by the build and payload checks:

```text
wpa_supplicant-2.10.tar.gz
20df7ae5154b3830355f8ab4269123a87affdea59fe74fe9292a91d0d7e17b2f

embedding_model.onnx (openWakeWord v0.5.1)
70d164290c1d095d1d4ee149bc5e00543250a7316b59f31d056cff7bd3075c1f

silero_vad.onnx as published upstream (input to controller/tools/silero_typed.py — DO NOT push raw)
a35ebf52fd3ce5f1469b2a36158dba761bc47b973ea3382b3186ca15b1f5af28

silero_vad.onnx after controller/tools/silero_typed.py (push THIS file to the Dot)
da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0
```

---

## Step 1 — Clone `openDot` & Set Up the Host Toolchain

1. Clone the repository with submodules:

```bash
git clone --recurse-submodules https://github.com/qsmtco/openDot.git
cd openDot
```

2. Install **Android NDK r21e** at `/opt/android/ndk/21.4.7075529` (the Google zip extracts as `android-ndk-r21e`; move or symlink it so `/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi21-clang` and `armv7a-linux-androideabi22-clang` exist).
3. Install **Go `1.26.0`** (`PATH` or `~/.local/go/bin/go`), **Android `platform-tools`** (`adb` and `fastboot` on `PATH` or `~/.local/platform-tools/`), and **`uv`**.
4. Install the USB `udev` rules from the [`firebreak` README](https://github.com/bboe/firebreak#install) (Amazon `1949`, fastboot `0bb4:0c01`, MediaTek bootrom `0e8d:0003`, preloader `0e8d:2000`, Fire OS 6 `0e8d:201c`) and stop `ModemManager` so it cannot hijack MediaTek USB serial ports:

```bash
sudo systemctl stop ModemManager || true
```

5. Create an external workspace outside the git repository for your unit's partition backup and downloaded binaries:

```bash
mkdir -p "$HOME/opendot-work/oww"
```

---

## Step 2 — Unlock the Bootloader & Verify `RS03QR` (`biscuit`)

1. **Check the bottom ring label** before plugging in USB: it must read **Model No. `RS03QR`** (Echo Dot 2nd Gen, micro-USB port). Do **not** register a new unit in the Alexa app or connect it to Wi-Fi beforehand.
2. Run [`firebreak`](https://github.com/bboe/firebreak) to unlock the MT8163 bootrom and install rooted Fire OS 6 (`NS6575/8349`) with `amonet` v2 and TWRP (`omni_biscuit`). Units still on older Fire OS 5 builds (such as `5.5.2.0`) require `--factory-reset`:

```bash
uvx firebreak@latest --verbose unlock --factory-reset
```

Follow `firebreak`'s prompts. Full bootrom notes are in [`docs/rooting.md`](docs/rooting.md).

3. Once the Dot boots into rooted Fire OS 6 (`adb get-state` prints `device`), back up your host ADB keys outside git and run the hardware identity check:

```bash
cp ~/.android/adbkey ~/.android/adbkey.pub "$HOME/opendot-work/" 2>/dev/null || true
./emos/tools/require-biscuit-id.sh
```

`require-biscuit-id.sh` reads `/proc/idme/device_type_id` over `adb` and succeeds **only** for `A3S5BH2HU6VAYF` (`RS03QR`).

---

## Step 3 — Back Up the Stock Boot Partition (`boot_a_x`)

Dump `/dev/block/mmcblk0p10` before flashing anything:

```bash
adb root
sleep 1
adb exec-out dd if=/dev/block/mmcblk0p10 > "$HOME/opendot-work/boot_a_x.img"
ls -lh "$HOME/opendot-work/boot_a_x.img"
head -c 8 "$HOME/opendot-work/boot_a_x.img"
# must print: ANDROID! (16777216 bytes)
```

Keep `boot_a_x.img` safe. `emos/build.sh` unpacks your device's kernel and DTBs from it, and writing `boot_a_x.img` back to `mmcblk0p10` restores stock Fire OS boot in seconds.

---

## Step 4 — Build All Userspace Payloads on the Host

Build the Wi-Fi tools, `busybox`, wake-word models, and `server` binary first so `emos/build.sh` can also pack `emos/prebuilt/{wpa_supplicant,wpa_cli,busybox}` directly into the ramdisk (`/sbin/`).

### 4.1 Static `wpa_supplicant` & `wpa_cli` (`CONFIG_AP=y`)

Amazon's `/system/bin/wpa_supplicant` on Fire OS 6 depends on Android Binder IPC and omits `CONFIG_AP`. Compile `emOS`'s standalone static ARM32 binaries:

```bash
(cd emos/tools && ./build-wpa-supplicant.sh)
mkdir -p emos/prebuilt
cp emos/tools/build-wpa/out/wpa_supplicant emos/tools/build-wpa/out/wpa_cli emos/prebuilt/ 2>/dev/null || true
ls -l emos/prebuilt/wpa_supplicant emos/prebuilt/wpa_cli
```

### 4.2 Static `armhf` `busybox`

Fire OS 6's `toybox` lacks `ip` and `udhcpc`. Extract Debian's static `armhf` `busybox`:

```bash
curl -fL -o "$HOME/opendot-work/busybox-static.deb" \
  https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb
dpkg-deb -x "$HOME/opendot-work/busybox-static.deb" "$HOME/opendot-work/busybox-deb"
cp "$HOME/opendot-work/busybox-deb/bin/busybox" emos/prebuilt/busybox
chmod 755 emos/prebuilt/busybox
```

### 4.3 Wake-Word Models & the ARMv7 `silero_vad.onnx` Alignment Fix

Download the seven `openWakeWord` `v0.5.1` `.onnx` models and unpack `jni/armeabi-v7a/libonnxruntime.so` from ONNX Runtime `1.19.2`:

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

**Do not skip this step:** Upstream `silero_vad.onnx` stores tensor weights in unaligned protobuf `raw_data`, which triggers an immediate `SIGBUS` (`exit 135`) on 32-bit ARMv7 the first time a wake word fires. Rewrite it into aligned typed arrays with [`controller/tools/silero_typed.py`](controller/tools/silero_typed.py) and verify the bundle:

```bash
uv run --with onnx --with numpy python3 controller/tools/silero_typed.py \
  "$OWW_DIR/silero_vad.onnx" "$OWW_DIR/silero_vad.onnx"

sha256sum "$OWW_DIR/silero_vad.onnx"
# must equal: da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0

./emos/tools/check-oww-payload.sh "$OWW_DIR"
```

### 4.4 Build the 32-bit ARMv7 `server` Binary

`GoTinyAlsa` stays pinned at submodule commit `87dafa7032286031c63aa7ec95779b032d31f2b8` (never advance the submodule SHA or push to `wilbowes/GoTinyAlsa`). [`device/scripts/build-armv7.sh`](device/scripts/build-armv7.sh) idempotently applies both local patches in [`device/patches/`](device/patches/) via [`device/scripts/apply-patches.sh`](device/scripts/apply-patches.sh), compiles static `tinyalsa` `v2.0.0` (`libtinyalsa.a`), builds `device/build/server` (`GOOS=android GOARCH=arm GOARM=7 -tags server`, `--hash-style=both`, embedded setup UI + logo), and verifies dynamic linkage:

- [`device/patches/gotinyalsa-arm-uint.patch`](device/patches/gotinyalsa-arm-uint.patch) — `C.uint` threshold casts required by 32-bit ARM NDK headers.
- [`device/patches/gotinyalsa-writei-frames.patch`](device/patches/gotinyalsa-writei-frames.patch) — replaces `tinyalsa` v2.0.0's `pcm_write` in `em_pcm_write_whole` with raw `SNDRV_PCM_IOCTL_WRITEI_FRAMES` + raw `SNDRV_PCM_IOCTL_PREPARE` (`EPIPE`/`ESTRPIPE`/`EBADFD`) under `SIG_BLOCK`, avoiding `tinyalsa`'s `-ENXIO` mmap fallback `SYNC_PTR` bug that otherwise garbles audio at ~3.26x realtime.

Run from the repository root:

```bash
./device/scripts/build-armv7.sh
```

*(Optional: pass `EM_EXTRA_TAGS=bench ./device/scripts/build-armv7.sh` to log 60-second `[speaker] write loop:` timing summaries.)*

---

## Step 5 — Build the Patched `emOS` Boot Image (`emos-boot-setup.img`)

Build the boot image in three commands from `emos/`:

1. Pack an initial `emOS` boot image from your stock `boot_a_x.img` (carrying your device's kernel/DTBs plus `emos/prebuilt/{wpa_supplicant,wpa_cli,busybox}`).
2. Apply [`emos/tools/patch-aaa-txdone.py`](emos/tools/patch-aaa-txdone.py) so MediaTek's built-in `wlan_mt` driver keeps newly associated setup-AP clients when `aaaFsmRunEventTxDone` reports `TX_RESULT_MPDU_ERROR` (`status=3`).
3. Repack `emOS` **using `emos-boot-txdone.img` as the input image** (re-running against `boot_a_x.img` would overwrite the patched kernel):

```bash
cd emos
./build.sh "$HOME/opendot-work/boot_a_x.img" "$HOME/opendot-work/emos-boot.img"
python3 tools/patch-aaa-txdone.py "$HOME/opendot-work/emos-boot.img" "$HOME/opendot-work/emos-boot-txdone.img"
./build.sh "$HOME/opendot-work/emos-boot-txdone.img" "$HOME/opendot-work/emos-boot-setup.img"
cd ..
```

Leave `EMOS_SYSTEM_PART` unset (`init` defaults to `/dev/block/mmcblk0p13`, `system_a` on `biscuit`).

---

## Step 6 — Stage `/data` & Flash `emos-boot-setup.img` in TWRP

Boot into TWRP recovery (`adb reboot recovery` from rooted Fire OS, or `/init recovery` from an existing `emOS` serial console). Once `adb devices` reports `recovery`, ensure `/data` is mounted (`adb shell mount /data 2>/dev/null || true`), push all `/data/local` files, and flash `mmcblk0p10` with readback verification:

```bash
OWW_DIR="$HOME/opendot-work/oww"

adb shell mkdir -p /data/local/bin /data/local/etc/echomuse /data/local/share/echomuse/oww

adb push device/build/server /data/local/bin/server_a
adb shell cp -p /data/local/bin/server_a /data/local/bin/server_b
adb shell ln -sfn server_a /data/local/bin/server
adb push controller/device_payloads/start_server.sh /data/local/bin/start_server.sh
adb push emos/prebuilt/wpa_supplicant emos/prebuilt/wpa_cli emos/prebuilt/busybox /data/local/bin/

# Required: adb push strips +x, and init ignores non-executable supplicants via access(X_OK).
adb shell chmod 755 \
  /data/local/bin/server_a \
  /data/local/bin/server_b \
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

# Flash emos-boot-setup.img to mmcblk0p10 and verify SHA-256 readback after dropping cache
adb push "$HOME/opendot-work/emos-boot-setup.img" /tmp/emos-boot-setup.img
IMG_BYTES=$(stat -c%s "$HOME/opendot-work/emos-boot-setup.img")
HOST_SHA=$(sha256sum "$HOME/opendot-work/emos-boot-setup.img" | awk '{print $1}')

adb shell "/data/local/bin/busybox dd if=/tmp/emos-boot-setup.img of=/dev/block/mmcblk0p10 bs=2048 conv=fsync && sync && echo 3 > /proc/sys/vm/drop_caches"
DEV_SHA=$(adb shell "/data/local/bin/busybox head -c $IMG_BYTES /dev/block/mmcblk0p10 | /data/local/bin/busybox sha256sum" | awk '{print $1}')
echo "host=$HOST_SHA device=$DEV_SHA"
test "$HOST_SHA" = "$DEV_SHA"

adb reboot
```

After reboot, `adb` is gone by design — `emOS` exposes a root serial console (`1949:2007`) on `/dev/ttyACM0` at `115200` baud. Unplug from your computer and plug into a regular USB wall adapter whenever you like.

---

## Step 7 — First-Boot Wi-Fi Setup, Settings & Talking to Your Dot

### 7.1 Join Your Home Wi-Fi via `openDot-XXXX` (`http://192.168.4.1/`)

With no `/data/emos/wpa.conf` present, `init` finishes the boot ring animation, touches `/run/setup-mode` and `/run/daemon-go`, and launches `server`. The daemon brings up an open 2.4 GHz AP on `p2p0` (channel 6, `192.168.4.1/24`) named **`openDot-XXXX`** (last four hex digits of `wlan0`'s MAC):

1. Connect your phone or laptop to **`openDot-XXXX`** (open network, no password).
2. Open **`http://192.168.4.1/`** if a captive sheet does not pop up automatically.
3. Select your **2.4 GHz WPA/WPA2-PSK** (or open) network, enter its password, and tap **Join Wi-Fi**. *(The MT8163 radio supports 2.4 GHz WPA/WPA2-PSK and open SSIDs — not 5 GHz-only or WPA3-SAE-only networks.)*
4. The Dot shows the connection confirmation screen (`http://opendot.local` and `http://opendot-XXXX.local`), shuts down the hotspot, writes `/data/emos/wpa.conf` (`0600`), and hands `wlan0` back to `init` + `udhcpc` **without rebooting**. Once online, it advertises its `.local` address over mDNS and speaks its IPv4 address out loud twice (`"I'm online. My address is ..."`).
   - Wrong password? After ~45s of failed handshakes, `init` automatically re-opens `openDot-XXXX`.
   - Hotspot timed out after 10 idle minutes? Press the physical **Action (`•`)** button on top of the Dot to re-open it.

### 7.2 Set Your PIN & OpenRouter Key (`http://opendot.local/`)

1. Reconnect your phone or computer to your home Wi-Fi and open **`http://opendot.local/`** in your browser (or **`http://opendot-XXXX.local/`**, matching the four hex digits of your Dot's `openDot-XXXX` hotspot name — guaranteed unique when multiple Dots share the same network).
   - If your browser or network blocks `.local` multicast lookups, listen to your Dot and type the numeric IPv4 address it speaks out loud directly into your browser (`http://<spoken-ip>/`).
   - Missed the spoken address? Hold the top **Action (`•`)** button for **2 seconds** (or tap **Speak IP address** on the settings page) to hear it again anytime.

2. Configure your Dot on the settings page — it is organised into five tabs (**Address**, **Voice**, **Tools**, **Accounts**, **System**):
   - **Set a PIN (first visit):** Pick a 4–32 character PIN (`bcrypt` cost-10 hash stored in `/data/opendot/config.json`; session cookies stay in RAM).
   - **Voice tab:** Paste your OpenRouter API token (`sk-or-v1-...`), keep the default speech model (`openai/gpt-audio`) and voice (`alloy`), and set your system prompt. The tool model defaults to `google/gemini-3.7-flash` (change it under Tools if you prefer another text model). Saved tokens are write-only (`Saved` placeholder) and never echoed back. You can also pick a reasoning effort (default `minimal` — low latency), a hear timeout (default 25 s, bounds how long the tool model may think before the turn fails with a spoken error), and a hear max-tokens cap (off by default).
   - **Tools tab:** Enable web search and memory search, set a decision model, tune ack prefetch and the thanks/goodbye fast path.
   - **Accounts tab (all optional):** Email needs a qmail agent token (ask the qmail server admin to mint a `qm_ag_...` token scoped to your mailbox), plus the qmail URL and the *real* mailbox name (aliases are refused). Contacts take a CardDAV account + app-specific password (iCloud: generate one at appleid.apple.com; the Dot finds the address book itself). Calendar takes a CalDAV account + app password. Texting/calling take Twilio credentials. Every credential is write-only and never displayed again.
   - **System tab:** Timezone (uses the Dot's embedded tzdata), wake word (`hey_jarvis_v0.1`, `alexa_v0.1`, `hey_mycroft_v0.1`, or `hey_rhasspy_v0.1`), volume, reminder settings, memory export/import/clear, and factory reset.

### 7.3 Automatic Wall-Clock Sync

Echo Dot 2 hardware has no battery-backed RTC and wakes up in `2010-01-01 UTC`. Whenever `wlan0` acquires a LAN IPv4 address, `device/internal/clock/sync.go` automatically steps `CLOCK_REALTIME` via SNTPv4 (`pool.ntp.org:123`) with a plain HTTP `Date:` header fallback against your configured provider host before any TLS handshake runs.

### 7.4 Using Your Dot

- **Start a turn:** Say **"Hey Jarvis"** (or tap the **Action `•`** button), speak naturally, and pause.
- **Light ring guide:**
  - **Blue:** Listening (`silero_vad` / RMS endpointing; 5s no-speech timeout, 600ms silence tail, 20s max turn)
  - **Orange:** Thinking (tool model call in flight; speech during this window is a barge-in that cancels and re-listens)
  - **Green:** Speaking (reply audio streamed period-by-period and upsampled to 48 kHz stereo ALSA output)
  - **Red (2s flash):** Missing/invalid API token, network/TLS error, or text-only model response
  - **Solid Red:** Microphone muted
- **Top buttons:** **`+` / `-`** change speaker volume locally; **Action (`•`)** short tap starts a voice turn, while a **2-second hold** speaks the Dot's current IPv4 address out loud; **Mute** blocks wake-word and button capture.
- **Interrupting the Dot (barge-in):** While the Dot is *thinking* (amber ring, model call in flight), simply speak over it — the Dot hears you, cancels the pending turn, and listens to your correction. While the Dot is *speaking* (green ring), voice is ignored so the Dot never interrupts itself — a **button tap** closes the session instead if you want it to stop.

---

## Step 8 — Updating the `server` (Signed OTA + A/B Slots)

### 8.1 Signed over-the-air updates (no host required)

Every openDot release on GitHub (`qsmtco/openDot/releases`) ships three assets: the ARMv7 `server` binary, an `update.json` manifest with its SHA-256, and an Ed25519 signature over that manifest. The public half of the signing key is **compiled into the daemon**; a release is accepted only if the signature verifies against it and the binary hash matches. Nothing on the Dot trusts GitHub itself — an unsigned or tampered release cannot install.

- **Ask your Dot to update:** Say *"update yourself"* (or tap the Action button and ask). The `self_update` tool fetches `releases/latest`, verifies the signature, downloads the binary into the **inactive slot**, flips the `/data/local/bin/server` symlink, and restarts into it. It answers *"Updated to version v0.1.x."* — or *"Already up to date."*
- **Weekly auto-update:** Once a week (default: Sunday, check the System tab's schedule fields if you want to change it) the Dot checks, and if a newer signed release exists, installs it the same way — no interaction needed.
- **Trial boot with automatic rollback:** After any slot swap, the next boot runs a health check (daemon up, audio device open, network joined). If the new binary fails, the symlink flips back to the previous slot automatically — a bad release cannot brick the Dot. On success the Dot speaks the version announcement on its next turn.
- **Releases are published by the project maintainers** with `tools/publish_release.py`; if you run your own fork, re-sign releases with your own key pair (the private key lives off-repo, the public key goes into `device/internal/v2/update/pubkey.go`).

### 8.2 Manual push over LAN (no release needed)

To build and deploy a fresh `server` binary yourself — without reflashing boot or touching `/data` configs — build it, serve it over your LAN, and pull it into the inactive slot from the USB serial console:

```bash
# 1. Build on your workstation
./device/scripts/build-armv7.sh

# 2. Serve device/build/ temporarily on your workstation LAN IP
python3 -m http.server 8099 --directory device/build

# 3. In a second terminal, pull into the inactive slot over USB serial and send SIGTERM
python3 emos/tools/emconsole.py --timeout 60 /dev/ttyACM0 \
  'CUR=$(readlink /data/local/bin/server); if [ "$CUR" = "server_a" ]; then NEXT=server_b; else NEXT=server_a; fi; \
   /sbin/busybox wget -O /data/local/bin/$NEXT.tmp http://<workstation-lan-ip>:8099/server && \
   chmod 755 /data/local/bin/$NEXT.tmp && \
   mv /data/local/bin/$NEXT.tmp /data/local/bin/$NEXT && \
   ln -sfn $NEXT /data/local/bin/server && sync && \
   PID=$(/sbin/busybox pidof server) && kill -TERM $PID'
```

> **Always use `SIGTERM` (`kill -TERM`), never `kill -9`:** `SIGTERM` lets `server` mute the DAC and close `/dev/snd/pcmC0D23p` cleanly (`PcmSpeaker.Close()`). `SIGKILL` leaves the MediaTek I2S playback substream wedged until a power cycle.

`/data/local/bin/start_server.sh` supervises the A/B slots and additionally rolls back to the alternate slot automatically if a newly deployed binary exits in under 15 seconds three times in a row — so even a manual push that panics on boot falls back to the working binary.

---

## Step 9 — Diagnostics, Recovery & Host Tests

### Serial Console & Audio Health

Always connect to `/dev/ttyACM0` through [`emos/tools/emconsole.py`](emos/tools/emconsole.py) (opening `/dev/ttyACM0` with default terminal `ECHO` feeds the shell prompt back into `sh`):

```bash
python3 emos/tools/emconsole.py --list
python3 emos/tools/emconsole.py /dev/ttyACM0 \
  'uname -a' \
  'date -u' \
  'cat /proc/asound/card0/pcm23p/sub0/sw_params' \
  'cat /proc/asound/card0/pcm23p/sub0/status; sleep 1; cat /proc/asound/card0/pcm23p/sub0/status'
```

Healthy playback shows `avail_min: 2048`, `start_threshold: 2048`, `stop_threshold: 8192`, `state: RUNNING`, and `hw_ptr` / `appl_ptr` advancing by ~`48,000` frames/s (`1.0x` realtime). Use `/data/local/bin/busybox reboot` for a normal reboot (`/system/bin/reboot` requires Android properties and is a no-op under `emOS`).

### Recovery & Returning to Stock

- **Boot into TWRP:** Run `/init recovery` over `/dev/ttyACM0`, or unplug power and hold **Mute** (or **Volume `+`**) while plugging USB back in.
- **Re-flash `emOS`:** From TWRP, `dd` `emos-boot-setup.img` to `/dev/block/mmcblk0p10` with `bs=2048 conv=fsync`.
- **Restore stock Fire OS:** From TWRP, `dd` your saved `boot_a_x.img` back to `/dev/block/mmcblk0p10` with `bs=2048 conv=fsync`.

### Running Off-Target Checks on Your Workstation

```bash
# 1. Verify GoTinyAlsa patches apply idempotently
./device/scripts/apply-patches.sh
./device/scripts/apply-patches.sh --check

# 2. Run Go unit tests & firmware AST guards
(cd device && go test ./internal/wifi/... ./internal/setup/... ./internal/clock/... ./internal/turn/... ./internal/v2/mem/... ./internal/v2/dav/... ./internal/v2/mail/... ./internal/v2/mailfmt/... ./internal/v2/runtime/... ./internal/opendot/... ./internal/opendotcfg/... ./internal/atomicfile/... ./pkg/board/... ./internal/mdns/... ./internal/announce/... ./internal/firewall/...)

# 3. Run all 14 emOS C init checks, LED ring simulator, and em-wifi shell checks
(cd emos/init && for f in *check.c; do cc -O2 -o "/tmp/${f%.c}" "$f" && "/tmp/${f%.c}"; done)
(cd emos/init && cc -O2 -o /tmp/ringsim ringsim.c -lm && /tmp/ringsim --check)
sh emos/device/em-wifi-check.sh
```

---

## License

openDot is released under the [MIT License](LICENSE). Forked from [EchoMuse](https://github.com/wilbowes/EchoMuse) by Wil Bowes (MIT); upstream notices and third-party licenses remain in [`NOTICE.md`](NOTICE.md).

openDot is an independent open-source project and is not affiliated with Amazon, EchoMuse, OpenRouter, or Meta.
