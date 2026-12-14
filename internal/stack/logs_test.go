package stack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type logsDocker struct {
	logs map[string]string
	args []string
}

func (d *logsDocker) Run(context.Context, time.Duration, ...string) ([]byte, error) {
	var b strings.Builder
	for n := range d.logs {
		fmt.Fprintf(&b, "{\"Names\":%q,\"State\":\"running\"}\n", n)
	}
	return []byte(b.String()), nil
}

func (d *logsDocker) Logs(_ context.Context, _ time.Duration, args ...string) ([]byte, error) {
	d.args = append(d.args, strings.Join(args, " "))
	return []byte(d.logs[args[len(args)-1]]), nil
}

func TestLogs(t *testing.T) {
	d := &logsDocker{logs: map[string]string{
		ServiceEdge:  "of a cut line\n2026-12-13T10:00:01.5Z one\n2026-12-13T10:00:03Z three\n",
		ServiceWebUI: "2026-12-13T10:00:02Z \x1b[32mtwo\x1b[0m\r\n2026-12-13T10:00:04Z\n",
	}}
	got, err := Logs(context.Background(), d, LogQuery{Lines: 100})
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, l := range got {
		s = append(s, l.Text)
	}
	if strings.Join(s, "|") != "one|two|three|" {
		t.Errorf("%q", s)
	}
	since := time.Date(2026, 12, 13, 10, 0, 1, 5e8, time.UTC)
	d.args = nil
	got, err = Logs(context.Background(), d, LogQuery{Service: "edge", Since: since, Lines: 5})
	if err != nil || len(got) != 1 || got[0].Text != "three" || got[0].Service != ServiceEdge {
		t.Errorf("%+v %v", got, err)
	}
	if want := "--tail 5 --since 2026-12-13T10:00:01.5Z " + ServiceEdge; len(d.args) != 1 || d.args[0] != want {
		t.Errorf("docker logs %q, want %q", d.args, want)
	}
	for _, bad := range []string{"postgres", "--help", "hobkeep-"} {
		d.args = nil
		if _, err := Logs(context.Background(), d, LogQuery{Service: bad, Lines: 5}); !errors.Is(err, ErrNoService) || len(d.args) != 0 {
			t.Errorf("%q: %v, docker logs %q", bad, err, d.args)
		}
	}
	if _, err := Logs(context.Background(), d, LogQuery{Lines: MaxLogLines + 1}); err == nil {
		t.Error("too many lines accepted")
	}
}

func TestCleanLog(t *testing.T) {
	for in, want := range map[string]string{
		"plain é 日本":              "plain é 日本",
		"\x1b[1;31mred\x1b[0m":    "red",
		"\x1b]0;title\a\x1b[2J":   `\u{1b}]0;title\u{7}\u{1b}[2J`,
		"a\rb":                    `a\u{d}b`,
		"user\u202etxt.exe\u200b": `user\u{202e}txt.exe\u{200b}`,
		"bad \xff\x9b byte":       `bad \xff\x9b byte`,
	} {
		if got := cleanLog(in); got != want {
			t.Errorf("cleanLog(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanLog(strings.Repeat("é", maxLogLine)); len(got) > maxLogLine+10 || !strings.HasSuffix(got, "é [cut]") {
		t.Errorf("long line: %d bytes", len(got))
	}
}
