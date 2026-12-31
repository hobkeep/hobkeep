// Package system installs and removes hobkeep's system service on Linux: a
// dedicated unprivileged user (_hobkeep) that owns the hobkeep directory,
// runs its own rootless Docker daemon and runs the engine. The login user
// reaches the engine only through its socket, as a member of the hobkeep
// group. A compromised container or engine then holds _hobkeep's rights,
// not the login user's: no home directory, SSH keys, browser profile or
// cloud credentials.
//
// Every change is recorded in a root-owned manifest before it is made, so
// Uninstall reverses exactly what Install did and nothing else.
package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

// Fixed names and locations.
const (
	User         = "_hobkeep"
	Group        = "hobkeep"
	HomeDir      = "/var/lib/hobkeep"
	DataDir      = HomeDir + "/data" // HOBKEEP_HOME for the service
	BinaryDir    = "/usr/local/lib/hobkeep"
	BinaryPath   = BinaryDir + "/hobkeep"
	EngineUnit   = "hobkeep-engine.service"
	DockerUnit   = "hobkeep-docker.service"
	EngineUnitAt = "/etc/systemd/system/" + EngineUnit
	DockerUnitAt = "/etc/systemd/user/" + DockerUnit
	TmpfilesAt   = "/etc/tmpfiles.d/hobkeep.conf"
	// GPURulesAt gives the service user access to AMD GPUs' render nodes.
	GPURulesAt   = "/etc/udev/rules.d/70-hobkeep-gpu.rules"
	SocketPath   = "/run/hobkeep/engine.sock"
	ManifestDir  = "/etc/hobkeep"
	ManifestPath = ManifestDir + "/system.jsonl"
)

// Tools are looked up in these directories only, never $PATH.
var toolDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin", "/usr/local/bin"}

// Runner runs a system command as root.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Options configure Install and Uninstall.
type Options struct {
	// LoginUser is the person's account, added to the hobkeep group.
	LoginUser string
	// Binary is the hobkeep executable to install.
	Binary string
	// Root prefixes every path (tests use a fake tree). Empty means "/".
	Root string
	// Runner runs commands; nil means the real one.
	Runner Runner
	// Out receives progress lines.
	Out io.Writer
	// SkipChecks skips the root/systemd/tool preconditions (tests only).
	SkipChecks bool
	// WaitTimeout bounds the wait for the engine socket; 0 skips it.
	WaitTimeout time.Duration
}

func (o *Options) path(p string) string {
	if o.Root == "" {
		return p
	}
	return filepath.Join(o.Root, p)
}

func (o *Options) say(format string, a ...any) {
	if o.Out != nil {
		fmt.Fprintf(o.Out, format+"\n", a...)
	}
}

