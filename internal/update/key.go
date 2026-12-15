package update

import (
	"crypto/ed25519"
	"encoding/base64"
)

// releaseKeys are the public keys a release may be signed with, as
// sign.go's `generate` prints them.
//
// The private half is on the maintainer's machine and in no CI secret. To replace
// a key, add the new one here, ship a release signed with the old one, and only
// then drop the old: an agent takes a release signed by any key it carries, and one
// that carried the old key alone could never reach a release signed by the new.
var releaseKeys = []string{
	"Bh+LHPMPcOFeZFLi0hchyzay1S0wFmsT40q3SWTRVUs=",
}

// ReleaseKeys decodes them. A malformed entry panics, at the first use and in the
// test that reads them: a key that silently failed to decode is an agent that
// refuses every release and says the signature is wrong.
func ReleaseKeys() []ed25519.PublicKey {
	keys := make([]ed25519.PublicKey, 0, len(releaseKeys))
	for _, encoded := range releaseKeys {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			panic("update: malformed release key " + encoded)
		}
		keys = append(keys, raw)
	}
	return keys
}
