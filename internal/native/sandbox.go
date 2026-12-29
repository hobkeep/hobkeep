package native

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Paths are what the runtime may touch.
type Paths struct {
	Programs []string // read and run
	Models   string   // read only
	Config   string   // llama-swap's config file, read only
	// Cache is the user's cache folder (getconf DARWIN_USER_CACHE_DIR):
	// only its Metal shader caches are open.
	Cache string
	// Temp is the runtime's own temporary folder, its TMPDIR.
	Temp string
}

// Profile is the macOS sandbox (SBPL) the runtime runs in. The last
// matching rule wins, so each deny comes before the allow it narrows.
//
// It may: read and run its own programs, read the models and its config,
// read the system's libraries, use the GPU, listen and connect on
// 127.0.0.1, and signal processes in the same sandbox (llama-swap stops
// llama-server). Everything else is denied, names included: a DNS lookup
// can carry data out, and the runtime never needs one.
func Profile(p Paths) (string, error) {
	q := func(s string) (string, error) {
		if !filepath.IsAbs(s) {
			return "", fmt.Errorf("sandbox: unusable path %q", s)
		}
		s = realPath(s)
		if strings.ContainsAny(s, "\"\\") || strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return "", fmt.Errorf("sandbox: unusable path %q", s)
		}
		return `"` + s + `"`, nil
	}
	var progs []string
	for _, d := range p.Programs {
		s, err := q(d)
		if err != nil {
			return "", err
		}
		progs = append(progs, "(subpath "+s+")")
	}
	models, err := q(p.Models)
	if err != nil {
		return "", err
	}
	config, err := q(p.Config)
	if err != nil {
		return "", err
	}
	var cache []string
	for _, d := range []string{filepath.Join(p.Cache, "com.apple.metal"), filepath.Join(p.Cache, "com.apple.gpuarchiver"), p.Temp} {
		s, err := q(d)
		if err != nil {
			return "", err
		}
		cache = append(cache, "(subpath "+s+")")
	}
	if len(progs) == 0 {
		return "", fmt.Errorf("sandbox: no programs")
	}
	all := strings.Join(progs, " ")
	return `(version 1)
(deny default)
(import "system.sb")

(allow process-exec ` + all + `)
(allow process-fork)
(allow signal (target same-sandbox))
(allow file-read* ` + all + ` (subpath ` + models + `) (literal ` + config + `))
(allow file-read-metadata)
(allow file-read* (subpath "/System") (subpath "/usr/lib") (subpath "/Library/Apple") (subpath "/private/var/db/timezone") (literal "/dev/null") (literal "/dev/urandom"))
(allow file-write* (literal "/dev/null"))
(allow sysctl-read)

; GPU (Metal): the driver, the shader compiler and its caches; and the
; runtime's own temporary folder. Not the rest of the user's temporary and
; cache folders, which hold other programs' files.
(allow iokit-open)
(allow iokit-get-properties)
(allow mach-lookup (global-name "com.apple.MTLCompilerService"))
(allow file-read* file-write* ` + strings.Join(cache, " ") + `)

; network: 127.0.0.1 only, no names
(deny network-bind (local ip "*:*"))
(deny network-outbound (remote ip "*:*"))
(deny network-outbound (literal "/private/var/run/mDNSResponder"))
(deny mach-lookup (global-name "com.apple.dnssd.service") (global-name "com.apple.mDNSResponder"))
(allow network-bind (local ip "localhost:*"))
(allow network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
`, nil
}

// realPath resolves symlinks, as the sandbox does before it matches a rule
// (/var is /private/var on macOS). A path that does not exist yet is
// resolved through its nearest existing parent.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}
