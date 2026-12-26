package config

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
)

// ecdhX25519 generates a new X25519 key pair and returns base64url (no padding)
// private and public keys in the same encoding sing-box uses for REALITY.
func ecdhX25519() ([2]string, error) {
	var out [2]string
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return out, err
	}
	out[0] = base64.RawURLEncoding.EncodeToString(priv.Bytes())
	out[1] = base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	return out, nil
}

// RealityPublicKey derives the base64url public key from a base64url private key
// (sing-box REALITY key format).
func RealityPublicKey(privB64 string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(privB64)
	if err != nil {
		// tolerate padded input
		raw, err = base64.URLEncoding.DecodeString(privB64)
		if err != nil {
			return "", err
		}
	}
	if len(raw) != 32 {
		return "", errBadKeyLength
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

type keyLenError struct{}

func (keyLenError) Error() string { return "reality private key must be 32 bytes" }

var errBadKeyLength = keyLenError{}
