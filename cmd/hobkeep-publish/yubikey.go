//go:build yubikey

// YubiKey support: a root (or targets) key in a PIV slot, generated on the
// device. It needs cgo and PC/SC (built into macOS; libpcsclite on Linux),
// so it is behind the yubikey build tag and release binaries leave it out.

package main

import (
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-piv/piv-go/v2/piv"

	"github.com/hobkeep/hobkeep/internal/tufrepo"
)

func pivSlot(s string) (piv.Slot, error) {
	v, err := parseSlot(s)
	if err != nil {
		return piv.Slot{}, err
	}
	switch v {
	case 0x9a:
		return piv.SlotAuthentication, nil
	case 0x9c:
		return piv.SlotSignature, nil
	case 0x9d:
		return piv.SlotKeyManagement, nil
	default:
		return piv.SlotCardAuthentication, nil
	}
}

// openCard opens the one YubiKey plugged in. More than one is refused, so
// a key is never taken from the wrong device.
func openCard() (*piv.YubiKey, error) {
	cards, err := piv.Cards()
	if err != nil {
		return nil, fmt.Errorf("listing smart cards: %w", err)
	}
	var yks []string
	for _, c := range cards {
		if strings.Contains(strings.ToLower(c), "yubikey") {
			yks = append(yks, c)
		}
	}
	switch len(yks) {
	case 0:
		return nil, errors.New("no YubiKey found: plug it in (and quit anything holding it, such as gpg's scdaemon)")
	case 1:
		return piv.Open(yks[0])
	}
	return nil, fmt.Errorf("%d YubiKeys are plugged in: keep only the one to use", len(yks))
}

// attested is a slot's key, proven by Yubico's attestation chain to have
// been generated on this YubiKey (an imported key cannot be attested), with
// the policies the signing guide requires.
type attested struct {
	pub        crypto.PublicKey
	info       *piv.Attestation
	slotCert   *x509.Certificate
	deviceCert *x509.Certificate
}

func attest(yk *piv.YubiKey, slot piv.Slot) (*attested, error) {
	sc, err := yk.Attest(slot)
	if err != nil {
		return nil, fmt.Errorf("slot %s has no key generated on this YubiKey: %w", slot, err)
	}
	dc, err := yk.AttestationCertificate()
	if err != nil {
		return nil, fmt.Errorf("reading the YubiKey's attestation certificate: %w", err)
	}
	info, err := piv.Verify(dc, sc)
	if err != nil {
		return nil, fmt.Errorf("the attestation does not chain to Yubico's CA: %w", err)
	}
	if err := tufrepo.CheckPublicKey(sc.PublicKey); err != nil {
		return nil, fmt.Errorf("slot %s: %w (generate it with -a ED25519 or -a ECCP256)", slot, err)
	}
	if info.TouchPolicy != piv.TouchPolicyAlways {
		return nil, fmt.Errorf("slot %s: the touch policy must be ALWAYS, so every signature needs a touch", slot)
	}
	if info.PINPolicy != piv.PINPolicyAlways {
		return nil, fmt.Errorf("slot %s: the PIN policy must be ALWAYS", slot)
	}
	return &attested{pub: sc.PublicKey, info: info, slotCert: sc, deviceCert: dc}, nil
}

func (a *attested) String() string {
	v := a.info.Version
	return fmt.Sprintf("YubiKey serial %d, firmware %d.%d.%d, slot %s: %s, generated on the device, PIN and touch for every signature",
		a.info.Serial, v.Major, v.Minor, v.Patch, a.info.Slot, describe(a.pub))
}

func yubikeyPublic(slotName, attestDir string) (crypto.PublicKey, error) {
	slot, err := pivSlot(slotName)
	if err != nil {
		return nil, err
	}
	yk, err := openCard()
	if err != nil {
		return nil, err
	}
	defer yk.Close()
	a, err := attest(yk, slot)
	if err != nil {
		return nil, err
	}
	fmt.Println(a)
	if attestDir != "" {
		base := filepath.Join(attestDir, fmt.Sprintf("yubikey-%d-%s", a.info.Serial, slotName))
		for _, f := range []struct {
			path string
			cert *x509.Certificate
		}{{base + ".attestation.pem", a.slotCert}, {base + ".device.pem", a.deviceCert}} {
			if err := writeNew(f.path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.cert.Raw})); err != nil {
				return nil, err
			}
			fmt.Println("Wrote", f.path)
		}
	}
	return a.pub, nil
}

// touchSigner asks for the PIN and a touch before each signature.
type touchSigner struct {
	key  crypto.Signer
	what string
}

func (t touchSigner) Public() crypto.PublicKey { return t.key.Public() }

func (t touchSigner) Sign(r io.Reader, d []byte, o crypto.SignerOpts) ([]byte, error) {
	fmt.Fprintf(os.Stderr, "Signing with %s: enter the PIN, then touch the YubiKey when it blinks.\n", t.what)
	sig, err := t.key.Sign(r, d, o)
	if err != nil {
		return nil, fmt.Errorf("YubiKey signature: %w (no touch within 15 seconds, or a wrong PIN)", err)
	}
	return sig, nil
}

func openYubiKey(slotName string) (crypto.Signer, func(), error) {
	slot, err := pivSlot(slotName)
	if err != nil {
		return nil, nil, err
	}
	yk, err := openCard()
	if err != nil {
		return nil, nil, err
	}
	a, err := attest(yk, slot)
	if err != nil {
		_ = yk.Close()
		return nil, nil, err
	}
	fmt.Fprintln(os.Stderr, a)
	priv, err := yk.PrivateKey(slot, a.pub, piv.KeyAuth{
		PINPolicy: piv.PINPolicyAlways,
		PINPrompt: func() (string, error) {
			p, err := readPassphrase("YubiKey PIN: ")
			return string(p), err
		},
	})
	if err != nil {
		_ = yk.Close()
		return nil, nil, err
	}
	s, ok := priv.(crypto.Signer)
	if !ok {
		_ = yk.Close()
		return nil, nil, errors.New("the YubiKey key cannot sign")
	}
	what := fmt.Sprintf("YubiKey %d slot %s", a.info.Serial, slotName)
	return touchSigner{s, what}, func() { _ = yk.Close() }, nil
}
