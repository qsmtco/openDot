#!/bin/sh
# Refuse to continue a flash unless the id file is an Echo Dot 2nd Gen RS03QR.
# Pass the id file as $1. The default is the live idme node, which exists only
# after the still-Amazon device is attached. Tests pass a copy of the file.
set -eu
idfile=${1:-/proc/idme/device_type_id}
if [ ! -r "$idfile" ]; then
    echo "refuse flash: cannot read $idfile" >&2
    exit 1
fi
id=$(tr -d '\000\n\r' < "$idfile")
echo "device_type_id=$id"
if [ "$id" != "A3S5BH2HU6VAYF" ]; then
    echo "refuse flash: $id is not an RS03QR (A3S5BH2HU6VAYF)" >&2
    exit 1
fi
exit 0