// tool finds a system tool by name in toolDirs.
func (o *Options) tool(name string) (string, error) {
	for _, d := range toolDirs {
		p := filepath.Join(d, name)
		if fi, err := os.Stat(o.path(p)); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found in %s", name, strings.Join(toolDirs, ", "))
}

func (o *Options) run(ctx context.Context, name string, args ...string) error {
	p, err := o.tool(name)
	if err != nil && o.SkipChecks {
		p, err = name, nil
	}
	if err != nil {
		return err
	}
	out, err := o.Runner.Run(ctx, p, args...)
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// etc returns the account database view: getent through the runner, so
// NSS-provided accounts are seen.
func (o *Options) etc(ctx context.Context) etc {
	return etc{root: o.Root, getent: func(db, key string) ([]string, error) {
		p, err := o.tool("getent")
		if err != nil && o.SkipChecks {
			p, err = "getent", nil
		}
		if err != nil {
			return nil, err
		}
		out, err := o.Runner.Run(ctx, p, db, key)
		line := strings.TrimSpace(string(out))
		if err != nil {
			if line == "" {
				return nil, nil // getent exits 2 when there is no such entry
			}
			return nil, fmt.Errorf("getent %s %s: %w: %s", db, key, err, line)
		}
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		return strings.Split(line, ":"), nil
	}}
}

// ExecRunner runs commands with a minimal environment.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- absolute tool path from toolDirs; arguments built here
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.Bytes(), err
}

func (o *Options) defaults() error {
	if o.Runner == nil {
		o.Runner = ExecRunner{}
	}
	if o.LoginUser == "" {
		return errors.New("no login user: run with sudo, or pass --login-user")
	}
	if o.LoginUser == "root" || o.LoginUser == User {
		return fmt.Errorf("login user %q is not allowed: name the account you use day to day", o.LoginUser)
	}
	return nil
}

// preflight checks what Install needs and returns the rootless Docker
// launcher's path.
func (o *Options) preflight() (string, error) {
	if o.SkipChecks {
		return "/usr/bin/dockerd-rootless.sh", nil
	}
	if os.Geteuid() != 0 {
		return "", errors.New("hobkeep system install must run as root (sudo)")
	}
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		return "", errors.New("systemd is not running; the system service needs systemd")
	}
	var missing []string
	for _, t := range []string{"useradd", "usermod", "userdel", "groupadd", "groupdel", "gpasswd", "getent", "runuser", "loginctl", "systemctl", "newuidmap", "newgidmap", "rootlesskit"} {
		if _, err := o.tool(t); err != nil {
			missing = append(missing, t)
		}
	}
	d, err := o.tool("dockerd-rootless.sh")
	if err != nil {
		missing = append(missing, "dockerd-rootless.sh")
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("missing: %s. Install Docker's rootless extras and uidmap first, for example: "+
			"sudo apt-get install docker-ce-rootless-extras uidmap (the package also installs the AppArmor profile rootlesskit needs on Ubuntu 24.04 and later)",
			strings.Join(missing, ", "))
	}
	return d, nil
}

