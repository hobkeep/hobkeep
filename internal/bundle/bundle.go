// Package bundle keeps the model catalog up to date from a signed data
// bundle, verified with The Update Framework (go-tuf). TUF gives what a
// single signed file does not: protection against rollback, freeze and
// mix-and-match attacks, threshold signatures, and key rotation.
//
// The trusted root ships in the binary. A check refreshes the TUF
// metadata from one https host, downloads the catalog target, verifies its
// length and hash against the signed targets metadata, parses it strictly,
// and only then makes it the last good catalog. A failed check keeps the
// last good catalog; an expired one is used with a "stale" warning.
package bundle

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/theupdateframework/go-tuf/v2/metadata"
	"github.com/theupdateframework/go-tuf/v2/metadata/config"
	"github.com/theupdateframework/go-tuf/v2/metadata/updater"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/home"
)

// The trusted root and the repository URL ship in the binary. Until the
// root is published (keys are created in an offline ceremony), trustedRoot
// is empty and the built-in catalog is the only one.
var (
	//go:embed root.json
	trustedRoot []byte
	// RepositoryURL is the TUF repository: metadata at RepositoryURL/metadata,
	// targets at RepositoryURL/targets.
	RepositoryURL = "https://hobkeep.github.io/data"
)

// TargetCatalog is the catalog's target name.
const TargetCatalog = "catalog.json"

// MaxCatalogBytes caps the catalog target.
const MaxCatalogBytes = 4 << 20

// Configured reports whether this build ships a trusted root.
func Configured() bool { return len(bytes.TrimSpace(trustedRoot)) > 0 }

// ErrNotConfigured means this build has no trusted root.
var ErrNotConfigured = errors.New("no signed catalog is configured in this build")

// Options configure Check.
type Options struct {
	// Root is the trusted root.json; nil means the embedded one.
	Root []byte
	// URL is the repository; empty means RepositoryURL.
	URL string
	// Client overrides the HTTP client (tests). Its transport is wrapped
	// with the host check and the egress log.
	Client *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
}

func (o Options) root() []byte {
	if o.Root != nil {
		return o.Root
	}
	return bytes.TrimSpace(trustedRoot)
}

