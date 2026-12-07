package bundle

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/hobkeep/hobkeep/internal/download"
	"github.com/hobkeep/hobkeep/internal/egress"
)

// client returns the HTTP client for the repository: the downloader's
// hardened client (no proxy, TLS 1.2+), refusing any URL off the one
// repository host, redirects included, and logging every request.
func client(o Options, allow []string, log *egress.Log) *http.Client {
	base := o.Client
	if base == nil {
		base = download.NewClient()
	}
	c := *base
	inner := c.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	c.Transport = &guard{inner: inner, allow: allow, log: log}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		return download.CheckURL(req.URL, allow)
	}
	return &c
}

type guard struct {
	inner http.RoundTripper
	allow []string
	log   *egress.Log
}

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	host := strings.ToLower(req.URL.Hostname())
	name := path.Base(req.URL.Path)
	if err := download.CheckURL(req.URL, g.allow); err != nil {
		g.record(host, egress.Denied, 0, name+": "+err.Error())
		return nil, err
	}
	resp, err := g.inner.RoundTrip(req)
	if err != nil {
		g.record(host, egress.Allowed, 0, name+": "+err.Error())
		return nil, err
	}
	g.record(host, egress.Allowed, resp.ContentLength, fmt.Sprintf("%s: HTTP %s", name, strconv.Itoa(resp.StatusCode)))
	return resp, nil
}

func (g *guard) record(host, decision string, n int64, note string) {
	if n < 0 {
		n = 0
	}
	_ = g.log.Append(egress.Event{
		Source: egress.SourceUpdater, Client: "hobkeep", Dest: host, Port: 443,
		Decision: decision, Rule: "bundle-repository", Bytes: n, Note: note,
	})
}
