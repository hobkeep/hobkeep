// Package tufrepo publishes the signed catalog: it writes the TUF
// repository that internal/bundle reads (metadata/ and targets/, with
// consistent snapshots, so every file a client fetches is immutable).
//
// Keys are Ed25519, in PKCS#8 PEM files. The root keys stay offline; the
// targets, snapshot and timestamp keys are CI secrets. Nothing here talks
// to the network.
package tufrepo

import (
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// GenerateKey writes a new Ed25519 private key to path (0600, never
// overwriting) and returns its public key.
func GenerateKey(path string) (ed25519.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- operator-chosen output path
	if err != nil {
		return nil, err
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return pub, f.Close()
}

// LoadKey reads an Ed25519 private key written by GenerateKey.
func LoadKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-chosen key path
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s: not a PEM private key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an Ed25519 key", path)
	}
	return ek, nil
}

type signable interface {
	Sign(signature.Signer) (*metadata.Signature, error)
	ClearSignatures()
	ToBytes(bool) ([]byte, error)
}

func sign(m signable, keys ...ed25519.PrivateKey) error {
	m.ClearSignatures()
	for _, k := range keys {
		s, err := signature.LoadSigner(k, crypto.Hash(0))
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

// RootKeys are the keys a new root names: Root holds the root keys (all
// required: the threshold is len(Root)); the rest are public keys.
type RootKeys struct {
	Root      []ed25519.PrivateKey
	Targets   ed25519.PublicKey
	Snapshot  ed25519.PublicKey
	Timestamp ed25519.PublicKey
}

// InitRoot writes metadata/1.root.json under dir, signed by every root key.
func InitRoot(dir string, k RootKeys, now time.Time) error {
	if len(k.Root) == 0 {
		return errors.New("at least one root key is needed")
	}
	if _, err := os.Stat(filepath.Join(dir, "metadata", "1.root.json")); err == nil {
		return errors.New("this repository already has a root")
	}
	root := metadata.Root(now.Add(RootExpiry).UTC().Truncate(time.Second))
	root.Signed.ConsistentSnapshot = true
	for _, rk := range k.Root {
		if err := addKey(root, rk.Public(), metadata.ROOT); err != nil {
			return err
		}
	}
	root.Signed.Roles[metadata.ROOT].Threshold = len(k.Root)
	for role, pub := range map[string]ed25519.PublicKey{
		metadata.TARGETS: k.Targets, metadata.SNAPSHOT: k.Snapshot, metadata.TIMESTAMP: k.Timestamp,
	} {
		if len(pub) != ed25519.PublicKeySize {
			return fmt.Errorf("%s: missing public key", role)
		}
		if err := addKey(root, pub, role); err != nil {
			return err
		}
	}
	if err := sign(root, k.Root...); err != nil {
		return err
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
	Targets, Snapshot, Timestamp ed25519.PrivateKey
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

// Publish adds a new catalog: it checks it with the client's own strict
// parser, writes targets/<sha256>.catalog.json, and signs the next
// targets, snapshot and timestamp versions.
func Publish(dir string, cat []byte, k SigningKeys, now time.Time) error {
	if len(cat) > bundle.MaxCatalogBytes {
		return fmt.Errorf("catalog is %d bytes, over the %d the client accepts", len(cat), bundle.MaxCatalogBytes)
	}
	if _, err := catalog.Parse(cat); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	if rv, err := latest(dir, metadata.ROOT); err != nil || rv == 0 {
		return fmt.Errorf("no root in %s/metadata; run init-root first", dir)
	}
	now = now.UTC().Truncate(time.Second)

	sum := sha256.Sum256(cat)
	tpath := filepath.Join(dir, "targets", hex.EncodeToString(sum[:])+"."+bundle.TargetCatalog)
	if err := os.MkdirAll(filepath.Dir(tpath), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(tpath, cat, 0o644); err != nil { // #nosec G306 -- public target
		return err
	}

	tv, err := latest(dir, metadata.TARGETS)
	if err != nil {
		return err
	}
	targets := metadata.Targets(now.Add(TargetsExpiry))
	targets.Signed.Version = tv + 1
	tf, err := metadata.TargetFile().FromBytes(bundle.TargetCatalog, cat, "sha256")
	if err != nil {
		return err
	}
	targets.Signed.Targets[bundle.TargetCatalog] = tf
	if err := sign(targets, k.Targets); err != nil {
		return err
	}
	if err := write(filepath.Join(dir, "metadata", fmt.Sprintf("%d.targets.json", targets.Signed.Version)), targets); err != nil {
		return err
	}
	return snapshotAndTimestamp(dir, targets.Signed.Version, k, now)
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

func timestamp(dir string, snapshotVersion int64, key ed25519.PrivateKey, now time.Time) error {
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

// Refresh re-signs the timestamp with a new expiry, for the scheduled
// job, so a quiet catalog does not look frozen.
func Refresh(dir string, key ed25519.PrivateKey, now time.Time) error {
	old, err := readTimestamp(dir)
	if err != nil {
		return err
	}
	if old == nil {
		return errors.New("nothing published yet")
	}
	return timestamp(dir, old.Signed.Meta["snapshot.json"].Version, key, now.UTC().Truncate(time.Second))
}
