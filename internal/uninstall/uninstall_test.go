package uninstall

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// fakeDocker is an in-memory Docker daemon.
type fakeDocker struct {
	objects map[string]map[string]string // "kind/id" -> labels
	failOn  string                       // "kind/id" whose removal fails
	removed []string
}

func newFakeDocker() *fakeDocker { return &fakeDocker{objects: map[string]map[string]string{}} }

func (f *fakeDocker) add(kind manifest.Kind, id string, labels map[string]string) {
	f.objects[string(kind)+"/"+id] = labels
}

func (f *fakeDocker) Labels(_ context.Context, kind manifest.Kind, id string) (map[string]string, bool, error) {
	l, ok := f.objects[string(kind)+"/"+id]
	return l, ok, nil
}

func (f *fakeDocker) Remove(_ context.Context, kind manifest.Kind, id string) error {
	key := string(kind) + "/" + id
	if key == f.failOn {
		return errors.New("device or resource busy")
	}
	delete(f.objects, key)
	f.removed = append(f.removed, key)
	return nil
}

func (f *fakeDocker) ListManaged(_ context.Context, kind manifest.Kind) ([]string, error) {
	var ids []string
	for key, l := range f.objects {
		k, id, _ := strings.Cut(key, "/")
		if k == string(kind) && l[LabelManaged] == "true" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

var managed = map[string]string{LabelManaged: "true"}

// machine is a fake computer: a user home folder plus a Docker daemon.
type machine struct {
	t       *testing.T
	user    string // user's home folder
	hobkeep string
	docker  *fakeDocker
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	user := t.TempDir()
	if err := os.WriteFile(filepath.Join(user, "notes.txt"), []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The user's own WSL settings, which install will edit.
	if err := os.WriteFile(filepath.Join(user, ".wslconfig"), []byte("[wsl2]\nmemory=8GB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newFakeDocker()
	d.add(manifest.KindContainer, "users-own-postgres", map[string]string{"app": "other"})
	return &machine{t: t, user: user, hobkeep: filepath.Join(user, ".local", "share", "hobkeep"), docker: d}
}

// snapshot lists every file (with contents) and Docker object.
func (m *machine) snapshot() []string {
	m.t.Helper()
	var out []string
	_ = filepath.WalkDir(m.user, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(m.user, p)
		if strings.HasPrefix(d.Name(), "hobkeep-uninstall-report") {
			return nil
		}
		entry := "fs:" + rel
		if !d.IsDir() {
			b, _ := os.ReadFile(p)
			entry += "=" + string(b)
		}
		out = append(out, entry)
		return nil
	})
	for key := range m.docker.objects {
		out = append(out, "docker:"+key)
	}
	sort.Strings(out)
	return out
}

// install simulates an install: the hobkeep directory, secrets, config,
// a models file, an edited ~/.wslconfig and a Docker stack.
func (m *machine) install() home.Layout {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.hobkeep), 0o700); err != nil {
		m.t.Fatal(err)
	}
	l, man, err := install.PrepareHome(m.hobkeep)
	if err != nil {
		m.t.Fatal(err)
	}
	defer man.Close()
	write := func(kind manifest.Kind, path, data string, attrs map[string]string) {
		if err := man.Record(kind, path, attrs, func() error { return os.WriteFile(path, []byte(data), 0o600) }); err != nil {
			m.t.Fatal(err)
		}
	}
	write(manifest.KindSecret, filepath.Join(l.Secrets, "webui_jwt"), "s3cret-jwt", nil)
	write(manifest.KindFile, filepath.Join(l.Config, "compose.yaml"), "services: {}", map[string]string{manifest.AttrClass: manifest.ClassData})
	write(manifest.KindFile, filepath.Join(l.Models, "qwen.gguf"), "GGUF", map[string]string{manifest.AttrClass: manifest.ClassModels})

	wsl := filepath.Join(m.user, ".wslconfig")
	backup := filepath.Join(l.Backups, "wslconfig.orig")
	write(manifest.KindFile, backup, "[wsl2]\nmemory=8GB\n", nil)
	write(manifest.KindFileEdit, wsl, "[wsl2]\nmemory=24GB\n", map[string]string{manifest.AttrBackup: backup})

	for _, o := range []struct {
		kind  manifest.Kind
		id    string
		class string
	}{
		{manifest.KindNetwork, "hobkeep_core", ""},
		{manifest.KindVolume, "hobkeep_webui", manifest.ClassData},
		{manifest.KindImage, "ghcr.io/open-webui/open-webui@sha256:abc", ""},
		{manifest.KindContainer, "hobkeep-webui", ""},
	} {
		labels := map[string]string{LabelManaged: "true"}
		attrs := map[string]string{}
		if o.class != "" {
			labels[LabelClass] = o.class
			attrs[manifest.AttrClass] = o.class
		}
		if err := man.Record(o.kind, o.id, attrs, func() error { m.docker.add(o.kind, o.id, labels); return nil }); err != nil {
			m.t.Fatal(err)
		}
	}
	return l
}

func (m *machine) uninstall(opts Options) (Report, error) {
	m.t.Helper()
	opts.UserHome = m.user
	var buf bytes.Buffer
	opts.WriteReport = func(r Report) error { return r.WriteText(&buf) }
	r, err := Run(context.Background(), m.hobkeep, m.docker, opts)
	m.t.Logf("report:\n%s", buf.String())
	return r, err
}

func TestInstallThenUninstallRestoresTheMachine(t *testing.T) {
	m := newMachine(t)
	if err := os.MkdirAll(filepath.Dir(m.hobkeep), 0o700); err != nil {
		t.Fatal(err)
	}
	before := m.snapshot()
	m.install()
	if slices.Equal(before, m.snapshot()) {
		t.Fatal("install changed nothing; the test is broken")
	}
	r, err := m.uninstall(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Complete {
		t.Fatal("report says incomplete")
	}
	if after := m.snapshot(); !slices.Equal(before, after) {
		t.Fatalf("machine differs after uninstall\nbefore: %v\nafter:  %v", before, after)
	}
	if !slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "full-disk encryption") }) {
		t.Error("report must warn that overwriting secrets is unreliable on SSDs")
	}
	if !slices.Contains(m.docker.removed, "container/hobkeep-webui") || slices.Contains(m.docker.removed, "container/users-own-postgres") {
		t.Errorf("docker removals = %v", m.docker.removed)
	}
	// Containers are removed before the network and volume they use.
	if i, j := slices.Index(m.docker.removed, "container/hobkeep-webui"), slices.Index(m.docker.removed, "network/hobkeep_core"); i > j {
		t.Errorf("container removed after its network: %v", m.docker.removed)
	}
}

