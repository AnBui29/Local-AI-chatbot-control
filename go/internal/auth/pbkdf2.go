package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"hash"
)

// pbkdf2Key derives a key from a password using PBKDF2-HMAC-SHA256.
//
// This is the RFC 8018 / RFC 2898 construction implemented with the standard
// library only. The Go module cache used for this build has no
// golang.org/x/crypto available offline, and PBKDF2 is small enough that
// vendoring the algorithm is safer than adding a dependency for one function.
// The output must stay byte-for-byte identical to Python's
// “hashlib.pbkdf2_hmac("sha256", ...)“ so existing hashes verify.
func pbkdf2Key(password, salt []byte, iterations, keyLength int, newHash func() hash.Hash) []byte {
	if keyLength <= 0 || iterations <= 0 {
		return []byte{}
	}
	prf := hmac.New(newHash, password)
	hashLength := prf.Size()
	numBlocks := (keyLength + hashLength - 1) / hashLength

	derived := make([]byte, 0, numBlocks*hashLength)
	block := make([]byte, 4)
	previous := make([]byte, hashLength)
	candidate := make([]byte, hashLength)

	for index := 1; index <= numBlocks; index++ {
		// U1 = PRF(password, salt || INT_32_BE(index))
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(block, uint32(index))
		prf.Write(block)
		previous = prf.Sum(previous[:0])
		copy(candidate, previous)

		// U2..Uc, XORed into the running result.
		for round := 2; round <= iterations; round++ {
			prf.Reset()
			prf.Write(previous)
			previous = prf.Sum(previous[:0])
			for offset := range candidate {
				candidate[offset] ^= previous[offset]
			}
		}
		derived = append(derived, candidate...)
	}
	return derived[:keyLength]
}

// pbkdf2SHA256 is the only variant this package needs.
func pbkdf2SHA256(password, salt []byte, iterations, keyLength int) []byte {
	return pbkdf2Key(password, salt, iterations, keyLength, sha256.New)
}
