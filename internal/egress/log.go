// Package egress records and reads outbound-connection events: DNS queries
// from containers, model downloads, and (later) host firewall decisions.
//
// Events are append-only JSON lines, one file per source per UTC day, under
// <hobkeep dir>/logs/egress/. Each source writes only its own files, so two
// writers never share a file across a bind mount. Every event is fsynced
// before Append returns: the log is the write-ahead record, and a crash must
// not lose an attempt that was already blocked.
//
// Destination names come from untrusted clients (a DNS exfiltration attempt
// controls the whole query name). They are stored as escaped presentation
// text and must be passed through Printable before reaching a terminal.
package egress

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Sources.
const (
	SourceDNS        = "dns"
	SourceDownloader = "downloader"
	SourceHost       = "host"
	SourceUpdater    = "updater"
)

// Decisions.
const (
	Allowed = "allowed"
	Denied  = "denied"
)

// DefaultRetention is how long event files are kept.
const DefaultRetention = 30 * 24 * time.Hour

// MaxLine caps one event line, on write and on read.
const MaxLine = 16 << 10

// Event is one outbound attempt or decision.
type Event struct {
	Time     time.Time `json:"time"`
	Source   string    `json:"source"`
	Client   string    `json:"client,omitempty"` // container name, or IP if unknown
	Dest     string    `json:"dest"`             // DNS name or host
	QType    string    `json:"qtype,omitempty"`
	Port     int       `json:"port,omitempty"`
	Decision string    `json:"decision"`
	Rule     string    `json:"rule"`
	Bytes    int64     `json:"bytes,omitempty"`
	// Count is set when one line stands for several identical events,
	// e.g. suppressed repeats.
	Count int    `json:"count,omitempty"`
	Note  string `json:"note,omitempty"`
}

var sourceRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// fileRE matches event files: egress-<source>-<YYYY-MM-DD>.jsonl.
var fileRE = regexp.MustCompile(`^egress-([a-z][a-z0-9-]{0,31})-(\d{4}-\d{2}-\d{2})\.jsonl$`)

const dayLayout = "2006-01-02"

func fileName(source string, day time.Time) string {
	return "egress-" + source + "-" + day.UTC().Format(dayLayout) + ".jsonl"
}

// Log appends events for one source.
type Log struct {
	dir       string
	source    string
	Retention time.Duration
	Now       func() time.Time

	mu  sync.Mutex
	f   *os.File
	day string
}

// OpenLog prepares dir (0700) for appending events from source.
func OpenLog(dir, source string) (*Log, error) {
	if !sourceRE.MatchString(source) {
		return nil, fmt.Errorf("bad source %q", source)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Log{dir: dir, source: source, Retention: DefaultRetention, Now: time.Now}, nil
}

// Append writes e and syncs it to disk. Time and Source are filled in if
// empty.
func (l *Log) Append(e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.Time.IsZero() {
		e.Time = l.Now()
	}
	e.Time = e.Time.UTC()
	e.Source = l.source
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(b) >= MaxLine {
		return errors.New("event too large")
	}
	if err := l.rotate(e.Time); err != nil {
		return err
	}
	b = append(b, '\n')
	if _, err := l.f.Write(b); err != nil {
		return err
	}
	return l.f.Sync()
}

func (l *Log) rotate(t time.Time) error {
	day := t.Format(dayLayout)
	if l.f != nil && day == l.day {
		return nil
	}
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	p := filepath.Join(l.dir, fileName(l.source, t))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) // #nosec G304 -- fixed name pattern inside the log dir
	if err != nil {
		return err
	}
	l.f, l.day = f, day
	l.prune(t)
	return nil
}

// prune removes this source's files older than the retention period.
func (l *Log) prune(now time.Time) {
	ents, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-l.Retention)
	for _, e := range ents {
		m := fileRE.FindStringSubmatch(e.Name())
		if m == nil || m[1] != l.source || !e.Type().IsRegular() {
			continue
		}
		d, err := time.Parse(dayLayout, m[2])
		if err != nil {
			continue
		}
		if d.Add(24 * time.Hour).Before(cutoff) {
			_ = os.Remove(filepath.Join(l.dir, e.Name()))
		}
	}
}

// Close closes the current file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// Printable makes an untrusted string safe for a terminal: control
// characters, escape sequences and non-ASCII are shown as \xNN or \u{...}.
func Printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r >= 0x20 && r < 0x7f:
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u{%x}`, r)
		}
	}
	return b.String()
}
