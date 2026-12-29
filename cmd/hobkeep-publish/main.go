// Command hobkeep-publish is the maintainers' tool for the signed catalog
// repository (hobkeep/data). It never talks to the network: it reads keys
// and a catalog, and writes TUF metadata into a directory that is then
// served as-is. docs/catalog-keys.md is the runbook.
//
// By the maintainer (root keys: a YubiKey, an encrypted key file, a paper
// backup):
//
//	hobkeep-publish keygen [-encrypt] KEYFILE
//	hobkeep-publish pubkey [-attest DIR] KEY OUT.pub
//	hobkeep-publish init-root -dir SITE -root-key K1 -root-key K2 [-root-pub P3] [-threshold N] \
//	    -targets-pub P -snapshot-pub P -timestamp-pub P
//	hobkeep-publish next-root -dir SITE -root-key K1 -root-key K2 [-remove KEYID] [-add-pub P] [-threshold N] \
//	    [-targets-pub P] [-snapshot-pub P] [-timestamp-pub P]
//
// In CI (hobkeep/data, plain keys from environment secrets):
//
//	hobkeep-publish add-root -dir SITE N.root.json...
//	hobkeep-publish sign-targets -dir SITE -catalog catalog.json -targets-key K -out signed/
//	hobkeep-publish release -dir SITE -staged signed/ -snapshot-key K -timestamp-key K
//	hobkeep-publish refresh -dir SITE -timestamp-key K [-snapshot-key K]
//
// SITE is a checkout of the published repository (the pages branch).
// A private key K is a key file, or yubikey:SLOT (yubikey:9c) for a key
// on a YubiKey, in a binary built with -tags yubikey. Passphrases and
// PINs are read from the terminal, never from flags or the environment.
// Public keys (-*-pub) are .pub files, as keygen and pubkey write them.
package main