// Install creates the service user, group, rootless Docker daemon and
// engine service. It is safe to run again: steps already recorded are
// skipped, and the binary and unit files are refreshed.
func Install(ctx context.Context, o Options) error {
	if err := o.defaults(); err != nil {
		return err
	}
	dockerd, err := o.preflight()
	if err != nil {
		return err
	}
	e := o.etc(ctx)
	login, err := e.user(o.LoginUser)
	if err != nil {
		return err
	}
	if login == nil || login.UID == 0 {
		return fmt.Errorf("login user %q not found in /etc/passwd (or is uid 0)", o.LoginUser)
	}

	if err := os.MkdirAll(o.path(ManifestDir), 0o700); err != nil {
		return err
	}
	m, err := manifest.Open(o.path(ManifestPath))
	if err != nil {
		return err
	}
	defer m.Close()

	// 1. Group.
	if !m.Has(manifest.KindGroup, Group) {
		g, err := e.group(Group)
		if err != nil {
			return err
		}
		if g != nil {
			return fmt.Errorf("group %q already exists and hobkeep did not create it; remove it or resolve the clash first", Group)
		}
		o.say("Creating group %s", Group)
		if err := m.Record(manifest.KindGroup, Group, nil, func() error {
			return o.run(ctx, "groupadd", "--system", Group)
		}); err != nil {
			return err
		}
	}

	// 2. User: system account, own primary group, no password, no shell.
	if !m.Has(manifest.KindUser, User) {
		u, err := e.user(User)
		if err != nil {
			return err
		}
		if u != nil {
			return fmt.Errorf("user %q already exists and hobkeep did not create it", User)
		}
		o.say("Creating user %s (home %s, no login shell)", User, HomeDir)
		if err := m.Record(manifest.KindUser, User, map[string]string{"home": HomeDir}, func() error {
			return o.run(ctx, "useradd", "--system", "--user-group", "--groups", Group,
				"--home-dir", HomeDir, "--create-home", "--shell", "/usr/sbin/nologin",
				"--comment", "hobkeep service", User)
		}); err != nil {
			return err
		}
	}
	svc, err := e.user(User)
	if err != nil {
		return err
	}
	if svc == nil || svc.UID == 0 {
		return fmt.Errorf("user %s missing after useradd", User)
	}
	if err := os.Chmod(o.path(HomeDir), 0o700); err != nil { // #nosec G302 -- a directory: 0700 is owner-only
		return fmt.Errorf("restrict %s: %w", HomeDir, err)
	}

	// 3. Subordinate ids for rootless Docker.
	if !m.Has(manifest.KindSubIDs, User) {
		uids, gids, err := e.ownSubIDs(User)
		if err != nil {
			return err
		}
		if len(uids) == 0 || len(gids) == 0 {
			start, err := e.freeSubIDs()
			if err != nil {
				return err
			}
			r := fmt.Sprintf("%d-%d", start, start+subIDCount-1)
			o.say("Giving %s subordinate ids %s", User, r)
			if err := m.Record(manifest.KindSubIDs, User, map[string]string{"range": r}, func() error {
				return o.run(ctx, "usermod", "--add-subuids", r, "--add-subgids", r, User)
			}); err != nil {
				return err
			}
		}
	}

	// 4. The login user joins the hobkeep group.
	memberID := o.LoginUser + ":" + Group
	if !m.Has(manifest.KindGroupMember, memberID) {
		in, err := e.inGroup(o.LoginUser, Group)
		if err != nil {
			return err
		}
		if !in {
			o.say("Adding %s to group %s", o.LoginUser, Group)
			if err := m.Record(manifest.KindGroupMember, memberID, map[string]string{"user": o.LoginUser, "group": Group}, func() error {
				// gpasswd, not usermod: the login user may come from NSS
				// rather than /etc/passwd, which usermod insists on.
				return o.run(ctx, "gpasswd", "--add", o.LoginUser, Group)
			}); err != nil {
				return err
			}
		}
	}

	// 5. Files: the binary (root-owned, so the service cannot replace its
	// own executable), the two units and the tmpfiles entry.
	if err := o.writeFile(m, BinaryPath, 0o755, func(w io.Writer) error {
		f, err := os.Open(o.Binary) // #nosec G304 -- our own executable
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	}); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	if err := o.writeFile(m, DockerUnitAt, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, dockerUserUnit(dockerd))
		return err
	}); err != nil {
		return err
	}
	if err := o.writeFile(m, EngineUnitAt, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, engineUnit(svc.UID))
		return err
	}); err != nil {
		return err
	}
	if err := o.writeFile(m, TmpfilesAt, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, tmpfiles)
		return err
	}); err != nil {
		return err
	}
	if err := o.run(ctx, "systemd-tmpfiles", "--create", TmpfilesAt); err != nil {
		return err
	}
	if err := o.gpuAccess(ctx, m, svc.UID); err != nil {
		return err
	}

	// 6. Linger: the service user's systemd manager (and its Docker) runs
	// without anyone logged in as it.
	if !m.Has(manifest.KindLinger, User) {
		o.say("Enabling linger for %s", User)
		if err := m.Record(manifest.KindLinger, User, nil, func() error {
			return o.run(ctx, "loginctl", "enable-linger", User)
		}); err != nil {
			return err
		}
	}
	if err := o.waitUserManager(ctx, svc.UID); err != nil {
		return err
	}

	// 7. Rootless Docker, then the engine.
	userScope := []string{"--user", "--machine=" + User + "@"}
	if err := o.run(ctx, "systemctl", append(userScope, "daemon-reload")...); err != nil {
		return err
	}
	if !m.Has(manifest.KindService, "user:"+DockerUnit) {
		o.say("Starting rootless Docker for %s", User)
		if err := m.Record(manifest.KindService, "user:"+DockerUnit, map[string]string{"scope": "user"}, func() error {
			return o.run(ctx, "systemctl", append(userScope, "enable", "--now", DockerUnit)...)
		}); err != nil {
			return err
		}
	} else if err := o.run(ctx, "systemctl", append(userScope, "restart", DockerUnit)...); err != nil {
		return err
	}
	if err := o.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if !m.Has(manifest.KindService, EngineUnit) {
		o.say("Starting the hobkeep engine")
		if err := m.Record(manifest.KindService, EngineUnit, map[string]string{"scope": "system"}, func() error {
			return o.run(ctx, "systemctl", "enable", "--now", EngineUnit)
		}); err != nil {
			return err
		}
	} else if err := o.run(ctx, "systemctl", "restart", EngineUnit); err != nil {
		return err
	}
	return o.waitSocket(ctx)
}