func TestInterruptedUninstallCanBeRerun(t *testing.T) {
	m := newMachine(t)
	m.install()
	m.docker.failOn = "network/hobkeep_core"
	r, err := m.uninstall(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Complete {
		t.Fatal("a failed removal must make the report incomplete")
	}
	if !manifest.Exists(home.At(m.hobkeep).Manifest) {
		t.Fatal("manifest must be kept when anything failed")
	}
	m.docker.failOn = ""
	r, err = m.uninstall(Options{})
	if err != nil || !r.Complete {
		t.Fatalf("re-run: complete=%v err=%v", r.Complete, err)
	}
	if _, err := os.Stat(m.hobkeep); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("hobkeep directory still there: %v", err)
	}
}

func TestLeftoverOutsideManifestIsFoundAndReported(t *testing.T) {
	m := newMachine(t)
	m.install()
	m.docker.add(manifest.KindVolume, "hobkeep_stray", managed) // e.g. a manual `docker compose up`
	r, err := m.uninstall(Options{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Items, func(it Item) bool { return it.ID == "hobkeep_stray" })
	if i < 0 || !r.Items[i].Leftover || r.Items[i].Action != ActionRemoved {
		t.Fatalf("stray volume not reported as a removed leftover: %+v", r.Items)
	}
	var buf bytes.Buffer
	_ = r.WriteText(&buf)
	if !strings.Contains(buf.String(), "Found outside the manifest (1)") {
		t.Errorf("report text:\n%s", buf.String())
	}
}

func TestTamperedManifestCannotDeleteUserFiles(t *testing.T) {
	m := newMachine(t)
	l := m.install()
	man, err := manifest.Open(l.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(m.user, "notes.txt")
	ssh := filepath.Join(m.user, ".ssh")
	_ = os.Mkdir(ssh, 0o700)
	_ = os.WriteFile(filepath.Join(ssh, "id_ed25519"), []byte("key"), 0o600)
	bashrc := filepath.Join(m.user, ".bashrc")
	_ = os.WriteFile(bashrc, []byte("mine"), 0o600)
	for _, e := range []struct {
		kind  manifest.Kind
		id    string
		attrs map[string]string
	}{
		{manifest.KindDir, ssh, nil},
		{manifest.KindFile, notes, nil},
		{manifest.KindFile, filepath.Join(l.Root, "..", "..", "notes.txt"), nil},
		{manifest.KindFileEdit, bashrc, map[string]string{manifest.AttrBackup: filepath.Join(l.Backups, "wslconfig.orig")}},
		{manifest.KindContainer, "users-own-postgres", nil},
		{manifest.KindVolume, "--help", nil},
	} {
		_ = man.Record(e.kind, e.id, e.attrs, func() error { return nil })
	}
	// A symlink inside the hobkeep directory pointing at the user's files.
	link := filepath.Join(l.State, "evil")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(m.user, link); err != nil {
			t.Fatal(err)
		}
		_ = man.Record(manifest.KindDir, filepath.Join(link, ".ssh"), nil, func() error { return nil })
	}
	_ = man.Close()

	r, _ := m.uninstall(Options{})
	for _, p := range []string{notes, filepath.Join(ssh, "id_ed25519")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was deleted: %v", p, err)
		}
	}
	if b, _ := os.ReadFile(bashrc); string(b) != "mine" {
		t.Errorf(".bashrc was overwritten: %q", b)
	}
	if _, ok := m.docker.objects["container/users-own-postgres"]; !ok {
		t.Error("unlabelled container was removed")
	}
	refused := 0
	for _, it := range r.Items {
		if it.Action == ActionRefused {
			refused++
		}
	}
	if refused < 5 {
		t.Errorf("want the tampered entries refused and reported, got %d refusals: %+v", refused, r.Items)
	}
	if r.Complete && refused > 0 {
		// Refusals do not make the uninstall incomplete: hobkeep's own
		// things are gone; the refused entries were never hobkeep's.
		t.Log("complete despite refusals: expected")
	}
}

