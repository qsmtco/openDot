#!/bin/sh
# Read device_type_id from a still-Amazon Echo on USB and refuse anything
# that is not an Echo Dot 2nd Gen RS03QR. Does not flash and does not write
# to the device.
#
#   emos/tools/require-biscuit-id.sh [-s SERIAL]
#   emos/tools/require-biscuit-id.sh /path/to/id-file
#
# With no file, the id is `adb exec-out cat /proc/idme/device_type_id`.
# A file argument is only for a saved copy or a host test.
set -eu

want=A3S5BH2HU6VAYF
serial=""
idfile=""

while [ $# -gt 0 ]; do
    case "$1" in
        -s)
            serial=${2:?missing serial}
            shift 2
            ;;
        --)
            shift
            break
            ;;
        -*)
            echo "refuse flash: unknown option $1" >&2
            exit 2
            ;;
        *)
            idfile=$1
            shift
            ;;
    esac
done

accept() {
    id=$(printf '%s' "$1" | tr -d '\000\n\r')
    echo "device_type_id=$id"
    if [ "$id" != "$want" ]; then
        echo "refuse flash: $id is not an RS03QR ($want)" >&2
        exit 1
    fi
    exit 0
}

if [ -n "$idfile" ]; then
    if [ ! -r "$idfile" ]; then
        echo "refuse flash: cannot read $idfile" >&2
        exit 1
    fi
    accept "$(cat "$idfile")"
fi

ADB=""
if command -v adb >/dev/null 2>&1; then
    ADB=$(command -v adb)
elif [ -x "$HOME/.local/platform-tools/adb" ]; then
    ADB=$HOME/.local/platform-tools/adb
else
    echo "refuse flash: adb is not installed" >&2
    exit 1
fi

adb_do() {
    if [ -n "$serial" ]; then
        "$ADB" -s "$serial" "$@"
    else
        "$ADB" "$@"
    fi
}

state=$(adb_do get-state 2>/dev/null || true)
if [ "$state" != "device" ]; then
    echo "refuse flash: no adb device (state: ${state:-none}). The Dot must be on USB and still running Amazon software." >&2
    exit 1
fi

# Strip the trailing NUL on the host. Stock FireOS has no tr.
raw=$(adb_do exec-out "cat /proc/idme/device_type_id" 2>/dev/null || true)
if [ -z "$raw" ]; then
    echo "refuse flash: the device did not return /proc/idme/device_type_id" >&2
    exit 1
fi
accept "$raw"
