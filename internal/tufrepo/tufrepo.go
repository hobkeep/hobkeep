// Package tufrepo publishes the signed catalog: it writes the TUF
// repository that internal/bundle reads (metadata/ and targets/, with
// consistent snapshots, so every file a client fetches is immutable).
//
// Keys are Ed25519 or ECDSA P-256 (signer.go), held in PKCS#8 PEM files
// or on a YubiKey: anything that is a crypto.Signer. docs/catalog-keys.md
// says where each role's key lives. Nothing here talks to the network.
package tufrepo

import (
	"crypto"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"

	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
)

// Expiry of each role, as docs/signed-catalog.md sets them.
var (
	RootExpiry      = 365 * 24 * time.Hour
	TargetsExpiry   = 90 * 24 * time.Hour
	SnapshotExpiry  = 30 * 24 * time.Hour
	TimestampExpiry = 7 * 24 * time.Hour
)

type signable interface {
	Sign(signature.Signer) (*metadata.Signature, error)
	ClearSignatures()
	ToBytes(bool) ([]byte, error)
}

func sign(m signable, keys ...crypto.Signer) error {
	m.ClearSignatures()
	for _, k := range keys {
		s, err := newSigner(k)
		if err != nil {
			return err
		}
		if _, err := m.Sign(s); err != nil {
			return err
		}
	}
	return nil
}

func write(path string, m signable) error {
	b, err := m.ToBytes(true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644) // #nosec G306 -- public metadata
}

// RootKeys are the keys a new root names.
//
// Root lists every root key's public key, including keys that do not sign
// this time (a paper backup). Threshold is how many of them must sign a
// root; 0 means all of them. Signers sign this root: at least Threshold
// of them, each one of Root. Targets, Snapshot and Timestamp are public
// keys. No key may serve two roles.
type RootKeys struct {
	Root      []crypto.PublicKey
	Threshold int
	Signers   []crypto.Signer

	Targets   crypto.PublicKey
	Snapshot  crypto.PublicKey
	Timestamp crypto.PublicKey
}

// threshold returns the effective root threshold.
func (k RootKeys) threshold() int {
	if k.Threshold == 0 {
		return len(k.Root)
	}
	return k.Threshold
}

// Check refuses a key set that would make a weak or unusable root: no
// root key, a threshold out of range, a key used twice (as two root keys
// or in two roles), a signer that is not a root key, too few signers, or
// a key of a type the repository does not accept.
func (k RootKeys) Check() error {
	seen, err := k.checkKeys()
	if err != nil {
		return err
	}
	signed := map[string]bool{}
	for _, s := range k.Signers {
		if s == nil {
			return errors.New("missing signer")
		}
		id, err := KeyID(s.Public())
		if err != nil {
			return err
		}
		if !strings.HasPrefix(seen[id], "root key ") {
			return fmt.Errorf("signing key %s is not one of the root keys", id)
		}
		if signed[id] {
			return fmt.Errorf("signing key %s given twice", id)
		}
		signed[id] = true
	}
	if t := k.threshold(); len(signed) < t {
		return fmt.Errorf("%d root key(s) sign, the threshold is %d", len(signed), t)
	}
	return nil
}

// checkKeys checks everything but the signers, and returns what each key
// ID is used for.
func (k RootKeys) checkKeys() (map[string]string, error) {
	if len(k.Root) == 0 {
		return nil, errors.New("at least one root key is needed")
	}
	t := k.threshold()
	if t < 1 || t > len(k.Root) {
		return nil, fmt.Errorf("root threshold %d with %d root keys", t, len(k.Root))
	}
	seen := map[string]string{}
	use := func(pub crypto.PublicKey, what string) error {
		id, err := KeyID(pub)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if prev, ok := seen[id]; ok {
			return fmt.Errorf("%s is the same key as %s: every key has one role", what, prev)
		}
		seen[id] = what
		return nil
	}
	for i, pub := range k.Root {
		if err := use(pub, fmt.Sprintf("root key %d", i+1)); err != nil {
			return nil, err
		}
	}
	for _, r := range []struct {
		role string
		pub  crypto.PublicKey
	}{{metadata.TARGETS, k.Targets}, {metadata.SNAPSHOT, k.Snapshot}, {metadata.TIMESTAMP, k.Timestamp}} {
		if err := use(r.pub, r.role); err != nil {
			return nil, err
		}
	}
	return seen, nil
}