import (
	"bytes"
	"crypto"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

const yubikeyPrefix = "yubikey:"

// loadSigner opens a private key: yubikey:SLOT, or a key file (asking
// for its passphrase if it is encrypted, and only if interactive is set).
// close releases a YubiKey.
func loadSigner(ref string, interactive bool) (s crypto.Signer, closeFn func(), err error) {
	if slot, ok := strings.CutPrefix(ref, yubikeyPrefix); ok {
		return openYubiKey(slot)
	}
	var pass tufrepo.Passphrase
	if interactive {
		pass = askFor(ref)
	}
	k, err := tufrepo.LoadKey(ref, pass)
	if err != nil {
		return nil, nil, err
	}
	return k, func() {}, nil
}

func describe(pub crypto.PublicKey) string {
	id, err := tufrepo.KeyID(pub)
	if err != nil {
		return "invalid key: " + err.Error()
	}
	return tufrepo.KeyType(pub) + " " + id
}

func writeNew(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 G304 G703 -- a public file, at the path the maintainer named
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hobkeep-publish keygen|pubkey|init-root|next-root|add-root|sign-targets|release|refresh ...")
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
		b, err := tufrepo.MarshalPublicKey(pub)
		if err != nil {
			return err
		}
		fmt.Println(filepath.Base(path)+":", describe(pub))
		return os.WriteFile(path+".pub", b, 0o644) // #nosec G306 G703 -- a public key, at the path the maintainer named

	case "pubkey":
		// Proves a key is usable (an encrypted file's passphrase works, a
		// YubiKey's key was made on the device) and writes its public key.
		attest := fs.String("attest", "", "for a YubiKey: directory for its attestation certificates")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: hobkeep-publish pubkey [-attest DIR] KEY OUT.pub")
		}
		ref, out := fs.Arg(0), fs.Arg(1)
		var pub crypto.PublicKey
		if slot, ok := strings.CutPrefix(ref, yubikeyPrefix); ok {
			p, err := yubikeyPublic(slot, *attest)
			if err != nil {
				return err
			}
			pub = p
		} else {
			if *attest != "" {
				return errors.New("-attest is for a YubiKey")
			}
			k, err := tufrepo.LoadKey(ref, askFor(ref))
			if err != nil {
				return err
			}
			pub = k.Public()
		}
		b, err := tufrepo.MarshalPublicKey(pub)
		if err != nil {
			return err
		}
		if err := writeNew(out, b); err != nil {
			return err
		}
		fmt.Println(filepath.Base(out)+":", describe(pub))
		return nil

	case "init-root":
		var signers, pubs list
		fs.Var(&signers, "root-key", "root private key that signs this root (repeat)")
		fs.Var(&pubs, "root-pub", "root public key that does not sign this time, such as a paper backup (repeat)")
		threshold := fs.Int("threshold", 0, "root keys needed to sign a root (default: all of them)")
		tp := fs.String("targets-pub", "", "targets public key")
		sp := fs.String("snapshot-pub", "", "snapshot public key")
		ts := fs.String("timestamp-pub", "", "timestamp public key")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if len(pubs) > 0 && *threshold == 0 {
			return errors.New("with -root-pub, give -threshold: how many root keys must sign a root")
		}
		k := tufrepo.RootKeys{Threshold: *threshold}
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
		var lines []string
		for _, p := range signers {
			s, closeFn, err := loadSigner(p, true)
			if err != nil {
				return err
			}
			defer closeFn()
			k.Signers = append(k.Signers, s)
			k.Root = append(k.Root, s.Public())
			lines = append(lines, "  root       "+describe(s.Public())+"  signs now ("+p+")")
		}
		for _, p := range pubs {
			pub, err := loadPub(p)
			if err != nil {
				return err
			}
			k.Root = append(k.Root, pub)
			lines = append(lines, "  root       "+describe(pub)+"  does not sign now ("+p+")")
		}
		if err := k.Check(); err != nil {
			return err
		}
		t := *threshold
		if t == 0 {
			t = len(k.Root)
		}
		fmt.Printf("New root, version 1, expires %s; %d of %d root keys must sign a root.\n",
			time.Now().Add(tufrepo.RootExpiry).UTC().Format(time.DateOnly), t, len(k.Root))
		for _, l := range lines {
			fmt.Println(l)
		}
		fmt.Println("  targets    " + describe(k.Targets))
		fmt.Println("  snapshot   " + describe(k.Snapshot))
		fmt.Println("  timestamp  " + describe(k.Timestamp))
		if err := tufrepo.InitRoot(need(*dir), k, time.Now()); err != nil {
			return err
		}
		fmt.Println("Wrote and verified", filepath.Join(*dir, "metadata", "1.root.json"))
		return nil

	case "next-root":
		// The yearly renewal (no change but the expiry), and every key
		// change: a lost YubiKey, a retired key file, a new role key.
		var signers, adds, removes list
		fs.Var(&signers, "root-key", "private key that signs (repeat): the threshold of the current root's keys and of the new root's")
		fs.Var(&adds, "add-pub", "public key to add as a root key (repeat)")
		fs.Var(&removes, "remove", "key ID of a root key to drop (repeat)")
		threshold := fs.Int("threshold", 0, "new root threshold (default: keep the current one)")
		tp := fs.String("targets-pub", "", "new targets public key (default: keep)")
		sp := fs.String("snapshot-pub", "", "new snapshot public key (default: keep)")
		ts := fs.String("timestamp-pub", "", "new timestamp public key (default: keep)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		c := tufrepo.RootChange{Remove: removes, Threshold: *threshold}
		for _, p := range adds {
			pub, err := loadPub(p)
			if err != nil {
				return err
			}
			c.Add = append(c.Add, pub)
		}
		for _, r := range []struct {
			path string
			dst  *crypto.PublicKey
		}{{*tp, &c.Targets}, {*sp, &c.Snapshot}, {*ts, &c.Timestamp}} {
			if r.path == "" {
				continue
			}
			pub, err := loadPub(r.path)
			if err != nil {
				return err
			}
			*r.dst = pub
		}
		plan, old, err := c.Plan(need(*dir))
		if err != nil {
			return err
		}
		fmt.Printf("Root version %d -> %d, expires %s; %d of %d root keys must sign a root (was %d).\n",
			old.Signed.Version, old.Signed.Version+1, time.Now().Add(tufrepo.RootExpiry).UTC().Format(time.DateOnly),
			plan.Threshold, len(plan.Root), old.Signed.Roles["root"].Threshold)
		for _, pub := range plan.Root {
			fmt.Println("  root       " + describe(pub))
		}
		for _, id := range removes {
			fmt.Println("  removed    " + id)
		}
		fmt.Println("  targets    " + describe(plan.Targets))
		fmt.Println("  snapshot   " + describe(plan.Snapshot))
		fmt.Println("  timestamp  " + describe(plan.Timestamp))
		for _, p := range signers {
			s, closeFn, err := loadSigner(p, true)
			if err != nil {
				return err
			}
			defer closeFn()
			c.Signers = append(c.Signers, s)
		}
		v, err := tufrepo.NextRoot(*dir, c, time.Now())
		if err != nil {
			return err
		}
		fmt.Printf("Wrote and verified %s\n", filepath.Join(*dir, "metadata", strconv.FormatInt(v, 10)+".root.json"))
		return nil

	case "add-root":
		// CI: publish roots signed on the maintainer's machine, checking
		// the chain. Already published identical roots are skipped.
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		for _, p := range fs.Args() {
			b, err := os.ReadFile(p) // #nosec G304 G703 -- the root file the workflow named
			if err != nil {
				return err
			}
			v, err := tufrepo.AddRoot(need(*dir), b, time.Now())
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			fmt.Printf("%s: root version %d published or already there\n", p, v)
		}
		return nil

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
		k, closeFn, err := loadSigner(*tk, true)
		if err != nil {
			return err
		}
		defer closeFn()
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
		sk := fs.String("snapshot-key", "", "snapshot private key, to renew the snapshot when it is due")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		var k tufrepo.SigningKeys
		var err error
		if k.Timestamp, err = tufrepo.LoadKey(*xk, nil); err != nil {
			return err
		}
		if *sk != "" {
			if k.Snapshot, err = tufrepo.LoadKey(*sk, nil); err != nil {
				return err
			}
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

func loadPub(path string) (crypto.PublicKey, error) {
	if path == "" {
		return nil, errors.New("a public key flag (-*-pub) is missing")
	}
	b, err := os.ReadFile(path) // #nosec G304 G703 -- the key path the maintainer named
	if err != nil {
		return nil, err
	}
	k, err := tufrepo.ParsePublicKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// parseSlot accepts the PIV slots a signing key can be in, as ykman
// names them: 9a, 9c (the default for signing), 9d, 9e.
func parseSlot(s string) (uint32, error) {
	v, err := strconv.ParseUint(strings.ToLower(s), 16, 8)
	if err != nil || (v != 0x9a && v != 0x9c && v != 0x9d && v != 0x9e) {
		return 0, fmt.Errorf("YubiKey slot %q: use 9c (or 9a, 9d, 9e)", s)
	}
	return uint32(v), nil
}