func TestKeepDataKeepsDirectoryAndManifest(t *testing.T) {
	m := newMachine(t)
	l := m.install()
	r, err := m.uninstall(Options{KeepData: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Config, "compose.yaml")); err != nil {
		t.Errorf("--keep-data removed config: %v", err)
	}
	if _, ok := m.docker.objects["volume/hobkeep_webui"]; !ok {
		t.Error("--keep-data removed the data volume")
	}
	if _, err := os.Stat(filepath.Join(l.Secrets, "webui_jwt")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("secrets must still be removed")
	}
	if !manifest.Exists(l.Manifest) {
		t.Fatal("manifest must stay while kept items remain")
	}
	_ = r
	r, err = m.uninstall(Options{})
	if err != nil || !r.Complete {
		t.Fatalf("second uninstall: %v %v", r.Complete, err)
	}
	if _, err := os.Stat(m.hobkeep); !errors.Is(err, fs.ErrNotExist) {
		t.Error("hobkeep directory still there")
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	m := newMachine(t)
	m.install()
	before := m.snapshot()
	r, err := m.uninstall(Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if after := m.snapshot(); !slices.Equal(before, after) {
		t.Fatal("dry run changed the machine")
	}
	if !slices.ContainsFunc(r.Items, func(it Item) bool { return it.Action == ActionPlanned }) {
		t.Error("dry run planned nothing")
	}
}

func TestModelsOnAnotherDrive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ask     func(string) bool
		marker  bool
		want    Action
		removed bool
	}{
		{"non-interactive keeps", nil, true, ActionKept, false},
		{"user says no", func(string) bool { return false }, true, ActionKept, false},
		{"user says yes", func(string) bool { return true }, true, ActionRemoved, true},
		{"foreign folder refused", func(string) bool { return true }, false, ActionRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t)
			l := m.install()
			drive := filepath.Join(t.TempDir(), "E", "hobkeep-models")
			man, _ := manifest.Open(l.Manifest)
			_ = man.Record(manifest.KindModelsDir, drive, nil, func() error {
				if err := os.MkdirAll(drive, 0o700); err != nil {
					return err
				}
				if tc.marker {
					if err := home.WriteMarker(drive, l.InstallID); err != nil {
						return err
					}
				}
				return os.WriteFile(filepath.Join(drive, "big.gguf"), []byte("GGUF"), 0o600)
			})
			_ = man.Close()
			r, err := m.uninstall(Options{Ask: tc.ask})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Items, func(it Item) bool { return it.ID == drive })
			if i < 0 || r.Items[i].Action != tc.want {
				t.Fatalf("models item = %+v", r.Items)
			}
			_, statErr := os.Stat(drive)
			if gone := errors.Is(statErr, fs.ErrNotExist); gone != tc.removed {
				t.Errorf("removed=%v, want %v", gone, tc.removed)
			}
		})
	}
}

