package stack

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxLogLines is the most lines of one service Logs returns.
	MaxLogLines = 2000
	maxLogLine  = 4 << 10
)

// LogQuery says which log lines to return.
type LogQuery struct {
	Service string    // one service, with or without "hobkeep-"; "" for all
	Since   time.Time // only later lines, if set
	Lines   int       // the last lines of each service
}

// LogLine is one line a service wrote, safe to print on a terminal.
type LogLine struct {
	Service string    `json:"service"`
	Time    time.Time `json:"time"`
	Text    string    `json:"text"`
}

// logDocker is the part of *dockercli.Client that reads logs.
type logDocker interface {
	Logs(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error)
}

// ErrNoService means the stack has no such container.
var ErrNoService = errors.New("no such service")

// Logs returns log lines of the stack's containers, oldest first.
func Logs(ctx context.Context, d Docker, q LogQuery) ([]LogLine, error) {
	ld, ok := d.(logDocker)
	if !ok {
		return nil, errors.New("this Docker client cannot read logs")
	}
	if q.Lines < 1 || q.Lines > MaxLogLines {
		return nil, fmt.Errorf("lines must be 1 to %d", MaxLogLines)
	}
	// The names come from Docker, so a request can only name containers
	// that hobkeep made.
	rows, err := Status(ctx, d)
	if err != nil {
		return nil, err
	}
	var out []LogLine
	var names []string
	found := false
	for _, r := range rows {
		names = append(names, strings.TrimPrefix(r.Service, "hobkeep-"))
		if q.Service != "" && q.Service != r.Service && "hobkeep-"+q.Service != r.Service {
			continue
		}
		found = true
		args := []string{"--tail", strconv.Itoa(q.Lines)}
		if !q.Since.IsZero() {
			args = append(args, "--since", q.Since.UTC().Format(time.RFC3339Nano))
		}
		b, err := ld.Logs(ctx, 10*time.Second, append(args, r.Service)...)
		if err != nil {
			return nil, err
		}
		for _, l := range parseLog(r.Service, b) {
			if l.Time.After(q.Since) {
				out = append(out, l)
			}
		}
	}
	if q.Service != "" && !found {
		if len(names) == 0 {
			return nil, fmt.Errorf("%w: hobkeep is not running", ErrNoService)
		}
		return nil, fmt.Errorf("%w; there are: %s", ErrNoService, strings.Join(names, ", "))
	}
	slices.SortStableFunc(out, func(a, b LogLine) int {
		return cmp.Or(a.Time.Compare(b.Time), strings.Compare(a.Service, b.Service))
	})
	return out, nil
}

// parseLog reads docker logs --timestamps. A line without a time is the
// rest of one that was cut off, and is dropped.
func parseLog(service string, b []byte) []LogLine {
	var out []LogLine
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		ts, text, _ := strings.Cut(string(line), " ")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		out = append(out, LogLine{Service: service, Time: t, Text: cleanLog(text)})
	}
	return out
}

var ansiColour = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// cleanLog makes a container's text safe for a terminal. Colours are
// dropped; other control characters and invisible ones, which could move
// the cursor or reorder text, are shown as codes.
func cleanLog(s string) string {
	s = ansiColour.ReplaceAllString(strings.TrimRight(s, "\r"), "")
	if len(s) > maxLogLine {
		s = strings.ToValidUTF8(s[:maxLogLine], "") + " [cut]"
	}
	var b strings.Builder
	for i, r := range s {
		_, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			fmt.Fprintf(&b, `\u{%x}`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