// InitRoot writes metadata/1.root.json under dir, signed by k.Signers,
// and checks the result against its own threshold before writing it.
func InitRoot(dir string, k RootKeys, now time.Time) error {
	if err := k.Check(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "metadata", "1.root.json")); err == nil {
		return errors.New("this repository already has a root")
	}
	root := metadata.Root(now.Add(RootExpiry).UTC().Truncate(time.Second))
	root.Signed.ConsistentSnapshot = true
	for _, pub := range k.Root {
		if err := addKey(root, pub, metadata.ROOT); err != nil {
			return err
		}
	}
	root.Signed.Roles[metadata.ROOT].Threshold = k.threshold()
	for role, pub := range map[string]crypto.PublicKey{
		metadata.TARGETS: k.Targets, metadata.SNAPSHOT: k.Snapshot, metadata.TIMESTAMP: k.Timestamp,
	} {
		if err := addKey(root, pub, role); err != nil {
			return err
		}
	}
	if err := sign(root, k.Signers...); err != nil {
		return err
	}
	// The client checks the first root against itself; so do we, so a
	// signer that produced a bad signature (a hardware fault, a wrong
	// scheme) is caught here and not by every client.
	if err := root.VerifyDelegate(metadata.ROOT, root); err != nil {
		return fmt.Errorf("the new root does not verify: %w", err)
	}
	return write(filepath.Join(dir, "metadata", "1.root.json"), root)
}

func addKey(root *metadata.Metadata[metadata.RootType], pub crypto.PublicKey, role string) error {
	k, err := metadata.KeyFromPublicKey(pub)
	if err != nil {
		return err
	}
	return root.Signed.AddKey(k, role)
}

// SigningKeys sign a publish.
type SigningKeys struct {
	Targets, Snapshot, Timestamp crypto.Signer
}

var versionedRE = regexp.MustCompile(`^([0-9]+)\.(root|targets|snapshot)\.json$`)

// latest returns the highest version of role in dir/metadata, or 0.
func latest(dir, role string) (int64, error) {
	ents, err := os.ReadDir(filepath.Join(dir, "metadata"))
	if err != nil {
		return 0, err
	}
	var max int64
	for _, e := range ents {
		m := versionedRE.FindStringSubmatch(e.Name())
		if m == nil || m[2] != role {
			continue
		}
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil && v > max {
			max = v
		}
	}
	return max, nil
}

func readTimestamp(dir string) (*metadata.Metadata[metadata.TimestampType], error) {
	b, err := os.ReadFile(filepath.Join(dir, "metadata", "timestamp.json")) // #nosec G304 -- the repository being published
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return metadata.Timestamp().FromBytes(b)
}

func checkCatalog(cat []byte) error {
	if len(cat) > bundle.MaxCatalogBytes {
		return fmt.Errorf("catalog is %d bytes, over the %d the client accepts", len(cat), bundle.MaxCatalogBytes)
	}
	if _, err := catalog.Parse(cat); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	return nil
}

// SignTargets checks the catalog with the client's own strict parser and
// returns the next targets metadata (version one above the newest in dir)
// naming it, signed with the targets key, which must be the key the
// newest root names for targets. Nothing is written to dir.
func SignTargets(dir string, cat []byte, key crypto.Signer, now time.Time) ([]byte, error) {
	if err := checkCatalog(cat); err != nil {
		return nil, err
	}
	root, err := latestRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("%w; run init-root first", err)
	}
	tv, err := latest(dir, metadata.TARGETS)
	if err != nil {
		return nil, err
	}
	targets := metadata.Targets(now.UTC().Truncate(time.Second).Add(TargetsExpiry))
	targets.Signed.Version = tv + 1
	tf, err := metadata.TargetFile().FromBytes(bundle.TargetCatalog, cat, "sha256")
	if err != nil {
		return nil, err
	}
	targets.Signed.Targets[bundle.TargetCatalog] = tf
	if err := sign(targets, key); err != nil {
		return nil, err
	}
	if err := root.VerifyDelegate(metadata.TARGETS, targets); err != nil {
		return nil, fmt.Errorf("this is not the targets key the root names: %w", err)
	}
	return targets.ToBytes(true)
}

func latestRoot(dir string) (*metadata.Metadata[metadata.RootType], error) {
	rv, err := latest(dir, metadata.ROOT)
	if err != nil || rv == 0 {
		return nil, fmt.Errorf("no root in %s/metadata", dir)
	}
	b, err := os.ReadFile(filepath.Join(dir, "metadata", fmt.Sprintf("%d.root.json", rv))) // #nosec G304 -- the repository being published
	if err != nil {
		return nil, err
	}
	return metadata.Root().FromBytes(b)
}

