// Package dnsguard is hobkeep-dns: the resolver every hobkeep container
// uses. It answers only the stack's own service names (by forwarding to
// Docker's embedded DNS) and returns NXDOMAIN for everything else, logging
// each query as an egress event.
//
// Containers on hobkeep's internal network have no route out, so this is
// not what blocks egress. It is what makes attempts visible: DNS is the
// first step of almost every outbound connection and the classic
// exfiltration channel when TCP is blocked.
//
// The DNS wire format is parsed here with a small bounds-checked parser
// rather than a third-party library, because every byte of a query comes
// from a container we treat as potentially compromised.
package dnsguard

import (
	"encoding/binary"
	"errors"
	"strconv"
	"strings"
)

// Wire-format constants (RFC 1035).
const (
	headerLen   = 12
	maxNameLen  = 255
	maxLabelLen = 63
	maxPointers = 16

	flagQR = 1 << 15
	flagAA = 1 << 10
	flagTC = 1 << 9
	flagRD = 1 << 8
	flagRA = 1 << 7

	rcodeOK       = 0
	rcodeFormErr  = 1
	rcodeServFail = 2
	rcodeNXDomain = 3
	rcodeNotImp   = 4
	rcodeRefused  = 5

	typeA    = 1
	typePTR  = 12
	typeAAAA = 28
	classIN  = 1
)

var errFormat = errors.New("malformed DNS message")

// header is the fixed DNS header.
type header struct {
	ID      uint16
	Flags   uint16
	QDCount uint16
	ANCount uint16
	NSCount uint16
	ARCount uint16
}

func parseHeader(b []byte) (header, error) {
	if len(b) < headerLen {
		return header{}, errFormat
	}
	return header{
		ID:      binary.BigEndian.Uint16(b[0:]),
		Flags:   binary.BigEndian.Uint16(b[2:]),
		QDCount: binary.BigEndian.Uint16(b[4:]),
		ANCount: binary.BigEndian.Uint16(b[6:]),
		NSCount: binary.BigEndian.Uint16(b[8:]),
		ARCount: binary.BigEndian.Uint16(b[10:]),
	}, nil
}

func (h header) opcode() int { return int(h.Flags>>11) & 0xf }
func (h header) rcode() int  { return int(h.Flags & 0xf) }

// question is a parsed question. Name is in presentation form: lowercase,
// no trailing dot, with bytes outside [a-z0-9_-] escaped as \DDD, so it is
// safe to log and compare. Raw keeps the wire bytes for echoing.
type question struct {
	Name  string
	Type  uint16
	Class uint16
	Raw   []byte // name + type + class, as received
}

// readName decodes a possibly compressed name starting at off. It returns
// the presentation name and the offset just past the name in the original
// position (not following pointers).
func readName(msg []byte, off int) (string, int, error) {
	var b strings.Builder
	end := -1
	total := 0
	hops := 0
	for {
		if off >= len(msg) {
			return "", 0, errFormat
		}
		l := int(msg[off])
		switch l & 0xc0 {
		case 0x00:
			off++
			if l == 0 {
				if end < 0 {
					end = off
				}
				name := b.String()
				if name == "" {
					name = "."
				}
				return name, end, nil
			}
			if l > maxLabelLen || off+l > len(msg) {
				return "", 0, errFormat
			}
			total += l + 1
			if total > maxNameLen {
				return "", 0, errFormat
			}
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			writeLabel(&b, msg[off:off+l])
			off += l
		case 0xc0:
			if off+1 >= len(msg) {
				return "", 0, errFormat
			}
			hops++
			if hops > maxPointers {
				return "", 0, errFormat
			}
			if end < 0 {
				end = off + 2
			}
			ptr := int(binary.BigEndian.Uint16(msg[off:]) & 0x3fff)
			if ptr >= off {
				return "", 0, errFormat // pointers must point backwards
			}
			off = ptr
		default:
			return "", 0, errFormat // 0x40/0x80 label types are obsolete
		}
	}
}

func writeLabel(b *strings.Builder, label []byte) {
	for _, c := range label {
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteByte(c)
		default:
			b.WriteByte('\\')
			s := strconv.Itoa(int(c))
			b.WriteString(strings.Repeat("0", 3-len(s)) + s)
		}
	}
}

