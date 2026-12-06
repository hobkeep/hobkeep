package apikey

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Schema is the key file format version.
const Schema = 1

// MaxFileSize caps how much of a key file is read. A few thousand keys fit
// in well under this.
const MaxFileSize = 4 << 20

// DefaultRatePerMin is the default per-key request rate.
const DefaultRatePerMin = 60

// All is the wildcard scope entry.
const All = "*"

// Route names a group of API paths a key may call. The edge maps paths to
// routes; anything not in its table is refused for every key.
type Route = string

// Routes known to the edge.
const (
	RouteChat        Route = "chat"
	RouteCompletions Route = "completions"
	RouteEmbeddings  Route = "embeddings"
	RouteModels      Route = "models"
)

// KnownRoutes lists every route a key can be scoped to.
var KnownRoutes = []Route{RouteChat, RouteCompletions, RouteEmbeddings, RouteModels}

// DefaultRoutes is the scope of a key created without --routes.
var DefaultRoutes = []Route{RouteChat, RouteCompletions, RouteEmbeddings, RouteModels}

// Record is one key as stored. It never holds the secret.
type Record struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Hash        string     `json:"sha256"`
	Models      []string   `json:"models"`
	Routes      []Route    `json:"routes"`
	RatePerMin  int        `json:"rate_per_min"`
	Created     time.Time  `json:"created"`
	Expires     *time.Time `json:"expires,omitempty"`
	Revoked     *time.Time `json:"revoked,omitempty"`
	RotatedFrom string     `json:"rotated_from,omitempty"`
}

// Status describes a record at a point in time.
func (r Record) Status(now time.Time) string {
	switch {
	case r.Revoked != nil:
		return "revoked"
	case r.Expires != nil && !now.Before(*r.Expires):
		return "expired"
	default:
		return "active"
	}
}

// Active reports whether the key may be used at now.
func (r Record) Active(now time.Time) bool { return r.Status(now) == "active" }

// AllowsModel reports whether the key's scope covers model.
func (r Record) AllowsModel(model string) bool {
	return slices.Contains(r.Models, All) || slices.Contains(r.Models, model)
}

// AllowsRoute reports whether the key's scope covers route.
func (r Record) AllowsRoute(route Route) bool {
	return slices.Contains(r.Routes, All) || slices.Contains(r.Routes, route)
}

// File is the key store document.
type File struct {
	Schema int      `json:"schema"`
	Keys   []Record `json:"keys"`
}

var (
	labelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	hashRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidLabel reports whether s is an acceptable key label.
func ValidLabel(s string) bool { return labelRE.MatchString(s) }

// ValidModel reports whether s is an acceptable model scope entry.
func ValidModel(s string) bool { return s == All || modelRE.MatchString(s) }

// Validate checks a record from disk. The key file is input to a security
// decision, so anything unexpected rejects the whole file.
func (r Record) Validate() error {
	if !ValidID(r.ID) {
		return errors.New("bad id")
	}
	if !ValidLabel(r.Label) {
		return fmt.Errorf("key %s: bad label", r.ID)
	}
	if !hashRE.MatchString(r.Hash) {
		return fmt.Errorf("key %s: bad hash", r.ID)
	}
	if len(r.Models) == 0 || len(r.Models) > 256 {
		return fmt.Errorf("key %s: models scope must list 1 to 256 entries", r.ID)
	}
	for _, m := range r.Models {
		if !ValidModel(m) {
			return fmt.Errorf("key %s: bad model %q", r.ID, m)
		}
	}
	if len(r.Routes) == 0 {
		return fmt.Errorf("key %s: empty routes scope", r.ID)
	}
	for _, rt := range r.Routes {
		if rt != All && !slices.Contains(KnownRoutes, rt) {
			return fmt.Errorf("key %s: unknown route %q", r.ID, rt)
		}
	}
	if r.RatePerMin < 1 || r.RatePerMin > 100000 {
		return fmt.Errorf("key %s: rate must be 1 to 100000 per minute", r.ID)
	}
	if r.RotatedFrom != "" && !ValidID(r.RotatedFrom) {
		return fmt.Errorf("key %s: bad rotated_from", r.ID)
	}
	return nil
}

// Decode parses and validates a key file. Duplicate ids reject the file.
// Labels may repeat: a key rotated with a grace period shares its label
// with its replacement until the grace ends.
func Decode(b []byte, _ time.Time) (*File, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	if dec.More() {
		return nil, errors.New("key file: trailing data")
	}
	if f.Schema != Schema {
		return nil, fmt.Errorf("key file: unsupported schema %d", f.Schema)
	}
	ids := map[string]bool{}
	for _, r := range f.Keys {
		if err := r.Validate(); err != nil {
			return nil, fmt.Errorf("key file: %w", err)
		}
		if ids[r.ID] {
			return nil, fmt.Errorf("key file: duplicate id %s", r.ID)
		}
		ids[r.ID] = true
	}
	return &f, nil
}

// ReadFile reads and validates the key file at path. A missing file is an
// empty store.
func ReadFile(path string) (*File, error) {
	b, err := readCapped(path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{Schema: Schema}, nil
	}
	if err != nil {
		return nil, err
	}
	return Decode(b, time.Now())
}

func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- the key file path comes from hobkeep's own config
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileSize {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, MaxFileSize)
	}
	return b, nil
}