// Release is the online step: it takes targets metadata signed by the
// targets key (sign-targets, run apart from this step) and the catalog it names, and publishes them with a new snapshot and
// timestamp. Before writing anything it checks that the targets are
// signed by the threshold of targets keys the newest root names, are the
// next version, have not expired, and name exactly this catalog, and that
// the catalog passes the client's parser. The targets bytes are written
// as given, so the targets key's signature is what clients verify.
func Release(dir string, signedTargets, cat []byte, k SigningKeys, now time.Time) error {
	now = now.UTC().Truncate(time.Second)
	root, err := latestRoot(dir)
	if err != nil {
		return err
	}
	targets, err := metadata.Targets().FromBytes(signedTargets)
	if err != nil {
		return fmt.Errorf("targets: %w", err)
	}
	if err := root.VerifyDelegate(metadata.TARGETS, targets); err != nil {
		return fmt.Errorf("targets are not signed by the targets key(s) the root names: %w", err)
	}
	tv, err := latest(dir, metadata.TARGETS)
	if err != nil {
		return err
	}
	if targets.Signed.Version != tv+1 {
		return fmt.Errorf("targets version %d, want %d (one above the published %d)", targets.Signed.Version, tv+1, tv)
	}
	if !targets.Signed.Expires.After(now) {
		return fmt.Errorf("targets expired on %s", targets.Signed.Expires)
	}
	if len(targets.Signed.Targets) != 1 || targets.Signed.Targets[bundle.TargetCatalog] == nil {
		return fmt.Errorf("targets must name %s and nothing else", bundle.TargetCatalog)
	}
	if err := targets.Signed.Targets[bundle.TargetCatalog].VerifyLengthHashes(cat); err != nil {
		return fmt.Errorf("the catalog is not the one the targets name: %w", err)
	}
	if err := checkCatalog(cat); err != nil {
		return err
	}

	sum := sha256.Sum256(cat)
	tpath := filepath.Join(dir, "targets", hex.EncodeToString(sum[:])+"."+bundle.TargetCatalog)
	if err := os.MkdirAll(filepath.Dir(tpath), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(tpath, cat, 0o644); err != nil { // #nosec G306 -- public target
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata", fmt.Sprintf("%d.targets.json", targets.Signed.Version)), signedTargets, 0o644); err != nil { // #nosec G306 -- public metadata
		return err
	}
	return snapshotAndTimestamp(dir, targets.Signed.Version, k, now)
}

// Publish signs and releases in one go, for tests and for a repository
// whose targets key is online.
func Publish(dir string, cat []byte, k SigningKeys, now time.Time) error {
	t, err := SignTargets(dir, cat, k.Targets, now)
	if err != nil {
		return err
	}
	return Release(dir, t, cat, k, now)
}

func snapshotAndTimestamp(dir string, targetsVersion int64, k SigningKeys, now time.Time) error {
	sv, err := latest(dir, metadata.SNAPSHOT)
	if err != nil {
		return err
	}
	snap := metadata.Snapshot(now.Add(SnapshotExpiry))
	snap.Signed.Version = sv + 1
	snap.Signed.Meta["targets.json"] = metadata.MetaFile(targetsVersion)
	if err := sign(snap, k.Snapshot); err != nil {
		return err
	}
	if err := write(filepath.Join(dir, "metadata", fmt.Sprintf("%d.snapshot.json", snap.Signed.Version)), snap); err != nil {
		return err
	}
	return timestamp(dir, snap.Signed.Version, k.Timestamp, now)
}

func timestamp(dir string, snapshotVersion int64, key crypto.Signer, now time.Time) error {
	old, err := readTimestamp(dir)
	if err != nil {
		return err
	}
	ts := metadata.Timestamp(now.Add(TimestampExpiry))
	ts.Signed.Version = 1
	if old != nil {
		ts.Signed.Version = old.Signed.Version + 1
	}
	ts.Signed.Meta["snapshot.json"] = metadata.MetaFile(snapshotVersion)
	if err := sign(ts, key); err != nil {
		return err
	}
	return write(filepath.Join(dir, "metadata", "timestamp.json"), ts)
}

// SnapshotRenewal is how long before it expires the daily refresh renews
// the snapshot. The signing workflow runs monthly and waits for approval;
// without this the snapshot, at 30 days, would lapse between two runs.
const SnapshotRenewal = 14 * 24 * time.Hour

// Refresh is the scheduled job's step: it re-signs the timestamp with a new
// expiry, so a quiet catalog does not look frozen, and renews the snapshot
// when it expires within SnapshotRenewal. The snapshot key may be nil; the
// timestamp is still refreshed, and an error says that the snapshot needs
// it. The new snapshot names the same targets: only the online keys sign.
func Refresh(dir string, k SigningKeys, now time.Time) error {
	now = now.UTC().Truncate(time.Second)
	old, err := readTimestamp(dir)
	if err != nil {
		return err
	}
	if old == nil {
		return errors.New("nothing published yet")
	}
	sv := old.Signed.Meta["snapshot.json"].Version
	b, err := os.ReadFile(filepath.Join(dir, "metadata", fmt.Sprintf("%d.snapshot.json", sv))) // #nosec G304 -- the repository being published
	if err != nil {
		return err
	}
	snap, err := metadata.Snapshot().FromBytes(b)
	if err != nil {
		return fmt.Errorf("snapshot %d: %w", sv, err)
	}
	if snap.Signed.Expires.After(now.Add(SnapshotRenewal)) {
		return timestamp(dir, sv, k.Timestamp, now)
	}
	if k.Snapshot == nil {
		if err := timestamp(dir, sv, k.Timestamp, now); err != nil {
			return err
		}
		return fmt.Errorf("the snapshot expires on %s and renewing it needs the snapshot key", snap.Signed.Expires.Format(time.DateOnly))
	}
	return snapshotAndTimestamp(dir, snap.Signed.Meta["targets.json"].Version, k, now)
}
