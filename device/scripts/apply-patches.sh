#!/usr/bin/env bash
# Idempotently initialise and patch the pinned GoTinyAlsa submodule.
#
# GoTinyAlsa is an external submodule pinned at PINNED_SHA; openDot never
# commits a new submodule SHA or pushes to upstream. Both patches in
# device/patches/ must be present in GoTinyAlsa/ before building `server` or
# running `-tags server` speaker tests.
#
# Usage:
#   ./device/scripts/apply-patches.sh           # apply any unapplied patches
#   ./device/scripts/apply-patches.sh --check   # verify patches are applied
set -euo pipefail

PINNED_SHA="87dafa7032286031c63aa7ec95779b032d31f2b8"
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)
SUBMOD="$REPO_ROOT/GoTinyAlsa"
PATCH_DIR="$REPO_ROOT/device/patches"

PATCHES=(
    "$PATCH_DIR/gotinyalsa-arm-uint.patch"
    "$PATCH_DIR/gotinyalsa-writei-frames.patch"
)

MODE="apply"
if [ "${1:-}" = "--check" ]; then
    MODE="check"
elif [ $# -gt 0 ]; then
    echo "usage: $0 [--check]" >&2
    exit 2
fi

if [ ! -e "$SUBMOD/.git" ]; then
    if [ "$MODE" = "check" ]; then
        echo "[patches] GoTinyAlsa submodule is not initialised" >&2
        exit 1
    fi
    echo "[patches] initialising GoTinyAlsa submodule..."
    git -C "$REPO_ROOT" submodule update --init GoTinyAlsa
fi

ACTUAL_SHA=$(git -C "$SUBMOD" rev-parse HEAD)
if [ "$ACTUAL_SHA" != "$PINNED_SHA" ]; then
    echo "[patches] GoTinyAlsa HEAD is $ACTUAL_SHA, expected $PINNED_SHA" >&2
    exit 1
fi

for patch in "${PATCHES[@]}"; do
    name=$(basename "$patch")
    if [ ! -f "$patch" ]; then
        echo "[patches] missing patch file: $patch" >&2
        exit 1
    fi
    if git -C "$SUBMOD" apply --reverse --check "$patch" >/dev/null 2>&1; then
        echo "[patches] ok (already applied): $name"
        continue
    fi
    if [ "$MODE" = "check" ]; then
        echo "[patches] NOT applied: $name" >&2
        exit 1
    fi
    git -C "$SUBMOD" apply --check "$patch"
    git -C "$SUBMOD" apply "$patch"
    echo "[patches] applied: $name"
done
