// Package dockercli runs the docker command-line client from a fixed path
// with a minimal environment. Callers validate every argument that comes
// from outside hobkeep before it reaches here.
package dockercli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Paths are the only places the docker CLI is run from: never $PATH.
var Paths = []string{
	"/usr/bin/docker", "/usr/local/bin/docker", "/opt/homebrew/bin/docker",
	`C:\Program Files\Docker\Docker\resources\bin\docker.exe`,
}

// Client runs docker.
type Client struct {
	path string
}

// ErrNotReachable means docker is installed but its daemon does not answer.
var ErrNotReachable = errors.New("docker daemon not reachable")

// Find returns a Client if docker is installed and the daemon answers, or
// an error saying which.
func Find(ctx context.Context) (*Client, error) {
	for _, p := range Paths {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			c := &Client{path: p}
			if _, err := c.Run(ctx, time.Minute, "version", "--format", "{{.Server.Version}}"); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrNotReachable, err)
			}
			return c, nil
		}
	}
	return nil, errors.New("docker CLI not found")
}

// Run runs docker with args and returns stdout.
func (c *Client) Run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	var stdout bytes.Buffer
	err := c.Stream(ctx, timeout, &stdout, nil, args...)
	return stdout.Bytes(), err
}

// Stream runs docker with stdout to w and stdin from in (may be nil).
func (c *Client) Stream(ctx context.Context, timeout time.Duration, w io.Writer, in io.Reader, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// #nosec G204 -- fixed absolute binary; callers validate arguments.
	cmd := exec.CommandContext(ctx, c.path, args...)
	cmd.Env = Env()
	// Docker's own helpers (credential helpers, compose) sit next to the
	// real binary: on a Mac, inside Docker.app, which a fixed PATH misses.
	if real, err := filepath.EvalSymlinks(c.path); err == nil {
		if dir := filepath.Dir(real); dir != "/usr/bin" && dir != "/bin" {
			cmd.Env[0] += string(os.PathListSeparator) + dir
		}
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = w, &stderr, in
	if err := cmd.Run(); err != nil {
		return &Error{Err: err, Stderr: strings.TrimSpace(stderr.String())}
	}
	return nil
}

// Logs returns the end of a container's log, stdout and stderr together,
// each line starting with its time.
func (c *Client) Logs(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// #nosec G204 -- fixed absolute binary; callers validate arguments.
	cmd := exec.CommandContext(ctx, c.path, append([]string{"logs", "--timestamps"}, args...)...)
	cmd.Env = Env()
	// Docker's own helpers (credential helpers, compose) sit next to the
	// real binary: on a Mac, inside Docker.app, which a fixed PATH misses.
	if real, err := filepath.EvalSymlinks(c.path); err == nil {
		if dir := filepath.Dir(real); dir != "/usr/bin" && dir != "/bin" {
			cmd.Env[0] += string(os.PathListSeparator) + dir
		}
	}
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out // one writer: exec keeps the order
	if err := cmd.Run(); err != nil {
		return nil, &Error{Err: err, Stderr: strings.TrimSpace(string(out.b[max(0, len(out.b)-1000):]))}
	}
	return out.b, nil
}

// tail keeps at least the last tailSize bytes written to it, so that a
// container cannot fill our memory with its log.
type tail struct{ b []byte }

const tailSize = 4 << 20

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if n := len(t.b) - tailSize; n > tailSize {
		t.b = append(t.b[:0], t.b[n:]...)
	}
	return len(p), nil
}

// Error is a failed docker command.
type Error struct {
	Err    error
	Stderr string
}

func (e *Error) Error() string { return fmt.Sprintf("docker: %v: %s", e.Err, e.Stderr) }

func (e *Error) Unwrap() error { return e.Err }

// IsNotFound reports whether err says the object does not exist.
func IsNotFound(err error) bool {
	var de *Error
	if !errors.As(err, &de) {
		return false
	}
	s := strings.ToLower(de.Stderr)
	return strings.Contains(s, "no such") || strings.Contains(s, "not found")
}

// Env passes through only what the client needs to find the daemon
// (rootless Docker lives under XDG_RUNTIME_DIR).
func Env() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	for _, k := range []string{"HOME", "USERPROFILE", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "XDG_RUNTIME_DIR", "SystemRoot", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
