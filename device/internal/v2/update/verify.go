package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	KindDaemon  = "daemon"
	KindReflash = "reflash"

	// ReflashConfirm is the fixed spoken line before a reflash. It is not a paraphrase.
	ReflashConfirm = "This update replaces the system. Say yes to continue. I keep a recovery copy."
	// ReflashQuiet is spoken after the user agrees, before the Dot goes quiet.
	ReflashQuiet = "I am about to reflash, I will go quiet for a minute."
	// ReflashRollback is spoken when a reflash or a daemon boot check rolls back.
	ReflashRollback = "The update did not work, I am back on the previous version."
)

// Manifest is update.json. The signature covers the file bytes, not a re-encoding.
type Manifest struct {
	Version string `json:"version"`
	Kind    string `json:"kind"`
	Asset   string `json:"asset"`
	SHA256  string `json:"sha256"`
	Notes   string `json:"notes"`
}

func (m Manifest) Validate() error {
	if !versionOK(m.Version) {
		return fmt.Errorf("update: bad version %q", m.Version)
	}
	if m.Kind != KindDaemon && m.Kind != KindReflash {
		return fmt.Errorf("update: kind must be daemon or reflash, got %q", m.Kind)
	}
	if !assetOK(m.Asset) {
		return fmt.Errorf("update: bad asset name %q", m.Asset)
	}
	if _, err := parseSHA(m.SHA256); err != nil {
		return err
	}
	return nil
}

func versionOK(v string) bool {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v = strings.TrimPrefix(v, "V")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func assetOK(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

func parseSHA(s string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != 32 {
		return out, errors.New("update: sha256 must be 64 hex characters")
	}
	copy(out[:], raw)
	return out, nil
}

// Verify checks the signature over the exact update.json bytes, then the
// manifest fields, then the asset hash. Any failure refuses the release.
func Verify(pub ed25519.PublicKey, manifestJSON, sig, asset []byte) (Manifest, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Manifest{}, errors.New("update: public key is missing")
	}
	rawSig, err := decodeSig(sig)
	if err != nil {
		return Manifest{}, err
	}
	if !ed25519.Verify(pub, manifestJSON, rawSig) {
		return Manifest{}, errors.New("update: signature did not verify")
	}
	var m Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return Manifest{}, fmt.Errorf("update: update.json: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	sum := sha256.Sum256(asset)
	want, err := parseSHA(m.SHA256)
	if err != nil {
		return Manifest{}, err
	}
	if sum != want {
		return Manifest{}, errors.New("update: asset hash does not match update.json")
	}
	return m, nil
}

func decodeSig(sig []byte) ([]byte, error) {
	s := strings.TrimSpace(string(sig))
	if s == "" {
		return nil, errors.New("update: missing signature")
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(s)
	}
	if err != nil || len(raw) != ed25519.SignatureSize {
		return nil, errors.New("update: signature must be 64 bytes, base64")
	}
	return raw, nil
}

// Newer reports whether latest should replace current. A non-numeric current
// version, including "dev", is older than any numeric release.
func Newer(latest, current string) bool {
	l, okL := parseVer(latest)
	c, okC := parseVer(current)
	if !okL {
		return false
	}
	if !okC {
		return true
	}
	for i := 0; i < 3; i++ {
		if l[i] > c[i] {
			return true
		}
		if l[i] < c[i] {
			return false
		}
	}
	return false
}

func parseVer(v string) ([3]int, bool) {
	var out [3]int
	if !versionOK(v) {
		return out, false
	}
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v = strings.TrimPrefix(v, "V")
	parts := strings.Split(v, ".")
	for i := 0; i < 3; i++ {
		n := 0
		for _, r := range parts[i] {
			n = n*10 + int(r-'0')
		}
		out[i] = n
	}
	return out, true
}

// UpdatedLine is the spoken confirmation after a daemon install.
func UpdatedLine(version string) string {
	return "Updated to version " + strings.TrimSpace(version) + "."
}

// BackLine is spoken after a reflash that booted.
func BackLine(version string) string {
	return "I am back, now on version " + strings.TrimSpace(version) + "."
}
