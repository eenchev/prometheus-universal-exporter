package fetch

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
)

// Signing a JSON Web Token (RFC 7519) with a private key, for a jwt login
// (loginjwt.go) and Google's access tokens (gcptoken.go).

// jwtGrant is the grant_type a JWT is exchanged for a token with (RFC 7523).
const jwtGrant = "urn:ietf:params:oauth:grant-type:jwt-bearer"

// jwtSigner is a private key as a JWT is signed with it: the algorithm its
// header names and the signature of what is signed.
type jwtSigner struct {
	algorithm string
	sign      func(signed []byte) ([]byte, error)
}

// errNoPEMKey says the text of a key holds no PEM block.
var errNoPEMKey = errors.New("holds no PEM private key (-----BEGIN PRIVATE KEY-----)")

// parseJWTSigner reads a PEM private key: an RSA key signs with RS256, one of
// P-256 or P-384 with ES256 or ES384, and an Ed25519 key with EdDSA. Its
// errors say what is wrong with the file that held the key, without what it
// holds.
func parseJWTSigner(text string) (jwtSigner, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return jwtSigner{}, errNoPEMKey
	}
	var key any
	var err error
	if key, err = x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		if key, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
				return jwtSigner{}, errors.New("holds a PEM block that is no private key this login signs with: an RSA, an elliptic curve or an Ed25519 key, not encrypted")
			}
		}
	}
	switch key := key.(type) {
	case *rsa.PrivateKey:
		return jwtSigner{"RS256", func(signed []byte) ([]byte, error) {
			digest := sha256.Sum256(signed)
			return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		}}, nil
	case *ecdsa.PrivateKey:
		return ecdsaJWTSigner(key)
	case ed25519.PrivateKey:
		return jwtSigner{"EdDSA", func(signed []byte) ([]byte, error) { return ed25519.Sign(key, signed), nil }}, nil
	}
	return jwtSigner{}, errors.New("holds a key this login does not sign with; it signs with an RSA, an elliptic curve or an Ed25519 key")
}

func ecdsaJWTSigner(key *ecdsa.PrivateKey) (jwtSigner, error) {
	size := (key.Curve.Params().BitSize + 7) / 8
	var signer jwtSigner
	var digest func([]byte) []byte
	switch size {
	case 32:
		signer.algorithm, digest = "ES256", func(b []byte) []byte { d := sha256.Sum256(b); return d[:] }
	case 48:
		signer.algorithm, digest = "ES384", func(b []byte) []byte { d := sha512.Sum384(b); return d[:] }
	default:
		return jwtSigner{}, errors.New("holds an elliptic curve key of a curve other than P-256 and P-384")
	}
	signer.sign = func(signed []byte) ([]byte, error) {
		r, s, err := ecdsa.Sign(rand.Reader, key, digest(signed))
		if err != nil {
			return nil, err
		}
		// The two numbers, each of the curve's size (RFC 7518 § 3.4).
		signature := make([]byte, 2*size)
		r.FillBytes(signature[:size])
		s.FillBytes(signature[size:])
		return signature, nil
	}
	return signer, nil
}

// jwt is the token of claims signed with the key, whose id its header names
// when keyID is not "".
func (s jwtSigner) jwt(keyID string, claims map[string]any) (string, error) {
	header := map[string]string{"alg": s.algorithm, "typ": "JWT"}
	if keyID != "" {
		header["kid"] = keyID
	}
	encode := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	unsigned := encode(header) + "." + encode(claims)
	signature, err := s.sign([]byte(unsigned))
	if err != nil {
		return "", err
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
