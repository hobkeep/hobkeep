// Command hobkeep-publish is the maintainers' tool for the signed catalog
// repository (hobkeep/data). It never talks to the network: it reads keys
// and a catalog, and writes TUF metadata into a directory that is then
// served as-is. docs/offline-signing.md is the runbook.
//
// Offline (clean boot, keys on USB, passphrase-encrypted):
//
//	hobkeep-publish keygen [-encrypt] KEYFILE
//	hobkeep-publish init-root -dir SITE -root-key K1 -root-key K2 -targets-pub P -snapshot-pub P -timestamp-pub P
//	hobkeep-publish sign-targets -dir SITE -catalog catalog.json -targets-key K -out signed/
//
// Online (CI, plain keys from secrets):
//
//	hobkeep-publish release -dir SITE -staged signed/ -snapshot-key K -timestamp-key K
//	hobkeep-publish refresh -dir SITE -timestamp-key K
//
// SITE is a checkout of the published repository (the pages branch).
// Passphrases are read from the terminal, never from flags or the
// environment. Public keys (-*-pub) are the KEYFILE.pub files keygen writes.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/term"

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

// readPassphrase reads a passphrase from the terminal without echo.
func readPassphrase(prompt string) ([]byte, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("a passphrase is needed and there is no terminal to ask on")
	}
	defer tty.Close()
	fmt.Fprint(tty, prompt)
	p, err := term.ReadPassword(int(tty.Fd())) // #nosec G115 -- a file descriptor fits in int
	fmt.Fprintln(tty)
	return p, err
}

func askFor(path string) tufrepo.Passphrase {
	return func() ([]byte, error) {
		return readPassphrase("Passphrase for " + filepath.Base(path) + ": ")
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hobkeep-publish keygen|init-root|sign-targets|release|refresh ...")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("dir", "", "published repository directory (holds metadata/ and targets/)")
	switch args[0] {
	case "keygen":
		enc := fs.Bool("encrypt", false, "encrypt the key with a passphrase (for offline keys)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: hobkeep-publish keygen [-encrypt] KEYFILE")
		}
		path := fs.Arg(0)
		var pass []byte
		if *enc {
			p1, err := readPassphrase("New passphrase: ")
			if err != nil {
				return err
			}
			p2, err := readPassphrase("Again: ")
			if err != nil {
				return err
			}
			if !bytes.Equal(p1, p2) {
				return errors.New("the passphrases differ")
			}
			pass = p1
		}
		pub, err := tufrepo.GenerateKey(path, pass)
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return err
		}
		return os.WriteFile(path+".pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644) // #nosec G306 G703 -- a public key, at the path the maintainer named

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
			rk, err := tufrepo.LoadKey(p, askFor(p))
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

	case "sign-targets":
		cat := fs.String("catalog", "", "catalog.json to sign")
		tk := fs.String("targets-key", "", "targets private key")
		out := fs.String("out", "", "directory for targets.json and catalog.json")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		b, err := os.ReadFile(*cat) // #nosec G304 G703 -- the catalog the maintainer named
		if err != nil {
			return err
		}
		k, err := tufrepo.LoadKey(*tk, askFor(*tk))
		if err != nil {
			return err
		}
		t, err := tufrepo.SignTargets(need(*dir), b, k, time.Now())
		if err != nil {
			return err
		}
		o := need(*out)
		if err := os.MkdirAll(o, 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(o, "targets.json"), t, 0o644); err != nil { // #nosec G306 G703 -- public metadata, where the maintainer said
			return err
		}
		return os.WriteFile(filepath.Join(o, "catalog.json"), b, 0o644) // #nosec G306 G703 -- public catalog, where the maintainer said

	case "release":
		staged := fs.String("staged", "", "directory with the offline-signed targets.json and its catalog.json")
		sk := fs.String("snapshot-key", "", "snapshot private key")
		xk := fs.String("timestamp-key", "", "timestamp private key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		s := need(*staged)
		t, err := os.ReadFile(filepath.Join(s, "targets.json")) // #nosec G304 G703 -- the staged directory the workflow named
		if err != nil {
			return err
		}
		c, err := os.ReadFile(filepath.Join(s, "catalog.json")) // #nosec G304 G703 -- the staged directory the workflow named
		if err != nil {
			return err
		}
		var k tufrepo.SigningKeys
		if k.Snapshot, err = tufrepo.LoadKey(*sk, nil); err != nil {
			return err
		}
		if k.Timestamp, err = tufrepo.LoadKey(*xk, nil); err != nil {
			return err
		}
		return tufrepo.Release(need(*dir), t, c, k, time.Now())

	case "refresh":
		xk := fs.String("timestamp-key", "", "timestamp private key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		k, err := tufrepo.LoadKey(*xk, nil)
		if err != nil {
			return err
		}
		return tufrepo.Refresh(need(*dir), k, time.Now())
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func need(v string) string {
	if v == "" {
		fmt.Fprintln(os.Stderr, "hobkeep-publish: a required flag is missing (-dir, -out or -staged)")
		os.Exit(2)
	}
	return v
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
