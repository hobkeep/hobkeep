package edge

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/link"
)

const linkToken = "linktok-llllllllllllllllllllllllllllllllllll"

// linkFixture is an edge whose runtime can only be reached through the link:
// api_upstream names a port where nothing listens.
func linkFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	cfg := *f.srv.cfg
	cfg.APIUpstream = "http://127.0.0.1:1"
	cfg.AdminUpstream = cfg.APIUpstream
	cfg.LinkTokenFile = filepath.Join(t.TempDir(), "link")
	writeFile(t, cfg.LinkTokenFile, linkToken)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(&cfg, slog.New(slog.NewJSONHandler(f.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	f.start()
	return f
}

// connect runs a link client until the test ends or the returned func is called.
func (f *fixture) connect(runtime, token string) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	c := &link.Client{Edge: strings.TrimPrefix(f.url, "http://"), Host: adminHost, Runtime: runtime, Token: token, Log: slog.New(slog.NewTextHandler(f.logs, nil))}
	go func() { done <- c.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			f.t.Error(err)
		}
	})
	f.t.Cleanup(stop)
	return stop
}

func (f *fixture) chatReq(ctx context.Context, tok string) (*http.Response, error) {
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.url+"/v1/chat/completions", strings.NewReader(chatBody("small")))
	r.Host = apiHost
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+tok)
	return http.DefaultClient.Do(r)
}

func TestLinkCarriesRequests(t *testing.T) {
	f := linkFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	f.connect(strings.TrimPrefix(f.api.URL, "http://"), linkToken)
	// More at once than there are idle connections.
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			resp, err := f.chatReq(context.Background(), tok)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(b) != `{"ok":true}` {
				t.Errorf("%d %s", resp.StatusCode, b)
			}
		})
	}
	wg.Wait()
	if strings.Contains(f.logs.String(), linkToken) {
		t.Error("the link token is in the log")
	}
}

// Tokens arrive as they are made, and giving up reaches the runtime.
func TestLinkStreamsAndCancels(t *testing.T) {
	gone := make(chan struct{})
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: one\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(gone)
	}))
	defer rt.Close()
	f := linkFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	f.connect(strings.TrimPrefix(rt.URL, "http://"), linkToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := f.chatReq(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "data: one\n" {
		t.Fatalf("%q %v", line, err)
	}
	cancel()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the runtime was not told that the client gave up")
	}
}

func TestLinkComesBack(t *testing.T) {
	f := linkFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	addr := strings.TrimPrefix(f.api.URL, "http://")
	for i := range 2 {
		stop := f.connect(addr, linkToken)
		resp, err := f.chatReq(context.Background(), tok)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("round %d: %d", i, resp.StatusCode)
		}
		stop()
	}
}

func TestLinkRefusesWrongToken(t *testing.T) {
	f := linkFixture(t)
	f.connect(strings.TrimPrefix(f.api.URL, "http://"), "wrong-"+linkToken)
	f.waitLog("does not know the link token")
	if _, err := f.srv.link.Dial(context.Background(), "", ""); err != link.ErrNoLink {
		t.Errorf("dial: %v", err)
	}
	// Someone who skips the client's check still has no proof to give.
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /link HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\nHobkeep-Link-Nonce: %s\r\n\r\n%s",
		adminHost, link.Protocol, strings.Repeat("ab", 32), strings.Repeat("x", 32))
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.Copy(io.Discard, conn) // until the edge hangs up
	if _, err := f.srv.link.Dial(context.Background(), "", ""); err != link.ErrNoLink {
		t.Errorf("after a forged proof: %v", err)
	}
	f.waitLog("wrong link proof")
}

func TestLinkRefusesPlainRequests(t *testing.T) {
	f := linkFixture(t)
	if w := f.do(req{host: adminHost, path: link.Path, hdr: auth(f.adminTok)}); w.Code != http.StatusBadRequest {
		t.Errorf("plain request: %d", w.Code)
	}
	if w := f.do(req{host: apiHost, path: link.Path}); w.Code == http.StatusBadRequest || w.Code < 400 {
		t.Errorf("the API host answers /link: %d", w.Code)
	}
	// Without the setting the path does not exist.
	if w := newFixture(t).do(req{host: adminHost, path: link.Path}); w.Code != http.StatusUnauthorized {
		t.Errorf("link off: %d", w.Code)
	}
}

func TestLinkClientOnlyUsesLoopback(t *testing.T) {
	for _, c := range []*link.Client{
		{Edge: "127.0.0.1:1", Runtime: "192.168.1.5:80", Token: "t"},
		{Edge: "example.com:80", Runtime: "127.0.0.1:1", Token: "t"},
		{Edge: "127.0.0.1:1", Runtime: "127.0.0.1:1"},
	} {
		if err := c.Run(context.Background()); err == nil {
			t.Errorf("%s to %s was accepted", c.Edge, c.Runtime)
		}
	}
}

func writeFile(t *testing.T, path, v string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) waitLog(want string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(f.logs.String(), want) {
		if time.Now().After(deadline) {
			f.t.Fatalf("%q is not in the log: %s", want, f.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The runtime's side hears when the edge refuses it for having a way out,
// and gets through once that is closed.
func TestLinkReportsNotOffline(t *testing.T) {
	f := linkFixture(t)
	f.srv.cfg.RequireOffline = true
	f.srv.procNet = routes(t, v4Header+v4Default+v4Local, v6None)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	told := make(chan struct{}, 64)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &link.Client{Edge: strings.TrimPrefix(f.url, "http://"), Host: adminHost, Runtime: strings.TrimPrefix(f.api.URL, "http://"), Token: linkToken,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), NotOffline: func() { told <- struct{}{} }}
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("not told")
	}
	// The edge reads the file on every request: rewrite it in place.
	writeFile(t, filepath.Join(f.srv.procNet, "route"), v4Header+v4Local)
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := f.chatReq(context.Background(), tok)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no request got through after the route went: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done
}
