package dnsguard

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/egress"
)

type memSink struct {
	mu  sync.Mutex
	evs []egress.Event
}

func (m *memSink) Append(e egress.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evs = append(m.evs, e)
	return nil
}

func (m *memSink) all() []egress.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]egress.Event(nil), m.evs...)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeUpstream answers A queries with 10.0.0.9 and PTR queries for
// 10.0.0.5 with "probe.hobkeep_core.".
func fakeUpstream(_ context.Context, q []byte) ([]byte, error) {
	h, qq, err := parseQuery(q)
	if err != nil {
		return nil, err
	}
	r := response(h, &qq, rcodeOK)
	r[2] |= byte(flagAA >> 8)
	switch {
	case qq.Type == typePTR && qq.Name == "5.0.0.10.in-addr.arpa":
		binary.BigEndian.PutUint16(r[6:], 1)
		target := []byte{5, 'p', 'r', 'o', 'b', 'e', 12, 'h', 'o', 'b', 'k', 'e', 'e', 'p', '_', 'c', 'o', 'r', 'e', 0}
		r = append(r, 0xc0, headerLen, 0, typePTR, 0, classIN, 0, 0, 0, 60, 0, byte(len(target)))
		r = append(r, target...)
	case qq.Type == typeA:
		binary.BigEndian.PutUint16(r[6:], 1)
		r = append(r, 0xc0, headerLen, 0, typeA, 0, classIN, 0, 0, 0, 60, 0, 4, 10, 0, 0, 9)
	}
	return r, nil
}

func newTestServer(t *testing.T, allow ...string) (*Server, *memSink) {
	t.Helper()
	cfg := &Config{Allow: allow, LogDir: t.TempDir()}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	sink := &memSink{}
	s := newServer(cfg, quiet, sink)
	s.exchange = fakeUpstream
	return s, sink
}

