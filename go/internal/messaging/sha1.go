package messaging

import (
	"crypto/sha1"
	"encoding/hex"
)

func sha1Sum(raw []byte) string {
	sum := sha1.Sum(raw)
	return hex.EncodeToString(sum[:])
}
