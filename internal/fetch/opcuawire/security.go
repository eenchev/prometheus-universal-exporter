package opcuawire

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // G505: Basic256Sha256 encrypts with RSA-OAEP over SHA-1 and names certificates by their SHA-1 thumbprint (OPC 10000-7)
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"hash"
	"strings"
)

// The security policies a channel speaks.
const (
	PolicyNone           = "http://opcfoundation.org/UA/SecurityPolicy#None"
	PolicyBasic256Sha256 = "http://opcfoundation.org/UA/SecurityPolicy#Basic256Sha256"
)

// Mode is a channel's security mode: none, its messages signed, or signed
// and encrypted.
type Mode uint32

// The security modes, as the protocol numbers them.
const (
	ModeNone           Mode = 1
	ModeSign           Mode = 2
	ModeSignAndEncrypt Mode = 3
)

// ModeNames are the modes by the names a configuration writes.
var ModeNames = map[string]Mode{"None": ModeNone, "Sign": ModeSign, "SignAndEncrypt": ModeSignAndEncrypt}

// String is the mode's name.
func (m Mode) String() string {
	for name, mode := range ModeNames {
		if mode == m {
			return name
		}
	}
	return fmt.Sprintf("mode %d", uint32(m))
}

// PolicyName is a policy URI's name, the part after its #.
func PolicyName(uri string) string {
	_, name, found := strings.Cut(uri, "#")
	if !found {
		return uri
	}
	return name
}

// keys are one side's keys of a secure channel: what it signs and encrypts
// its messages with (OPC 10000-6 6.7.5).
type keys struct{ sign, encrypt, iv []byte }

// deriveKeys is the keys made of secret and seed with P_SHA256, 32 bytes
// to sign, 32 to encrypt and 16 of initialization vector.
func deriveKeys(secret, seed []byte) keys {
	out := pSHA256(secret, seed, 80)
	return keys{sign: out[:32], encrypt: out[32:64], iv: out[64:80]}
}

// pSHA256 is TLS 1.2's P_SHA256 (RFC 5246 section 5), n bytes of it.
func pSHA256(secret, seed []byte, n int) []byte {
	var out []byte
	a := seed
	for len(out) < n {
		a = hmacSHA256(secret, a)
		out = append(out, hmacSHA256(secret, a, seed)...)
	}
	return out[:n]
}

func hmacSHA256(key []byte, data ...[]byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, d := range data {
		mac.Write(d)
	}
	return mac.Sum(nil)
}

// aesCBC encrypts or decrypts data, whole blocks, with key and iv.
func aesCBC(key, iv, data []byte, encrypt bool) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(data)%aes.BlockSize != 0 {
		return nil, errors.New("an encrypted message that is not whole blocks")
	}
	out := make([]byte, len(data))
	if encrypt {
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	} else {
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	}
	return out, nil
}

// rsaSign signs data with RSA PKCS #1 v1.5 over SHA-256, as
// Basic256Sha256 signs asymmetrically.
func rsaSign(key *rsa.PrivateKey, data ...[]byte) ([]byte, error) {
	h := sha256.New()
	for _, d := range data {
		h.Write(d)
	}
	return rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h.Sum(nil))
}

// rsaVerify checks a signature rsaSign made.
func rsaVerify(key *rsa.PublicKey, signature []byte, data ...[]byte) error {
	h := sha256.New()
	for _, d := range data {
		h.Write(d)
	}
	return rsa.VerifyPKCS1v15(key, crypto.SHA256, h.Sum(nil), signature)
}

// oaepHash is the hash of the RSA-OAEP a policy URI encrypts with: SHA-256
// for Aes256_Sha256_RsaPss, SHA-1 for the others.
func oaepHash(policy string) (hash.Hash, string) {
	if strings.HasSuffix(policy, "#Aes256_Sha256_RsaPss") {
		return sha256.New(), "http://opcfoundation.org/UA/security/rsa-oaep-sha2-256"
	}
	return sha1.New(), "http://www.w3.org/2001/04/xmlenc#rsa-oaep" //nolint:gosec // G401: the policy's OAEP hash
}

// rsaEncrypt encrypts data with RSA-OAEP over h, in blocks of what the key
// takes.
func rsaEncrypt(key *rsa.PublicKey, h hash.Hash, data []byte) ([]byte, error) {
	block := key.Size() - 2*h.Size() - 2
	var out []byte
	for len(data) > 0 {
		n := min(block, len(data))
		c, err := rsa.EncryptOAEP(h, rand.Reader, key, data[:n], nil)
		if err != nil {
			return nil, err
		}
		out, data = append(out, c...), data[n:]
	}
	return out, nil
}

// rsaDecrypt decrypts what rsaEncrypt made with SHA-1.
func rsaDecrypt(key *rsa.PrivateKey, data []byte) ([]byte, error) {
	if len(data)%key.Size() != 0 {
		return nil, errors.New("an encrypted message that is not whole blocks")
	}
	var out []byte
	for len(data) > 0 {
		p, err := rsa.DecryptOAEP(sha1.New(), nil, key, data[:key.Size()], nil) //nolint:gosec // G401: Basic256Sha256's OAEP hash
		if err != nil {
			return nil, errors.New("the message does not decrypt with the exporter's key")
		}
		out, data = append(out, p...), data[key.Size():]
	}
	return out, nil
}

// thumbprint is a certificate's SHA-1, by which a message names the one it
// was encrypted for: its own, not its chain's.
func thumbprint(der []byte) []byte {
	sum := sha1.Sum(Leaf(der)) //nolint:gosec // G401: a certificate's thumbprint is its SHA-1 (OPC 10000-6 6.7.2.3)
	return sum[:]
}

// Leaf is the first certificate of der, a certificate or a chain of them
// one after another, as a server may send its own.
func Leaf(der []byte) []byte {
	certs, err := x509.ParseCertificates(der)
	if err != nil || len(certs) == 0 {
		return der
	}
	return certs[0].Raw
}

// publicKey is a certificate's RSA key, of the first of a chain.
func publicKey(der []byte) (*rsa.PublicKey, error) {
	cert, err := x509.ParseCertificate(Leaf(der))
	if err != nil {
		return nil, fmt.Errorf("the server's certificate does not parse: %w", err)
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the server's certificate has no RSA key")
	}
	return key, nil
}

// nonce is 32 random bytes, the length Basic256Sha256 asks for.
func nonce() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}