func TestNoInstallStillScansForLeftovers(t *testing.T) {
	m := newMachine(t)
	m.docker.add(manifest.KindVolume, "hobkeep_orphan", managed)
	r, err := m.uninstall(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Items) != 1 || r.Items[0].ID != "hobkeep_orphan" || !r.Items[0].Leftover {
		t.Fatalf("items = %+v", r.Items)
	}
}

func TestRefusesUnmarkedDirectory(t *testing.T) {
	m := newMachine(t)
	if err := os.MkdirAll(m.hobkeep, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.uninstall(Options{}); err == nil {
		t.Fatal("must refuse a directory without the hobkeep marker")
	}
}

func TestSecretIsOverwrittenBeforeRemoval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s")
	if err := os.WriteFile(path, []byte("top secret value"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := shred(root, "s"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if len(b) != len("top secret value") || bytes.Contains(b, []byte("secret")) {
		t.Fatalf("not overwritten in place: %q", b)
	}
}

type fakePS struct{ scripts []string }

func (f *fakePS) Run(_ context.Context, s string) ([]byte, error) {
	f.scripts = append(f.scripts, s)
	return nil, nil
}

func TestUninstallRestoresHyperV(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ps       bool
		previous string
		id       string
		want     Action
	}{
		{"restored", true, "NotConfigured", wsl.HyperVEntryID, ActionRemoved},
		{"not on Windows", false, "Allow", wsl.HyperVEntryID, ActionFailed},
		{"tampered value", true, "Allow; calc.exe", wsl.HyperVEntryID, ActionFailed},
		{"unknown id", true, "Allow", "hyperv:{other}", ActionRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t)
			l := m.install()
			man, _ := manifest.Open(l.Manifest)
			_ = man.Record(manifest.KindFirewallRule, tc.id, map[string]string{wsl.AttrType: wsl.TypeHyperV, wsl.AttrPrevious: tc.previous}, func() error { return nil })
			_ = man.Close()
			ps := &fakePS{}
			o := Options{}
			if tc.ps {
				o.PowerShell = ps
			}
			r, err := m.uninstall(o)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Items, func(it Item) bool { return it.ID == tc.id })
			if i < 0 || r.Items[i].Action != tc.want {
				t.Fatalf("items %+v", r.Items)
			}
			ran := len(ps.scripts) > 0
			if ran != (tc.want == ActionRemoved) {
				t.Errorf("scripts %q", ps.scripts)
			}
			if ran && !strings.HasSuffix(ps.scripts[0], "-DefaultInboundAction "+tc.previous) {
				t.Errorf("script %s", ps.scripts[0])
			}
		})
	}
}

type fakeWSL struct {
	distros []string
	ran     [][]string
}

func (f *fakeWSL) Run(_ context.Context, args ...string) ([]byte, error) {
	f.ran = append(f.ran, args)
	switch args[0] {
	case "--list":
		return []byte(strings.Join(f.distros, "\n")), nil
	case "--unregister":
		f.distros = slices.DeleteFunc(f.distros, func(d string) bool { return d == args[1] })
	}
	return nil, nil
}

