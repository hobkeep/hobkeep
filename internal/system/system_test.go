package system

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

// fakeHost applies the effect of the account tools to a fake /etc, so
// Install and Uninstall can be tested end to end without root.
type fakeHost struct {
	t     *testing.T
	root  string
	calls []string
	fail  string // a call prefix that fails
}

func (f *fakeHost) file(name string) string { return filepath.Join(f.root, "etc", name) }

func (f *fakeHost) read(name string) []string {
	b, err := os.ReadFile(f.file(name))
	if err != nil {
		return nil
	}
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func (f *fakeHost) write(name string, lines []string) {
	out := strings.Join(lines, "\n")
	if out != "" {
		out += "\n"
	}
	if err := os.WriteFile(f.file(name), []byte(out), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeHost) edit(name string, fn func([]string) []string) { f.write(name, fn(f.read(name))) }

func drop(prefix string) func([]string) []string {
	return func(ls []string) []string {
		return slices.DeleteFunc(ls, func(l string) bool { return strings.HasPrefix(l, prefix) })
	}
}

func (f *fakeHost) nextID(name string, from int) int {
	id := from
	for _, l := range f.read(name) {
		var n int
		parts := strings.Split(l, ":")
		if _, err := fmt.Sscan(parts[2], &n); err == nil && n >= id {
			id = n + 1
		}
	}
	return id
}

func (f *fakeHost) setMembers(group string, fn func([]string) []string) {
	f.edit("group", func(ls []string) []string {
		for i, l := range ls {
			p := strings.Split(l, ":")
			if p[0] != group {
				continue
			}
			var ms []string
			if p[3] != "" {
				ms = strings.Split(p[3], ",")
			}
			p[3] = strings.Join(fn(ms), ",")
			ls[i] = strings.Join(p, ":")
		}
		return ls
	})
}

func (f *fakeHost) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if filepath.Base(name) == "getent" {
		for _, l := range f.read(args[0]) {
			if strings.HasPrefix(l, args[1]+":") {
				return []byte(l + "\n"), nil
			}
		}
		return nil, fmt.Errorf("exit status 2")
	}
	call := filepath.Base(name) + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.HasPrefix(call, f.fail) {
		return []byte("simulated failure"), fmt.Errorf("exit status 1")
	}
	last := args[len(args)-1]
	switch filepath.Base(name) {
	case "groupadd":
		f.edit("group", func(ls []string) []string {
			return append(ls, fmt.Sprintf("%s:x:%d:", last, f.nextID("group", 990)))
		})
	case "useradd":
		uid := f.nextID("passwd", 990)
		gid := f.nextID("group", 990)
		f.edit("group", func(ls []string) []string { return append(ls, fmt.Sprintf("%s:x:%d:", last, gid)) })
		f.setMembers(Group, func(ms []string) []string { return append(ms, last) })
		f.edit("passwd", func(ls []string) []string {
			return append(ls, fmt.Sprintf("%s:x:%d:%d:hobkeep service:%s:/usr/sbin/nologin", last, uid, gid, HomeDir))
		})
		if err := os.MkdirAll(filepath.Join(f.root, HomeDir), 0o755); err != nil {
			f.t.Fatal(err)
		}
	case "usermod":
		switch args[0] {
		case "--add-subuids":
			r := strings.Split(args[1], "-")
			var a, b int
			fmt.Sscan(r[0], &a)
			fmt.Sscan(r[1], &b)
			for _, fl := range []string{"subuid", "subgid"} {
				f.edit(fl, func(ls []string) []string { return append(ls, fmt.Sprintf("%s:%d:%d", last, a, b-a+1)) })
			}
		case "--del-subuids":
			for _, fl := range []string{"subuid", "subgid"} {
				f.edit(fl, drop(last+":"))
			}
		}

	case "gpasswd":
		if args[0] == "--add" {
			f.setMembers(args[2], func(ms []string) []string { return append(ms, args[1]) })
			break
		}
		f.setMembers(args[2], func(ms []string) []string { return slices.DeleteFunc(ms, func(m string) bool { return m == args[1] }) })
	case "userdel":
		f.edit("passwd", drop(last+":"))
		f.edit("group", drop(last+":"))
		_ = os.RemoveAll(filepath.Join(f.root, HomeDir))
	case "groupdel":
		f.edit("group", drop(last+":"))
	}
	return nil, nil
}

var (
	basePasswd = []string{"root:x:0:0:root:/root:/bin/bash", "muz:x:1000:1000:Muz:/home/muz:/bin/bash"}
	baseGroup  = []string{"root:x:0:", "muz:x:1000:", "docker:x:999:muz"}
	baseSubuid = []string{"muz:100000:65536"}
)

func newFake(t *testing.T) (*fakeHost, Options) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the system service is Linux-only; file modes are not meaningful on Windows")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeHost{t: t, root: root}
	f.write("passwd", basePasswd)
	f.write("group", baseGroup)
	f.write("subuid", baseSubuid)
	f.write("subgid", baseSubuid)
	bin := filepath.Join(t.TempDir(), "hobkeep")
	if err := os.WriteFile(bin, []byte("#!binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, Options{LoginUser: "muz", Binary: bin, Root: root, Runner: f, SkipChecks: true}
}

func TestInstall(t *testing.T) {
	f, o := newFake(t)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"groupadd --system hobkeep",
		"useradd --system --user-group --groups hobkeep --home-dir /var/lib/hobkeep --create-home --shell /usr/sbin/nologin --comment hobkeep service _hobkeep",
		"usermod --add-subuids 196608-262143 --add-subgids 196608-262143 _hobkeep",
		"gpasswd --add muz hobkeep",
		"systemd-tmpfiles --create /etc/tmpfiles.d/hobkeep.conf",
		"loginctl enable-linger _hobkeep",
		"systemctl --user --machine=_hobkeep@ daemon-reload",
		"systemctl --user --machine=_hobkeep@ enable --now hobkeep-docker.service",
		"systemctl daemon-reload",
		"systemctl enable --now hobkeep-engine.service",
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	for p, mode := range map[string]os.FileMode{BinaryPath: 0o755, EngineUnitAt: 0o644, DockerUnitAt: 0o644, TmpfilesAt: 0o644, ManifestPath: 0o600, HomeDir: 0o700} {
		fi, err := os.Stat(filepath.Join(o.Root, p))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("%s mode %v, want %v", p, fi.Mode().Perm(), mode)
		}
	}
	unit, _ := os.ReadFile(filepath.Join(o.Root, EngineUnitAt))
	svc, _ := etc{root: o.Root}.user(User)
	run := fmt.Sprintf("/run/user/%d", svc.UID)
	for _, line := range []string{
		"User=_hobkeep", "Group=hobkeep", "ProtectHome=tmpfs", "BindPaths=" + run,
		"DOCKER_HOST=unix://" + run + "/docker.sock", "Requires=user@" + strings.TrimPrefix(run, "/run/user/") + ".service", "NoNewPrivileges=yes", "CapabilityBoundingSet=\n",
		"ProtectSystem=strict", "ReadWritePaths=/var/lib/hobkeep", "RuntimeDirectoryMode=0750",
		"HOBKEEP_SOCKET_GROUP=hobkeep", "After=nvidia-cdi-refresh.service", "ExecStart=/usr/local/lib/hobkeep/hobkeep engine",
	} {
		if !strings.Contains(string(unit), line) {
			t.Errorf("engine unit lacks %q", line)
		}
	}
	docker, _ := os.ReadFile(filepath.Join(o.Root, DockerUnitAt))
	if !strings.Contains(string(docker), "ConditionUser=_hobkeep") {
		t.Error("docker user unit can start for any user")
	}

	// Again: nothing is re-created; units and services are refreshed.
	f.calls = nil
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "groupadd") || strings.HasPrefix(c, "useradd") || strings.HasPrefix(c, "usermod") || strings.HasPrefix(c, "loginctl") {
			t.Errorf("second install repeated %q", c)
		}
	}
}

