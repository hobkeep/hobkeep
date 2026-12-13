package tufrepo

import (
	"crypto"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// threeKeyRepo is the planned setup: YubiKey (P-256 here), key file,
// paper backup; 2 of 3; published once.
func threeKeyRepo(t *testing.T) (dir string, k keys, yubikey crypto.Signer, file, paper crypto.Signer) {
	t.Helper()
	k = newKeys(t)
	yubikey, file, paper = p256(t), k.root1, k.root2
	dir = t.TempDir()
	if err := InitRoot(dir, RootKeys{
		Root:      []crypto.PublicKey{yubikey.Public(), file.Public(), paper.Public()},
		Threshold: 2,
		Signers:   []crypto.Signer{yubikey, file},
		Targets:   k.targets.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
	}, t0); err != nil {
		t.Fatal(err)
	}
	if err := Publish(dir, builtinCatalog(t), k.signing(), t0); err != nil {
		t.Fatal(err)
	}
	return dir, k, yubikey, file, paper
}

func TestRenewRoot(t *testing.T) {
	dir, k, yubikey, file, _ := threeKeyRepo(t)
	state := t.TempDir()
	if _, err := check(t, dir, state, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(364 * 24 * time.Hour)
	v, err := NextRoot(dir, RootChange{Signers: []crypto.Signer{yubikey, file}}, later)
	if err != nil || v != 2 {
		t.Fatalf("renewal: v%d %v", v, err)
	}
	if err := Publish(dir, builtinCatalog(t), k.signing(), later); err != nil {
		t.Fatal(err)
	}
	// Past the first root's expiry, the client is fine: it followed v2.
	if _, err := check(t, dir, state, t0.Add(366*24*time.Hour)); err != nil {
		t.Fatalf("after renewal: %v", err)
	}
}

// The YubiKey is lost: the key file and the paper backup replace it.
func TestReplaceLostYubiKey(t *testing.T) {
	dir, k, lost, file, paper := threeKeyRepo(t)
	state := t.TempDir()
	if _, err := check(t, dir, state, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	lostID, _ := KeyID(lost.Public())
	replacement := p256(t)

	// One current key is not enough.
	if _, err := NextRoot(dir, RootChange{
		Remove: []string{lostID}, Add: []crypto.PublicKey{replacement.Public()},
		Signers: []crypto.Signer{file, replacement},
	}, t0.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "current root") {
		t.Fatalf("a root signed by one current key was written: %v", err)
	}
	// A stranger's key is refused outright.
	if _, err := NextRoot(dir, RootChange{Signers: []crypto.Signer{file, paper, k.snapshot}}, t0.Add(time.Hour)); err == nil ||
		!strings.Contains(err.Error(), "neither") {
		t.Fatalf("a non-root signer was accepted: %v", err)
	}
	// Removing a key that is not there is refused.
	if _, err := NextRoot(dir, RootChange{Remove: []string{"00"}, Signers: []crypto.Signer{file, paper}}, t0.Add(time.Hour)); err == nil {
		t.Fatal("removed an unknown key")
	}

	v, err := NextRoot(dir, RootChange{
		Remove: []string{lostID}, Add: []crypto.PublicKey{replacement.Public()},
		Signers: []crypto.Signer{file, paper},
	}, t0.Add(time.Hour))
	if err != nil || v != 2 {
		t.Fatalf("rotation: v%d %v", v, err)
	}
	if err := Publish(dir, builtinCatalog(t), k.signing(), t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := check(t, dir, state, t0.Add(3*time.Hour)); err != nil {
		t.Fatalf("client did not follow the rotation: %v", err)
	}

	// The lost key no longer counts: it and the file key cannot sign v3.
	if _, err := NextRoot(dir, RootChange{Signers: []crypto.Signer{lost, file}}, t0.Add(4*time.Hour)); err == nil {
		t.Fatal("the removed key still signs roots")
	}
	// The new YubiKey and the file key can.
	if _, err := NextRoot(dir, RootChange{Signers: []crypto.Signer{replacement, file}}, t0.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// A compromised targets key is replaced, and the old one stops working.
func TestRotateTargetsKey(t *testing.T) {
	dir, k, yubikey, file, _ := threeKeyRepo(t)
	nk := newKeys(t).targets
	if _, err := NextRoot(dir, RootChange{Targets: nk.Public(), Signers: []crypto.Signer{yubikey, file}}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := Publish(dir, builtinCatalog(t), k.signing(), t0.Add(2*time.Hour)); err == nil {
		t.Fatal("the replaced targets key still signs")
	}
	sk := k.signing()
	sk.Targets = nk
	if err := Publish(dir, builtinCatalog(t), sk, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := check(t, dir, t.TempDir(), t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// Roots signed on the maintainer's machine are published by CI through
// AddRoot, which checks the chain.
func TestAddRoot(t *testing.T) {
	src, k, yubikey, file, paper := threeKeyRepo(t)
	if _, err := NextRoot(src, RootChange{Signers: []crypto.Signer{yubikey, file}}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	read := func(v int) []byte {
		b, err := os.ReadFile(filepath.Join(src, "metadata", fmt.Sprintf("%d.root.json", v)))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dst := t.TempDir()
	if _, err := AddRoot(dst, read(2), t0); err == nil {
		t.Fatal("version 2 accepted with no version 1")
	}
	for _, v := range []int{1, 2, 2} {
		if got, err := AddRoot(dst, read(v), t0.Add(2*time.Hour)); err != nil || got != int64(v) {
			t.Fatalf("AddRoot v%d: %d %v", v, got, err)
		}
	}
	// A version 3 signed by one root key only.
	lone := t.TempDir()
	for _, v := range []int{1, 2} {
		if _, err := AddRoot(lone, read(v), t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NextRoot(lone, RootChange{Threshold: 1, Signers: []crypto.Signer{paper}}, t0); err == nil {
		t.Fatal("NextRoot accepted one signer under a 2-of-3 root")
	}
	// Forge one by hand: version 3 of a root naming only the paper key,
	// signed by it alone.
	forged := t.TempDir()
	if err := InitRoot(forged, RootKeys{
		Root: []crypto.PublicKey{paper.Public()}, Signers: []crypto.Signer{paper},
		Targets: k.targets.Public(), Snapshot: k.snapshot.Public(), Timestamp: k.timestamp.Public(),
	}, t0); err != nil {
		t.Fatal(err)
	}
	for range 2 { // versions 2 and 3
		if _, err := NextRoot(forged, RootChange{Signers: []crypto.Signer{paper}}, t0); err != nil {
			t.Fatal(err)
		}
	}
	b3, _ := os.ReadFile(filepath.Join(forged, "metadata", "3.root.json"))
	if _, err := AddRoot(lone, b3, t0); err == nil || !strings.Contains(err.Error(), "threshold of version 2") {
		t.Fatalf("a root signed by one key was published: %v", err)
	}
	// A different version 1 over a published one.
	b1, _ := os.ReadFile(filepath.Join(forged, "metadata", "1.root.json"))
	if _, err := AddRoot(lone, b1, t0); err == nil || !strings.Contains(err.Error(), "different") {
		t.Fatalf("a published root was replaced: %v", err)
	}
	// Expired.
	if _, err := AddRoot(t.TempDir(), read(1), t0.Add(2*RootExpiry)); err == nil {
		t.Fatal("an expired root was published")
	}
}
