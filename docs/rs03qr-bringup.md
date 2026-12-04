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
| Android NDK | r21e (`21.4.7075529`) | https://dl.google.com/android/repository/android-ndk-r21e-linux-x86_64.zip |
| Go | 1.26.0 | https://go.dev/dl/go1.26.0.linux-amd64.tar.gz |
| firebreak | current `uvx firebreak@latest` | https://github.com/bboe/firebreak |
| uv | Astral installer | https://docs.astral.sh/uv/ |
| hostapd | 2.10 | https://w1.fi/releases/hostapd-2.10.tar.gz |
| busybox | Debian `busybox-static` 1.35.0-4+deb12u1+b1, armhf | https://deb.debian.org/debian/pool/main/b/busybox/busybox-static_1.35.0-4+deb12u1+b1_armhf.deb |
| Wake models | openWakeWord release v0.5.1, via openwakeword 0.6.0 | listed below |
| ONNX Runtime | 1.19.2, `armeabi-v7a` | https://repo1.maven.org/maven2/com/microsoft/onnxruntime/onnxruntime-android/1.19.2/onnxruntime-android-1.19.2.aar |

Install the NDK so this compiler exists:

```
/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin/armv7a-linux-androideabi21-clang
```

The daemon build uses the same NDK's `armv7a-linux-androideabi22-clang`.
hostapd and `wpa_supplicant` use the API 21 compiler, which is what
[build-wpa-supplicant.sh](../emos/tools/build-wpa-supplicant.sh) uses.

hostapd 2.10 sha256:

```
206e7c799b678572c2e3d12030238784bc4a9f82323b0156b4c9466f1498915d
```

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

## 1. Confirm the model

The Dot is a MediaTek MT65xx Preloader (`0e8d:2000`) for about one second,
then it drops off USB. A data cable is required. With the unit still on
Amazon software and `adb` able to see it:

```
emos/tools/require-biscuit-id.sh
```

It accepts only `A3S5BH2HU6VAYF`.

## 2. Host tools and unlock

Install `adb` and `fastboot` (Android platform-tools), and `uv` so that
`uvx` exists. Install the udev rules from the firebreak README (Amazon
`1949`, fastboot `0bb4:0c01`, bootrom `0e8d:0003`, Fire OS 6 `0e8d:201c`,
and the matching tty nodes) and stop ModemManager.

The unit used here shipped on Fire OS 5.5.2.0. firebreak will not migrate
that build, so the unlock that ran was a factory reset:

```
uvx firebreak@latest --verbose unlock --factory-reset
```

That left Fire OS 6.5.7.5 (`NS6575/8349`) with root `adb`. `su` is not
installed. Use `adb root`, then `adb shell`. Back up `~/.android/adbkey`
on the host before going further. Do not commit the key.

## 3. Back up the boot partition and write emOS

`mmcblk0p10` is the boot partition. Read it before writing anything:

```
adb root
adb exec-out dd if=/dev/block/mmcblk0p10 > boot_a_x.img
```

Build from that file, from `emos/`:

```
./build.sh /path/to/boot_a_x.img /path/to/emos-boot.img
```

`build.sh` reuses the kernel and DTBs from the backup and builds a static
init for that kernel. This unit's kernel is 32-bit ARM, so the init is
32-bit. Write only `mmcblk0p10`, from TWRP (`/init recovery` once emOS is
installed; the first write is from the rooted Fire OS shell):

```
dd if=/path/to/emos-boot.img of=/dev/block/mmcblk0p10
```

Reboot. emOS enumerates as USB serial (`1949:2007`, product `emOS`) on
`/dev/ttyACM0`, 115200. `adb` is gone until `/init recovery`.

The image now on this unit is that emOS image with the kernel change in
section 9. Its file is `emos-boot-txdone.img`. The factory file
`boot_a_x.img` is unchanged. Restoring emOS without the kernel change is a
`dd` of `emos-boot.img` back onto `mmcblk0p10`. Restoring Amazon's boot is
a `dd` of `boot_a_x.img`.

## 4. Build the daemon

The binary is 32-bit ARM, dynamically linked against `/system/bin/linker`.
`device/compile.sh` is the Docker path. Without Docker, the flags that
produced the running binary are:

```
export CC=$NDK/armv7a-linux-androideabi22-clang
export CGO_ENABLED=1
GOOS=android GOARCH=arm GOARM=7 go build -o server ./cmd/
```

Run that from `device/`, with Go 1.26.0. Two fixes are required:

- `device/cmd/server.go` no longer declares the unused `boardReport`.
  That variable does not compile.
