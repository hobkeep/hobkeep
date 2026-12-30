// Package secrets generates and stores the stack's internal secrets: the
// edge admin token, the Open WebUI signing key and first admin password,
// the llama-server API key, and so on.
//
// Each secret is 32 bytes from crypto/rand, base64url without padding, in
// its own file under <hobkeep dir>/secrets (0700) with mode 0600. Services
// read them as mounted files where they support *_FILE settings. Every
// file is recorded in the install manifest as a secret, so uninstall
// overwrites it before removing it.
package secrets

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// Names of the stack's secrets.
const (
	EdgeAdminToken = "edge-admin-token" // engine -> edge admin host
	UpstreamKey    = "upstream-api-key" // edge -> runtime; never leaves the edge and the runtime
	// EdgeLinkToken proves the native runtime's link to the edge, and the
	// edge to it (macOS, where models run outside Docker).
	EdgeLinkToken = "edge-link-token" // #nosec G101 -- a file name, not a credential
	// EdgeMetricsToken lets Prometheus read the edge's metrics and nothing
	// else. The two Grafana secrets are its first admin login and its
	// key for encrypting settings.
	EdgeMetricsToken = "edge-metrics-token" // #nosec G101 -- a file name, not a credential
	GrafanaAdminPass = "grafana-admin-password"
	GrafanaSecretKey = "grafana-secret-key"
	WebUISecretKey   = "webui-secret-key"     // Open WebUI session signing
	WebUIAdminPass   = "webui-admin-password" // first admin login, printed once
	// WebUIAPIKey holds Open WebUI's per-app API key (a full hobkeep_
	// token, whose hash is in the edge key store). It is written by
	// `hobkeep up`, not generated here.
	WebUIAPIKey = "webui-api-key" // #nosec G101 -- a file name, not a credential
	// ChatAPIKey is the per-app key of the dashboard's chat page. Only the
	// engine holds it; the browser never sees it.
	ChatAPIKey = "chat-api-key" // #nosec G101 -- a file name, not a credential
)

// Stack lists the secrets `hobkeep up` needs.
var Stack = []string{EdgeAdminToken, UpstreamKey, WebUISecretKey, WebUIAdminPass}

// Dashboards lists the secrets of the optional dashboards.
var Dashboards = []string{EdgeMetricsToken, GrafanaAdminPass, GrafanaSecretKey}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// Store is the secrets directory.
type Store struct {
	Dir string
}

// Open returns the store for a hobkeep layout, checking that its directory
// is private.
func Open(l home.Layout) (*Store, error) {
	if err := home.CheckPrivate(l.Secrets); err != nil {
		return nil, err
	}
	return &Store{Dir: l.Secrets}, nil
}

func (s *Store) path(name string) (string, error) {
	if !nameRE.MatchString(name) {
		return "", fmt.Errorf("bad secret name %q", name)
	}
	return filepath.Join(s.Dir, name), nil
}

// Path returns the file holding name, for mounting into a container.
func (s *Store) Path(name string) (string, error) { return s.path(name) }

// Read returns a secret's value.
func (s *Store) Read(name string) (string, error) {
	p, err := s.path(name)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	if os.PathSeparator == '/' && fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s has permissions %v; expected 0600", p, fi.Mode().Perm())
	}
	b, err := os.ReadFile(p) // #nosec G304 -- validated name inside the secrets dir
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if len(v) < 32 {
		return "", fmt.Errorf("%s: secret too short", p)
	}
	return v, nil
}

// New returns a fresh random secret.
func New() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Ensure creates any of names that do not exist yet, recording each in m.
// Existing secrets are left alone. It returns the names it created.
func (s *Store) Ensure(m *manifest.Manifest, names ...string) ([]string, error) {
	var created []string
	for _, n := range names {
		p, err := s.path(n)
		if err != nil {
			return created, err
		}
		if _, err := os.Lstat(p); err == nil {
			if _, err := s.Read(n); err != nil {
				return created, err
			}
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return created, err
		}
		v, err := New()
		if err != nil {
			return created, err
		}
		err = m.Record(manifest.KindSecret, p, nil, func() error { return writeNew(p, v) })
		if err != nil {
			return created, err
		}
		created = append(created, n)
	}
	return created, nil
}

// Rotate replaces existing secrets with fresh values. Services must be
// restarted to pick them up.
func (s *Store) Rotate(names ...string) error {
	for _, n := range names {
		p, err := s.path(n)
		if err != nil {
			return err
		}
		if _, err := s.Read(n); err != nil {
			return err
		}
		v, err := New()
		if err != nil {
			return err
		}
		tmp := p + ".new"
		_ = os.Remove(tmp)
		if err := writeNew(tmp, v); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return nil
}

// writeNew creates p exclusively with mode 0600 and syncs it.
func writeNew(p, v string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- validated name inside the secrets dir
	if err != nil {
		return err
	}
	if _, err := f.WriteString(v + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
