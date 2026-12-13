package tufrepo

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// Key types the repository accepts. Ed25519 is the default, for key
// files and for YubiKeys from firmware 5.7. ECDSA P-256 is there for
// hardware keys that cannot hold Ed25519 (YubiKey firmware before 5.7).
// go-tuf, and so the client, verifies both; any other type is refused
// here, so a root never names a key the project has not decided on.

// CheckPublicKey refuses a public key that is not Ed25519 or ECDSA P-256.
func CheckPublicKey(pub crypto.PublicKey) error {
	switch k := pub.(type) {
	case ed25519.PublicKey:
		if len(k) != ed25519.PublicKeySize {
			return errors.New("malformed Ed25519 public key")
		}
		return nil
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() {
			return fmt.Errorf("ECDSA key on %s: only P-256 is accepted", k.Curve.Params().Name)
		}
		return nil
	case nil:
		return errors.New("missing public key")
	default:
		return fmt.Errorf("%T: only Ed25519 and ECDSA P-256 keys are accepted", pub)
	}
}

// KeyType names a public key's type for people: "ed25519" or
// "ecdsa-p256".
func KeyType(pub crypto.PublicKey) string {
	switch pub.(type) {
	case ed25519.PublicKey:
		return "ed25519"
	case *ecdsa.PublicKey:
		return "ecdsa-p256"
	}
	return fmt.Sprintf("%T", pub)
}

// KeyID is the TUF key ID of a public key: the ID that root.json lists
// and that every signature names.
func KeyID(pub crypto.PublicKey) (string, error) {
	if err := CheckPublicKey(pub); err != nil {
		return "", err
	}
	k, err := metadata.KeyFromPublicKey(pub)
	if err != nil {
		return "", err
	}
	return k.ID()
}

// MarshalPublicKey returns a public key as PKIX PEM, the .pub format.
func MarshalPublicKey(pub crypto.PublicKey) ([]byte, error) {
	if err := CheckPublicKey(pub); err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// ParsePublicKey reads a PKIX PEM public key (a .pub file) and refuses
// any type CheckPublicKey refuses.
func ParsePublicKey(b []byte) (crypto.PublicKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PUBLIC KEY" {
		return nil, errors.New("not a PEM public key")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	if err := CheckPublicKey(k); err != nil {
		return nil, err
	}
	return k, nil
}

// tufSigner adapts any crypto.Signer (a key in memory or one on a
// YubiKey) to the signer go-tuf calls: Ed25519 signs the message itself,
// ECDSA P-256 signs its SHA-256 digest (ASN.1 DER, as TUF's
// ecdsa-sha2-nistp256 scheme expects).
type tufSigner struct{ s crypto.Signer }

func (t tufSigner) PublicKey(...signature.PublicKeyOption) (crypto.PublicKey, error) {
	return t.s.Public(), nil
}

func (t tufSigner) SignMessage(r io.Reader, _ ...signature.SignOption) ([]byte, error) {
	msg, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	switch t.s.Public().(type) {
	case ed25519.PublicKey:
		return t.s.Sign(rand.Reader, msg, crypto.Hash(0))
	case *ecdsa.PublicKey:
		d := sha256.Sum256(msg)
		return t.s.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	return nil, CheckPublicKey(t.s.Public())
}

func newSigner(s crypto.Signer) (signature.Signer, error) {
	if s == nil {
		return nil, errors.New("missing signing key")
	}
	if err := CheckPublicKey(s.Public()); err != nil {
		return nil, err
	}
	return tufSigner{s}, nil
}
