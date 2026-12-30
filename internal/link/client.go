package link

import (
	"bufio"
	"context"
	"crypto/hmac"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultIdle  = 8
	runtimeLimit = 2 * time.Second
	maxBackoff   = 5 * time.Second
)

// Client is the runtime's end. It connects the edge to one fixed address and
// to nothing else, whatever the edge asks for.
type Client struct {
	Edge    string // the edge's published address, 127.0.0.1:PORT
	Host    string // the edge's admin host name, with its port
	Runtime string // the model runtime, 127.0.0.1:PORT
	Token   string
	Log     *slog.Logger
	// NotOffline, if set, is called when the edge refuses the link because
	// its container has a way out (see edge's require_offline). It may
	// close it; the link keeps trying.
	NotOffline func()

	down atomic.Bool // whether the log says that the link is down
}

// Run keeps the link up until ctx ends.
func (c *Client) Run(ctx context.Context) error {
	for _, a := range []string{c.Edge, c.Runtime} {
		ap, err := netip.ParseAddrPort(a)
		if err != nil || !ap.Addr().IsLoopback() {
			return fmt.Errorf("link: %q is not a loopback address", a)
		}
	}
	if c.Token == "" {
		return errors.New("link: empty token")
	}
	var wg sync.WaitGroup
	for range defaultIdle {
		wg.Go(func() { c.keep(ctx, &wg) })
	}
	wg.Wait()
	return nil
}

// keep holds one idle connection open, and opens the next as soon as the edge
// uses it.
func (c *Client) keep(ctx context.Context, wg *sync.WaitGroup) {
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		conn, err := c.connect(ctx)
		if err != nil {
			if ctx.Err() == nil && !c.down.Swap(true) {
				c.Log.Warn("link to hobkeep-edge is down", "err", err)
			}
			wait = min(max(2*wait, 250*time.Millisecond), maxBackoff)
			continue
		}
		if c.down.Swap(false) {
			c.Log.Info("link to hobkeep-edge is up")
		}
		b := make([]byte, 1)
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		_, err = io.ReadFull(conn, b)
		stop()
		if err != nil || b[0] != msgOpen {
			_ = conn.Close()
			wait = 250 * time.Millisecond
			continue
		}
		wait = 0
		wg.Go(func() { c.serve(ctx, conn) })
	}
}

// connect dials the edge, checks that it knows the token and proves the same.
func (c *Client) connect(ctx context.Context) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: handshakeLimit, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", c.Edge)
	if err != nil {
		return nil, err
	}
	if err := c.handshake(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Client) handshake(conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(handshakeLimit)); err != nil {
		return err
	}
	client := newNonce()
	req, err := http.NewRequest(http.MethodGet, "http://"+c.Host+Path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", Protocol)
	req.Header.Set(nonceHeader, hex.EncodeToString(client))
	if err := req.Write(conn); err != nil {
		return err
	}
	br := bufio.NewReader(io.LimitReader(conn, 16<<10))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable && c.NotOffline != nil && resp.Header.Get(NotOfflineHeader) == "1" {
		c.NotOffline()
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Upgrade") != Protocol {
		return fmt.Errorf("the edge answered %s", resp.Status)
	}
	edge, ok := decode(resp.Header.Get(nonceHeader))
	sum, ok2 := decode(resp.Header.Get(proofHeader))
	if !ok || !ok2 || !hmac.Equal(sum, proof(c.Token, "edge", client, edge)) {
		return errors.New("what listens on the edge's port does not know the link token")
	}
	if _, err := conn.Write(proof(c.Token, "client", client, edge)); err != nil {
		return err
	}
	return conn.SetDeadline(time.Time{})
}

// serve connects one link connection to the runtime.
func (c *Client) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	rt, err := (&net.Dialer{Timeout: runtimeLimit}).DialContext(ctx, "tcp", c.Runtime)
	if err != nil {
		_, _ = conn.Write([]byte{msgFailed})
		return
	}
	defer rt.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close(); _ = rt.Close() })()
	if _, err := conn.Write([]byte{msgReady}); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(rt, conn)
		// The edge gave up on the request: closing tells the runtime to
		// stop generating.
		_ = rt.Close()
	}()
	_, _ = io.Copy(conn, rt)
	// Let the edge read the end of the answer before the connection goes.
	if t, ok := conn.(*net.TCPConn); ok {
		_ = t.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(handshakeLimit))
	<-done
}