func TestUninstallRestores(t *testing.T) {
	f, o := newFake(t)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(o.Root, DataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	items, err := Uninstall(context.Background(), o)
	if err != nil {
		t.Fatalf("%v %+v", err, items)
	}
	if !slices.Equal(f.read("passwd"), basePasswd) || !slices.Equal(f.read("group"), baseGroup) ||
		!slices.Equal(f.read("subuid"), baseSubuid) || !slices.Equal(f.read("subgid"), baseSubuid) {
		t.Fatalf("account files not restored:\n%v\n%v\n%v", f.read("passwd"), f.read("group"), f.read("subuid"))
	}
	for _, p := range []string{BinaryPath, BinaryDir, EngineUnitAt, DockerUnitAt, TmpfilesAt, ManifestPath, ManifestDir, HomeDir} {
		if _, err := os.Lstat(filepath.Join(o.Root, p)); !os.IsNotExist(err) {
			t.Errorf("%s left behind", p)
		}
	}
	// The stack is removed as the service user before anything else.
	if !strings.HasPrefix(f.calls[0], "systemctl stop hobkeep-engine") || !strings.HasPrefix(f.calls[1], "runuser -u _hobkeep -- /usr/bin/env -i") {
		t.Fatalf("order: %v", f.calls[:2])
	}
	if i, j := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "userdel") }),
		slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "groupdel") }); i < 0 || j < i {
		t.Fatalf("userdel/groupdel order: %v", f.calls)
	}
}

