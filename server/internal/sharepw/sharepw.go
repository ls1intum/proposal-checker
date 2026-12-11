// Package sharepw hashes share-link passwords in the format of the former
// server: "v1:<iterations>:<salt_hex>:<hash_hex>", PBKDF2-SHA256, 32-byte salt and key.
package sharepw

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

const (
	version    = "v1"
	iterations = 200_000
	keyLen     = 32
	saltLen    = 32
)

// Hash returns a versioned hash with a random salt.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%s:%s", version, iterations, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

// Verify checks a password against a stored hash in constant time.
func Verify(password, stored string) bool {
	parts := strings.Split(stored, ":")
	if len(parts) != 4 || parts[0] != version {
		return false
	}
	it, err := strconv.Atoi(parts[1])
	if err != nil || it <= 0 {
		return false
	}
	salt, err1 := hex.DecodeString(parts[2])
	want, err2 := hex.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(salt) != saltLen || len(want) != keyLen {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, it, keyLen)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