// parseQuery checks a client query and returns its header and single
// question. Queries must not use compression in the question.
func parseQuery(msg []byte) (header, question, error) {
	h, err := parseHeader(msg)
	if err != nil {
		return h, question{}, err
	}
	if h.Flags&flagQR != 0 || h.QDCount != 1 || h.ANCount != 0 || h.NSCount != 0 {
		return h, question{}, errFormat
	}
	start := headerLen
	off := start
	for {
		if off >= len(msg) {
			return h, question{}, errFormat
		}
		l := int(msg[off])
		if l&0xc0 != 0 {
			return h, question{}, errFormat
		}
		off++
		if l == 0 {
			break
		}
		off += l
	}
	name, nend, err := readName(msg, start)
	if err != nil || nend != off {
		return h, question{}, errFormat
	}
	if off+4 > len(msg) {
		return h, question{}, errFormat
	}
	q := question{
		Name:  name,
		Type:  binary.BigEndian.Uint16(msg[off:]),
		Class: binary.BigEndian.Uint16(msg[off+2:]),
		Raw:   msg[start : off+4],
	}
	return h, q, nil
}

// response builds a reply with no records. The question is echoed when
// known; EDNS options from the query are dropped.
func response(h header, q *question, rcode int) []byte {
	out := make([]byte, headerLen, headerLen+260)
	flags := uint16(flagQR) | h.Flags&(0xf<<11) | h.Flags&flagRD | flagRA | uint16(rcode&0xf)
	binary.BigEndian.PutUint16(out[0:], h.ID)
	binary.BigEndian.PutUint16(out[2:], flags)
	if q != nil {
		binary.BigEndian.PutUint16(out[4:], 1)
		out = append(out, q.Raw...)
	}
	return out
}

// buildQuery makes a recursive query for name (dotted, no trailing dot).
func buildQuery(id uint16, name string, qtype uint16) ([]byte, error) {
	out := make([]byte, headerLen, headerLen+len(name)+6)
	binary.BigEndian.PutUint16(out[0:], id)
	binary.BigEndian.PutUint16(out[2:], flagRD)
	binary.BigEndian.PutUint16(out[4:], 1)
	for _, l := range strings.Split(name, ".") {
		if l == "" || len(l) > maxLabelLen {
			return nil, errFormat
		}
		out = append(out, byte(len(l))) // #nosec G115 -- len(l) <= 63, checked above
		out = append(out, l...)
	}
	out = append(out, 0)
	out = binary.BigEndian.AppendUint16(out, qtype)
	out = append(out, 0, classIN)
	return out, nil
}

// firstPTR returns the first PTR target in a response to a PTR query.
func firstPTR(msg []byte) (string, bool) {
	h, err := parseHeader(msg)
	if err != nil || h.Flags&flagQR == 0 || h.rcode() != rcodeOK || h.QDCount != 1 {
		return "", false
	}
	_, off, err := readName(msg, headerLen)
	if err != nil {
		return "", false
	}
	off += 4
	for range int(h.ANCount) {
		_, n, err := readName(msg, off)
		if err != nil || n+10 > len(msg) {
			return "", false
		}
		typ := binary.BigEndian.Uint16(msg[n:])
		rdlen := int(binary.BigEndian.Uint16(msg[n+8:]))
		rd := n + 10
		if rd+rdlen > len(msg) {
			return "", false
		}
		if typ == typePTR {
			target, _, err := readName(msg, rd)
			if err != nil {
				return "", false
			}
			return target, true
		}
		off = rd + rdlen
	}
	return "", false
}

// typeName renders a query type for logs.
func typeName(t uint16) string {
	switch t {
	case typeA:
		return "A"
	case 2:
		return "NS"
	case 5:
		return "CNAME"
	case 6:
		return "SOA"
	case typePTR:
		return "PTR"
	case 15:
		return "MX"
	case 16:
		return "TXT"
	case typeAAAA:
		return "AAAA"
	case 33:
		return "SRV"
	case 64:
		return "SVCB"
	case 65:
		return "HTTPS"
	case 255:
		return "ANY"
	}
	return "TYPE" + strconv.Itoa(int(t))
}
