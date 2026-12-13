//go:build !yubikey

package main

import (
	"crypto"
	"errors"
)

var errNoYubiKey = errors.New("this hobkeep-publish was built without YubiKey support; build it with: go build -tags yubikey ./cmd/hobkeep-publish (needs cgo, see docs/catalog-keys.md)")

func openYubiKey(string) (crypto.Signer, func(), error) { return nil, nil, errNoYubiKey }

func yubikeyPublic(string, string) (crypto.PublicKey, error) { return nil, errNoYubiKey }
