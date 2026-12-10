#!/usr/bin/env bash
# Build the 32-bit ARMv7 `server` daemon for Echo Dot 2nd Gen (RS03QR, biscuit)
# directly on a Linux x86_64 host (no Docker required).
#
# Environment overrides:
#   GO             path to Go >= 1.26 binary (default: `go` on PATH or ~/.local/go/bin/go)
#   NDK            Android NDK r21e toolchain bin dir
#                  (default: /opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin)
#   TINYALSA_DIR   tinyalsa v2.0.0 source checkout (cloned into $REPO_ROOT/tinyalsa if absent)
#   EM_EXTRA_TAGS  extra Go build tags appended to `server` (e.g. `bench`)
#   OUT            output binary path (default: $REPO_ROOT/device/build/server)
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)
TINYALSA_PIN="1c5fb68ced57d838f2b7ecd0c00bc1fefc9ab60d" # v2.0.0

"$SCRIPT_DIR/apply-patches.sh"

if [ -z "${GO:-}" ]; then
    if command -v go >/dev/null 2>&1; then
        GO=$(command -v go)
    elif [ -x "$HOME/.local/go/bin/go" ]; then
        GO="$HOME/.local/go/bin/go"
    else
        echo "error: Go 1.26+ not found on PATH or at ~/.local/go/bin/go" >&2
        exit 1
    fi
fi

NDK=${NDK:-/opt/android/ndk/21.4.7075529/toolchains/llvm/prebuilt/linux-x86_64/bin}
CC_ARM="$NDK/armv7a-linux-androideabi22-clang"
AR_ARM="$NDK/llvm-ar"
if [ ! -x "$CC_ARM" ] || [ ! -x "$AR_ARM" ]; then
    echo "error: Android NDK r21e toolchain not found at $NDK" >&2
    echo "expected $CC_ARM and $AR_ARM" >&2
    exit 1
fi

TINYALSA_DIR=${TINYALSA_DIR:-"$REPO_ROOT/tinyalsa"}
if [ ! -d "$TINYALSA_DIR/src" ] || [ ! -d "$TINYALSA_DIR/include/tinyalsa" ]; then
    echo "[tinyalsa] cloning tinyalsa v2.0.0 into $TINYALSA_DIR..."
    git clone --branch v2.0.0 https://github.com/tinyalsa/tinyalsa.git "$TINYALSA_DIR"
fi
if [ -e "$TINYALSA_DIR/.git" ]; then
    TA_SHA=$(git -C "$TINYALSA_DIR" rev-parse HEAD)
    if [ "$TA_SHA" != "$TINYALSA_PIN" ]; then
        echo "error: $TINYALSA_DIR is at $TA_SHA, expected v2.0.0 ($TINYALSA_PIN)" >&2
        exit 1
    fi
fi

TA_BUILD="$TINYALSA_DIR/build-armv7a"
TA_LIB="$TA_BUILD/libtinyalsa.a"
if [ ! -f "$TA_LIB" ]; then
    echo "[tinyalsa] building static armv7a libtinyalsa.a..."
    mkdir -p "$TA_BUILD"
    TA_OBJS=()
    for src in limits mixer pcm pcm_plugin pcm_hw snd_card_plugin mixer_plugin mixer_hw; do
        obj="$TA_BUILD/${src}.o"
        "$CC_ARM" -Wall -Wextra -Werror -Wfatal-errors \
            -I"$TINYALSA_DIR/include" \
            -fPIC -O2 -c "$TINYALSA_DIR/src/${src}.c" -o "$obj"
        TA_OBJS+=("$obj")
    done
    rm -f "$TA_LIB"
    "$AR_ARM" rcs "$TA_LIB" "${TA_OBJS[@]}"
fi

GIT_VERSION=$(git -C "$REPO_ROOT" describe --tags --match 'v*' --always --dirty 2>/dev/null || echo "dev")
if printf '%s' "$GIT_VERSION" | grep -q "dirty"; then
    VERSION="$(date +%Y%m%d-%H%M)-dev"
else
    VERSION="$GIT_VERSION"
fi
if [ -n "${EM_EXTRA_TAGS:-}" ]; then
    VERSION="${VERSION}-${EM_EXTRA_TAGS// /-}"
fi
BUILD_UNIX=$(date +%s)
BUILD_TAGS="server${EM_EXTRA_TAGS:+ $EM_EXTRA_TAGS}"
OUT=${OUT:-"$REPO_ROOT/device/build/server"}
mkdir -p "$(dirname "$OUT")"

echo "[build] compiling openDot server ($VERSION, tags: $BUILD_TAGS)..."
(
    cd "$REPO_ROOT/device"
    CC="$CC_ARM" \
    CGO_ENABLED=1 \
    CGO_CFLAGS="-I$TINYALSA_DIR/include -Wno-deprecated-declarations -Wno-null-dereference" \
    CGO_LDFLAGS="-Wl,--hash-style=both -L$TA_BUILD -ltinyalsa" \
    GOOS=android GOARCH=arm GOARM=7 \
    "$GO" build \
        -tags "$BUILD_TAGS" \
        -ldflags "-X github.com/wilbowes/EchoMuse/internal/client.Version=${VERSION} -X github.com/wilbowes/EchoMuse/internal/client.BuildUnix=${BUILD_UNIX}" \
        -o "$OUT" ./cmd/
)

if command -v readelf >/dev/null 2>&1; then
    if readelf -d "$OUT" | grep -q "libtinyalsa.so"; then
        echo "error: $OUT dynamically links libtinyalsa.so; static libtinyalsa.a is required" >&2
        exit 1
    fi
fi

echo "[build] ok -> $OUT ($(stat -c%s "$OUT") bytes)"
