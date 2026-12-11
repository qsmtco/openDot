// Package update checks qsmtco/openDot releases, verifies an ed25519 signature
// over update.json, and installs a daemon build or stages a reflash.
// A checksum without a valid signature is never installed. A reflash is never
// committed by the weekly check.
package update
