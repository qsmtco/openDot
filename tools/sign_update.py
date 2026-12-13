#!/usr/bin/env python3
"""Sign and assemble a qsmtco/openDot device release.

The Dot's auto-updater (device/internal/v2/update) polls
https://api.github.com/repos/qsmtco/openDot/releases/latest and expects
three assets on the published release:

  server            the ARMv7 daemon binary (built by device/scripts/build-armv7.sh)
  update.json       manifest: version, kind, asset, sha256, notes
  update.json.sig   base64 Ed25519 signature over the RAW update.json bytes

The signature is verified against the public key compiled into the daemon
(device/internal/v2/update/pubkey.go). The private key is a release secret
and lives outside the repository, passphrase-protected.

Wire format notes (verified against Verify() in verify.go):
  - the signature covers the exact manifest bytes as uploaded — do not
    re-encode or canonicalize after signing;
  - base64 (standard or raw), 64 bytes decoded;
  - version must be strictly `v?N.N.N` (three ASCII-numeric parts): the
    daemon's Validate() rejects anything else and Newer() ranks a
    non-numeric version below every numeric one.

Usage:
  sign_update.py keygen KEY.pem
      Generate a new passphrase-protected Ed25519 key. Print the public key
      hex for pubkey.go. Run ONCE; never overwrite an existing key.

  sign_update.py sign KEY.pem VERSION SERVER_BIN [--notes TEXT] [--out DIR]
      Build update.json + update.json.sig for SERVER_BIN. Writes both files
      to DIR (default: alongside the binary). Prints the release-upload
      checklist.

  sign_update.py pubkey KEY.pem
      Print the public key hex (for pubkey.go) from an existing key.
"""
from __future__ import annotations

import argparse
import base64
import getpass
import hashlib
import json
import re
import sys
from pathlib import Path

from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import (
    Ed25519PrivateKey,
    Ed25519PublicKey,
)

# The trust anchor is read straight from the daemon source — single source
# of truth. If it changes there, this tool follows with no manual sync.
PUBKEY_GO_PATH = (Path(__file__).resolve().parent.parent
                  / "device" / "internal" / "v2" / "update" / "pubkey.go")


def embedded_pub_hex() -> str:
    """Extract updatePubHex from the daemon source, exactly as devices
    compile it."""
    try:
        src = PUBKEY_GO_PATH.read_text()
    except FileNotFoundError:
        sys.exit(f"cannot find {PUBKEY_GO_PATH} — run from the repo, or "
                 "fix PUBKEY_GO_PATH")
    m = re.search(r'updatePubHex\s*=\s*"([0-9a-fA-F]{64})"', src)
    if not m:
        sys.exit(f"cannot read updatePubHex from {PUBKEY_GO_PATH}")
    return m.group(1).lower()


def load_key(path: Path) -> Ed25519PrivateKey:
    """Load a passphrase-protected PEM key. The passphrase is never echoed,
    never stored, and never written to disk or logs."""
    pem = path.read_bytes()
    for _ in range(3):
        pw = getpass.getpass(f"Passphrase for {path.name}: ").encode()
        try:
            key = serialization.load_pem_private_key(pem, password=pw)
        except ValueError:
            print("wrong passphrase", file=sys.stderr)
            continue
        if not isinstance(key, Ed25519PrivateKey):
            sys.exit(f"{path} is not an Ed25519 key")
        return key
    sys.exit("too many wrong passphrases")


def pub_hex(key: Ed25519PrivateKey) -> str:
    raw = key.public_key().public_bytes(
        serialization.Encoding.Raw, serialization.PublicFormat.Raw)
    return raw.hex()


def keygen(out: Path) -> None:
    # A 0-byte file is the corpse of an aborted generation, not a key.
    if out.exists() and out.stat().st_size > 0:
        sys.exit(f"{out} exists and is non-empty; refusing to overwrite a "
                 "release key")
    out.parent.mkdir(parents=True, exist_ok=True)
    pw = getpass.getpass("New key passphrase: ").encode()
    if not pw or pw != getpass.getpass("Again: ").encode():
        sys.exit("passphrases empty or different")
    key = Ed25519PrivateKey.generate()
    out.write_bytes(key.private_bytes(
        serialization.Encoding.PEM,
        serialization.PrivateFormat.PKCS8,
        serialization.BestAvailableEncryption(pw)))
    out.chmod(0o600)
    print(f"Wrote {out}.")
    print("Back this file up offline; losing it means re-deploying every")
    print("device with a new pubkey before they can update again.")
    print()
    print("Public key for device/internal/v2/update/pubkey.go:")
    print(f"  {pub_hex(key)}")


def cmd_pubkey(path: Path) -> None:
    key = load_key(path)
    print(pub_hex(key))


def version_ok(v: str) -> None:
    """Mirror the daemon's versionOK() exactly: TrimSpace, then one optional
    'v' prefix, then one optional 'V' prefix (Go strips both in sequence),
    then three non-empty, ASCII-digit-only parts."""
    body = v.strip()
    if body.startswith("v"):
        body = body[1:]
    if body.startswith("V"):
        body = body[1:]
    parts = body.split(".")
    ok = len(parts) == 3 and all(
        p and all(c in "0123456789" for c in p) for p in parts)
    if not ok:
        sys.exit(
            f"version {v!r} must be v?N.N.N (three ASCII-numeric parts) — "
            "the daemon rejects anything else")


