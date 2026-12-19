package devcloud

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The local Glue signs X-Hola-Identity tokens with an Ed25519 key that
// hola dev generates once per project (same format as
// `glue2 -generateidentitykey`: "<kid>:<base64>"). hola dev itself signs one
// kind of token: the platform operator token that creates the platform
// databases in inceptiondb-saas before Glue runs (like e2e/tools/holasign).

// GenerateIdentityKey returns a new signing key pair: the private key
// ("<kid>:<base64 seed>", for Glue) and the public key ("<kid>:<base64 key>",
// for the services, HOLA_IDENTITY_KEYS).
func GenerateIdentityKey() (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	kidBytes := make([]byte, 6)
	if _, err := rand.Read(kidBytes); err != nil {
		return "", "", err
	}
	kid := "k" + time.Now().UTC().Format("20060102") + "-dev-" + hex.EncodeToString(kidBytes)
	return kid + ":" + base64.StdEncoding.EncodeToString(priv.Seed()),
		kid + ":" + base64.StdEncoding.EncodeToString(pub), nil
}

// identityToken is the payload of the tokens hola dev signs (a subset of
// holaidentity.Identity).
type identityToken struct {
	KeyID     string         `json:"kid"`
	Issuer    string         `json:"iss"`
	Kind      string         `json:"kind"`
	Subject   string         `json:"sub"`
	User      map[string]any `json:"user,omitempty"`
	Audience  string         `json:"aud,omitempty"`
	IssuedAt  int64          `json:"iat"`
	ExpiresAt int64          `json:"exp"`
}

var b64url = base64.RawURLEncoding

// signUserToken signs a short lived user identity for audience aud.
func signUserToken(private, user, aud string, now time.Time) (string, error) {
	kid, seed, ok := strings.Cut(private, ":")
	if !ok || kid == "" {
		return "", fmt.Errorf("malformed identity key")
	}
	raw, err := base64.StdEncoding.DecodeString(seed)
	if err != nil || len(raw) != ed25519.SeedSize {
		return "", fmt.Errorf("malformed identity key seed")
	}
	key := ed25519.NewKeyFromSeed(raw)
	payload, err := json.Marshal(identityToken{
		KeyID: kid, Issuer: "glue", Kind: "user", Subject: user,
		User: map[string]any{"id": user}, Audience: aud,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}
	signed := "hola1." + b64url.EncodeToString(payload)
	return signed + "." + b64url.EncodeToString(ed25519.Sign(key, []byte(signed))), nil
}