func query(t *testing.T, id uint16, name string, qtype uint16) []byte {
	t.Helper()
	q, err := buildQuery(id, name, qtype)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

var probe = netip.MustParseAddr("10.0.0.5")

func TestDeniedNameGetsNXDomainAndIsLogged(t *testing.T) {
	s, sink := newTestServer(t, "litellm")
	r := s.handle(context.Background(), query(t, 7, "Exfil-abc123.Attacker.example", typeTXT), probe)
	h, err := parseHeader(r)
	if err != nil || h.ID != 7 || h.rcode() != rcodeNXDomain || h.Flags&flagQR == 0 || h.QDCount != 1 {
		t.Fatalf("response %+v %v", h, err)
	}
	evs := sink.all()
	if len(evs) != 1 {
		t.Fatalf("events: %+v", evs)
	}
	e := evs[0]
	if e.Decision != egress.Denied || e.Client != "probe" || e.Dest != "exfil-abc123.attacker.example" || e.QType != "TXT" || e.Rule != ruleNotAllowlisted {
		t.Fatalf("event %+v", e)
	}
}

const typeTXT = 16

func TestAllowedNameIsForwardedAndDeduped(t *testing.T) {
	s, sink := newTestServer(t, "llama-swap")
	for i := range 3 {
		r := s.handle(context.Background(), query(t, uint16(i), "llama-swap", typeA), probe)
		h, _ := parseHeader(r)
		if h.rcode() != rcodeOK || h.ANCount != 1 {
			t.Fatalf("allowed: rcode %d an %d", h.rcode(), h.ANCount)
		}
	}
	evs := sink.all()
	if len(evs) != 1 || evs[0].Decision != egress.Allowed {
		t.Fatalf("allowed events not deduped: %+v", evs)
	}
}

func TestAllowMatchIsExact(t *testing.T) {
	s, _ := newTestServer(t, "litellm")
	for _, n := range []string{"litellm.attacker.example", "xlitellm", "litellm.hobkeep_core", "lite\\046llm"} {
		r := s.handle(context.Background(), query(t, 1, n, typeA), probe)
		if h, _ := parseHeader(r); h.rcode() != rcodeNXDomain {
			t.Errorf("%s: rcode %d", n, h.rcode())
		}
	}
	// A dot inside a label is not a label separator.
	q := []byte{0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 11, 'l', 'i', 't', 'e', 'l', 'l', 'm', '.', 'x', 'y', 'z', 0, 0, 1, 0, 1}
	if h, _ := parseHeader(s.handle(context.Background(), q, probe)); h.rcode() != rcodeNXDomain {
		t.Fatal("dot in label treated as separator")
	}
}

func TestDeniedFloodIsSummarised(t *testing.T) {
	s, sink := newTestServer(t)
	now := time.Now()
	for i := range 500 {
		s.rl.denied("probe", "x"+string(rune('a'+i%26))+".example", "A", now)
	}
	s.rl.flush(now)
	evs := sink.all()
	if len(evs) != deniedBurst+1 {
		t.Fatalf("%d events", len(evs))
	}
	last := evs[len(evs)-1]
	if last.Count != 500-deniedBurst || last.Rule != ruleSuppressed {
		t.Fatalf("summary %+v", last)
	}
}

func TestMalformedQueries(t *testing.T) {
	s, sink := newTestServer(t, "litellm")
	good := query(t, 9, "litellm", typeA)
	cases := map[string][]byte{
		"short":            {0, 1, 2},
		"response bit":     func() []byte { b := bytes.Clone(good); b[2] |= 0x80; return b }(),
		"two questions":    func() []byte { b := bytes.Clone(good); b[5] = 2; return b }(),
		"pointer in qname": {0, 9, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xc0, 0x0c, 0, 1, 0, 1},
		"truncated":        good[:len(good)-2],
		"long label":       append(append([]byte{0, 9, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 64}, bytes.Repeat([]byte{'a'}, 64)...), 0, 0, 1, 0, 1),
	}
	for name, q := range cases {
		r := s.handle(context.Background(), q, probe)
		if r == nil {
			continue // not a query at all: no answer
		}
		if h, _ := parseHeader(r); h.rcode() != rcodeFormErr {
			t.Errorf("%s: rcode %d", name, h.rcode())
		}
	}
	notQuery := bytes.Clone(good)
	notQuery[2] |= 0x80
	if s.handle(context.Background(), notQuery, probe) != nil {
		t.Fatal("answered a response (reflection)")
	}
	update := bytes.Clone(good)
	update[2] |= 5 << 3
	if h, _ := parseHeader(s.handle(context.Background(), update, probe)); h.rcode() != rcodeNotImp {
		t.Fatal("non-query opcode")
	}
	if len(sink.all()) != 0 {
		t.Fatal("malformed queries logged as events")
	}
}

func TestClientNameFallsBackToIP(t *testing.T) {
	s, sink := newTestServer(t)
	s.handle(context.Background(), query(t, 1, "a.example", typeA), netip.MustParseAddr("10.0.0.77"))
	if evs := sink.all(); evs[0].Client != "10.0.0.77" {
		t.Fatalf("client %q", evs[0].Client)
	}
}

func TestUpstreamFailureIsServFail(t *testing.T) {
	s, _ := newTestServer(t, "litellm")
	s.exchange = func(context.Context, []byte) ([]byte, error) { return nil, errors.New("down") }
	if h, _ := parseHeader(s.handle(context.Background(), query(t, 1, "litellm", typeA), probe)); h.rcode() != rcodeServFail {
		t.Fatal("want SERVFAIL")
	}
}

func TestServeUDPAndTCP(t *testing.T) {
	s, sink := newTestServer(t, "litellm")
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, pc, ln) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	c, err := net.Dial("udp", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write(query(t, 42, "evil.example", typeA))
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := parseHeader(buf[:n]); h.ID != 42 || h.rcode() != rcodeNXDomain {
		t.Fatalf("udp: %+v", h)
	}

	tc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
	q := query(t, 43, "litellm", typeA)
	_, _ = tc.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...))
	var l [2]byte
	if _, err := io.ReadFull(tc, l[:]); err != nil {
		t.Fatal(err)
	}
	r := make([]byte, binary.BigEndian.Uint16(l[:]))
	if _, err := io.ReadFull(tc, r); err != nil {
		t.Fatal(err)
	}
	if h, _ := parseHeader(r); h.ID != 43 || h.rcode() != rcodeOK || h.ANCount != 1 {
		t.Fatalf("tcp: %+v", h)
	}
	if len(sink.all()) != 2 {
		t.Fatalf("events: %+v", sink.all())
	}
}

