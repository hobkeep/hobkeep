//go:build darwin

package game

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// Processes lists the file names of running programs, from ps (which on
// macOS can see every user's processes' names).
func Processes() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "comm=").Output()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if n := baseName(strings.TrimSpace(line)); n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

func baseName(p string) string { return p[strings.LastIndexAny(p, `/\`)+1:] }
