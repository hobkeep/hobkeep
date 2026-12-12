// Package download fetches model files: only over HTTPS, only from
// allowlisted hosts (redirects included), never more bytes than the
// catalog says, SHA-256 verified before the file is renamed into the
// models folder, and every connection written to the egress log.
//
// A model file is code-adjacent: llama.cpp parses it, and a swapped or
// malformed file is a real attack path. So the rules here are not
// best-effort. Any deviation fails the download and removes what it wrote,
// except a partial file whose bytes all came from the pinned URL, which is
// kept so the next attempt can resume.
package download

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

// File is one file to fetch, as the catalog pins it.
type File struct {
	// Name is the file name in the models folder.
	Name string
	// URL is the https URL, pinned to an immutable revision.
	URL string
	// SHA256 is the expected hash, lowercase hex.
	SHA256 string
	// Size is the exact size in bytes.
	Size int64
}

// Formats that may be downloaded. Pickle-based formats (.bin, .pt, .pth,
// .ckpt, .pkl) are refused outright: they execute code when loaded.
var allowedExt = []string{".gguf"}

var pickleExt = []string{".bin", ".pt", ".pth", ".ckpt", ".pkl", ".pickle"}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// MaxSize caps any single file (the largest GGUF a home PC could run is far
// below this).
const MaxSize = 256 << 30

// Validate checks a File before any connection is made.
func (f File) Validate(allow []string) error { return f.validate(allow, allowedExt) }

func (f File) validate(allow, exts []string) error {
	if !nameRE.MatchString(f.Name) || strings.Contains(f.Name, "..") {
		return fmt.Errorf("bad file name %q", f.Name)
	}
	if !slices.ContainsFunc(exts, func(e string) bool { return strings.HasSuffix(strings.ToLower(f.Name), e) }) {
		return fmt.Errorf("%s: only %s files can be downloaded", f.Name, strings.Join(exts, ", "))
	}
	if !hashRE.MatchString(f.SHA256) {
		return fmt.Errorf("%s: bad SHA-256 %q", f.Name, f.SHA256)
	}
	if f.Size <= 0 || f.Size > MaxSize {
		return fmt.Errorf("%s: bad size %d", f.Name, f.Size)
	}
	u, err := url.Parse(f.URL)
	if err != nil {
		return fmt.Errorf("%s: bad URL: %w", f.Name, err)
	}
	if err := CheckURL(u, allow); err != nil {
		return fmt.Errorf("%s: %w", f.Name, err)
	}
	return nil
}

// CheckURL applies the downloader's URL rules: https, port 443, no user
// info, a host on the allowlist.
func CheckURL(u *url.URL, allow []string) error {
	if u.Scheme != "https" {
		return fmt.Errorf("refusing %s: only https", u.Redacted())
	}
	if u.User != nil {
		return errors.New("refusing a URL with credentials")
	}
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Errorf("refusing port %s", p)
	}
	host := strings.ToLower(u.Hostname())
	if !HostAllowed(allow, host) {
		return fmt.Errorf("refusing %s: host not on the allowlist", host)
	}
	return nil
}

// HostAllowed reports whether host matches the allowlist. An entry is an
// exact host name, or "*." followed by a domain, which matches any name
// below that domain (not the domain itself): a CDN with regional names.
func HostAllowed(allow []string, host string) bool {
	for _, a := range allow {
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) && len(host) > len(suffix)+1 {
				return true
			}
			continue
		}
		if host == a {
			return true
		}
	}
	return false
}

// Options configure Fetch.
type Options struct {
	// Allow is the host allowlist (exact names, lowercase).
	Allow []string
	// Log receives one event per connection. Required.
	Log *egress.Log
	// Progress, if set, is called with bytes done and the total.
	Progress func(done, total int64)
	// Client overrides the HTTP client (tests); its CheckRedirect is
	// replaced with the allowlist check.
	Client *http.Client
	// Stall is how long a transfer may go without a byte; 0 means 60s.
	Stall time.Duration
	// Extensions replaces the allowed file extensions (default: .gguf),
	// for the few non-model files hobkeep fetches by a pinned hash, such
	// as the WSL image. Pickle formats stay refused whatever it says.
	Extensions []string
	// Verify, if set, checks the file's contents after its size and
	// SHA-256 match and before it is renamed into place (and checks an
	// existing file). A file it refuses is deleted.
	Verify func(path string) error
}

// Result describes a finished download.
type Result struct {
	Path    string
	Bytes   int64 // bytes transferred in this call
	Resumed bool
	Already bool // the file was already in place and verified
}

// NewClient returns the downloader's HTTP client: system roots, TLS 1.2+,
// no proxy from the environment, timeouts on every stage but the body
// (which the stall timer bounds).
func NewClient() *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Client{Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
	}}
}