- The GoTinyAlsa checkout
  (`github.com/Binozo/GoTinyAlsa`, replaced with `../GoTinyAlsa`) must
  take [gotinyalsa-arm-uint.patch](../device/patches/gotinyalsa-arm-uint.patch).
  On this NDK, `pcm_config` threshold fields are `unsigned int`. The
  upstream file assigns `C.ulong`, and cgo rejects that for `GOARCH=arm`.

Copy the binary to `/data/local/bin/server_a` and point
`/data/local/bin/server` at it. Copy
[start_server.sh](../controller/device_payloads/start_server.sh) to
`/data/local/bin/start_server.sh`. Push both from TWRP with `adb`; the
emOS console is a serial shell, not `adb`.

## 5. Wake models

Build `wpa_supplicant` with
[build-wpa-supplicant.sh](../emos/tools/build-wpa-supplicant.sh) (hostap
2.10, static ARM32, `CONFIG_AP=y`, libnl-tiny). Put that binary at
`/data/local/bin/wpa_supplicant`. A copy in `/sbin` disappears on reboot
because `/sbin` is the ramdisk.

Put the eight files from the table above in
`/data/local/share/echomuse/oww/`.

## 6. busybox

emOS toybox has no `ip`. The setup scripts call `ip`. Take the static
`busybox` out of the Debian armhf package above and install it at
`/data/local/bin/busybox`. Link `/sbin/ip` to it for the current boot.
`/sbin` is ramdisk, so the link has to be made again after each reboot
until the image carries it.

## 7. hostapd

`wlan0` cannot be an access point. The station wiphy does not advertise
AP. Writing `P` to `/dev/wmtWifi` creates `p2p0`, which does.

hostapd is not on the device image. Build 2.10 static for ARM with the
API 21 clang, the libnl-tiny already built for `wpa_supplicant`, and:

```
CONFIG_DRIVER_NL80211=y
CONFIG_LIBNL_TINY=y
CONFIG_TLS=internal
CONFIG_INTERNAL_LIBTOMMATH=y
CONFIG_CTRL_IFACE=y
CONFIG_NO_RANDOM_POOL=y
```

`priv_netlink.h` needs the same `<linux/netlink.h>` include the
`wpa_supplicant` build adds, or the NDK headers do not compile. Install
the binary at `/data/local/bin/hostapd`.

## 8. Setup AP

These steps are not in emOS init. After each boot that should offer the
setup page:

```
printf P > /dev/wmtWifi
```

Then hostapd, once, on `p2p0`, open network, channel 6 (2437 MHz):

```
interface=p2p0
driver=nl80211
ssid=openDot-cea6
hw_mode=g
channel=6
auth_algs=1
wpa=0
ctrl_interface=/data/emos/sockets
```

`openDot-cea6` is the SSID this unit's MAC suffix produces. Another unit
gets its own suffix from the last four hex digits of the MAC.

```
ip link set p2p0 up
ip addr add 192.168.4.1/24 dev p2p0
ip link set lo up
```

`lo` already has `127.0.0.1/8`. It has to be up. Without that, a local
connection to `192.168.4.1` stays `SYN_SENT` and never completes.

`net.ipv6.bindv6only` must be `0`. The daemon listens on `:80`. Confirm
with a request from the Dot to `http://192.168.4.1/`. The running unit
answers `HTTP/1.0 200 OK`. The listener may show up as the IPv6 wildcard
in `/proc/net/tcp6` while still accepting IPv4. If that request fails and
`/proc/net/tcp` has no `0.0.0.0:80`, restart the one server that
`start_server.sh` is supervising. Do not start a second copy.

The daemon does not hand out DHCP or DNS. A client needs a manual address
in `192.168.4.0/24`, for example `192.168.4.2/24`, and then opens
`http://192.168.4.1/`.

## 9. Association-response TX-done

`wlan_mt` is built into this kernel (`CONFIG_MTK_COMBO_WIFI=y`). The P2P
wiphy has no `add_station`. A client becomes a driver station in
`p2pRunEventAAAComplete()`, which runs before the association response is
sent and moves the record to `STA_STATE_3`. hostapd is told only afterwards,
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
flush, and dropped-in-driver still delete it. The source form of that
change is [aaa-txdone-mpdu-error.patch](../emos/patches/aaa-txdone-mpdu-error.patch).

The public bboe tree does not contain commit `ecb8cb46060`. The file on
this unit (`emos-boot-txdone.img`, written to `mmcblk0p10`) is the
device's own kernel with that condition patched in, packed with the emOS
ramdisk the same way `emos/build.sh` packs a boot image. A later rebuild
from matching source should apply the patch instead of repeating the
binary edit. Do not replace this kernel with an unrelated tree.
