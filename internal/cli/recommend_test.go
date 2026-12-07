package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/recommend"
	"github.com/hobkeep/hobkeep/internal/storage"
)

func TestPrintPlan(t *testing.T) {
	cat, err := catalog.Parse([]byte(`{"schema":1,"published":"2026-12-07","sources":[{"id":"hf","base":"https://huggingface.co","hosts":["huggingface.co"]}],
"models":[{"id":"m-q4","name":"M","tasks":["chat"],"licence":{"id":"MIT","url":"https://example.com","requires_acceptance":false},
"files":[{"name":"m.gguf","source":"hf","repo":"o/r","revision":"0123456789abcdef0123456789abcdef01234567","path":"m.gguf","sha256":"` + strings.Repeat("a", 64) + `","size":4000000000}],
"fit":{"family":"m","quant":"Q4_K_M","quality":{"chat":0.6},"kv_bytes_per_token":{"f16":65536},"max_context":32768}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := hardware.Report{Memory: hardware.Memory{TotalBytes: 32 << 30}, GPUs: []hardware.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3060", MemoryBytes: 12 << 30, FreeMemoryBytes: 11 << 30, Usable: true}}}
	var out bytes.Buffer
	if err := printPlan(&out, recommend.Recommend(r, cat, recommend.Options{}), true); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"GPU: NVIDIA GeForce RTX 3060", "chat    m-q4", "gpu", "16k, f16 cache", "coding  nothing fits", "4.0 GB", "SCORE"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestStorageEstimate(t *testing.T) {
	const gb = 1_000_000_000
	disks := []hardware.Disk{
		{Mount: "/", TotalBytes: 1000 * gb, FreeBytes: 200 * gb, Kind: hardware.DiskNVMe},
		{Mount: "/mnt/ext", TotalBytes: 4000 * gb, FreeBytes: 3900 * gb, Kind: hardware.DiskHDD, External: true},
	}
	files := []catalog.File{{Name: "a.gguf", Size: 20 * gb}, {Name: "b.gguf", Size: 12 * gb}}
	st := storage.Status{ModelsDir: "/home/me/.local/share/hobkeep/models", Volume: storage.Volume{Total: 1000 * gb, Free: 200 * gb}}
	res := estimate([]string{"a", "b"}, files, []string{"b.gguf"}, st, disks, false)
	if res.Bytes != 32*gb || len(res.Drives) != 2 {
		t.Fatalf("%+v", res)
	}
	cur, ext := res.Drives[0], res.Drives[1]
	// Installed b.gguf costs nothing on the current drive.
	if !cur.Current || cur.Need != 20*gb || !cur.Warn || !cur.Fits {
		t.Errorf("current %+v", cur)
	}
	if ext.Current || ext.Need != 32*gb || ext.Status() != "ok, slow loads" {
		t.Errorf("external %+v", ext)
	}
	var out bytes.Buffer
	if err := printEstimate(&out, res); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"32.0 GB in all", "* /", "nvme", "hdd, usb", "over 80% full", "ok, slow loads"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	// A folder on no listed disk still gets its own row.
	res = estimate([]string{"a"}, files[:1], nil, storage.Status{ModelsDir: "/srv/x", Volume: storage.Volume{Total: 100 * gb, Free: 50 * gb}}, nil, false)
	if len(res.Drives) != 1 || !res.Drives[0].Current || res.Drives[0].Path != "/srv/x" {
		t.Errorf("%+v", res.Drives)
	}
}

func TestDiskFor(t *testing.T) {
	disks := []hardware.Disk{{Mount: `C:\`}, {Mount: `E:\`}, {Mount: `E:\Games`}}
	for path, want := range map[string]int{`e:\games\models`: 2, `E:\Gamesx`: 1, `C:\Users\me`: 0, `D:\x`: -1} {
		if got := diskFor(path, disks, true); got != want && filepath.Separator == '\\' {
			t.Errorf("%s: %d, want %d", path, got, want)
		}
	}
	unix := []hardware.Disk{{Mount: "/nonexistent-a"}, {Mount: "/nonexistent-a/b"}}
	if filepath.Separator == '/' {
		if got := diskFor("/nonexistent-a/b/c", unix, false); got != 1 {
			t.Errorf("prefix: %d", got)
		}
		if got := diskFor("/nonexistent-a/bc", unix, false); got != 0 {
			t.Errorf("not a prefix: %d", got)
		}
	}
}
