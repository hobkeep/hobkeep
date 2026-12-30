//go:build !windows

package native

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SandboxExec is macOS's sandbox runner.
const SandboxExec = "/usr/bin/sandbox-exec"

// Runtime describes one start of llama-swap.
type Runtime struct {
	Swap    string // llama-swap
	Profile string // the sandbox profile file
	Config  string // llama-swap's config file
	Port    int    // on 127.0.0.1
	Key     string // the upstream key
	Temp    string // TMPDIR, the folder Paths.Temp opens
	Log     *os.File
}

// Proc is a running runtime.
type Proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

// Start runs llama-swap in the sandbox and waits until it answers. The
// environment is built from scratch, so nothing of the caller's leaks in.
func (r Runtime) Start(ctx context.Context) (*Proc, error) {
	if r.Port < 1 || r.Port > 65535 || r.Key == "" || r.Temp == "" {
		return nil, errors.New("native: port, key and temp folder are required")
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Port))
	// #nosec G204 -- fixed program; the arguments are hobkeep's own paths
	cmd := exec.Command(SandboxExec, "-f", r.Profile, r.Swap, "--config", r.Config, "--listen", addr)
	cmd.Env = []string{EnvKey + "=" + r.Key, "PATH=/usr/bin:/bin", "TMPDIR=" + r.Temp + "/", "HOME=/var/empty"}
	cmd.Dir = filepath.Dir(r.Config)
	cmd.Stdout, cmd.Stderr = r.Log, r.Log
	// Its own process group, so Stop reaches llama-server too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &Proc{cmd: cmd, done: make(chan struct{})}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	if err := p.ready(ctx, "http://"+addr+"/health"); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

func (p *Proc) ready(ctx context.Context, url string) error {
	c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	limit := time.After(30 * time.Second)
	for {
		select {
		case <-p.done:
			return fmt.Errorf("the model runtime exited at start: %v", p.err)
		case <-ctx.Done():
			return ctx.Err()
		case <-limit:
			return errors.New("the model runtime did not answer within 30 seconds")
		case <-time.After(200 * time.Millisecond):
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if resp, err := c.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
	}
}

// Done is closed when the runtime exits.
func (p *Proc) Done() <-chan struct{} { return p.done }

// Stop asks the runtime to stop, then kills what is left after ten seconds.
func (p *Proc) Stop() {
	pg := -p.cmd.Process.Pid
	_ = syscall.Kill(pg, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
	}
	_ = syscall.Kill(pg, syscall.SIGKILL)
	<-p.done
}

// UserCacheDir is the user's cache folder, where Metal keeps compiled
// shaders.
func UserCacheDir(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "/usr/bin/getconf", "DARWIN_USER_CACHE_DIR").Output()
	if err != nil {
		return "", fmt.Errorf("getconf DARWIN_USER_CACHE_DIR: %w", err)
	}
	d := strings.TrimSpace(string(out))
	if !filepath.IsAbs(d) {
		return "", fmt.Errorf("odd user cache folder %q", d)
	}
	return d, nil
}
