# Fix the station Wi-Fi join on a hand-provisioned RS03QR

Branch: `cursor/rs03qr-bringup-3a16` → `main`
Commits on top of PR #16's merge point: `8fb3de7`, `679638a`, `3dae250`

## What was wrong

The Dot (G090LF11815513UH) had a saved network for the house Wi-Fi but never
got a LAN address. It associated, sat for three minutes with no DHCP, and
fell back to the setup hotspot. Two independent faults, both reproduced on
the serial console on 2026-12-04, plus a latent third that the fix image
itself exposed:

1. **init started Amazon's supplicant.** `supps[]` was
   `{/sbin, /system/bin}` and the ramdisk carried none at `/sbin`, so
   `first_exec` fell to `/system/bin/wpa_supplicant` — the bionic build that
   aborts before `main()` without `/dev/binder`. It prints nothing on `-v`.
   The working hostap 2.10 was at `/data/local/bin`, which the setup AP
   already preferred — so the hotspot worked while the join could not.
2. **The firewall dropped TCP 80 on wlan0.** INPUT policy DROP with accepts
   for `lo`, `p2p0`, mDNS, DHCP, ICMP only. A Dot that *had* joined answered
   ping in 3–6 ms while its page sat at HTTP 000 against `:::80 LISTEN`.
3. **syslogd was in a usage loop.** `-s` and `-b` are not options in this
   busybox; it printed its help into `/run/net.log` (220 KB of it) and
   init's own netlog was lost.
4. **(found while deploying) busybox's applet loop self-linked.** With the
   binary at `/sbin`, `ln -sf /sbin/busybox /sbin/busybox` destroyed it — no
   udhcpc, no syslogd, "busybox: not found" on a console whose wlan0 was
   associated. No earlier image had `/sbin/busybox`, so the loop had been
   right until this one.

## What changed

- `emos/init/init.c`: `station_supplicant()` and `station_cli()` resolve
  `/sbin` → `/data/local/bin` → `/system/bin`; `firewall_script()` admits
  `-i wlan0 -p tcp --dport 80` (p2p0 stays whole); syslogd argv is
  `-n -O /run/messages` only; the applet loop skips its own source path.
- `device/internal/wifi/wifi.go`: `ownSupplicant()` checks both paths and
  **requires the exec bit** the way `first_exec()` does (a 0644 binary from
  `adb push` otherwise got a root-only conf for a uid-1010 supplicant — the
  EFF 2026-09-20 strand in a new form). FireOS `0660 wifi:wifi` unchanged.
- `emos/device/em-wifi` + `em-wifi-check.sh`: same three-way resolution;
  wowlan field covers both of our paths.
- `README.md`: `chmod 755` now covers `wpa_supplicant` **and** `wpa_cli`, with
  the reason inline.
- New host-checks in the house convention (`#define main init_main_unused`,
  include `init.c` whole): `suppcheck.c` (15), `fwcheck.c` (13),
  `syslogcheck.c` (13), `appletcheck.c` (9). `CLAUDE.md` quickref updated.

## Verification

Host: suppcheck 15/15, fwcheck 13/13, syslogcheck 13/13, appletcheck 9/9,
setupcheck/wpacheck unchanged, `em-wifi-check.sh` 6/6 wowlan cases,
`go test ./internal/wifi/... ./internal/setup/...` ok (go1.26.0),
`test_emos_build.py` 73 passed.

Device, after flashing the rebuilt image and a clean reboot with no cable
intervention: `/sbin/wpa_supplicant` running on wlan0, udhcpc took
`192.168.1.25` from `192.168.1.1`, `/run/net-up` present, `/run/setup-mode`
absent (never fell back), `/sbin/busybox -> /data/local/bin/busybox`,
syslogd writing real kernel lines, `iptables` rule 1 = `tcp dpt:80`, and
**the settings page answered HTTP 200 from a laptop over the LAN in 108 ms.**

Kernel in the flashed image is byte-identical to the patched reference
(sha `8d7ae70a…`) — the TX-done patch is preserved.

## Needs a follow-up on `main` (cannot be done from this branch)

`.github/workflows/` exists only on `main`. `emos-release.yml` must run the
four new checks, and `controller/tests/test_deploy.py:2929` must list them —
otherwise `suppcheck`/`fwcheck`/`syslogcheck`/`appletcheck` exist but gate
nothing. (The test reads the workflow file, so extending it on this branch
would fail here.)

Also: `.gitignore` covers 2 of 87 stageable `.crabcakes/` files
(`feed.json.tmp` is 1 MB and continuously written).

## Not in this PR

Boot images and device state stay off the repo per the handover rules.
The TX-done kernel patch is still unverified as *necessary* — it was
preserved, not tested. Work-queue items #2 (patch necessity), #3 (3-minute
saved-station wait), and #4 (tighten p2p0 to TCP 80 + UDP 67) remain open.