// renderNodes are the device nodes the GPU rule covers.
const renderNodes = "/dev/dri/renderD*"

// gpuRules is the udev rules that let the service user open the render
// nodes of the GPUs the model runtime can use: an ACL entry for that one
// uid, added whenever a node appears. AMD GPUs, and the discrete Intel Arc
// GPUs hobkeep knows by device ID; never integrated Intel graphics, which
// it does not use. Under rootless Docker the model runtime runs as that
// user, and a supplementary group (render) would not survive into the
// container. Render nodes are DRM's unprivileged compute interface;
// display (card) nodes are left alone.
func gpuRules(uid int) string {
	return fmt.Sprintf(`# Written by hobkeep system install; removed by hobkeep system uninstall.
# The hobkeep service user (uid %d) may use the render nodes of AMD GPUs
# and Intel Arc GPUs, so the model runtime can run models on them through
# Vulkan. Display nodes (card*) and integrated Intel graphics are not touched.
SUBSYSTEM=="drm", KERNEL=="renderD*", ATTRS{vendor}=="0x1002", RUN+="/usr/bin/setfacl -m u:%d:rw $devnode"
SUBSYSTEM=="drm", KERNEL=="renderD*", ATTRS{vendor}=="0x8086", ATTRS{device}=="%s", RUN+="/usr/bin/setfacl -m u:%d:rw $devnode"
`, uid, uid, strings.Join(hardware.ArcDeviceIDs(), "|"), uid)
}

// gpuAccess installs the GPU rule and applies it to the nodes there now.
// A machine without udev or setfacl still installs: the stack then runs
// models on the CPU and says why.
func (o *Options) gpuAccess(ctx context.Context, m *manifest.Manifest, uid int) error {
	id := strconv.Itoa(uid)
	// Recorded before the rule, so uninstall removes the rule first and
	// then the entries.
	if !m.Has(manifest.KindDeviceACL, renderNodes) {
		if err := m.Record(manifest.KindDeviceACL, renderNodes, map[string]string{"uid": id}, func() error { return nil }); err != nil {
			return err
		}
	}
	if err := o.writeFile(m, GPURulesAt, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, gpuRules(uid))
		return err
	}); err != nil {
		return err
	}
	if _, err := os.Stat(o.path("/usr/bin/setfacl")); err != nil {
		o.say("note: /usr/bin/setfacl is missing (package acl), so the model runtime cannot use an AMD GPU")
		return nil
	}
	if err := o.run(ctx, "udevadm", "control", "--reload"); err != nil {
		o.say("note: udev did not reload its rules (%v); an AMD GPU works after a reboot", err)
		return nil
	}
	if err := o.run(ctx, "udevadm", "trigger", "--subsystem-match=drm", "--action=change"); err != nil {
		o.say("note: udev did not apply the GPU rule (%v); an AMD GPU works after a reboot", err)
	}
	return nil
}

// writeFile writes a root-owned file atomically, recording it once.
func (o *Options) writeFile(m *manifest.Manifest, p string, mode os.FileMode, fill func(io.Writer) error) error {
	write := func() error {
		dst := o.path(p)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { // #nosec G301 -- system directories (/usr/local/lib/hobkeep, /etc/systemd/...)
			return err
		}
		tmp := dst + ".hobkeep-new"
		_ = os.Remove(tmp)
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) // #nosec G302 G304 -- fixed system path; units and the binary must be world-readable
		if err != nil {
			return err
		}
		if err := fill(f); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
		if err := f.Chmod(mode); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		return os.Rename(tmp, dst)
	}
	if m.Has(manifest.KindSystemFile, p) {
		return write()
	}
	if _, err := os.Lstat(o.path(p)); err == nil {
		return fmt.Errorf("%s already exists and hobkeep did not create it", p)
	}
	return m.Record(manifest.KindSystemFile, p, nil, write)
}

