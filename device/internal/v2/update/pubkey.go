package update

import "encoding/hex"

// updatePub is the release trust anchor. The matching private key is a release
// secret and is not in this repository. A checksum cannot replace this signature.
const updatePubHex = "ead715b1ef701acd74b515c122407303ad7bc8162693ebabf85cafb9b27b1dc7"

func embeddedPub() []byte {
	b, err := hex.DecodeString(updatePubHex)
	if err != nil || len(b) != 32 {
		return nil
	}
	return b
}
