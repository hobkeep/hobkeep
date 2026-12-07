package storage

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
)

const GB = 1_000_000_000

func TestEstimate(t *testing.T) {
	tb := uint64(1000 * GB)
	for _, tc := range []struct {
		name              string
		total, free, need uint64
		fits, warn        bool
		freeAfter         uint64
		usedAfter         float64
		reason            string
	}{
		{"plenty", tb, 600 * GB, 20 * GB, true, false, 580 * GB, 0.42, ""},
		{"nothing to download", tb, 600 * GB, 0, true, false, 600 * GB, 0.40, ""},
		// The margin on a 1 TB drive is 1% (10 GB), above 1 GiB.
		{"exactly the margin left", tb, 30 * GB, 20 * GB, true, true, 10 * GB, 0.99, ""},
		{"one byte under the margin", tb, 30 * GB, 20*GB + 1, false, true, 10*GB - 1, 0.99, "must stay free"},
		{"more than free", tb, 10 * GB, 20 * GB, false, true, 0, 1, "only 10.0 GB free"},
		{"crosses 80%", tb, 250 * GB, 60 * GB, true, true, 190 * GB, 0.81, ""},
		{"ends at exactly 80%", tb, 250 * GB, 50 * GB, true, false, 200 * GB, 0.80, ""},
		// On a small drive the margin is 1 GiB, above 1%.
		{"small drive margin", 64 * GB, 5 * GB, 5*GB - GiB, true, true, GiB, 0.98, ""},
		{"small drive under margin", 64 * GB, 5 * GB, 5*GB - GiB + 1, false, true, GiB - 1, 0.98, "must stay free"},
		{"unknown size", 0, 0, 1, false, false, 0, 0, "unknown"},
		{"free over total", 10, 20, 1, false, false, 0, 0, "unknown"},
	} {
		e := EstimateFor(Volume{Path: "/x", Total: tc.total, Free: tc.free}, tc.need)
		if e.Fits != tc.fits || e.Warn != tc.warn || e.FreeAfter != tc.freeAfter || !strings.Contains(e.Reason, tc.reason) || (tc.reason == "" && e.Reason != "") {
			t.Errorf("%s: %+v", tc.name, e)
		}
		if d := e.UsedAfter - tc.usedAfter; d > 0.005 || d < -0.005 {
			t.Errorf("%s: used after %.4f, want %.2f", tc.name, e.UsedAfter, tc.usedAfter)
		}
	}
}

