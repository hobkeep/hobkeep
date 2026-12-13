package tufrepo

import (
	"crypto"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// RootChange describes the next root version. With nothing set but
// Signers it renews the root (a new expiry, the same keys), which is due
// every year.
type RootChange struct {
	Remove    []string           // key IDs of root keys to drop (lost, retired)
	Add       []crypto.PublicKey // new root keys
	Threshold int                // 0 keeps the current root threshold

	// A role key replaces that role's current key; nil keeps it.
	Targets, Snapshot, Timestamp crypto.PublicKey

	// Signers must include the threshold of the current root's keys and
	// the threshold of the new root's keys (TUF checks both), so a key
	// being added must sign too when the remaining old keys are not
	// enough on their own.
	Signers []crypto.Signer
}

// Plan returns the key set the next root will have, checked like a first
// root's, and the current root's version and threshold.
func (c RootChange) Plan(dir string) (RootKeys, *metadata.Metadata[metadata.RootType], error) {
	old, err := latestRoot(dir)
	if err != nil {
		return RootKeys{}, nil, err
	}
	pub := func(id string) (crypto.PublicKey, error) {
		k := old.Signed.Keys[id]
		if k == nil {
			return nil, fmt.Errorf("the current root names key %s without its value", id)
		}
		return k.ToPublicKey()
	}
	k := RootKeys{Threshold: c.Threshold, Signers: c.Signers}
	if k.Threshold == 0 {
		k.Threshold = old.Signed.Roles[metadata.ROOT].Threshold
	}
	drop := map[string]bool{}
	for _, id := range c.Remove {
		drop[id] = true
	}
	for _, id := range old.Signed.Roles[metadata.ROOT].KeyIDs {
		if drop[id] {
			delete(drop, id)
			continue
		}
		p, err := pub(id)
		if err != nil {
			return k, nil, err
		}
		k.Root = append(k.Root, p)
	}
	for id := range drop {
		return k, nil, fmt.Errorf("key %s is not a root key of the current root", id)
	}
	k.Root = append(k.Root, c.Add...)
	for _, r := range []struct {
		role string
		dst  *crypto.PublicKey
		new  crypto.PublicKey
	}{{metadata.TARGETS, &k.Targets, c.Targets}, {metadata.SNAPSHOT, &k.Snapshot, c.Snapshot}, {metadata.TIMESTAMP, &k.Timestamp, c.Timestamp}} {
		if r.new != nil {
			*r.dst = r.new
			continue
		}
		ids := old.Signed.Roles[r.role].KeyIDs
		if len(ids) != 1 {
			return k, nil, fmt.Errorf("the current root has %d %s keys; give the new one", len(ids), r.role)
		}
		p, err := pub(ids[0])
		if err != nil {
			return k, nil, err
		}
		*r.dst = p
	}
	if _, err := k.checkKeys(); err != nil {
		return k, nil, err
	}
	return k, old, nil
}

// NextRoot writes the next root version, metadata/N.root.json, and returns
// N. Before writing, it checks the new root the way a client following
// the chain will: signed by the threshold of the current root's keys and
// by the threshold of its own.
func NextRoot(dir string, c RootChange, now time.Time) (int64, error) {
	k, old, err := c.Plan(dir)
	if err != nil {
		return 0, err
	}
	if len(c.Signers) == 0 {
		return 0, errors.New("no signing keys given")
	}
	known := map[string]bool{}
	for _, id := range old.Signed.Roles[metadata.ROOT].KeyIDs {
		known[id] = true
	}
	for _, pub := range k.Root {
		id, _ := KeyID(pub)
		known[id] = true
	}
	for _, s := range c.Signers {
		id, err := KeyID(s.Public())
		if err != nil {
			return 0, err
		}
		if !known[id] {
			return 0, fmt.Errorf("signing key %s is a root key of neither the current nor the new root", id)
		}
	}
	next := metadata.Root(now.Add(RootExpiry).UTC().Truncate(time.Second))
	next.Signed.Version = old.Signed.Version + 1
	next.Signed.ConsistentSnapshot = old.Signed.ConsistentSnapshot
	for _, pub := range k.Root {
		if err := addKey(next, pub, metadata.ROOT); err != nil {
			return 0, err
		}
	}
	next.Signed.Roles[metadata.ROOT].Threshold = k.Threshold
	for role, pub := range map[string]crypto.PublicKey{
		metadata.TARGETS: k.Targets, metadata.SNAPSHOT: k.Snapshot, metadata.TIMESTAMP: k.Timestamp,
	} {
		if err := addKey(next, pub, role); err != nil {
			return 0, err
		}
	}
	if err := sign(next, c.Signers...); err != nil {
		return 0, err
	}
	if err := old.VerifyDelegate(metadata.ROOT, next); err != nil {
		return 0, fmt.Errorf("not signed by %d of the current root's keys: %w",
			old.Signed.Roles[metadata.ROOT].Threshold, err)
	}
	if err := next.VerifyDelegate(metadata.ROOT, next); err != nil {
		return 0, fmt.Errorf("not signed by %d of the new root's keys: %w", k.Threshold, err)
	}
	b, err := next.ToBytes(true)
	if err != nil {
		return 0, err
	}
	path := filepath.Join(dir, "metadata", fmt.Sprintf("%d.root.json", next.Signed.Version))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 G304 -- public metadata in the repository being published
	if err != nil {
		return 0, err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return 0, err
	}
	return next.Signed.Version, f.Close()
}

// AddRoot publishes a root version signed elsewhere (by init-root or
// next-root on the maintainer's machine, then merged into hobkeep/data's
// main): it must be version 1 of an empty repository and sign itself, or
// the next version, signed by the threshold of the current root and of
// its own. It is written byte for byte, so the signatures stay valid.
// The same root again is a no-op; a different root of a published
// version is refused.
func AddRoot(dir string, b []byte, now time.Time) (int64, error) {
	next, err := metadata.Root().FromBytes(b)
	if err != nil {
		return 0, fmt.Errorf("root: %w", err)
	}
	v := next.Signed.Version
	path := filepath.Join(dir, "metadata", fmt.Sprintf("%d.root.json", v))
	if have, err := os.ReadFile(path); err == nil { // #nosec G304 -- the repository being published
		if string(have) == string(b) {
			return v, nil
		}
		return 0, fmt.Errorf("a different version %d root is already published", v)
	}
	if next.Signed.IsExpired(now) {
		return 0, fmt.Errorf("root version %d expired on %s", v, next.Signed.Expires)
	}
	if err := checkRootKeys(next); err != nil {
		return 0, err
	}
	cur, err := latest(dir, metadata.ROOT)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if v != cur+1 {
		return 0, fmt.Errorf("root version %d, want %d", v, cur+1)
	}
	if cur > 0 {
		old, err := latestRoot(dir)
		if err != nil {
			return 0, err
		}
		if err := old.VerifyDelegate(metadata.ROOT, next); err != nil {
			return 0, fmt.Errorf("root version %d is not signed by the threshold of version %d: %w", v, cur, err)
		}
	}
	if err := next.VerifyDelegate(metadata.ROOT, next); err != nil {
		return 0, fmt.Errorf("root version %d is not signed by its own threshold: %w", v, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return 0, err
	}
	return v, os.WriteFile(path, b, 0o644) // #nosec G306 -- public metadata
}

// checkRootKeys applies the key rules of RootKeys.Check to a root made
// elsewhere: accepted key types only, one key per role, a single key for
// targets, snapshot and timestamp.
func checkRootKeys(r *metadata.Metadata[metadata.RootType]) error {
	pub := func(id string) (crypto.PublicKey, error) {
		k := r.Signed.Keys[id]
		if k == nil {
			return nil, fmt.Errorf("key %s is named but not given", id)
		}
		return k.ToPublicKey()
	}
	k := RootKeys{Threshold: r.Signed.Roles[metadata.ROOT].Threshold}
	for _, id := range r.Signed.Roles[metadata.ROOT].KeyIDs {
		p, err := pub(id)
		if err != nil {
			return err
		}
		k.Root = append(k.Root, p)
	}
	for _, x := range []struct {
		role string
		dst  *crypto.PublicKey
	}{{metadata.TARGETS, &k.Targets}, {metadata.SNAPSHOT, &k.Snapshot}, {metadata.TIMESTAMP, &k.Timestamp}} {
		ids := r.Signed.Roles[x.role].KeyIDs
		if len(ids) != 1 || r.Signed.Roles[x.role].Threshold != 1 {
			return fmt.Errorf("%s: want one key, threshold 1", x.role)
		}
		p, err := pub(ids[0])
		if err != nil {
			return err
		}
		*x.dst = p
	}
	_, err := k.checkKeys()
	return err
}
