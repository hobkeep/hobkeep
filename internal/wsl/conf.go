// Package wsl holds what locks down hobkeep's dedicated WSL distro: its
// wsl.conf, the fstab line for a models folder on a Windows drive, and the
// Hyper-V firewall setting for the WSL VM.
//
// The distro must not be a bridge into Windows: no automatic /mnt/c, no
// launching Windows programs from Linux, no Windows PATH. Windows can
// still drive the distro (wsl -d hobkeep), which is how hobkeep.exe talks
// to the engine.
package wsl

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// DistroName is the dedicated distro.
const DistroName = "hobkeep"

// Conf is /etc/wsl.conf for the hobkeep distro.
//
//   - systemd runs the engine and rootless Docker as services.
//   - automount off: Windows drives are not mounted under /mnt; only the
//     fstab entries hobkeep writes (the models folder) are.
//   - interop off: Linux cannot start Windows programs (cmd.exe,
//     powershell.exe), so a compromised container that escapes to the
//     distro cannot reach Windows that way, and the Windows PATH is not
//     appended.
func Conf() []byte {
	return []byte(`# Written by hobkeep. hobkeep doctor --security checks these settings.
[boot]
systemd=true

[automount]
enabled=false
mountFsTab=true

[interop]
enabled=false
appendWindowsPath=false
`)
}

// Required are the settings Conf sets that the lockdown depends on, as
// section.key = value.
var Required = map[string]string{
	"automount.enabled":         "false",
	"automount.mountFsTab":      "true",
	"interop.enabled":           "false",
	"interop.appendWindowsPath": "false",
}

// CheckConf parses a wsl.conf and lists every lockdown setting that is
// missing or different. WSL reads booleans case-insensitively.
func CheckConf(b []byte) []string {
	got := map[string]string{}
	section := ""
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		switch {
		case line == "":
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
		default:
			k, v, ok := strings.Cut(line, "=")
			if ok {
				got[section+"."+strings.ToLower(strings.TrimSpace(k))] = strings.ToLower(strings.Trim(strings.TrimSpace(v), `"`))
			}
		}
	}
	var bad []string
	for _, k := range slices.Sorted(maps.Keys(Required)) {
		want := Required[k]
		if v := got[strings.ToLower(k)]; v != strings.ToLower(want) {
			if v == "" {
				v = "unset"
			}
			bad = append(bad, fmt.Sprintf("%s is %s, want %s", k, v, want))
		}
	}
	return bad
}

var winPathRE = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// FstabLine mounts one Windows folder (the models folder on, say, an
// external drive) into the distro with drvfs: noexec, nosuid, nodev,
// owned by uid:gid with no access for anyone else. Only that folder is
// mounted, never a whole drive. nofail lets the distro start without the
// drive: systemd would otherwise stop at an emergency prompt.
func FstabLine(winPath, mountPoint string, uid, gid int) (string, error) {
	if !winPathRE.MatchString(winPath) {
		return "", fmt.Errorf("%q is not an absolute Windows path", winPath)
	}
	p := strings.ReplaceAll(winPath, `\`, "/")
	rest := strings.Trim(p[2:], "/")
	if rest == "" {
		return "", errors.New("mount a folder, not a whole drive")
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%q: empty, . or .. path segment", winPath)
		}
	}
	if !strings.HasPrefix(mountPoint, "/") || strings.Contains(mountPoint, "..") {
		return "", fmt.Errorf("%q is not an absolute Linux path", mountPoint)
	}
	if uid < 0 || gid < 0 {
		return "", errors.New("uid and gid must not be negative")
	}
	src, err := fstabEscape(strings.ToUpper(p[:1]) + ":/" + rest)
	if err != nil {
		return "", err
	}
	dst, err := fstabEscape(mountPoint)
	if err != nil {
		return "", err
	}
	opts := fmt.Sprintf("metadata,uid=%d,gid=%d,umask=077,fmask=077,dmask=077,noexec,nosuid,nodev,nofail", uid, gid)
	return fmt.Sprintf("%s %s drvfs %s 0 0", src, dst, opts), nil
}

// fstabEscape escapes the characters fstab splits on, and refuses control
// characters, which could start a new fstab line.
func fstabEscape(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f:
			return "", fmt.Errorf("%q contains a control character", s)
		case r == ' ':
			b.WriteString(`\040`)
		case r == '\\':
			b.WriteString(`\134`)
		case r == '#':
			b.WriteString(`\043`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), nil
}