func TestMultipleDrives(t *testing.T) {
	// The planned dev PC: a nearly full NVMe and a 4 TB external HDD.
	nvme := Volume{Path: `C:\`, Total: 1000 * GB, Free: 120 * GB, Kind: hardware.DiskNVMe}
	hdd := Volume{Path: `E:\`, Total: 4000 * GB, Free: 3500 * GB, Kind: hardware.DiskHDD, External: true}
	need := uint64(32 * GB)
	a, b := EstimateFor(nvme, need), EstimateFor(hdd, need)
	if !a.Fits || !a.Warn || a.Status() != "over 80% full" {
		t.Errorf("nvme %+v %s", a, a.Status())
	}
	if !b.Fits || b.Warn || b.Status() != "ok, slow loads" || !b.Slow() {
		t.Errorf("hdd %+v %s", b, b.Status())
	}
	if s := EstimateFor(Volume{Total: 2000 * GB, Free: 1000 * GB, Kind: hardware.DiskSSD}, need).Status(); s != "ok" {
		t.Errorf("ssd: %s", s)
	}
	if s := EstimateFor(Volume{Total: 2000 * GB, Free: 1 * GB}, need).Status(); s != "won't fit" {
		t.Errorf("full: %s", s)
	}
	if !(Volume{Note: "WSL2 9P bridge"}).Slow() {
		t.Error("9P not slow")
	}
}

func TestBytes(t *testing.T) {
	for n, want := range map[uint64]string{
		0: "0 B", 999: "999 B", 1000: "1.0 KB", 1500: "1.5 KB",
		19_100_000: "19.1 MB", 999_949_999: "999.9 MB", 999_950_000: "1.0 GB",
		1_950_000_000: "1.9 GB", 1_950_000_001: "2.0 GB", 4 * 1000 * GB: "4.0 TB",
		1 << 30: "1.1 GB", // a GiB is not a GB
		1 << 62: "4611.7 PB",
	} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestMargin(t *testing.T) {
	if Margin(64*GB) != GiB || Margin(1000*GB) != 10*GB {
		t.Error(Margin(64*GB), Margin(1000*GB))
	}
}

func TestNeed(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, n int) {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("done.gguf", 100)
	write(".partial.gguf.part", 30)
	write("wrong.gguf", 10)
	files := []catalog.File{{Name: "done.gguf", Size: 100}, {Name: "partial.gguf", Size: 100}, {Name: "wrong.gguf", Size: 100}, {Name: "new.gguf", Size: 50}}
	if n := Need(dir, files); n != 0+70+100+50 {
		t.Errorf("need %d", n)
	}
	if n := Installed(dir); n != 110 {
		t.Errorf("installed %d", n)
	}
}

func TestVolumeOf(t *testing.T) {
	v, err := VolumeOf(filepath.Join(t.TempDir(), "not", "yet"))
	if err != nil || v.Total == 0 || v.Free > v.Total {
		t.Fatalf("%+v %v", v, err)
	}
}

// setup makes a hobkeep directory with a manifest.
func setup(t *testing.T) (root string, man *manifest.Manifest, id string) {
	t.Helper()
	base := t.TempDir()
	if r, err := filepath.EvalSymlinks(base); err == nil {
		base = r
	}
	root = filepath.Join(base, "hobkeep")
	l := home.At(root)
	for _, d := range []string{root, l.Config, l.Models} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	id = "0123456789abcdef0123456789abcdef"
	if err := home.WriteMarker(root, id); err != nil {
		t.Fatal(err)
	}
	man, err := manifest.Open(l.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = man.Close() })
	return root, man, id
}

func TestSetModelsDir(t *testing.T) {
	root, man, id := setup(t)
	drive := filepath.Join(filepath.Dir(root), "drive")
	if err := os.Mkdir(drive, 0o700); err != nil {
		t.Fatal(err)
	}
	if d, _ := ModelsDir(root); d != home.At(root).Models {
		t.Fatalf("default %s", d)
	}
	dir := filepath.Join(drive, "models")
	got, err := SetModelsDir(root, man, id, dir)
	if err != nil || got != dir {
		t.Fatalf("set: %s %v", got, err)
	}
	if d, _ := ModelsDir(root); d != dir {
		t.Fatalf("configured %s", d)
	}
	if err := CheckModelsDir(dir, id); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if !man.Has(manifest.KindModelsDir, dir) {
		t.Error("not in the manifest")
	}
	// Setting it again changes nothing.
	if got, err := SetModelsDir(root, man, id, dir); err != nil || got != dir {
		t.Fatalf("again: %s %v", got, err)
	}
	// With a model in it, it cannot move.
	if err := os.WriteFile(filepath.Join(dir, "m.gguf"), []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetModelsDir(root, man, id, home.At(root).Models); !errors.Is(err, ErrModelsPresent) {
		t.Fatalf("models present: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "m.gguf")); err != nil {
		t.Fatal(err)
	}
	// Back to the default.
	if got, err := SetModelsDir(root, man, id, home.At(root).Models); err != nil || got != home.At(root).Models {
		t.Fatalf("reset: %s %v", got, err)
	}
	if d, _ := ModelsDir(root); d != home.At(root).Models {
		t.Fatalf("after reset %s", d)
	}
	// A folder this install already owns is taken back as it is.
	if got, err := SetModelsDir(root, man, id, dir); err != nil || got != dir {
		t.Fatalf("re-adopt: %s %v", got, err)
	}
}

func TestSetModelsDirRefusals(t *testing.T) {
	root, man, id := setup(t)
	base := filepath.Dir(root)
	mk := func(p string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	nonEmpty := mk(filepath.Join(base, "full"), 0o700)
	if err := os.WriteFile(filepath.Join(nonEmpty, "photo.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	other := mk(filepath.Join(base, "other"), 0o700)
	if err := home.WriteMarker(other, "ffffffffffffffffffffffffffffffff"); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"relative":                     "models",
		filepath.Join(root, "state"):   "inside the hobkeep directory",
		root:                           "inside the hobkeep directory",
		filepath.Join(base, "no", "x"): "the folder above",
		nonEmpty:                       "not empty",
		other:                          "another hobkeep install",
	}
	if runtime.GOOS != "windows" {
		target := mk(filepath.Join(base, "target"), 0o700)
		link := filepath.Join(base, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		cases[link] = "not a plain directory"
		open := mk(filepath.Join(base, "open"), 0o777)
		cases[filepath.Join(open, "models")] = "writable by every user"
	}
	for dir, want := range cases {
		if _, err := SetModelsDir(root, man, id, dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", dir, err, want)
		}
		if d, _ := ModelsDir(root); d != home.At(root).Models {
			t.Fatalf("%s: setting changed to %s", dir, d)
		}
	}
	if runtime.GOOS != "windows" {
		// An empty folder the person made is tightened to 0700.
		loose := mk(filepath.Join(base, "loose"), 0o755)
		if _, err := SetModelsDir(root, man, id, loose); err != nil {
			t.Errorf("loose: %v", err)
		} else if fi, _ := os.Stat(loose); fi.Mode().Perm() != 0o700 {
			t.Errorf("loose mode %v", fi.Mode().Perm())
		}
		if _, err := SetModelsDir(root, man, id, home.At(root).Models); err != nil {
			t.Fatal(err)
		}
		// A sticky world-writable parent (like /tmp) is fine.
		sticky := mk(filepath.Join(base, "sticky"), 0o777|os.ModeSticky)
		if _, err := SetModelsDir(root, man, id, filepath.Join(sticky, "models")); err != nil {
			t.Errorf("sticky: %v", err)
		}
	}
}

func TestSetModelsDirResolvesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root, man, id := setup(t)
	base := filepath.Dir(root)
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "via")); err != nil {
		t.Fatal(err)
	}
	got, err := SetModelsDir(root, man, id, filepath.Join(base, "via", "models"))
	if err != nil || got != filepath.Join(real, "models") {
		t.Fatalf("%s %v", got, err)
	}
}

func TestCheckModelsDir(t *testing.T) {
	root, man, id := setup(t)
	dir := filepath.Join(filepath.Dir(root), "models")
	if _, err := SetModelsDir(root, man, id, dir); err != nil {
		t.Fatal(err)
	}
	if err := CheckModelsDir(dir, "ffffffffffffffffffffffffffffffff"); !errors.Is(err, ErrModelsDir) || !strings.Contains(err.Error(), "marker") {
		t.Errorf("other id: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := CheckModelsDir(dir, id); !errors.Is(err, ErrModelsDir) || !strings.Contains(err.Error(), "drive connected") {
		t.Errorf("gone: %v", err)
	}
	st, err := Describe(root)
	if err != nil || st.Default || st.ModelsDir != dir || !strings.Contains(st.Error, "drive connected") {
		t.Errorf("describe %+v %v", st, err)
	}
	// With the drive gone, the folder can still be changed.
	if _, err := SetModelsDir(root, man, id, home.At(root).Models); err != nil {
		t.Errorf("reset with drive gone: %v", err)
	}
}

func TestLoadRejects(t *testing.T) {
	root, _, _ := setup(t)
	for _, body := range []string{`{"models_dir":"rel"}`, `{"models_dir":"/a/../b"}`, `{"extra":1}`, `nope`} {
		if err := os.WriteFile(configPath(root), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
}
