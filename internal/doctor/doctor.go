// Package doctor checks a hobkeep install: that it works, and that its
// secure defaults are still in place on the running system (not just in
// the generated files).
//
// Every check returns pass, warn, fail or skip with a one-line fix. Any
// fail makes `hobkeep doctor` exit non-zero, so scripts and CI can gate
// on it.
package doctor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/stack"
)

// Status of a check.
type Status string

// Statuses.
const (
	Pass Status = "pass"
	Warn Status = "warn"
	Fail Status = "fail"
	Skip Status = "skip"
)

// Result is one check's outcome.
type Result struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	// Detail says what was found; Fix says what to do about a warn or
	// fail.
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Report is every result.
type Report struct {
	Time    time.Time `json:"time"`
	Results []Result  `json:"results"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool {
	for _, x := range r.Results {
		if x.Status == Fail {
			return true
		}
	}
	return false
}

// Counts returns how many results have each status.
func (r Report) Counts() map[Status]int {
	c := map[Status]int{}
	for _, x := range r.Results {
		c[x.Status]++
	}
	return c
}

// Env is what the checks run against. Nil fields skip their checks.
type Env struct {
	// Root is the hobkeep directory.
	Root string
	// NoDocker leaves out the Docker checks (on Windows the stack's Docker
	// is inside the distro, which runs its own doctor).
	NoDocker bool
	// Docker runs the docker CLI; nil when Docker is unavailable.
	Docker stack.Docker
	// WSLConf reads /etc/wsl.conf; nil when not inside WSL.
	WSLConf func() ([]byte, error)
	// Native means models run outside Docker (macOS): the egress probe
	// tries hobkeep-edge's namespace instead of the ingress network, and
	// NativeChecks are added.
	Native       bool
	NativeChecks func(context.Context) []Result
	// SkipEgress leaves out the live egress probe.
	SkipEgress bool
	Now        func() time.Time
}

// Run runs every check.
func Run(ctx context.Context, env Env) Report {
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	r := Report{Time: now().UTC()}
	r.Results = append(r.Results, checkHome(env.Root)...)
	r.Results = append(r.Results, checkDisk(env.Root), checkCatalog(env.Root, now()))
	r.Results = append(r.Results, checkWSL(env.WSLConf))
	if !env.NoDocker {
		r.Results = append(r.Results, checkDocker(ctx, env)...)
	}
	if env.NativeChecks != nil {
		r.Results = append(r.Results, env.NativeChecks(ctx)...)
	}
	return r
}

func result(id, title string, st Status, detail, fix string) Result {
	return Result{ID: id, Title: title, Status: st, Detail: detail, Fix: fix}
}

// joinMax lists at most n items, then "and N more".
func joinMax(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(items[:n], "; "), len(items)-n)
}
