package update

import "encoding/hex"

// updatePub is the release trust anchor. The matching private key is a release
// secret and is not in this repository. A checksum cannot replace this signature.
const updatePubHex = "df1bad9a747737c29d2d018a11b7a174e06eba512ec2185cdbe21f877a44225a"

func embeddedPub() []byte {
	b, err := hex.DecodeString(updatePubHex)
	if err != nil || len(b) != 32 {
		return nil
	}
	return b
}
