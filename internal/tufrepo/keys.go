package tufrepo

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"

	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
)

// PEM block types. An encrypted key holds the PKCS#8 DER encrypted with
// scrypt (OWASP parameters: N=2^17, r=8, p=1) and NaCl secretbox, in
// go-securesystemslib's format, the one TUF and Sigstore tooling use.
const (
	pemPlain     = "PRIVATE KEY"
	pemEncrypted = "HOBKEEP ENCRYPTED PRIVATE KEY"
)

// MinPassphrase is the shortest passphrase accepted for a new key.
const MinPassphrase = 16

// Passphrase supplies a key's passphrase when one is needed.
type Passphrase func() ([]byte, error)

// GenerateKey writes a new Ed25519 private key to path (0600, never
// overwriting) and returns its public key. With a passphrase the key is
// encrypted at rest; without one (nil) it is plain PKCS#8, for the online
// keys that live in CI secrets.
func GenerateKey(path string, passphrase []byte) (ed25519.PublicKey, error) {
	if passphrase != nil && len(passphrase) < MinPassphrase {
		return nil, fmt.Errorf("the passphrase must be at least %d characters", MinPassphrase)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	blk := &pem.Block{Type: pemPlain, Bytes: der}
	if passphrase != nil {
		enc, err := encrypted.EncryptWithCustomKDFParameters(der, passphrase, encrypted.OWASP)
		if err != nil {
			return nil, err
		}
		blk = &pem.Block{Type: pemEncrypted, Bytes: enc}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- operator-chosen output path
	if err != nil {
		return nil, err
	}
	if err := pem.Encode(f, blk); err != nil {
		_ = f.Close()
		return nil, err
	}
	return pub, f.Close()
}

// IsEncrypted reports whether the key file at path is encrypted.
func IsEncrypted(path string) (bool, error) {
	blk, err := readPEM(path)
	if err != nil {
		return false, err
	}
	return blk.Type == pemEncrypted, nil
}

func readPEM(path string) (*pem.Block, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-chosen key path
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil || (blk.Type != pemPlain && blk.Type != pemEncrypted) {
		return nil, fmt.Errorf("%s: not a hobkeep private key", path)
	}
	return blk, nil
}

// LoadKey reads a key written by GenerateKey. pass is asked only for an
// encrypted key; nil refuses one.
func LoadKey(path string, pass Passphrase) (ed25519.PrivateKey, error) {
	blk, err := readPEM(path)
	if err != nil {
		return nil, err
	}
	der := blk.Bytes
	if blk.Type == pemEncrypted {
		if pass == nil {
			return nil, fmt.Errorf("%s is encrypted and no passphrase was given", path)
		}
		p, err := pass()
		if err != nil {
			return nil, err
		}
		der, err = encrypted.Decrypt(blk.Bytes, p)
		if err != nil {
			return nil, fmt.Errorf("%s: wrong passphrase or damaged key", path)
		}
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New(path + ": not an Ed25519 key")
	}
	return ek, nil
}
