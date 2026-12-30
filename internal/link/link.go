// Package link lets hobkeep-edge reach a model runtime that runs outside
// Docker, without giving the edge's container a way out. The runtime's side
// dials in: a Client keeps a few idle connections open to the edge's published
// port, and the edge's Pool hands them out wherever it would have dialled.
//
// Both sides prove that they know the link token and neither sends it, so a
// program that takes the edge's port while the edge is down learns nothing and
// gets no connection to the runtime.
package link

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// Path is where the edge's admin host accepts links.
	Path = "/link"
	// Protocol is the HTTP upgrade's name.
	Protocol = "hobkeep-link/1"

	// NotOfflineHeader marks the edge's refusal while its container has a
	// way out.
	NotOfflineHeader = "Hobkeep-Not-Offline"

	nonceHeader = "Hobkeep-Link-Nonce"
	proofHeader = "Hobkeep-Link-Proof"
	nonceSize   = 32

	// One byte each way starts a connection: the edge asks for the runtime,
	// the client says whether it got through.
	msgOpen   = 'O'
	msgReady  = 'R'
	msgFailed = 'F'

	handshakeLimit = 5 * time.Second
	maxIdle        = 64
)

var (
	// ErrNoLink means that the runtime's side is not connected.
	ErrNoLink = errors.New("no link to the model runtime")
	// ErrRuntime means that the link works but the runtime does not accept
	// connections.
	ErrRuntime = errors.New("the model runtime does not accept connections")
)

// proof shows knowledge of the token for one handshake. The role keeps one
// side's proof from being played back as the other's.
func proof(token, role string, client, edge []byte) []byte {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(Protocol + " " + role + "\n"))
	m.Write(client)
	m.Write(edge)
	return m.Sum(nil)
}

func newNonce() []byte {
	b := make([]byte, nonceSize)
	_, _ = rand.Read(b) // never fails
	return b
}

func decode(s string) ([]byte, bool) {
	b, err := hex.DecodeString(s)
	return b, err == nil && len(b) == nonceSize
}

// Pool is the edge's end: idle connections waiting to be used.
type Pool struct {
	token string

	mu     sync.Mutex
	idle   []net.Conn
	closed bool
}

// NewPool makes an empty pool. The token must not be empty.
func NewPool(token string) (*Pool, error) {
	if token == "" {
		return nil, errors.New("empty link token")
	}
	return &Pool{token: token}, nil
}

// Accept upgrades a request from a Client and adds its connection. It answers
// the request itself when it refuses.
func (p *Pool) Accept(w http.ResponseWriter, r *http.Request) error {
	client, ok := decode(r.Header.Get(nonceHeader))
	if r.Method != http.MethodGet || r.Header.Get("Upgrade") != Protocol || !ok {
		http.Error(w, "not a link request", http.StatusBadRequest)
		return errors.New("not a link request")
	}
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return err
	}
	if err := p.handshake(c, rw, client); err != nil {
		_ = c.Close()
		return err
	}
	p.add(c)
	return nil
}

func (p *Pool) handshake(c net.Conn, rw io.ReadWriter, client []byte) error {
	// Also clears the HTTP server's own deadlines.
	if err := c.SetDeadline(time.Now().Add(handshakeLimit)); err != nil {
		return err
	}
	edge := newNonce()
	_, err := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+Protocol+
		"\r\n"+nonceHeader+": "+hex.EncodeToString(edge)+
		"\r\n"+proofHeader+": "+hex.EncodeToString(proof(p.token, "edge", client, edge))+"\r\n\r\n")
	if err != nil {
		return err
	}
	// The client sends nothing after its proof until it is asked to, so the
	// reader's buffer is empty from here on.
	got := make([]byte, sha256.Size)
	if _, err := io.ReadFull(rw, got); err != nil {
		return err
	}
	if !hmac.Equal(got, proof(p.token, "client", client, edge)) {
		return errors.New("wrong link proof")
	}
	return c.SetDeadline(time.Time{})
}

// add keeps the newest connections: after a client is restarted the old ones
// may be dead.
func (p *Pool) add(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = c.Close()
		return
	}
	if len(p.idle) == maxIdle {
		_ = p.idle[0].Close()
		p.idle = p.idle[1:]
	}
	p.idle = append(p.idle, c)
}

func (p *Pool) take() net.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.idle)
	if n == 0 {
		return nil
	}
	c := p.idle[n-1]
	p.idle = p.idle[:n-1]
	return c
}

// Dial returns a connection to the runtime. It has the signature of
// net.Dialer.DialContext; the address is the client's to decide, not the
// edge's.
func (p *Pool) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	for ctx.Err() == nil {
		c := p.take()
		if c == nil {
			return nil, ErrNoLink
		}
		switch open(c) {
		case msgReady:
			return c, nil
		case msgFailed:
			_ = c.Close()
			return nil, ErrRuntime
		}
		_ = c.Close() // dead: try the next one
	}
	return nil, ctx.Err()
}

func open(c net.Conn) byte {
	b := []byte{msgOpen}
	if c.SetDeadline(time.Now().Add(handshakeLimit)) != nil {
		return 0
	}
	if _, err := c.Write(b); err != nil {
		return 0
	}
	if _, err := io.ReadFull(c, b); err != nil || c.SetDeadline(time.Time{}) != nil {
		return 0
	}
	return b[0]
}

// Close drops the idle connections and refuses new ones.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, c := range p.idle {
		_ = c.Close()
	}
	p.idle = nil
}