func TestUninstallRemovesTheDistro(t *testing.T) {
	for _, tc := range []struct {
		name    string
		id      string
		distros []string
		wsl     bool
		want    Action
		left    []string
	}{
		{"removed", wsl.DistroName, []string{"Ubuntu", "hobkeep"}, true, ActionRemoved, []string{"Ubuntu"}},
		{"already gone", wsl.DistroName, []string{"Ubuntu"}, true, ActionGone, []string{"Ubuntu"}},
		{"not on Windows", wsl.DistroName, []string{"hobkeep"}, false, ActionFailed, []string{"hobkeep"}},
		{"tampered id", "Ubuntu", []string{"Ubuntu"}, true, ActionRefused, []string{"Ubuntu"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t)
			l := m.install()
			man, _ := manifest.Open(l.Manifest)
			_ = man.Record(manifest.KindWSLDistro, tc.id, nil, func() error { return nil })
			_ = man.Close()
			w := &fakeWSL{distros: tc.distros}
			o := Options{}
			if tc.wsl {
				o.WSL = w
			}
			r, err := m.uninstall(o)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(r.Items, func(it Item) bool { return it.Kind == manifest.KindWSLDistro && !it.Leftover })
			if i < 0 || r.Items[i].Action != tc.want {
				t.Fatalf("items %+v", r.Items)
			}
			if !slices.Equal(w.distros, tc.left) {
				t.Fatalf("distros left %v, want %v", w.distros, tc.left)
			}
			for _, call := range w.ran {
				if call[0] == "--unregister" && call[1] != wsl.DistroName {
					t.Fatalf("unregistered %q", call[1])
				}
			}
		})
	}
}

func TestUninstallReportsAnUnrecordedDistro(t *testing.T) {
	m := newMachine(t)
	m.install()
	w := &fakeWSL{distros: []string{"hobkeep"}}
	r, err := m.uninstall(Options{WSL: w})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Items, func(it Item) bool { return it.Kind == manifest.KindWSLDistro })
	if i < 0 || !r.Items[i].Leftover || r.Items[i].Action != ActionFailed || r.Complete {
		t.Fatalf("items %+v complete %v", r.Items, r.Complete)
	}
	if len(w.distros) != 1 {
		t.Fatal("an unrecorded distro was removed")
	}
}

type fakeAgent struct {
	installed bool
	removed   int
}

func (a *fakeAgent) Installed(context.Context) bool { return a.installed }
func (a *fakeAgent) Remove(context.Context) error   { a.installed = false; a.removed++; return nil }

// The Mac's LaunchAgent goes first, so the models stop before their files
// go; one the manifest lost is found and removed too.
func TestLaunchAgentIsRemoved(t *testing.T) {
	m := newMachine(t)
	m.install()
	man, err := manifest.Open(home.At(m.hobkeep).Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := man.Record(manifest.KindService, AgentLabel, map[string]string{"type": "launchd"}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	_ = man.Close()
	a := &fakeAgent{installed: true}
	if r, err := m.uninstall(Options{DryRun: true, Agent: a}); err != nil || a.removed != 0 {
		t.Fatalf("dry run removed it: %v %d %+v", err, a.removed, r.Items)
	}
	r, err := m.uninstall(Options{Agent: a})
	if err != nil || a.removed != 1 || !r.Complete {
		t.Fatalf("err=%v removed=%d complete=%v", err, a.removed, r.Complete)
	}
	if r.Items[0].Kind != manifest.KindService || r.Items[0].Action != ActionRemoved {
		t.Errorf("first item: %+v", r.Items[0])
	}

	m2 := newMachine(t)
	m2.install()
	a = &fakeAgent{installed: true}
	r, err = m2.uninstall(Options{Agent: a})
	if err != nil || a.removed != 1 {
		t.Fatalf("leftover: err=%v removed=%d", err, a.removed)
	}
	if i := slices.IndexFunc(r.Items, func(it Item) bool { return it.ID == AgentLabel }); i < 0 || !r.Items[i].Leftover {
		t.Errorf("leftover not reported: %+v", r.Items)
	}
}