const maxRedirects = 5

// Fetch downloads f into dir. The file appears in dir only after its size
// and SHA-256 match; until then it is <dir>/.<name>.part.
func Fetch(ctx context.Context, f File, dir string, o Options) (Result, error) {
	if o.Log == nil {
		return Result{}, errors.New("download: an egress log is required")
	}
	exts := allowedExt
	if o.Extensions != nil {
		exts = o.Extensions
	}
	if slices.ContainsFunc(exts, func(e string) bool { return slices.Contains(pickleExt, strings.ToLower(e)) }) {
		return Result{}, errors.New("download: pickle formats can never be downloaded")
	}
	if err := f.validate(o.Allow, exts); err != nil {
		return Result{}, err
	}
	final := filepath.Join(dir, f.Name)
	part := filepath.Join(dir, "."+f.Name+".part")

	// Already there? Verify it rather than trust the name.
	if fi, err := os.Lstat(final); err == nil {
		if !fi.Mode().IsRegular() {
			return Result{}, fmt.Errorf("%s exists and is not a regular file", final)
		}
		sum, n, err := hashFile(final, f.Size+1)
		if err != nil {
			return Result{}, err
		}
		if n == f.Size && sum == f.SHA256 {
			if o.Verify != nil {
				if err := o.Verify(final); err != nil {
					return Result{}, fmt.Errorf("%s: %w", final, err)
				}
			}
			return Result{Path: final, Already: true}, nil
		}
		return Result{}, fmt.Errorf("%s exists with different contents (sha256 %s); remove it first", final, sum)
	}

	client := NewClient()
	if o.Client != nil {
		c := *o.Client
		client = &c
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		host := strings.ToLower(req.URL.Hostname())
		if len(via) >= maxRedirects {
			o.log(host, egress.Denied, 0, f.Name+": too many redirects")
			return errors.New("too many redirects")
		}
		if err := CheckURL(req.URL, o.Allow); err != nil {
			o.log(host, egress.Denied, 0, f.Name+": redirect refused")
			return fmt.Errorf("redirect: %w", err)
		}
		prev := via[len(via)-1].URL
		o.log(strings.ToLower(prev.Hostname()), egress.Allowed, 0, f.Name+": redirect to "+host)
		return nil
	}

	res, err := fetch(ctx, client, f, part, o)
	if err != nil {
		return res, err
	}
	if o.Verify != nil {
		if err := o.Verify(part); err != nil {
			_ = os.Remove(part)
			return res, fmt.Errorf("download %s: %w; the file was deleted", f.Name, err)
		}
	}
	if err := os.Rename(part, final); err != nil {
		return res, err
	}
	syncDir(dir)
	res.Path = final
	return res, nil
}

func (o Options) log(host, decision string, n int64, note string) {
	_ = o.Log.Append(egress.Event{
		Source: egress.SourceDownloader, Client: "hobkeep", Dest: host, Port: 443,
		Decision: decision, Rule: "catalog-allowlist", Bytes: n, Note: note,
	})
}

