#!/usr/bin/env python3
"""Patch aaaFsmRunEventTxDone inside an emOS boot image for this RS03QR kernel.

build.sh reuses the kernel from its reference and does not compile one. The
public biscuit tree does not contain commit ecb8cb46060, which is the kernel
Fire OS 6.5.7.5 (NS6575/8349) is running, so the C patch cannot be applied to
published source. The words below were read out of the uncompressed kernel in
the image that is booting: file offset is the virtual address minus the link
address c0008000.

The gzip stream is padded back to its original length the same way
controller/em_emos_build.py pads a kernel, so the zImage size does not move
and the boot header's size fields stay valid. The image id is recomputed.

Usage:
    python3 emos/tools/patch-aaa-txdone.py emos-boot.img emos-boot-txdone.img

An image that already has the words is copied through unchanged.
"""

import hashlib
import gzip
import struct
import sys
import zlib

PAGE = 2048
LINK = 0xC0008000

# (file offset, before word, after word), little-endian ARM.
WORDS = (
    (0x3CDE34, 0x1A000058, 0xE1A00000),  # nop the early exit
    (0x3CDE8C, 0xE3570000, 0xE3570003),  # cmp r7, #3
    (0x3CDE90, 0x1A000031, 0x13570000),  # cmpne r7, #0
    (0x3CDE94, 0xE30237AC, 0x1A000030),  # bne
    (0x3CDE98, 0xE3403001, 0xEA00003F),  # b
    (0x3CDF9C, 0xE30D3100, 0xE3A07000),  # trampoline
    (0x3CDFA0, 0xE34C30B0, 0xE30237AC),
    (0x3CDFA4, 0xE5930000, 0xE3403001),
    (0x3CDFA8, 0xEBF297BA, 0xEAFFFFBB),
)

UNPATCHED_SHA = "356aa0b09434a236387defa983193478e207670f0e8fb5b1c72599319bb024a6"
PATCHED_SHA = "209425b5ff47485e9be8fd53b9046d9ea7258bb3117d75d97a70119bf0f6cdc5"


def die(msg):
    raise SystemExit(msg)


def fitting_gzip(raw, size):
    """Gzip raw into at most size bytes. Mirrors em_emos_build._fitting_gzip."""
    tried = []
    gnu = None
    try:
        import subprocess
        gnu = subprocess.run(
            ["gzip", "-n", "-9", "-c"], input=raw,
            capture_output=True, check=True, timeout=120).stdout
    except (OSError, subprocess.SubprocessError):
        gnu = None
    for new in (gzip.compress(raw, compresslevel=9, mtime=0), gnu):
        if new is None:
            continue
        if new[3] == 0 and 0 <= size - len(new) <= 65536:
            return new
        tried.append(len(new))
    die("patched kernel does not fit its slot "
        f"({' or '.join(map(str, tried))} bytes against {size})")


def pad_stream(new, size):
    slack = size - len(new)
    if slack == 0:
        return new
    if slack < 1:
        die("gzip grew past the original stream")
    # FNAME, then slack-1 name bytes and a NUL. The kernel's gunzip skips it.
    return new[:3] + b"\x08" + new[4:10] + b"p" * (slack - 1) + b"\0" + new[10:]


def kernel_gzip(payload):
    idx = 0
    while True:
        off = payload.find(b"\x1f\x8b\x08", idx)
        if off < 0:
            die("no gzip stream in the kernel")
        dec = zlib.decompressobj(31)
        try:
            raw = dec.decompress(payload[off:])
        except zlib.error:
            idx = off + 1
            continue
        if dec.eof and b"Linux version" in raw:
            size = len(payload) - off - len(dec.unused_data)
            return off, size, raw
        idx = off + 1


def apply_words(raw):
    raw = bytearray(raw)
    already = True
    for off, before, after in WORDS:
        got = struct.unpack_from("<I", raw, off)[0]
        if got != after:
            already = False
        if got not in (before, after):
            die(
                f"word at {off:#x} (VA {LINK + off:#x}) is {got:08x}, "
                f"expected {before:08x} or {after:08x}. This is not the "
                "Fire OS 6.5.7.5 biscuit kernel the patch was measured on "
                f"(uncompressed sha256 {UNPATCHED_SHA})."
            )
    if already:
        return bytes(raw), True
    for off, _before, after in WORDS:
        struct.pack_into("<I", raw, off, after)
    return bytes(raw), False


def recompute_id(image, ksz, rsz):
    kernel = image[PAGE:PAGE + ksz]
    ram_off = PAGE + (len(kernel) + (-len(kernel) % PAGE))
    ramdisk = image[ram_off:ram_off + rsz]
    digest = hashlib.sha1()
    for region in (kernel, ramdisk, b""):
        digest.update(region)
        digest.update(struct.pack("<I", len(region)))
    image[576:576 + 32] = digest.digest().ljust(32, b"\0")


def patch(image):
    if image[:8] != b"ANDROID!":
        die("not an Android boot image")
    ksz = struct.unpack_from("<I", image, 8)[0]
    rsz = struct.unpack_from("<I", image, 16)[0]
    psz = struct.unpack_from("<I", image, 36)[0]
    if psz != PAGE:
        die(f"unexpected page size {psz}")
    kernel = image[PAGE:PAGE + ksz]
    if struct.unpack_from("<I", kernel, 0)[0] != 0x58881688:
        die("kernel is not MTK-wrapped")
    payload = bytearray(kernel[0x200:])
    off, size, raw = kernel_gzip(payload)
    patched, already = apply_words(raw)
    if already:
        print("already patched")
        print(f"uncompressed sha256 {hashlib.sha256(raw).hexdigest()}")
        return image
    stream = pad_stream(fitting_gzip(patched, size), size)
    if gzip.decompress(stream) != patched:
        die("recompressed kernel did not match")
    payload[off:off + size] = stream
    out = bytearray(image)
    out[PAGE + 0x200:PAGE + 0x200 + len(payload)] = payload
    recompute_id(out, ksz, rsz)
    print(f"uncompressed sha256 {hashlib.sha256(patched).hexdigest()}")
    return bytes(out)


def main():
    if len(sys.argv) != 3:
        die("usage: patch-aaa-txdone.py <in.img> <out.img>")
    src, dst = sys.argv[1], sys.argv[2]
    data = open(src, "rb").read()
    out = patch(data)
    open(dst, "wb").write(out)
    print(f"wrote {dst} ({len(out)} bytes)")


if __name__ == "__main__":
    main()