func TestUninstallKeepsManifestOnFailure(t *testing.T) {
	f, o := newFake(t)
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	f.fail = "userdel"
	if _, err := Uninstall(context.Background(), o); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(filepath.Join(o.Root, ManifestPath)); err != nil {
		t.Fatal("manifest removed after a failed step")
	}
	f.fail = ""
	if _, err := Uninstall(context.Background(), o); err != nil {
		t.Fatalf("second uninstall: %v", err)
	}
	if !slices.Equal(f.read("group"), baseGroup) {
		t.Fatalf("group not restored: %v", f.read("group"))
	}
}

func TestInstallRefusesForeignAccounts(t *testing.T) {
	f, o := newFake(t)
	f.edit("group", func(ls []string) []string { return append(ls, "hobkeep:x:500:") })
	if err := Install(context.Background(), o); err == nil || !strings.Contains(err.Error(), "did not create") {
		t.Fatalf("want refusal, got %v", err)
	}

	f, o = newFake(t)
	f.edit("passwd", func(ls []string) []string { return append(ls, "_hobkeep:x:500:500::/x:/bin/sh") })
	if err := Install(context.Background(), o); err == nil || !strings.Contains(err.Error(), "did not create") {
		t.Fatalf("want refusal, got %v", err)
	}

	for _, login := range []string{"", "root", User, "nobody-here"} {
		_, o = newFake(t)
		o.LoginUser = login
		if err := Install(context.Background(), o); err == nil {
			t.Errorf("login user %q accepted", login)
		}
	}
}

func TestFreeSubIDs(t *testing.T) {
	for _, tc := range []struct {
		uid, gid []string
		want     int
	}{
		{nil, nil, 131072},
		{[]string{"a:100000:65536"}, nil, 196608},
		{[]string{"a:100000:65536"}, []string{"b:300000:10"}, 327680},
		{[]string{"a:1:5"}, nil, 131072},
	} {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, "etc"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "etc", "subuid"), []byte(strings.Join(tc.uid, "\n")), 0o644)
		_ = os.WriteFile(filepath.Join(root, "etc", "subgid"), []byte(strings.Join(tc.gid, "\n")), 0o644)
		got, err := etc{root: root}.freeSubIDs()
		if err != nil || got != tc.want {
			t.Errorf("%v %v: got %d %v, want %d", tc.uid, tc.gid, got, err, tc.want)
		}
	}
}

func TestGPUAccess(t *testing.T) {
	f, o := newFake(t)
	for _, p := range []string{"usr/bin/setfacl", "dev/dri/renderD128", "dev/dri/card0"} {
		if err := os.MkdirAll(filepath.Join(o.Root, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(o.Root, p), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := Install(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	svc, _ := etc{root: o.Root}.user(User)
	rule, err := os.ReadFile(filepath.Join(o.Root, GPURulesAt))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`SUBSYSTEM=="drm", KERNEL=="renderD*", ATTRS{vendor}=="0x1002", RUN+="/usr/bin/setfacl -m u:%d:rw $devnode"`, svc.UID)
	arc := fmt.Sprintf(`SUBSYSTEM=="drm", KERNEL=="renderD*", ATTRS{vendor}=="0x8086", ATTRS{device}=="%s", RUN+="/usr/bin/setfacl -m u:%d:rw $devnode"`,
		strings.Join(hardware.ArcDeviceIDs(), "|"), svc.UID)
	if !strings.Contains(string(rule), want+"\n") || !strings.Contains(string(rule), arc+"\n") || !strings.Contains(arc, "0x56a0|") ||
		strings.Count(string(rule), "RUN+=") != 2 {
		t.Fatalf("rule:\n%s", rule)
	}
	if !slices.Contains(f.calls, "udevadm control --reload") || !slices.Contains(f.calls, "udevadm trigger --subsystem-match=drm --action=change") {
		t.Fatalf("calls: %v", f.calls)
	}
	f.calls = nil
	if _, err := Uninstall(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(o.Root, GPURulesAt)); !os.IsNotExist(err) {
		t.Error("rule left behind")
	}
	strip := fmt.Sprintf("setfacl -x u:%d /dev/dri/renderD128", svc.UID)
	if !slices.Contains(f.calls, strip) || slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "card0") }) {
		t.Fatalf("calls: %v", f.calls)
	}
	// The entries come off while the user still exists.
	if i, j := slices.Index(f.calls, strip), slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "userdel") }); i > j {
		t.Fatalf("ACL stripped after userdel: %v", f.calls)
	}
}