func (o Options) url() string {
	if o.URL != "" {
		return o.URL
	}
	return RepositoryURL
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Status is the state of the signed catalog, kept in status.json.
type Status struct {
	// Version is the version of the targets metadata of the last good
	// bundle; a lower one is refused.
	Version int64 `json:"version"`
	// Published is the catalog's own publication date.
	Published string `json:"published,omitempty"`
	// Expires is when the last good bundle's timestamp expires. Past it,
	// the catalog is stale: it is still used, with a warning.
	Expires   time.Time `json:"expires,omitzero"`
	LastCheck time.Time `json:"last_check,omitzero"`
	LastGood  time.Time `json:"last_good,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// Stale reports whether the last good bundle's timestamp has expired.
func (s Status) Stale(now time.Time) bool { return !s.Expires.IsZero() && now.After(s.Expires) }

// Paths under the hobkeep directory.
func dir(root string) string         { return filepath.Join(home.At(root).State, "bundle") }
func metaDir(root string) string     { return filepath.Join(dir(root), "metadata") }
func catalogPath(root string) string { return filepath.Join(dir(root), TargetCatalog) }
func statusPath(root string) string  { return filepath.Join(dir(root), "status.json") }

// ReadStatus returns the saved status; a missing file is a zero Status.
func ReadStatus(root string) (Status, error) {
	var s Status
	b, err := os.ReadFile(statusPath(root)) // #nosec G304 -- our own state dir
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("bundle status: %w", err)
	}
	return s, nil
}

func writeFile(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil { // #nosec G703 -- fixed names under our own state dir
		return err
	}
	return os.Rename(tmp, p)
}

func writeStatus(root string, s Status) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(statusPath(root), append(b, '\n'))
}

func ensureDirs(root string) error {
	for _, d := range []string{dir(root), metaDir(root)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := home.CheckPrivate(d); err != nil {
			return err
		}
	}
	return nil
}

// Check refreshes the signed catalog into the hobkeep directory at root.
// On any failure the last good catalog stays, and the error is recorded
// in the status.
func Check(ctx context.Context, root string, o Options) (Status, error) {
	st, err := ReadStatus(root)
	if err != nil {
		return st, err
	}
	if len(o.root()) == 0 {
		return st, ErrNotConfigured
	}
	if err := ensureDirs(root); err != nil {
		return st, err
	}
	logs := home.At(root).EgressLogs()
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return st, err
	}
	log, err := egress.OpenLog(logs, egress.SourceUpdater)
	if err != nil {
		return st, err
	}
	defer log.Close()

	st.LastCheck = o.now().UTC()
	next, err := refresh(ctx, root, o, log, st)
	if err != nil {
		st.LastError = err.Error()
		_ = writeStatus(root, st)
		return st, err
	}
	next.LastCheck = st.LastCheck
	next.LastGood = st.LastCheck
	if err := writeStatus(root, next); err != nil {
		return st, err
	}
	return next, nil
}

func refresh(ctx context.Context, root string, o Options, log *egress.Log, st Status) (Status, error) {
	base, err := url.Parse(o.url())
	if err != nil {
		return st, err
	}
	allow := []string{strings.ToLower(base.Hostname())}
	if err := download.CheckURL(base, allow); err != nil {
		return st, fmt.Errorf("bundle repository: %w", err)
	}

	// Trust the newest root this machine has verified, else the built-in
	// one. A local root that does not parse is ignored.
	trusted := o.root()
	if b, err := os.ReadFile(filepath.Join(metaDir(root), "root.json")); err == nil { // #nosec G304 -- our own state dir
		if _, err := metadata.Root().FromBytes(b); err == nil {
			trusted = b
		}
	}
	cfg, err := config.New(o.url()+"/metadata", trusted)
	if err != nil {
		return st, err
	}
	cfg.LocalMetadataDir = metaDir(root)
	cfg.LocalTargetsDir = dir(root)
	cfg.RemoteTargetsURL = o.url() + "/targets"
	cfg.PrefixTargetsWithHash = true
	cfg.DisableLocalCache = false
	if err := cfg.SetDefaultFetcherHTTPClient(client(o, allow, log)); err != nil {
		return st, err
	}
	up, err := updater.NewContext(ctx, cfg)
	if err != nil {
		return st, fmt.Errorf("bundle: trusted root: %w", err)
	}
	up.UnsafeSetRefTime(o.now())
	if err := up.RefreshContext(ctx); err != nil {
		var exp *metadata.ErrExpiredMetadata
		if errors.As(err, &exp) {
			return st, fmt.Errorf("bundle: the repository's metadata has expired (%w); keeping the last good catalog", err)
		}
		return st, fmt.Errorf("bundle: %w", err)
	}
	set := up.GetTrustedMetadataSet()
	targets := set.Targets[metadata.TARGETS]
	if targets == nil || set.Timestamp == nil {
		return st, errors.New("bundle: no trusted targets metadata")
	}
	if v := targets.Signed.Version; v < st.Version {
		return st, fmt.Errorf("bundle: targets version %d is older than %d, seen before; refused", v, st.Version)
	}
	ti, err := up.GetTargetInfoContext(ctx, TargetCatalog)
	if err != nil {
		return st, fmt.Errorf("bundle: %w", err)
	}
	if ti.Length <= 0 || ti.Length > MaxCatalogBytes {
		return st, fmt.Errorf("bundle: catalog target of %d bytes; the limit is %d", ti.Length, MaxCatalogBytes)
	}
	tmp := catalogPath(root) + ".new"
	_, data, err := up.DownloadTargetContext(ctx, ti, tmp, "")
	defer os.Remove(tmp)
	if err != nil {
		return st, fmt.Errorf("bundle: %w", err)
	}
	cat, err := catalog.Parse(data)
	if err != nil {
		return st, fmt.Errorf("bundle: signed catalog refused: %w", err)
	}
	if err := writeFile(catalogPath(root), data); err != nil {
		return st, err
	}
	return Status{
		Version:   targets.Signed.Version,
		Published: cat.Published,
		Expires:   set.Timestamp.Signed.Expires,
	}, nil
}

// Catalog returns the catalog to use: the last good signed catalog, if
// there is one and it is not older than the built-in one, else the
// built-in one. Stale is true when the signed catalog in use has expired.
func Catalog(root string, now time.Time) (cat *catalog.Catalog, source string, stale bool, err error) {
	builtin, err := catalog.Load()
	if err != nil {
		return nil, "", false, err
	}
	b, err := os.ReadFile(catalogPath(root)) // #nosec G304 -- our own state dir
	if err != nil {
		return builtin, "built-in", false, nil
	}
	signed, err := catalog.Parse(b)
	if err != nil || signed.Published < builtin.Published {
		return builtin, "built-in", false, nil
	}
	st, _ := ReadStatus(root)
	return signed, "signed", st.Stale(now), nil
}
