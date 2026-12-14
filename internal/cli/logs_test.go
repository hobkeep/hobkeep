package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/stack"
)

// growingDocker writes one more line each time its log is read.
type growingDocker struct {
	start time.Time
	reads int
	stop  func()
}

func (d *growingDocker) Run(context.Context, time.Duration, ...string) ([]byte, error) {
	return []byte(`{"Names":"hobkeep-edge","State":"running"}`), nil
}

func (d *growingDocker) Logs(context.Context, time.Duration, ...string) ([]byte, error) {
	d.reads++
	var b strings.Builder
	for i := range d.reads {
		b.WriteString(d.start.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano) + " line" + string(rune('0'+i)) + "\n")
	}
	if d.reads == 3 {
		d.stop()
	}
	return []byte(b.String()), nil
}

func TestLogsFollowShowsEachLineOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &growingDocker{start: time.Now(), stop: cancel}
	oldD, oldE := stackDocker, logsEvery
	stackDocker = func(context.Context) (stack.Docker, error) { return d, nil }
	logsEvery = time.Second / 100
	t.Cleanup(func() { stackDocker, logsEvery = oldD, oldE })

	cmd := newLogsCmd(&options{})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"edge", "--follow"})
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"line0", "line1", "line2"} {
		if strings.Count(out.String(), l) != 1 {
			t.Errorf("%s in %q", l, out.String())
		}
	}
}
