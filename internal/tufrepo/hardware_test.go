package tufrepo

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// opaque hides a key's concrete type, the way a YubiKey's key is only a
// crypto.Signer: the adapter must not rely on *ecdsa.PrivateKey or
// ed25519.PrivateKey.
type opaque struct{ s crypto.Signer }

func (o opaque) Public() crypto.PublicKey { return o.s.Public() }
func (o opaque) Sign(r io.Reader, d []byte, op crypto.SignerOpts) ([]byte, error) {
	return o.s.Sign(r, d, op)
}

func p256(t *testing.T) crypto.Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return opaque{k}
}

func ed(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The planned root: a YubiKey (ECDSA P-256 on firmware before 5.7, or
// Ed25519), a key file and a paper key that does not sign; 2 of 3.
func TestTwoOfThreeRootWithHardwareKeys(t *testing.T) {
	for _, hw := range []struct {
		name string
		key  func(*testing.T) crypto.Signer
	}{
		{"ecdsa-p256", p256},
		{"ed25519", func(t *testing.T) crypto.Signer { return opaque{ed(t)} }},
	} {
		t.Run(hw.name, func(t *testing.T) {
			k := newKeys(t)
			yubikey, file, paper := hw.key(t), k.root1, k.root2
			dir := t.TempDir()
			rk := RootKeys{
				Root:      []crypto.PublicKey{yubikey.Public(), file.Public(), paper.Public()},
				Threshold: 2,
				Signers:   []crypto.Signer{yubikey, file},
				Targets:   k.targets.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
			}
			if err := InitRoot(dir, rk, t0); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "metadata", "1.root.json"))
			if err != nil {
				t.Fatal(err)
			}
			var root struct {
				Signatures []json.RawMessage `json:"signatures"`
				Signed     struct {
					Roles map[string]struct {
						KeyIDs    []string `json:"keyids"`
						Threshold int      `json:"threshold"`
					} `json:"roles"`
				} `json:"signed"`
			}
			if err := json.Unmarshal(b, &root); err != nil {
				t.Fatal(err)
			}
			if r := root.Signed.Roles["root"]; r.Threshold != 2 || len(r.KeyIDs) != 3 || len(root.Signatures) != 2 {
				t.Fatalf("root role %+v with %d signatures", r, len(root.Signatures))
			}
			if err := Publish(dir, builtinCatalog(t), k.signing(), t0); err != nil {
				t.Fatal(err)
			}
			if _, err := check(t, dir, t.TempDir(), t0.Add(time.Hour)); err != nil {
				t.Fatalf("the client refused a root signed by a %s hardware key: %v", hw.name, err)
			}
		})
	}
}

// A hardware key may also hold the targets role.
func TestECDSATargetsKey(t *testing.T) {
	k := newKeys(t)
	tk := p256(t)
	dir := t.TempDir()
	if err := InitRoot(dir, RootKeys{
		Root: []crypto.PublicKey{k.root1.Public()}, Signers: []crypto.Signer{k.root1},
		Targets: tk.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
	}, t0); err != nil {
		t.Fatal(err)
	}
	sk := k.signing()
	sk.Targets = tk
	if err := Publish(dir, builtinCatalog(t), sk, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := check(t, dir, t.TempDir(), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestRootKeysCheck(t *testing.T) {
	k := newKeys(t)
	paper := ed(t)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	good := func() RootKeys {
		return RootKeys{
			Root:      []crypto.PublicKey{k.root1.Public(), k.root2.Public(), paper.Public()},
			Threshold: 2,
			Signers:   []crypto.Signer{k.root1, k.root2},
			Targets:   k.targets.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
		}
	}
	if err := good().Check(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		edit func(*RootKeys)
		want string
	}{
		"below threshold":    {func(r *RootKeys) { r.Signers = r.Signers[:1] }, "threshold is 2"},
		"same signer twice":  {func(r *RootKeys) { r.Signers[1] = k.root1 }, "given twice"},
		"outside signer":     {func(r *RootKeys) { r.Signers[1] = k.snapshot }, "not one of the root keys"},
		"default threshold":  {func(r *RootKeys) { r.Threshold = 0 }, "threshold is 3"},
		"threshold too high": {func(r *RootKeys) { r.Threshold = 4 }, "threshold 4"},
		"duplicate root key": {func(r *RootKeys) { r.Root[2] = k.root1.Public() }, "same key"},
		"root key reused":    {func(r *RootKeys) { r.Targets = paper.Public() }, "same key"},
		"role key reused":    {func(r *RootKeys) { r.Timestamp = r.Snapshot }, "same key"},
		"missing role key":   {func(r *RootKeys) { r.Snapshot = nil }, "missing public key"},
		"P-384":              {func(r *RootKeys) { r.Root[2] = p384.Public() }, "only P-256"},
		"no root keys":       {func(r *RootKeys) { r.Root = nil }, "at least one"},
	} {
		r := good()
		c.edit(&r)
		if err := r.Check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
		if err := InitRoot(t.TempDir(), r, t0); err == nil {
			t.Errorf("%s: InitRoot accepted it", name)
		}
	}
}

func TestPublicKeyPEM(t *testing.T) {
	for _, s := range []crypto.Signer{ed(t), p256(t)} {
		b, err := MarshalPublicKey(s.Public())
		if err != nil {
			t.Fatal(err)
		}
		pub, err := ParsePublicKey(b)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := KeyID(s.Public())
		c, _ := KeyID(pub)
		if a == "" || a != c {
			t.Fatalf("key ID changed through PEM: %q %q", a, c)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if _, err := MarshalPublicKey(p384.Public()); err == nil {
		t.Fatal("a P-384 key was written")
	}
}
