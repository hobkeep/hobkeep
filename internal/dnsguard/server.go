package dnsguard

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

// Config is hobkeep-dns's configuration file.
type Config struct {
	// Listen is the UDP and TCP address, e.g. ":53".
	Listen string `json:"listen"`
	// Upstream is Docker's embedded DNS as seen from this container.
	Upstream string `json:"upstream"`
	// Allow lists the names containers may resolve: the stack's service
	// names and aliases, matched exactly (case-insensitive, no trailing dot).
	Allow []string `json:"allow"`
	// LogDir is where egress events are written.
	LogDir string `json:"log_dir"`
}

// DefaultUpstream is Docker's embedded resolver.
const DefaultUpstream = "127.0.0.11:53"

// LoadConfig reads and validates a config file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-supplied config path
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// Validate fills defaults and checks the config.
func (c *Config) Validate() error {
	if c.Listen == "" {
		c.Listen = ":53"
	}
	if c.Upstream == "" {
		c.Upstream = DefaultUpstream
	}
	for _, a := range []string{c.Listen, c.Upstream} {
		if _, _, err := net.SplitHostPort(a); err != nil {
			return err
		}
	}
	for i, n := range c.Allow {
		n = strings.TrimSuffix(strings.ToLower(n), ".")
		var b strings.Builder
		for j, l := range strings.Split(n, ".") {
			if l == "" || len(l) > maxLabelLen {
				return fmt.Errorf("allow: bad name %q", c.Allow[i])
			}
			if j > 0 {
				b.WriteByte('.')
			}
			writeLabel(&b, []byte(l))
		}
		if b.String() != n || strings.HasSuffix(n, ".arpa") {
			return fmt.Errorf("allow: bad name %q", c.Allow[i])
		}
		c.Allow[i] = n
	}
	if c.LogDir == "" {
		return errors.New("log_dir is required")
	}
	return nil
}

// Server is a running hobkeep-dns.
type Server struct {
	cfg   *Config
	log   *slog.Logger
	allow map[string]bool
	ev    eventSink

	names *nameCache
	rl    *reporter

	// exchange sends a query upstream; tests replace it.
	exchange func(ctx context.Context, q []byte) ([]byte, error)
}

type eventSink interface {
	Append(egress.Event) error
}

// New builds a server. Events go to an egress log under cfg.LogDir.
func New(cfg *Config, log *slog.Logger) (*Server, error) {
	l, err := egress.OpenLog(cfg.LogDir, egress.SourceDNS)
	if err != nil {
		return nil, err
	}
	return newServer(cfg, log, l), nil
}

func newServer(cfg *Config, log *slog.Logger, sink eventSink) *Server {
	s := &Server{cfg: cfg, log: log, allow: map[string]bool{}, ev: sink, names: newNameCache()}
	for _, n := range cfg.Allow {
		s.allow[n] = true
	}
	s.exchange = s.udpExchange
	s.rl = newReporter(sink, log)
	return s
}

// handle answers one query from client. It never returns nil for a message
// that parsed far enough to have an ID.
func (s *Server) handle(ctx context.Context, msg []byte, client netip.Addr) []byte {
	h, q, err := parseQuery(msg)
	if err != nil {
		if len(msg) >= headerLen && h.Flags&flagQR == 0 {
			return response(h, nil, rcodeFormErr)
		}
		return nil
	}
	if h.opcode() != 0 {
		return response(h, &q, rcodeNotImp)
	}
	who := s.clientName(ctx, client)
	if q.Class != classIN || !s.allow[q.Name] {
		s.rl.denied(who, q.Name, typeName(q.Type), time.Now())
		return response(h, &q, rcodeNXDomain)
	}
	resp, err := s.exchange(ctx, msg)
	if err != nil {
		s.log.Warn("upstream DNS failed", "name", q.Name, "err", err)
		return response(h, &q, rcodeServFail)
	}
	s.rl.allowed(who, q.Name, typeName(q.Type), time.Now())
	return resp
}

// udpExchange forwards a query and returns the matching answer. The
// answer's ID and question must match the query.
func (s *Server) udpExchange(ctx context.Context, q []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", s.cfg.Upstream)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if _, err := c.Write(q); err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		r := buf[:n]
		if n >= headerLen && bytes.Equal(r[:2], q[:2]) && r[2]&0x80 != 0 && sameQuestion(q, r) {
			return bytes.Clone(r), nil
		}
	}
}

func sameQuestion(q, r []byte) bool {
	_, qq, err := parseQuery(q)
	if err != nil {
		return false
	}
	if len(r) < headerLen+len(qq.Raw) {
		return false
	}
	return bytes.EqualFold(r[headerLen:headerLen+len(qq.Raw)], qq.Raw)
}

