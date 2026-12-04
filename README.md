# openDot

openDot is a voice speaker built on an Echo Dot 2nd Gen (RS03QR, codename `biscuit`). This README is the path that took one sealed unit from Amazon software to the setup access point: emOS, the 32-bit daemon, the wake-word files, `wpa_supplicant` in AP mode on `p2p0`, and the association-response change in the kernel. A second RS03QR can be brought to that same point from this repository.

The device type id is `A3S5BH2HU6VAYF`. The kernel on this unit is `Linux version 3.18.19-gecb8cb46060-dirty`, 32-bit ARM. The setup page answers `HTTP/1.0 200 OK` at `http://192.168.4.1/` when the steps in [Setup access point](#setup-access-point) have been done after boot.

The factory boot image stays on the computer that read it. It is the recovery image. Do not commit it. Do not commit `adb` keys or Wi-Fi passwords.

A shorter copy of the same path is [docs/rs03qr-bringup.md](docs/rs03qr-bringup.md). emOS itself is [emos/README.md](emos/README.md). The model check is already on `main` ([pull request 8](https://github.com/qsmtco/openDot/pull/8)).

## What this point is

After the steps below, the Dot does this:

- USB serial is emOS (`1949:2007`, product `emOS`) on `/dev/ttyACM0` at 115200. `adb` is absent until `/init recovery`.
- `/data/local/bin/start_server.sh` is supervising `/data/local/bin/server`.
- `p2p0` is an open access point. On this unit the SSID is `openDot-cea6`, channel 6 (2437 MHz). Another unit's SSID is `openDot-` plus the last four hex digits of its MAC.
- `p2p0` has `192.168.4.1/24`. `lo` is up. A request from the Dot to `http://192.168.4.1/` returns `HTTP/1.0 200 OK`.
- The kernel keeps a P2P station when the association response was accepted and the firmware TX-done status is success or `TX_RESULT_MPDU_ERROR`.

The daemon serves that page on port 80 and answers DHCP on UDP 67 for `192.168.4.10` through `192.168.4.50`. It does not serve DNS. A phone that joins the setup network can take an address from that pool and open `http://192.168.4.1/`.

`/run` and `/sbin` are the ramdisk. After a power loss, init enters setup mode when there is no saved station, starts the daemon, and the daemon brings `p2p0` back. init's firewall accepts `p2p0` at the same time it sets `INPUT` to `DROP`. No manual `wmtWifi` or `wpa_supplicant` step is required on that boot.

## Downloads

| Piece | Version | URL |
|---|---|---|
| Android platform-tools (`adb`, `fastboot`) | current Linux zip | https://dl.google.com/android/repository/platform-tools-latest-linux.zip |
| Android NDK | r21e (`21.4.7075529`) | https://dl.google.com/android/repository/android-ndk-r21e-linux-x86_64.zip |
| Go | 1.26.0 | https://go.dev/dl/go1.26.0.linux-amd64.tar.gz |
| uv | Astral installer | https://docs.astral.sh/uv/ |
| firebreak | `uvx firebreak@latest` | https://github.com/bboe/firebreak |
| wpa_supplicant | 2.10 | https://w1.fi/releases/wpa_supplicant-2.10.tar.gz |
| libnl-tiny | commit `40493a655d8caa2ccf5206dde1e733abe2920432` | https://github.com/openwrt/libnl-tiny.git |
| busybox | Debian `busybox-static` 1.35.0-4+deb12u1+b1, armhf | https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb |
| Wake models | openWakeWord v0.5.1, fetched the way openwakeword 0.6.0 does | listed under [Wake models](#wake-models) |
| ONNX Runtime | 1.19.2, `armeabi-v7a` | https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar |

Pins the scripts already check:

```
wpa_supplicant-2.10.tar.gz
20df7ae5154b3830355f8ab4269123a87affdea59fe74fe9292a91d0d7e17b2f

embedding_model.onnx (openWakeWord v0.5.1)
70d164290c1d095d1d4ee149bc5e00543250a7316b59f31d056cff7bd3075c1f

silero_vad.onnx as published (input to the rewrite below)
a35ebf52fd3ce5f1469b2a36158dba761bc47b973ea3382b3186ca15b1f5af28

silero_vad.onnx after controller/tools/silero_typed.py
da5e8a9c9c07981b907e8affe5497fe604958c51b67bff07231778d701d164d0
```

Unzip the NDK so this compiler exists:

```
/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi21-clang
```

The zip unpacks as `android-ndk-r21e`. Move or link that directory to `/opt/android/ndk/21.4.7075529`. The daemon build uses the same NDK's `armv7a-linux-androideabi22-clang`. `wpa_supplicant` and the emOS init use the API 21 compiler.

`adb` can live on `PATH` or at `~/.local/platform-tools/adb`. [require-biscuit-id.sh](emos/tools/require-biscuit-id.sh) looks in both places.

## Host tools and unlock

The Dot is a MediaTek MT65xx Preloader (`0e8d:2000`) for about one second after it is plugged in, then it drops off USB. A data cable is required. The model check and the unlock run later, when Fire OS is up and `adb` reports state `device`.

Install platform-tools and `uv` so `adb`, `fastboot`, and `uvx` exist. Install the udev rules from the firebreak README. They cover Amazon `1949`, fastboot `0bb4:0c01`, bootrom `0e8d:0003`, Fire OS 6 `0e8d:201c`, and the matching tty nodes. Stop ModemManager so it does not claim the USB device.

The unit used here shipped on Fire OS 5.5.2.0. firebreak will not migrate that build. The unlock that ran was a factory reset:

```
uvx firebreak@latest --verbose unlock --factory-reset
```

Confirm the erase when it asks. That left Fire OS 6.5.7.5 (`NS6575/8349`) with root `adb`. `su` is not installed. Use `adb root`, then `adb shell` or `adb exec-out`. Copy `~/.android/adbkey` aside on the host before going further, and leave that copy out of git.

## Confirm the model

With the Dot still on Amazon software and `adb` in state `device`:

```
emos/tools/require-biscuit-id.sh
```

It reads `adb exec-out cat /proc/idme/device_type_id` and accepts only `A3S5BH2HU6VAYF`. Anything else exits 1 and prints `refuse flash`. A saved copy of that file can be passed as the argument. `-s SERIAL` selects one `adb` device.

## Back up the boot partition

`mmcblk0p10` is the boot partition. Read it before writing anything:

```
adb root
adb exec-out dd if=/dev/block/mmcblk0p10 > boot_a_x.img
```

This unit's backup is 16777317 bytes. Keep the file. `emos/build.sh` uses it as the kernel and DTB source, and a `dd` of that same file back onto `mmcblk0p10` restores Amazon's boot. Do not commit the file.

## Write emOS

From `emos/`, with the NDK compiler above on the machine:

```
./build.sh /path/to/boot_a_x.img /path/to/emos-boot.img
```

`build.sh` reads the kernel architecture out of the backup. This unit is 32-bit ARM, so the init it builds is 32-bit and static. The image reuses that kernel and its DTBs. The script prints the flash and recover lines when it finishes.

The first write is from the rooted Fire OS shell. There is no `su`:

```
adb push emos-boot.img /tmp/emos-boot.img
adb shell dd if=/tmp/emos-boot.img of=/dev/block/mmcblk0p10
adb reboot
```

Write only `mmcblk0p10`. Reboot. emOS comes back as USB serial, product `emOS`, `1949:2007`, on `/dev/ttyACM0` at 115200. [emos/tools/emconsole.py](emos/tools/emconsole.py) is the serial shell. `adb` does not enumerate. `/init recovery` reboots into TWRP (`omni_biscuit`), and `adb` returns there. Later boot writes are a `dd` from that recovery shell onto the same partition.

The image now on this unit is `emos-boot.img` with the kernel change in [Association TX-done](#association-tx-done). Its file is `emos-boot-txdone.img`. Restoring emOS without that change is a `dd` of `emos-boot.img`. Restoring Amazon's boot is a `dd` of `boot_a_x.img`. Leave both files off git.

## Build the daemon

The binary on the device is 32-bit ARM, dynamically linked, interpreter `/system/bin/linker`. emOS mounts the Fire OS `/system`, and that linker is there. Go is 1.26.0.

`device/compile.sh` is the Docker path. The flags that produced the running binary, without Docker, from `device/`:

```
export CC=/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi22-clang
export CGO_ENABLED=1
GOOS=android GOARCH=arm GOARM=7 go build -o server ./cmd/
```

Two fixes are required before that command succeeds. Both are on `cursor/armv7-daemon-build-3a16`:

- `device/cmd/server.go` no longer declares `boardReport`. The variable was unused, and the package does not compile with it.
- The GoTinyAlsa checkout (`github.com/Binozo/GoTinyAlsa`, replaced in `device/go.mod` with `../GoTinyAlsa`) needs [device/patches/gotinyalsa-arm-uint.patch](device/patches/gotinyalsa-arm-uint.patch). On this NDK the `pcm_config` threshold fields are `unsigned int`. The upstream file assigns `C.ulong`, and cgo rejects that for `GOARCH=arm`. Apply the patch in the checkout:

```
git -C GoTinyAlsa apply ../device/patches/gotinyalsa-arm-uint.patch
```

The submodule commit was not recorded. Do not commit a GoTinyAlsa SHA, and do not push `wilbowes/GoTinyAlsa`.

`file server` should report `ELF 32-bit LSB executable, ARM, EABI5` and a dynamic interpreter of `/system/bin/linker`.

## Wake models

`device/internal/opendot/boot.go` names the eight files. They live together at `/data/local/share/echomuse/oww/`. The library is `libonnxruntime.so`. The models are ONNX.

Download the seven model files from https://github.com/dscripka/openWakeWord/releases/download/v0.5.1/ :

- `silero_vad.onnx`
- `embedding_model.onnx`
- `melspectrogram.onnx`
- `hey_jarvis_v0.1.onnx`
- `alexa_v0.1.onnx`
- `hey_mycroft_v0.1.onnx`
- `hey_rhasspy_v0.1.onnx`

`openwakeword==0.6.0` `download_models()` fetches the feature models and the classifiers from those release assets. It requests the `.onnx` name beside each `.tflite` URL in the package's `FEATURE_MODELS` and `MODELS` tables. The controller Dockerfile pins `embedding_model.onnx` to the hash above.

`libonnxruntime.so` is `jni/armeabi-v7a/libonnxruntime.so` inside the ONNX Runtime 1.19.2 AAR linked in the table. Unzip that member out of the AAR. The daemon `dlopen`s it from the same directory as the models.

The speech gate loads `silero_vad.onnx` through that runtime. As openWakeWord publishes the file, ONNX Runtime 1.19 on this 32-bit ARM takes SIGBUS inside `CreateSession`. [controller/tools/silero_typed.py](controller/tools/silero_typed.py) rewrites every tensor into its typed field. The controller Dockerfile checks the published file and the rewritten file against the two silero hashes above. The copies placed for this unit are the release assets. Install the rewritten `silero_vad.onnx` under the same name before a turn opens the speech gate.

The SSID suffix the daemon would log comes from `/sys/class/net/wlan0/address`, last four hex digits, lower case. This unit's setup SSID is `openDot-cea6`.

## wpa_supplicant

Build it with [emos/tools/build-wpa-supplicant.sh](emos/tools/build-wpa-supplicant.sh). Run that script from `emos/tools`. It downloads hostap 2.10, checks the pin above, clones libnl-tiny at `40493a655d8caa2ccf5206dde1e733abe2920432`, and builds a static ARM32 `wpa_supplicant` and `wpa_cli` with the API 21 clang. The `.config` it writes includes `CONFIG_AP=y`, nl80211, libnl-tiny, and internal TLS. The script also patches `priv_netlink.h` to include `<linux/netlink.h>` before hostap's own struct copies, which is what makes the NDK headers compile.

The binary that was installed is the stripped `wpa_supplicant` from that script, at `/data/local/bin/wpa_supplicant`. A copy under `/sbin` disappears on reboot. The setup access point is this binary on `p2p0`, in AP mode. Keep it on `/data` because the image's ramdisk copy does not survive. The script's `.config` includes `CONFIG_AP=y`, which is what `mode=2` needs.

## busybox

emOS on Fire OS 6 has toybox and no `ip`. `start_server.sh` and the setup steps call `ip`. Take the static `busybox` out of the Debian armhf package:

```
dpkg-deb -x busybox-static_1.35.0-4+deb12u1+b1_armhf.deb busybox-deb
```

The binary is `busybox-deb/bin/busybox`. Install it at `/data/local/bin/busybox`. For the current boot:

```
ln -sf /data/local/bin/busybox /sbin/ip
```

`/sbin` is ramdisk, so make that link again after every reboot until an image carries it. `build.sh` will pack a busybox into the ramdisk when `emos/prebuilt/busybox` exists. The unit that is running got the Debian binary on `/data` and the link by hand.

## The setup radio

`wlan0` is a station interface. The access point is `p2p0`. The sequence that brings it up is `0`, then `1`, then `S`, written to `/dev/wmtWifi`. `S` and `P` both create `p2p0`. The access point that answers ping and the setup page is `wpa_supplicant` after `S`, not a separate hostapd.

init's `firewall()` sets `INPUT` to `DROP`, then accepts the loopback, established connections, DHCP replies, mDNS, and ICMP. A new TCP connection would die there. The same function inserts `iptables -I INPUT 1 -i p2p0 -j ACCEPT`, so the whole setup interface is admitted: the page on TCP 80 and DHCP on UDP 67, which is the rule that was verified. A TCP-80-only rule would still drop DHCP.

## Copy the payload

emOS has no `adbd`. From the serial shell, `/init recovery` reboots to TWRP, and `adb` comes back. `/data` is the userdata partition and survives that reboot. Push from the host:

```
adb shell mkdir -p /data/local/bin /data/local/share/echomuse/oww
adb push server /data/local/bin/server_a
adb shell ln -sfn server_a /data/local/bin/server
adb push controller/device_payloads/start_server.sh /data/local/bin/start_server.sh
adb shell chmod 755 /data/local/bin/start_server.sh /data/local/bin/server_a
adb push wpa_supplicant /data/local/bin/wpa_supplicant
adb push busybox /data/local/bin/busybox
adb push melspectrogram.onnx embedding_model.onnx silero_vad.onnx \
  hey_jarvis_v0.1.onnx alexa_v0.1.onnx hey_mycroft_v0.1.onnx hey_rhasspy_v0.1.onnx \
  libonnxruntime.so /data/local/share/echomuse/oww/
adb reboot
```

`start_server.sh` is the supervisor init already launches. It is absent until this copy, which init treats as ordinary. After the reboot back to emOS, init starts `/system/bin/sh /data/local/bin/start_server.sh` once `/run/daemon-go` exists. The script owns the `server` symlink and restarts the child. Do not start a second `server` by hand.

## Setup access point

When `/run/setup-mode` exists, the daemon is the process that starts `wpa_supplicant`. init leaves that to it. `bringAP` in `device/internal/setup` does the sequence that is working:

```
printf '0\n' > /dev/wmtWifi
printf '1\n' > /dev/wmtWifi
printf 'S\n' > /dev/wmtWifi
ip link set wlan0 down
ip link set lo up
ip link set p2p0 up
ip addr add 192.168.4.1/24 dev p2p0
```

Then `wpa_supplicant -i p2p0 -D nl80211 -c /run/setup-ap.conf -B`. The conf is `ap_scan=2`, an open `mode=2` network, frequency 2437. The SSID is `openDot-` plus the last four hex digits of the MAC. On this unit that is `openDot-cea6`.

`lo` already has `127.0.0.1/8`. The interface has to be up. With it down, a connection to `192.168.4.1` stays `SYN_SENT` and never completes.

The daemon also listens on UDP 67 and answers DHCP for `192.168.4.10` through `192.168.4.50`. Offers and acknowledgements for a client still at `0.0.0.0` go to `192.168.4.255:68`. `255.255.255.255` has no route after `192.168.4.1/24` is added, and those replies never leave the Dot. A phone can take an address from that pool. The page is `http://192.168.4.1/`.

A saved station that never gets an address still falls into setup after the no-IP wait. The hotspot comes back with no manual commands; that boot waits out the station attempt first.

`net.ipv6.bindv6only` must be `0`. The daemon listens on `:80`. On this boot the socket shows in `/proc/net/tcp6` as the IPv6 wildcard, and IPv4 connections still complete once `p2p0` is accepted by the filter.

## Association TX-done

`wlan_mt` is built into this kernel (`CONFIG_MTK_COMBO_WIFI=y`). The P2P wiphy has no `add_station`. A client becomes a driver station in `p2pRunEventAAAComplete()`, which runs before the association response is sent and moves the record to `STA_STATE_3`. The AP program is told only afterwards, and only when `aaaFsmRunEventTxDone` sees TX-done success and calls `p2pRunEventAAASuccess`. Any other firmware status calls `p2pRunEventAAATxFail` and deletes the record.

The association response is queued with a TX-done handler, so the driver sets `HIF_TX_HDR_NEED_ACK`. The firmware status is the ACK result:

| Status | Meaning | What the running kernel does |
|---|---|---|
| 0 `TX_RESULT_SUCCESS` | Acknowledged | Keep the station and indicate it |
| 3 `TX_RESULT_MPDU_ERROR` | Frame not acknowledged | Same, for a P2P station whose association status was already success |
| 1 life timeout, 2 RTS, 4 aging, 5 flushed, 32 dropped in the driver | Not delivered | Delete the station |

Status 3 is the case this image changes. The peer can accept the association response and still fail to acknowledge it. The unmodified driver then deletes the station, ARP never resolves, and the only frames submitted to `p2pHardStartXmit` are 42-byte ARP frames. The image on this unit, `emos-boot-txdone.img`, keeps that P2P station and indicates it. ICMP and the setup page now work with `wpa_supplicant` on `p2p0` after `S`. It is not yet known whether this kernel change is still required on that path. Leave it in the image until a boot without it has been tried. The source form is [aaa-txdone-mpdu-error.patch](emos/patches/aaa-txdone-mpdu-error.patch).

The C change is [emos/patches/aaa-txdone-mpdu-error.patch](emos/patches/aaa-txdone-mpdu-error.patch), in `aaaFsmRunEventTxDone`, case `AAA_STATE_SEND_ASSOC2`:

```c
if (STATUS_CODE_SUCCESSFUL == prStaRec->u2StatusCode) {
    if (TX_RESULT_SUCCESS == rTxDoneStatus ||
        (rTxDoneStatus == TX_RESULT_MPDU_ERROR &&
         prAdapter->fgIsP2PRegistered &&
         IS_STA_IN_P2P(prStaRec))) {
        prStaRec->eAuthAssocState = AA_STATE_IDLE;
        /* existing success path: p2pRunEventAAASuccess for a P2P station */
    } else {
        /* existing failure path, unchanged */
    }
}
```

The public bboe biscuit tree does not contain commit `ecb8cb46060`. `emos-boot-txdone.img` is this unit's own kernel with that condition patched in, packed with the emOS ramdisk the same way `emos/build.sh` packs a boot image: the gzip payload has to fit the original kernel slot, and the packer's extra command line is empty so an emOS image is not given a second copy of its command line. It was written to `mmcblk0p10`. A later rebuild from matching source should apply the patch file. Do not replace this kernel with an unrelated tree and call it the same boot.

A client that never received the association response can still hold a `STA_STATE_3` slot until it times out. Life timeout, RTS error, aging, flush, and dropped-in-driver stay on the failure path.

## License

openDot is [MIT](LICENSE). It is based on [EchoMuse](https://github.com/wilbowes/EchoMuse) by Wil Bowes, which is also MIT. EchoMuse's license notices, and the licenses of bundled third-party pieces, stay with this project.

openDot is not affiliated with Amazon, EchoMuse, OpenRouter, or Meta.
