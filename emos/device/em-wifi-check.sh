#!/bin/sh
# em-wifi-check.sh — em-wifi's security_of() against every flag form
# wpa_supplicant prints, plus the wowlan field's condition.
#
# Sources the real script, so this cannot drift from what ships. The vectors
# follow wpa_supplicant_ie_txt() and the scan-result flag writers in
# wpa_supplicant/ctrl_iface.c, hostap 2.10 (the version emOS builds): each
# bracket is [<proto>-<AKMs joined by +>-<ciphers joined by +>(-preauth)].
#
# The wowlan cases exist because that condition had NO coverage here: it was
# pinned only from Python, so a change to the shell half would have been caught
# by a test that reads the file as TEXT and not by one that runs it. It is
# driven through wowlan_on_deinit, the function the conf writer calls.
#
# Run: sh emos/device/em-wifi-check.sh    (exit 1 on any mismatch)
set -u
here=$(dirname "$0")
# shellcheck disable=SC2034  # read by em-wifi, sourced below
EM_WIFI_LIB=1
. "$here/em-wifi"

fail=0
expect() {
    got=$(security_of "$1")
    if [ "$got" = "$2" ]; then
        printf 'ok    %-5s %s\n' "$got" "$1"
    else
        printf 'FAIL  %-5s %s (want %s)\n' "$got" "$1" "$2"
        fail=1
    fi
}

# Joinable with a password.
expect '[WPA2-PSK-CCMP][ESS]'                        psk
expect '[WPA-PSK-TKIP][ESS]'                         psk
expect '[WPA-PSK-TKIP][WPA2-PSK-CCMP][WPS][ESS]'     psk
expect '[WPA2-PSK-TKIP+CCMP-preauth][ESS]'           psk
# WPA2/WPA3 transition mode: the bug this function exists for.
expect '[WPA2-PSK+SAE-CCMP][ESS]'                    psk
expect '[WPA2-PSK+FT/PSK+SAE+FT/SAE-CCMP][ESS]'      psk
# PSK offered alongside the SHA256 variant: plain PSK is enough.
expect '[WPA2-PSK+PSK-SHA256-CCMP][ESS]'             psk

# Open, including the open half of an Enhanced Open transition pair.
expect '[ESS]'                                       open
expect ''                                            open
expect '[WPS][ESS]'                                  open
expect '[OWE-TRANS-OPEN][ESS]'                       open

# Not joinable, each for its own reason.
expect '[WPA2-SAE-CCMP][ESS]'                        wpa3
expect '[WPA2-SAE+FT/SAE-CCMP][ESS]'                 wpa3
expect '[RSN-SAE-CCMP][MESH]'                        wpa3
expect '[WPA2-EAP-CCMP][ESS]'                        eap
expect '[WPA2-EAP-SUITE-B-192-GCMP-256][ESS]'        eap
expect '[WPA2-FT/EAP+EAP-SHA256-CCMP][ESS]'          eap
expect '[WPA2-OWE-CCMP][OWE-TRANS][ESS]'             owe
expect '[WEP][ESS]'                                  wep
# PSK-only variants the driver does not list; a token test that saw "PSK"
# inside them would offer a network that then fails at association.
expect '[WPA2-PSK-SHA256-CCMP][ESS]'                 other
expect '[WPA2-FT/PSK-CCMP][ESS]'                     other
expect '[WPA2-DPP-CCMP][ESS]'                        other
expect '[OSEN-OSEN-CCMP][ESS]'                       other
# An RSN element wpa_supplicant could not parse.
expect '[WPA2-?][ESS]'                               other

# A typed name reaches the conf as its exact bytes.
expect_hex() {
    got=$(text_hex "$1")
    if [ "$got" = "$2" ]; then
        printf 'ok    hex   %s\n' "$1"
    else
        printf 'FAIL  hex   %s -> %s (want %s)\n' "$1" "$got" "$2"
        fail=1
    fi
}
expect_hex 'net'              6e6574
expect_hex 'My Home WiFi'     4d7920486f6d652057694669
expect_hex 'a"b\c'            6122625c63
expect_hex "$(printf 'caf\303\251')" 636166c3a9
expect_hex ' x '              207820

# Every network block probes by name, or a network hidden after setup is lost
# at the next boot.
for psk_line in 'psk="12345678"' ''; do
    if network_block 6e6574 "$psk_line" WPA-PSK | grep -qx '        scan_ssid=1'; then
        printf 'ok    scan_ssid=1 (%s)\n' "${psk_line:-open}"
    else
        printf 'FAIL  no scan_ssid=1 (%s)\n' "${psk_line:-open}"
        fail=1
    fi
done
if [ "$(network_block 6e6574 '' NONE | grep -c psk)" != 0 ]; then
    echo 'FAIL  an open block carries a psk line'
    fail=1
fi

# wowlan_disconnect_on_deinit belongs to OUR supplicant and to no other. Both of
# our paths are the same root-run hostap 2.10 build, so both must get the field
# — and Amazon's, which on FireOS 5 may predate it and refuse the whole conf,
# must not. This is the condition the Python side pins in
# test_em_wifi_treats_both_of_our_supplicants_as_ours; it is driven here through
# the shipped function so the shell half cannot drift from it.
expect_wowlan() {
    SUP=$1
    if wowlan_on_deinit; then got=1; else got=0; fi
    if [ "$got" = "$2" ]; then
        printf 'ok    wowlan  %s -> %s\n' "$1" "$got"
    else
        printf 'FAIL  wowlan  %s -> %s (want %s)\n' "$1" "$got" "$2"
        fail=1
    fi
}
# The RS03QR's layout: ours in /data/local/bin, which keying off /sbin alone
# read as Amazon's and left the field out of the conf.
expect_wowlan /data/local/bin/wpa_supplicant 1
expect_wowlan /sbin/wpa_supplicant           1
expect_wowlan /system/bin/wpa_supplicant     0
# Nothing resolved at all is Amazon's fallback, not a reason to add the field.
expect_wowlan ''                             0

# And the conf writer must EMIT the field inside that branch, not merely compute
# the answer: a condition nobody consults writes nothing. sed rather than awk so
# this adds no dependency the script does not already have.
if sed -n '/^[[:space:]]*if wowlan_on_deinit; then/{n;p;q;}' "$here/em-wifi" |
        grep -q 'wowlan_disconnect_on_deinit=1'; then
    printf 'ok    wowlan  emitted inside the branch\n'
else
    printf 'FAIL  wowlan  the conf writer does not emit the field inside it\n'
    fail=1
fi

exit $fail