func TestUDPExchangeChecksIDAndQuestion(t *testing.T) {
	up, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := up.ReadFrom(buf)
			if err != nil {
				return
			}
			q := bytes.Clone(buf[:n])
			h, qq, _ := parseQuery(q)
			// A spoofed answer with the wrong ID, then one for another name,
			// then the real one.
			bad := response(header{ID: h.ID + 1, Flags: h.Flags}, &qq, rcodeOK)
			_, _ = up.WriteTo(bad, addr)
			other := query(t, h.ID, "other.example", typeA)
			other[2] |= 0x80
			_, _ = up.WriteTo(other, addr)
			_, _ = up.WriteTo(response(h, &qq, rcodeOK), addr)
		}
	}()
	s, _ := newTestServer(t, "litellm")
	s.cfg.Upstream = up.LocalAddr().String()
	r, err := s.udpExchange(context.Background(), query(t, 99, "litellm", typeA))
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := parseHeader(r); h.ID != 99 || h.rcode() != rcodeOK {
		t.Fatalf("%+v", h)
	}
}

func TestTruncate(t *testing.T) {
	q := query(t, 5, "litellm", typeA)
	h, qq, _ := parseQuery(q)
	r := append(response(h, &qq, rcodeOK), bytes.Repeat([]byte{0}, 600)...)
	binary.BigEndian.PutUint16(r[6:], 3)
	tr := truncate(r)
	th, _ := parseHeader(tr)
	if th.Flags&flagTC == 0 || th.ANCount != 0 || len(tr) != headerLen+len(qq.Raw) {
		t.Fatalf("%+v len %d", th, len(tr))
	}
}

func TestConfigValidate(t *testing.T) {
	for _, c := range []Config{
		{LogDir: ""},
		{LogDir: "/x", Allow: []string{"a..b"}},
		{LogDir: "/x", Allow: []string{"bad name"}},
		{LogDir: "/x", Allow: []string{"1.0.0.10.in-addr.arpa"}},
		{LogDir: "/x", Listen: "nope"},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	c := Config{LogDir: "/x", Allow: []string{"LiteLLM."}}
	if err := c.Validate(); err != nil || c.Allow[0] != "litellm" || c.Upstream != DefaultUpstream {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestNameEscaping(t *testing.T) {
	msg := []byte{0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 3, 'a', 0x1b, ' ', 0, 0, 1, 0, 1}
	_, q, err := parseQuery(msg)
	if err != nil || q.Name != `a\027\032` || strings.ContainsAny(q.Name, "\x1b ") {
		t.Fatalf("%q %v", q.Name, err)
	}
}

func FuzzParseQuery(f *testing.F) {
	q, _ := buildQuery(1, "litellm", typeA)
	f.Add(q)
	f.Add([]byte{0, 9, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xc0, 0x0c, 0, 1, 0, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, qq, err := parseQuery(b)
		if err != nil {
			return
		}
		for _, c := range []byte(qq.Name) {
			if c < 0x21 || c > 0x7e {
				t.Fatalf("unescaped byte %#x in %q", c, qq.Name)
			}
		}
		if len(qq.Name) > 4*maxNameLen {
			t.Fatal("name too long")
		}
	})
}

func FuzzFirstPTR(f *testing.F) {
	r, _ := fakeUpstream(context.Background(), func() []byte { q, _ := buildQuery(1, "5.0.0.10.in-addr.arpa", typePTR); return q }())
	f.Add(r)
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = firstPTR(b)
		_ = truncate(b)
	})
}