// Store manages the key file. Writers take an exclusive lock on a sibling
// lock file, then replace the key file atomically, so a reader (the edge)
// sees either the old or the new set and never a torn write.
//
// The edge reads the file from a read-only bind mount of its directory,
// not of the file itself: rename gives the file a new inode, which a
// single-file bind mount would never see.
type Store struct {
	Path string
	Now  func() time.Time
}

// NewStore returns a store for the key file at path.
func NewStore(path string) *Store { return &Store{Path: path, Now: time.Now} }

// CreateOptions describes a new key.
type CreateOptions struct {
	Label      string
	Models     []string
	Routes     []Route
	RatePerMin int
	TTL        time.Duration // zero means no expiry
}

func (o CreateOptions) normalise() (CreateOptions, error) {
	if !ValidLabel(o.Label) {
		return o, fmt.Errorf("label %q: use 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit", o.Label)
	}
	if len(o.Models) == 0 {
		o.Models = []string{All}
	}
	o.Models = dedupe(o.Models)
	for _, m := range o.Models {
		if !ValidModel(m) {
			return o, fmt.Errorf("model %q is not a valid model name", m)
		}
	}
	if slices.Contains(o.Models, All) {
		o.Models = []string{All}
	}
	if len(o.Routes) == 0 {
		o.Routes = slices.Clone(DefaultRoutes)
	}
	o.Routes = dedupe(o.Routes)
	for _, r := range o.Routes {
		if r != All && !slices.Contains(KnownRoutes, r) {
			return o, fmt.Errorf("route %q: known routes are %s", r, strings.Join(KnownRoutes, ", "))
		}
	}
	if o.RatePerMin == 0 {
		o.RatePerMin = DefaultRatePerMin
	}
	if o.RatePerMin < 1 || o.RatePerMin > 100000 {
		return o, errors.New("rate must be 1 to 100000 requests a minute")
	}
	if o.TTL < 0 {
		return o, errors.New("expiry must be in the future")
	}
	return o, nil
}