// clientName finds the container behind an address with a PTR query to
// the embedded DNS, which answers "<container>.<network>".
func (s *Server) clientName(ctx context.Context, a netip.Addr) string {
	if !a.IsValid() {
		return "unknown"
	}
	a = a.Unmap()
	if n, ok := s.names.get(a, time.Now()); ok {
		return n
	}
	name := a.String()
	if a.Is4() {
		b := a.As4()
		ptr := fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", b[3], b[2], b[1], b[0])
		var id [2]byte
		_, _ = rand.Read(id[:])
		if q, err := buildQuery(binary.BigEndian.Uint16(id[:]), ptr, typePTR); err == nil {
			if r, err := s.exchange(ctx, q); err == nil {
				if t, ok := firstPTR(r); ok {
					name, _, _ = strings.Cut(t, ".")
				}
			}
		}
	}
	s.names.put(a, name, time.Now())
	return name
}

// nameCache maps client addresses to container names for a minute.
type nameCache struct {
	mu sync.Mutex
	m  map[netip.Addr]cached
}

type cached struct {
	name string
	at   time.Time
}

func newNameCache() *nameCache { return &nameCache{m: map[netip.Addr]cached{}} }

func (c *nameCache) get(a netip.Addr, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[a]
	if !ok || now.Sub(v.at) > time.Minute {
		return "", false
	}
	return v.name, true
}

func (c *nameCache) put(a netip.Addr, name string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= 4096 {
		clear(c.m)
	}
	c.m[a] = cached{name, now}
}

// Serve runs UDP and TCP listeners until ctx is done.
func (s *Server) Serve(ctx context.Context) error {
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(ctx, "udp", s.cfg.Listen)
	if err != nil {
		return err
	}
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Listen)
	if err != nil {
		_ = pc.Close()
		return err
	}
	return s.serve(ctx, pc, ln)
}

func (s *Server) serve(ctx context.Context, pc net.PacketConn, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = pc.Close()
		_ = ln.Close()
	}()
	go s.rl.run(ctx)
	s.log.Info("hobkeep-dns listening", "addr", pc.LocalAddr().String(), "allowed_names", len(s.allow))
	errc := make(chan error, 2)
	go func() { errc <- s.serveUDP(ctx, pc) }()
	go func() { errc <- s.serveTCP(ctx, ln) }()
	err := <-errc
	cancel()
	<-errc
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (s *Server) serveUDP(ctx context.Context, pc net.PacketConn) error {
	sem := make(chan struct{}, 256)
	buf := make([]byte, 4096)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		msg := bytes.Clone(buf[:n])
		select {
		case sem <- struct{}{}:
		default:
			continue // overloaded: drop, the client retries
		}
		go func() {
			defer func() { <-sem }()
			if r := s.handle(ctx, msg, addrOf(addr)); r != nil {
				if len(r) > 512 && !hasEDNS(msg) {
					r = truncate(r)
				}
				_, _ = pc.WriteTo(r, addr)
			}
		}()
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener) error {
	sem := make(chan struct{}, 64)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			_ = c.Close()
			continue
		}
		go func() {
			defer func() { <-sem }()
			defer c.Close()
			s.serveConn(ctx, c)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	client := addrOf(c.RemoteAddr())
	for range 32 {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(l[:]))
		if n < headerLen {
			return
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(c, msg); err != nil {
			return
		}
		r := s.handle(ctx, msg, client)
		if r == nil {
			return
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(r))) // #nosec G115 -- responses are under 64 KiB
		if _, err := c.Write(append(out, r...)); err != nil {
			return
		}
	}
}

func addrOf(a net.Addr) netip.Addr {
	switch v := a.(type) {
	case *net.UDPAddr:
		return v.AddrPort().Addr()
	case *net.TCPAddr:
		return v.AddrPort().Addr()
	}
	return netip.Addr{}
}

// hasEDNS reports whether a query carries any additional record (an OPT
// record in practice), meaning the client accepts more than 512 bytes.
func hasEDNS(q []byte) bool {
	h, err := parseHeader(q)
	return err == nil && h.ARCount > 0
}

// truncate returns just the header and question with TC set, telling the
// client to retry over TCP.
func truncate(r []byte) []byte {
	h, err := parseHeader(r)
	if err != nil {
		return r
	}
	_, end, err := readName(r, headerLen)
	if err != nil || h.QDCount != 1 || end+4 > len(r) {
		return r
	}
	out := bytes.Clone(r[:end+4])
	binary.BigEndian.PutUint16(out[2:], h.Flags|flagTC)
	binary.BigEndian.PutUint16(out[6:], 0)
	binary.BigEndian.PutUint16(out[8:], 0)
	binary.BigEndian.PutUint16(out[10:], 0)
	return out
}
