package edge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
)

// ReloadInterval is how often the key file is re-read. Revocation must take
// effect within a second; reading a small file four times a second costs
// nothing and, unlike mtime or inotify, works on every filesystem and bind
// mount (9P under WSL, virtiofs, overlay).
const ReloadInterval = 250 * time.Millisecond

// keySet holds the current verifier and swaps it when the file changes.
type keySet struct {
	path string
	log  *slog.Logger
	cur  atomic.Pointer[apikey.Verifier]
	last []byte
	// failed is true while the file is unreadable or invalid.
	failed atomic.Bool
	// gone counts reloads that found a file with keys missing or empty.
	gone int
}

// goneGrace is how many reloads a missing or empty file is taken for the
// moment of an atomic replace before it counts. Over virtiofs (Docker
// Desktop) a rename can show the file as missing for a moment. Two reloads
// keep revocation within a second.
const goneGrace = 2

func newKeySet(path string, log *slog.Logger) *keySet {
	k := &keySet{path: path, log: log}
	k.cur.Store(apikey.NewVerifier(&apikey.File{}))
	k.reload()
	return k
}

func (k *keySet) verifier() *apikey.Verifier { return k.cur.Load() }

// reload re-reads the file. It fails closed: if the file cannot be read or
// does not validate, every key is refused until it does, because a broken
// file might be hiding a revocation.
func (k *keySet) reload() {
	b, err := readKeyFile(k.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		k.fail(err)
		return
	}
	if k.last != nil && bytes.Equal(b, k.last) && !k.failed.Load() {
		return
	}
	if len(b) == 0 && len(k.last) > 0 && !k.failed.Load() && k.gone < goneGrace {
		k.gone++
		return
	}
	k.gone = 0
	f := &apikey.File{Schema: apikey.Schema}
	if len(b) > 0 {
		if f, err = apikey.Decode(b, time.Now()); err != nil {
			k.fail(err)
			return
		}
	}
	k.cur.Store(apikey.NewVerifier(f))
	if k.last != nil || len(b) > 0 {
		k.log.Info("keys loaded", "keys", len(f.Keys))
	}
	k.last = b
	if b == nil {
		k.last = []byte{}
	}
	k.failed.Store(false)
}

func (k *keySet) fail(err error) {
	if !k.failed.Load() {
		k.log.Error("key file rejected; refusing all API keys until it is fixed", "err", err)
	}
	k.cur.Store(apikey.NewVerifier(&apikey.File{}))
	k.last = nil
	k.failed.Store(true)
}

func (k *keySet) run(ctx context.Context) {
	t := time.NewTicker(ReloadInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			k.reload()
		}
	}
}

func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- key file path from the edge config
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, apikey.MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > apikey.MaxFileSize {
		return nil, errors.New("key file too large")
	}
	return b, nil
}