func (o *Options) waitUserManager(ctx context.Context, uid int) error {
	if o.WaitTimeout == 0 {
		return nil
	}
	bus := o.path(fmt.Sprintf("/run/user/%d/bus", uid))
	return poll(ctx, o.WaitTimeout, func() bool {
		_, err := os.Stat(bus)
		return err == nil
	}, fmt.Sprintf("%s's systemd user manager did not start", User))
}

func (o *Options) waitSocket(ctx context.Context) error {
	if o.WaitTimeout == 0 {
		return nil
	}
	p := o.path(SocketPath)
	return poll(ctx, o.WaitTimeout, func() bool {
		fi, err := os.Lstat(p)
		return err == nil && fi.Mode()&os.ModeSocket != 0
	}, "the engine did not start; see: journalctl -u "+EngineUnit)
}

func poll(ctx context.Context, d time.Duration, ok func() bool, msg string) error {
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			return errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}

// Item is one step of Uninstall.
type Item struct {
	Kind   manifest.Kind `json:"kind"`
	ID     string        `json:"id"`
	Result string        `json:"result"` // removed | gone | failed
	Error  string        `json:"error,omitempty"`
}

// Uninstall removes the stack's data as the service user, then reverses
// every recorded change, newest first. Failures are reported and the rest
// still runs.
func Uninstall(ctx context.Context, o Options) ([]Item, error) {
	if o.Runner == nil {
		o.Runner = ExecRunner{}
	}
	if !o.SkipChecks && os.Geteuid() != 0 {
		return nil, errors.New("hobkeep system uninstall must run as root (sudo)")
	}
	if !manifest.Exists(o.path(ManifestPath)) {
		return nil, errors.New("no system install found (" + ManifestPath + ")")
	}
	m, err := manifest.Open(o.path(ManifestPath))
	if err != nil {
		return nil, err
	}
	e := o.etc(ctx)
	var items []Item

	// Stop the engine, then remove the stack (containers, images, the
	// hobkeep directory) with the service user's own Docker still running.
	if m.Has(manifest.KindService, EngineUnit) {
		_ = o.run(ctx, "systemctl", "stop", EngineUnit)
	}
	_, dataErr := os.Stat(o.path(DataDir))
	if svc, _ := e.user(User); svc != nil && m.Has(manifest.KindUser, User) && dataErr == nil {
		run := fmt.Sprintf("/run/user/%d", svc.UID)
		it := Item{Kind: manifest.KindHome, ID: DataDir, Result: "removed"}
		err := o.run(ctx, "runuser", "-u", User, "--", "/usr/bin/env", "-i",
			"HOME="+HomeDir, "HOBKEEP_HOME="+DataDir, "XDG_RUNTIME_DIR="+run,
			"DOCKER_HOST=unix://"+run+"/docker.sock", "PATH=/usr/bin:/bin",
			BinaryPath, "uninstall", "--yes")
		if err != nil {
			it.Result, it.Error = "failed", err.Error()
		}
		items = append(items, it)
	}

	entries := m.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		en := entries[i]
		if en.State == manifest.StateUndone {
			continue
		}
		it := Item{Kind: en.Kind, ID: en.ID, Result: "removed"}
		if err := o.undo(ctx, e, en); err != nil {
			it.Result, it.Error = "failed", err.Error()
		} else if err := m.MarkUndone(en.Seq); err != nil {
			it.Result, it.Error = "failed", err.Error()
		}
		items = append(items, it)
	}
	_ = o.run(ctx, "systemctl", "daemon-reload")
	_ = m.Close()

	failed := 0
	for _, it := range items {
		if it.Result == "failed" {
			failed++
		}
	}
	if failed > 0 {
		return items, fmt.Errorf("%d step(s) failed; the manifest at %s is kept so you can run this again", failed, ManifestPath)
	}
	if err := os.Remove(o.path(ManifestPath)); err != nil {
		return items, err
	}
	_ = os.Remove(o.path(ManifestDir))
	return items, nil
}

