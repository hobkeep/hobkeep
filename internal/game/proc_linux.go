package game

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// Processes lists the programs of every process this user can see, by the
// file name in their command line. Windows games under Proton show up as
// their .exe.
func Processes() ([]string, error) {
	files, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- listed under /proc
		if err != nil {
			continue // ended meanwhile
		}
		arg0, _, _ := bytes.Cut(b, []byte{0})
		if n := baseName(string(arg0)); n != "" {
			out = append(out, n)
		}
	}
	return out, nil
}

func baseName(p string) string { return p[strings.LastIndexAny(p, `/\`)+1:] }
