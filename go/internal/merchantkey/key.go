package merchantkey

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// Generate returns a one-time plaintext API key and its non-secret lookup ID.
func Generate() (keyID, plaintext string, secretHash [32]byte, err error) {
	idBytes := make([]byte, 8)
	secretBytes := make([]byte, 32)
	if _, err = rand.Read(idBytes); err != nil {
		return "", "", secretHash, fmt.Errorf("generate API key ID: %w", err)
	}
	if _, err = rand.Read(secretBytes); err != nil {
		return "", "", secretHash, fmt.Errorf("generate API key secret: %w", err)
	}
	keyID = hex.EncodeToString(idBytes)
	secret := base64.RawURLEncoding.EncodeToString(secretBytes)
	plaintext = "plmk_" + keyID + "." + secret
	secretHash = sha256.Sum256([]byte(secret))
	return keyID, plaintext, secretHash, nil
}

func Hash(secret string) [32]byte { return sha256.Sum256([]byte(secret)) }
