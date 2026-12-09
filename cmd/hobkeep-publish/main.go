// Command hobkeep-publish is the maintainers' tool for the signed catalog
// repository (hobkeep/data). It never talks to the network: it reads keys
// and a catalog, and writes TUF metadata into a directory that is then
// served as-is.
//
//	hobkeep-publish keygen KEYFILE
//	hobkeep-publish init-root -dir DIR -root-key K1 [-root-key K2] -targets-pub P -snapshot-pub P -timestamp-pub P
//	hobkeep-publish publish -dir DIR -catalog catalog.json -targets-key K -snapshot-key K -timestamp-key K
//	hobkeep-publish refresh -dir DIR -timestamp-key K
//
// Public keys (-*-pub) are the files keygen prints to KEYFILE.pub.
package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/hobkeep/hobkeep/internal/tufrepo"
)

type list []string

func (l *list) String() string     { return fmt.Sprint(*l) }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "hobkeep-publish:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hobkeep-publish keygen|init-root|publish|refresh ...")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("dir", "", "repository directory (holds metadata/ and targets/)")
	switch args[0] {
	case "keygen":
		if len(args) != 2 {
			return errors.New("usage: hobkeep-publish keygen KEYFILE")
		}
		pub, err := tufrepo.GenerateKey(args[1])
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return err
		}
		return os.WriteFile(args[1]+".pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644) // #nosec G306 G703 -- a public key, at the path the maintainer named

	case "init-root":
		var roots list
		fs.Var(&roots, "root-key", "root private key (repeat; all are required to sign)")
		tp := fs.String("targets-pub", "", "targets public key")
		sp := fs.String("snapshot-pub", "", "snapshot public key")
		ts := fs.String("timestamp-pub", "", "timestamp public key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		k := tufrepo.RootKeys{}
		for _, p := range roots {
			rk, err := tufrepo.LoadKey(p)
			if err != nil {
				return err
			}
			k.Root = append(k.Root, rk)
		}
		var err error
		if k.Targets, err = loadPub(*tp); err != nil {
			return err
		}
		if k.Snapshot, err = loadPub(*sp); err != nil {
			return err
		}
		if k.Timestamp, err = loadPub(*ts); err != nil {
			return err
		}
		return tufrepo.InitRoot(need(*dir), k, time.Now())

	case "publish":
		cat := fs.String("catalog", "", "catalog.json to publish")
		tk := fs.String("targets-key", "", "targets private key")
		sk := fs.String("snapshot-key", "", "snapshot private key")
		xk := fs.String("timestamp-key", "", "timestamp private key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		b, err := os.ReadFile(*cat) // #nosec G304 G703 -- the catalog the maintainer named
		if err != nil {
			return err
		}
		var k tufrepo.SigningKeys
		if k.Targets, err = tufrepo.LoadKey(*tk); err != nil {
			return err
		}
		if k.Snapshot, err = tufrepo.LoadKey(*sk); err != nil {
			return err
		}
		if k.Timestamp, err = tufrepo.LoadKey(*xk); err != nil {
			return err
		}
		return tufrepo.Publish(need(*dir), b, k, time.Now())

	case "refresh":
		xk := fs.String("timestamp-key", "", "timestamp private key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		k, err := tufrepo.LoadKey(*xk)
		if err != nil {
			return err
		}
		return tufrepo.Refresh(need(*dir), k, time.Now())
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func need(dir string) string {
	if dir == "" {
		fmt.Fprintln(os.Stderr, "hobkeep-publish: -dir is required")
		os.Exit(2)
	}
	return dir
}

func loadPub(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path) // #nosec G304 G703 -- the key path the maintainer named
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PUBLIC KEY" {
		return nil, fmt.Errorf("%s: not a PEM public key", path)
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	pk, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an Ed25519 key", path)
	}
	return pk, nil
}