// fetch fills part with the verified bytes of f.
func fetch(ctx context.Context, client *http.Client, f File, part string, o Options) (Result, error) {
	var res Result
	h := sha256.New()
	var have int64
	if fi, err := os.Lstat(part); err == nil {
		if !fi.Mode().IsRegular() {
			return res, fmt.Errorf("%s is not a regular file", part)
		}
		// Rehash what is there: resuming trusts no earlier state.
		if fi.Size() > 0 && fi.Size() < f.Size {
			pf, err := os.Open(part) // #nosec G304 -- our own temp file in the models dir
			if err != nil {
				return res, err
			}
			n, err := io.Copy(h, pf)
			_ = pf.Close()
			if err != nil {
				return res, err
			}
			have = n
		} else if err := os.Remove(part); err != nil {
			return res, err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("User-Agent", "hobkeep-downloader")
	req.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		u, _ := url.Parse(f.URL)
		o.log(u.Hostname(), egress.Denied, 0, f.Name+": "+errText(err))
		return res, fmt.Errorf("download %s: %w", f.Name, err)
	}
	defer resp.Body.Close()
	host := resp.Request.URL.Hostname()

	switch {
	case have > 0 && resp.StatusCode == http.StatusPartialContent:
		start, total, err := contentRange(resp.Header.Get("Content-Range"))
		if err != nil || start != have || (total >= 0 && total != f.Size) {
			o.log(host, egress.Allowed, 0, f.Name+": bad Content-Range")
			_ = os.Remove(part)
			return res, fmt.Errorf("download %s: server sent a range that does not match (%q); the partial file was removed", f.Name, resp.Header.Get("Content-Range"))
		}
		res.Resumed = true
	case resp.StatusCode == http.StatusOK:
		if have > 0 { // server ignored Range: start over
			h.Reset()
			have = 0
		}
	default:
		o.log(host, egress.Allowed, 0, f.Name+": HTTP "+strconv.Itoa(resp.StatusCode))
		return res, fmt.Errorf("download %s: HTTP %s", f.Name, resp.Status)
	}
	if cl := resp.ContentLength; cl >= 0 && have+cl != f.Size {
		o.log(host, egress.Allowed, 0, f.Name+": wrong length")
		return res, fmt.Errorf("download %s: server says %d bytes, catalog says %d", f.Name, have+cl, f.Size)
	}

	flags := os.O_WRONLY | os.O_CREATE
	if have > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(part, flags, 0o600) // #nosec G304 -- our own temp file in the models dir
	if err != nil {
		return res, err
	}
	stall := o.Stall
	if stall == 0 {
		stall = 60 * time.Second
	}
	body := &stallReader{r: resp.Body, d: stall, cancel: cancel}
	// Read at most one byte past the expected size, to detect oversize.
	limit := f.Size - have + 1
	w := io.MultiWriter(out, h)
	var n int64
	buf := make([]byte, 256<<10)
	for {
		m, rerr := body.Read(buf[:min(int64(len(buf)), limit-n)])
		if m > 0 {
			if _, err := w.Write(buf[:m]); err != nil {
				_ = out.Close()
				return res, err
			}
			n += int64(m)
			if o.Progress != nil {
				o.Progress(have+n, f.Size)
			}
		}
		if n >= limit {
			break
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Sync()
			_ = out.Close()
			res.Bytes = n
			o.log(host, egress.Allowed, n, f.Name+": interrupted")
			if body.stalled.Load() {
				return res, fmt.Errorf("download %s: no data for %s; run again to resume", f.Name, stall)
			}
			return res, fmt.Errorf("download %s: %w; run again to resume", f.Name, rerr)
		}
	}
	if body.t != nil {
		body.t.Stop()
	}
	res.Bytes = n
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return res, err
	}
	if err := out.Close(); err != nil {
		return res, err
	}
	total := have + n
	if total > f.Size {
		_ = os.Remove(part)
		o.log(host, egress.Allowed, n, f.Name+": oversized")
		return res, fmt.Errorf("download %s: more than the catalog's %d bytes; discarded", f.Name, f.Size)
	}
	if total < f.Size {
		o.log(host, egress.Allowed, n, f.Name+": short")
		return res, fmt.Errorf("download %s: got %d of %d bytes; run again to resume", f.Name, total, f.Size)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != f.SHA256 {
		_ = os.Remove(part)
		o.log(host, egress.Allowed, n, f.Name+": SHA-256 mismatch")
		return res, fmt.Errorf("download %s: SHA-256 mismatch: got %s, catalog says %s; the file was deleted", f.Name, sum, f.SHA256)
	}
	o.log(host, egress.Allowed, n, f.Name+": verified")
	return res, nil
}

// contentRange parses "bytes START-END/TOTAL" (TOTAL may be "*", -1).
func contentRange(s string) (start, total int64, err error) {
	rest, ok := strings.CutPrefix(s, "bytes ")
	if !ok {
		return 0, 0, errors.New("bad Content-Range")
	}
	rng, tot, ok := strings.Cut(rest, "/")
	if !ok {
		return 0, 0, errors.New("bad Content-Range")
	}
	a, _, ok := strings.Cut(rng, "-")
	if !ok {
		return 0, 0, errors.New("bad Content-Range")
	}
	if start, err = strconv.ParseInt(a, 10, 64); err != nil {
		return 0, 0, err
	}
	if tot == "*" {
		return start, -1, nil
	}
	total, err = strconv.ParseInt(tot, 10, 64)
	return start, total, err
}

// stallReader cancels the request if no byte arrives for d.
type stallReader struct {
	r       io.Reader
	d       time.Duration
	cancel  context.CancelFunc
	t       *time.Timer
	stalled atomic.Bool
}

func (s *stallReader) Read(p []byte) (int, error) {
	if s.t == nil {
		s.t = time.AfterFunc(s.d, func() { s.stalled.Store(true); s.cancel() })
	} else {
		s.t.Reset(s.d)
	}
	n, err := s.r.Read(p)
	if err != nil {
		s.t.Stop()
	}
	return n, err
}

func hashFile(p string, max int64) (string, int64, error) {
	f, err := os.Open(p) // #nosec G304 -- a file in the models dir
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, max))
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { // #nosec G304 -- the models dir
		_ = d.Sync()
		_ = d.Close()
	}
}

func errText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}