def cmd_sign(key_path: Path, version: str, server: Path, notes: str,
             out_dir: Path | None) -> None:
    version_ok(version)
    if not server.is_file():
        sys.exit(f"{server} not found")
    data = server.read_bytes()
    if not (1 << 20 < len(data) < 64 << 20):
        print(f"warning: server is {len(data)} bytes; the daemon accepts "
              "up to 64MB", file=sys.stderr)

    manifest = {
        "version": version,
        "kind": "daemon",
        "asset": "server",
        "sha256": hashlib.sha256(data).hexdigest(),
        "notes": notes,
    }
    man_bytes = json.dumps(manifest, indent=2).encode() + b"\n"

    key = load_key(key_path)
    pub = key.public_key().public_bytes(
        serialization.Encoding.Raw, serialization.PublicFormat.Raw).hex()
    anchor = embedded_pub_hex()
    if pub != anchor:
        print("warning: signing key's public key does not match the "
              "updatePubHex compiled into the daemon "
              f"({PUBKEY_GO_PATH}).\n  key: {pub}\n  anchor: {anchor}\n"
              "  A release signed with this key will fail verification "
              "on every device.\n  Fix pubkey.go (and rebuild) before "
              "publishing.", file=sys.stderr)
    sig = key.sign(man_bytes)
    sig_b64 = base64.b64encode(sig).decode()

    out = out_dir or server.parent
    out.mkdir(parents=True, exist_ok=True)
    (out / "update.json").write_bytes(man_bytes)
    (out / "update.json.sig").write_text(sig_b64 + "\n")
    (out / "server").write_bytes(data)

    print(f"Wrote {out/'update.json'} ({len(man_bytes)} bytes)")
    print(f"Wrote {out/'update.json.sig'} ({len(sig_b64)} base64 chars)")
    print(f"Copied {server} -> {out/'server'}")
    print()
    print("Verify locally before publishing (the daemon's own check):")
    print(f"  python3 {Path(__file__).name} verify {out}")
    print()
    print("Then create a GitHub release on qsmtco/openDot:")
    print(f"  tag:    {version}")
    print(f"  assets: server, update.json, update.json.sig")
    print("For a first test, publish as a PRERELEASE — the daemon ignores")
    print("drafts and prereleases, so nothing installs until you flip it.")


def cmd_verify(dir_path: Path) -> None:
    """Re-run the daemon's exact checks over a directory's three files,
    including the real Ed25519 signature check against the trust anchor
    compiled into the daemon (device/internal/v2/update/pubkey.go)."""
    man_bytes = (dir_path / "update.json").read_bytes()
    sig_b64 = (dir_path / "update.json.sig").read_text().strip()
    data = (dir_path / "server").read_bytes()

    # Same field checks as Manifest.Validate() in verify.go.
    man = json.loads(man_bytes)
    version_ok(man["version"])
    assert man["kind"] in ("daemon", "reflash"), f"bad kind {man['kind']!r}"
    assert man["asset"] == "server", f"bad asset name {man['asset']!r}"
    digest = hashlib.sha256(data).hexdigest()
    assert digest == man["sha256"], "sha256 mismatch"
    try:
        sig = base64.b64decode(sig_b64, validate=True)
    except ValueError as exc:
        sys.exit(f"update.json.sig is not valid base64: {exc}")
    assert len(sig) == 64, "signature must be 64 bytes, base64"

    # The real check: ed25519 over the exact update.json bytes, against
    # the anchor compiled into the daemon.
    pub = Ed25519PublicKey.from_public_bytes(bytes.fromhex(embedded_pub_hex()))
    pub.verify(sig, man_bytes)  # raises InvalidSignature on mismatch
    print(f"signature verified against {PUBKEY_GO_PATH}")
    print("manifest OK:", json.dumps(man, indent=2))
    print("sha256 OK:", digest)
    print("signature is 64 bytes: OK")


def main(argv: list[str]) -> None:
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = p.add_subparsers(dest="cmd", required=True)

    g = sub.add_parser("keygen", help="generate a new release key")
    g.add_argument("key", type=Path)

    s = sub.add_parser("sign", help="build update.json + sig for a server binary")
    s.add_argument("key", type=Path)
    s.add_argument("version")
    s.add_argument("server", type=Path)
    s.add_argument("--notes", default="")
    s.add_argument("--out", type=Path, default=None)

    v = sub.add_parser("verify", help="re-check a prepared release directory")
    v.add_argument("dir", type=Path)

    u = sub.add_parser("pubkey", help="print the public key hex")
    u.add_argument("key", type=Path)

    a = p.parse_args(argv)
    if a.cmd == "keygen":
        keygen(a.key)
    elif a.cmd == "pubkey":
        cmd_pubkey(a.key)
    elif a.cmd == "sign":
        cmd_sign(a.key, a.version, a.server, a.notes, a.out)
    elif a.cmd == "verify":
        cmd_verify(a.dir)


if __name__ == "__main__":
    main(sys.argv[1:])