func dedupe[T comparable](in []T) []T {
	var out []T
	for _, v := range in {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Create adds a key and returns its token. The token is shown once and
// cannot be recovered from the store.
func (s *Store) Create(o CreateOptions) (Token, Record, error) {
	o, err := o.normalise()
	if err != nil {
		return Token{}, Record{}, err
	}
	var tok Token
	var rec Record
	err = s.update(func(f *File, now time.Time) error {
		for _, r := range f.Keys {
			if r.Label == o.Label && r.Active(now) {
				return fmt.Errorf("an active key is already labelled %q; revoke or rotate it", o.Label)
			}
		}
		tok, rec, err = s.newRecord(f, now, o)
		if err != nil {
			return err
		}
		f.Keys = append(f.Keys, rec)
		return nil
	})
	return tok, rec, err
}

func (s *Store) newRecord(f *File, now time.Time, o CreateOptions) (Token, Record, error) {
	for range 8 {
		tok, err := Generate()
		if err != nil {
			return Token{}, Record{}, err
		}
		if slices.ContainsFunc(f.Keys, func(r Record) bool { return r.ID == tok.ID }) {
			continue
		}
		rec := Record{
			ID:         tok.ID,
			Label:      o.Label,
			Hash:       tok.Hash(),
			Models:     o.Models,
			Routes:     o.Routes,
			RatePerMin: o.RatePerMin,
			Created:    now.UTC(),
		}
		if o.TTL > 0 {
			exp := now.Add(o.TTL).UTC()
			rec.Expires = &exp
		}
		return tok, rec, nil
	}
	return Token{}, Record{}, errors.New("could not pick a unique key id")
}

// find resolves an id or the label of an active key.
func find(f *File, now time.Time, ref string) (int, error) {
	if ValidID(ref) {
		for i, r := range f.Keys {
			if r.ID == ref {
				return i, nil
			}
		}
	}
	found := -1
	for i, r := range f.Keys {
		if r.Label == ref && r.Active(now) {
			if found >= 0 {
				return -1, fmt.Errorf("more than one active key is labelled %q; use the key id (hobkeep keys list)", ref)
			}
			found = i
		}
	}
	if found < 0 {
		return -1, fmt.Errorf("no key %q", ref)
	}
	return found, nil
}

// Revoke revokes the key with the given id or active label. Revoking a
// revoked key is not an error.
func (s *Store) Revoke(ref string) (Record, error) {
	var out Record
	err := s.update(func(f *File, now time.Time) error {
		i, err := find(f, now, ref)
		if err != nil {
			return err
		}
		if f.Keys[i].Revoked == nil {
			t := now.UTC()
			f.Keys[i].Revoked = &t
		}
		out = f.Keys[i]
		return nil
	})
	return out, err
}

// Rotate issues a new key with the same label and scope. The old key is
// revoked now, or expires after grace if grace is positive, so a client
// can be switched over without downtime.
func (s *Store) Rotate(ref string, grace time.Duration) (Token, Record, error) {
	var tok Token
	var rec Record
	err := s.update(func(f *File, now time.Time) error {
		i, err := find(f, now, ref)
		if err != nil {
			return err
		}
		old := f.Keys[i]
		if !old.Active(now) {
			return fmt.Errorf("key %s is %s; create a new one instead", old.ID, old.Status(now))
		}
		o := CreateOptions{Label: old.Label, Models: old.Models, Routes: old.Routes, RatePerMin: old.RatePerMin}
		if old.Expires != nil {
			o.TTL = old.Expires.Sub(old.Created)
		}
		tok, rec, err = s.newRecord(f, now, o)
		if err != nil {
			return err
		}
		rec.RotatedFrom = old.ID
		if grace > 0 {
			end := now.Add(grace).UTC()
			if old.Expires == nil || end.Before(*old.Expires) {
				f.Keys[i].Expires = &end
			}
		} else {
			t := now.UTC()
			f.Keys[i].Revoked = &t
		}
		f.Keys = append(f.Keys, rec)
		return nil
	})
	return tok, rec, err
}

// List returns every record, oldest first.
func (s *Store) List() ([]Record, error) {
	f, err := ReadFile(s.Path)
	if err != nil {
		return nil, err
	}
	return f.Keys, nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// update runs fn on the current file under the lock and writes the result
// atomically. The rename happens only after fn and validation succeed.
func (s *Store) update(fn func(*File, time.Time) error) error {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(s.Path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	now := s.now()
	b, err := readCapped(s.Path)
	var f *File
	switch {
	case errors.Is(err, os.ErrNotExist):
		f = &File{Schema: Schema}
	case err != nil:
		return err
	default:
		if f, err = Decode(b, now); err != nil {
			return fmt.Errorf("%w (refusing to overwrite it; fix or move the file)", err)
		}
	}
	if err := fn(f, now); err != nil {
		return err
	}
	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if _, err := Decode(out, now); err != nil {
		return fmt.Errorf("internal error, not saved: %w", err)
	}
	return writeAtomic(s.Path, out)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".keys-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	syncDir(dir)
	return nil
}

// Verifier checks tokens against a loaded key set.
type Verifier struct {
	byID map[string]Record
}

// NewVerifier indexes f for lookups.
func NewVerifier(f *File) *Verifier {
	v := &Verifier{byID: make(map[string]Record, len(f.Keys))}
	for _, r := range f.Keys {
		v.byID[r.ID] = r
	}
	return v
}

// Verification errors. They are distinct so the edge can log the reason,
// but clients get the same 401 for all of them.
var (
	ErrUnknownKey = errors.New("unknown key")
	ErrBadSecret  = errors.New("wrong secret")
	ErrRevoked    = errors.New("key revoked")
	ErrExpired    = errors.New("key expired")
)

// Verify checks a token string. On success it returns the key's record.
// When the token parses, the returned id is set even on failure, for logs.
func (v *Verifier) Verify(token string, now time.Time) (Record, string, error) {
	t, err := Parse(token)
	if err != nil {
		return Record{}, "", ErrMalformed
	}
	r, ok := v.byID[t.ID]
	if !ok {
		// Hash anyway so unknown and known ids take similar time.
		_ = hashEqual(t.Hash(), strings.Repeat("0", 64))
		return Record{}, t.ID, ErrUnknownKey
	}
	if !hashEqual(t.Hash(), r.Hash) {
		return Record{}, t.ID, ErrBadSecret
	}
	switch r.Status(now) {
	case "revoked":
		return Record{}, t.ID, ErrRevoked
	case "expired":
		return Record{}, t.ID, ErrExpired
	}
	return r, t.ID, nil
}

// Len returns the number of records, including inactive ones.
func (v *Verifier) Len() int { return len(v.byID) }

// Has reports whether id is a key in the set, active or not.
func (v *Verifier) Has(id string) bool { _, ok := v.byID[id]; return ok }