func (o *Options) undo(ctx context.Context, e etc, en manifest.Entry) error {
	switch en.Kind {
	case manifest.KindService:
		if en.Attrs["scope"] == "user" {
			unit := strings.TrimPrefix(en.ID, "user:")
			err := o.run(ctx, "systemctl", "--user", "--machine="+User+"@", "disable", "--now", unit)
			if u, _ := e.user(User); u == nil {
				return nil // the user (and its manager) is already gone
			}
			return err
		}
		return o.run(ctx, "systemctl", "disable", "--now", en.ID)
	case manifest.KindLinger:
		if err := o.run(ctx, "loginctl", "disable-linger", en.ID); err != nil {
			return err
		}
		// Stop the user's manager and everything it runs (Docker).
		_ = o.run(ctx, "loginctl", "terminate-user", en.ID)
		if svc, _ := e.user(en.ID); svc != nil {
			_ = poll(ctx, 30*time.Second, func() bool {
				_, err := os.Stat(o.path(fmt.Sprintf("/run/user/%d", svc.UID)))
				return err != nil
			}, "")
		}
		return nil
	case manifest.KindSystemFile:
		err := os.Remove(o.path(en.ID))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if en.ID == BinaryPath {
			_ = os.Remove(o.path(BinaryDir))
		}
		return nil
	case manifest.KindDeviceACL:
		// The rule is already gone (it was written later, so undone
		// first); take the entries it added off the nodes there now.
		_ = o.run(ctx, "udevadm", "control", "--reload")
		nodes, _ := filepath.Glob(o.path(en.ID))
		for _, n := range nodes {
			_ = o.run(ctx, "setfacl", "-x", "u:"+en.Attrs["uid"], strings.TrimPrefix(n, o.Root))
		}
		return nil
	case manifest.KindGroupMember:
		user, group := en.Attrs["user"], en.Attrs["group"]
		if in, _ := e.inGroup(user, group); !in {
			return nil
		}
		return o.run(ctx, "gpasswd", "--delete", user, group)
	case manifest.KindSubIDs:
		if u, _ := e.user(en.ID); u == nil {
			return removeSubIDLines(o, en.ID)
		}
		r := en.Attrs["range"]
		return o.run(ctx, "usermod", "--del-subuids", r, "--del-subgids", r, en.ID)
	case manifest.KindUser:
		if u, _ := e.user(en.ID); u == nil {
			return nil
		}
		// --remove deletes the home: rootless Docker's data and anything
		// left in the hobkeep directory.
		return o.run(ctx, "userdel", "--remove", en.ID)
	case manifest.KindGroup:
		if g, _ := e.group(en.ID); g == nil {
			return nil
		}
		return o.run(ctx, "groupdel", en.ID)
	default:
		return fmt.Errorf("unknown entry kind %q", en.Kind)
	}
}

// removeSubIDLines drops a deleted user's leftover subordinate id lines.
func removeSubIDLines(o *Options, owner string) error {
	for _, f := range []string{"/etc/subuid", "/etc/subgid"} {
		p := o.path(f)
		b, err := os.ReadFile(p) // #nosec G304 -- fixed system file
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		var keep []string
		for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			if strings.HasPrefix(l, owner+":") {
				continue
			}
			keep = append(keep, l)
		}
		out := strings.Join(keep, "\n")
		if out != "" {
			out += "\n"
		}
		if err := os.WriteFile(p, []byte(out), 0o644); err != nil { // #nosec G306 G703 -- fixed /etc/subuid and /etc/subgid, world-readable by design
			return err
		}
	}
	return nil
}

// Installed reports whether the system service is set up.
func Installed(root string) bool {
	_, err := os.Lstat(filepath.Join(root, "/", ManifestPath))
	return err == nil
}
