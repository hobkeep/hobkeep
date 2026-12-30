package hardware

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Machine describes a captured fixture directory (machine.json).
type Machine struct {
	GOOS        string `json:"goos"`
	GOARCH      string `json:"goarch"`
	Description string `json:"description,omitempty"`
	// Source is "captured" (real outputs from `hobkeep hardware capture`) or
	// "synthetic" (hand-written from documented formats, to be replaced by a
	// real capture).
	Source string `json:"source"`
}

const machineFile = "machine.json"

// probesFor lists the probes Detect runs on goos.
func probesFor(goos string, wsl bool) []Probe {
	switch goos {
	case "linux":
		p := []Probe{probeNvidiaQuery, probeNvidiaVersion, probeLsblk, probeDf}
		if wsl {
			p = append(p, probeWindows)
		}
		return p
	case "darwin":
		return []Probe{probeSysctl, probeVMStat, probeSPDisplays, probeSPStorage}
	case "windows":
		return []Probe{probeWindows, probeNvidiaQuery, probeNvidiaVersion}
	}
	return nil
}

var sysfsGPUFiles = []string{"vendor", "device", "class", "uevent", "mem_info_vram_total", "mem_info_vram_used", "resource"}

// Capture writes the raw output of every probe and file Detect reads into
// dir, scrubbed of identifiers, so it can be replayed as a test fixture or
// attached to a bug report. It returns the files written.
func Capture(ctx context.Context, src Sources, dir string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := newScrubber()
	var written []string
	write := func(rel string, data []byte) error {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return err
		}
		written = append(written, rel)
		return nil
	}

	wsl := false
	if src.GOOS == "linux" && src.FS != nil {
		files := []string{fileCPUInfo, fileMemInfo, fileOSRelease}
		if cards, err := fs.ReadDir(src.FS, "sys/class/drm"); err == nil {
			for _, c := range cards {
				if drmCard.MatchString(c.Name()) {
					for _, f := range sysfsGPUFiles {
						files = append(files, path.Join("sys/class/drm", c.Name(), "device", f))
					}
					drm := path.Join("sys/class/drm", c.Name(), "device", "drm")
					if nodes, err := fs.ReadDir(src.FS, drm); err == nil {
						for _, n := range nodes {
							if drmRender.MatchString(n.Name()) {
								files = append(files, path.Join(drm, n.Name(), "dev"))
							}
						}
					}
				}
			}
		}
		for _, f := range files {
			b, err := fs.ReadFile(src.FS, f)
			if err != nil {
				continue
			}
			if f == fileOSRelease {
				wsl = isWSL(b)
			}
			if err := write(path.Join("root", f), s.text(b)); err != nil {
				return written, err
			}
		}
	}

	for _, p := range probesFor(src.GOOS, wsl) {
		out, err := src.Runner.Run(ctx, p)
		if errors.Is(err, ErrProbeUnavailable) {
			continue
		}
		if err != nil {
			if werr := write(p.ID+".err", s.text([]byte(err.Error()))); werr != nil {
				return written, werr
			}
			continue
		}
		if err := write(p.ID+".out", s.probe(p, out)); err != nil {
			return written, err
		}
	}

	m, _ := json.MarshalIndent(Machine{GOOS: src.GOOS, GOARCH: src.GOARCH, Source: "captured"}, "", "  ")
	if err := write(machineFile, append(m, '\n')); err != nil {
		return written, err
	}
	return written, nil
}

// scrubber removes identifiers from captured output: serial numbers,
// UUIDs, the user name and the host name. Hardware models and sizes stay;
// they are what the fixture is for.
type scrubber struct {
	replacer *strings.Replacer
}

var (
	uuidRe        = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	serialLineRe  = regexp.MustCompile(`(?im)^(\s*serial[^:\n]*:).*$`)
	sensitiveKey  = regexp.MustCompile(`(?i)serial|uuid|guid|displayid|smart_status|^spdisplays_ndrvs$`)
	jsonProbes    = map[string]bool{ProbeSPDisplays: true, ProbeSPStorage: true, ProbeWindowsInvent: true}
	minScrubbable = 3
)

func newScrubber() scrubber {
	var pairs []string
	if u, err := user.Current(); err == nil {
		name := u.Username
		if i := strings.LastIndexAny(name, `\/`); i >= 0 { // DOMAIN\user on Windows
			name = name[i+1:]
		}
		if len(name) >= minScrubbable {
			pairs = append(pairs, name, "user")
		}
	}
	if h, err := os.Hostname(); err == nil && len(h) >= minScrubbable {
		pairs = append(pairs, h, "host")
	}
	return scrubber{replacer: strings.NewReplacer(pairs...)}
}

func (s scrubber) text(b []byte) []byte {
	out := uuidRe.ReplaceAll(b, []byte("00000000-0000-0000-0000-000000000000"))
	out = serialLineRe.ReplaceAll(out, []byte("$1 REDACTED"))
	return []byte(s.replacer.Replace(string(out)))
}

func (s scrubber) probe(p Probe, out []byte) []byte {
	if jsonProbes[p.ID] {
		if i := bytes.IndexByte(out, '{'); i >= 0 {
			var v any
			if json.Unmarshal(out[i:], &v) == nil {
				if b, err := json.MarshalIndent(dropKeys(v), "", "  "); err == nil {
					return s.text(append(b, '\n'))
				}
			}
		}
	}
	return s.text(out)
}

func dropKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if sensitiveKey.MatchString(k) {
				delete(t, k)
				continue
			}
			t[k] = dropKeys(val)
		}
	case []any:
		for i := range t {
			t[i] = dropKeys(t[i])
		}
	}
	return v
}

// FixtureRunner replays probe output captured by Capture.
type FixtureRunner struct{ Dir string }

// Run returns <Dir>/<probe ID>.out, or the error recorded in .err.
func (f FixtureRunner) Run(_ context.Context, p Probe) ([]byte, error) {
	root, err := os.OpenRoot(f.Dir) // confines reads to the fixture directory
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(p.ID + ".out")
	if err == nil {
		return b, nil
	}
	if msg, err2 := root.ReadFile(p.ID + ".err"); err2 == nil {
		return nil, errors.New(strings.TrimSpace(string(msg)))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", p.ID, ErrProbeUnavailable)
	}
	return nil, err
}

// FixtureSources returns Sources that replay a directory written by Capture.
func FixtureSources(dir string) (Sources, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Sources{}, err
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(machineFile)
	if err != nil {
		return Sources{}, err
	}
	var m Machine
	if err := json.Unmarshal(b, &m); err != nil {
		return Sources{}, fmt.Errorf("%s: %w", machineFile, err)
	}
	src := Sources{GOOS: m.GOOS, GOARCH: m.GOARCH, Runner: FixtureRunner{Dir: dir}}
	if fi, err := os.Stat(filepath.Join(dir, "root")); err == nil && fi.IsDir() {
		src.FS = os.DirFS(filepath.Join(dir, "root"))
	}
	return src, nil
}
