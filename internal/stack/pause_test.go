package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
)

// runtimeDocker is a Docker with at most one container, the runtime.
type runtimeDocker struct {
	state string // "" without a container
	fail  bool
	calls []string
}

func (d *runtimeDocker) Run(_ context.Context, _ time.Duration, args ...string) ([]byte, error) {
	if args[0] == "ps" {
		if d.state == "" {
			return nil, nil
		}
		return fmt.Appendf(nil, `{"Names":%q,"State":%q}`, ServiceRuntime, d.state), nil
	}
	d.calls = append(d.calls, strings.Join(args, " "))
	if d.fail {
		return nil, errors.New("docker failed")
	}
	switch args[0] {
	case "stop":
		d.state = "exited"
	case "start":
		d.state = "running"
	}
	return nil, nil
}

func TestPause(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	d := &runtimeDocker{state: "running"}
	if _, err := StartPause(ctx, d, root, "", false); err == nil || len(d.calls) != 0 {
		t.Fatalf("before the first up: %v %q", err, d.calls)
	}
	if err := os.MkdirAll(home.At(root).EdgeDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	paused := func() *Pause {
		p, err := Paused(root)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// A failed stop stays recorded, and the next try stops it.
	d.fail = true
	if _, err := StartPause(ctx, d, root, "cs2.exe", false); err == nil || paused() == nil {
		t.Fatalf("failed stop: %v", err)
	}
	d.fail = false
	p, err := StartPause(ctx, d, root, "other.exe", false)
	if err != nil || d.state != "exited" || p.Reason != "cs2.exe" {
		t.Fatalf("pause: %+v, state %s, %v", p, d.state, err)
	}

	// A failed start stays paused.
	d.fail = true
	if err := EndPause(ctx, d, root); err == nil || paused() == nil {
		t.Fatalf("failed start: %v", err)
	}
	d.fail = false
	if err := EndPause(ctx, d, root); err != nil || d.state != "running" || paused() != nil {
		t.Fatalf("resume: %v, state %s", err, d.state)
	}
	n := len(d.calls)
	if err := EndPause(ctx, d, root); err != nil || len(d.calls) != n {
		t.Errorf("resume while off: %v %q", err, d.calls[n:])
	}

	// With the stack down only the record changes.
	d.state = ""
	if _, err := StartPause(ctx, d, root, "", false); err != nil || paused() == nil {
		t.Errorf("pause while down: %v", err)
	}
	if err := EndPause(ctx, d, root); err != nil || paused() != nil || len(d.calls) != n {
		t.Errorf("resume while down: %v %q", err, d.calls[n:])
	}

	// A broken record counts as an error until game off removes it.
	if err := os.WriteFile(home.At(root).EdgePause(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Paused(root); err == nil {
		t.Error("broken record accepted")
	}
	if err := EndPause(ctx, d, root); err != nil || paused() != nil {
		t.Errorf("resume with a broken record: %v", err)
	}
}
