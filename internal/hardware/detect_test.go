package hardware

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

var update = flag.Bool("update", false, "rewrite testdata/machines/*/expected.json")

const gib = 1 << 30

func detectFixture(t *testing.T, name string) Report {
	t.Helper()
	src, err := FixtureSources(filepath.Join("testdata", "machines", name))
	if err != nil {
		t.Fatal(err)
	}
	src.HostFeatures = func() Features { return Features{AVX2: true, AVX512F: true} }
	return Detect(context.Background(), src)
}

// TestGolden compares every fixture machine against its expected.json.
// Run `go test ./internal/hardware -update` after an intended change and
// review the diff.
func TestGolden(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("testdata", "machines", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, dir := range dirs {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			got, err := json.MarshalIndent(detectFixture(t, name), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			golden := filepath.Join(dir, "expected.json")
			if *update {
				if err := os.WriteFile(golden, got, 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("report differs from %s (run with -update and review the diff):\n%s", golden, got)
			}
		})
	}
}

func TestWSL2RTX5060Ti(t *testing.T) {
	r := detectFixture(t, "wsl2-ryzen9600x-rtx5060ti")
	if r.Environment != EnvWSL2 {
		t.Fatalf("environment = %q", r.Environment)
	}
	c := r.CPU
	if c.Model != "AMD Ryzen 5 9600X 6-Core Processor" || c.PhysicalCores != 6 || c.LogicalCores != 12 {
		t.Errorf("cpu = %+v", c)
	}
	if !c.Features.AVX2 || !c.Features.AVX512F {
		t.Errorf("Zen 5 should report AVX2 and AVX-512: %+v", c.Features)
	}
	if r.Memory.TotalBytes < 15*gib || r.Memory.TotalBytes > 16*gib {
		t.Errorf("WSL memory should be the VM limit (~16 GiB), got %d", r.Memory.TotalBytes)
	}
	if r.Memory.HostTotalBytes < 31*gib {
		t.Errorf("host memory should be ~32 GiB, got %d", r.Memory.HostTotalBytes)
	}
	if len(r.GPUs) != 1 {
		t.Fatalf("want only the NVIDIA GPU (no sysfs in WSL2), got %+v", r.GPUs)
	}
	g := r.GPUs[0]
	if !g.Usable || g.Model != "NVIDIA GeForce RTX 5060 Ti" || g.MemoryBytes != 16311<<20 ||
		g.ComputeCap != "12.0" || g.CUDAVersion != "13.0" {
		t.Errorf("gpu = %+v", g)
	}
	mounts := map[string]Disk{}
	for _, d := range r.Disks {
		mounts[d.Mount] = d
	}
	if _, ok := mounts["/usr/lib/wsl/drivers"]; ok {
		t.Error("WSL driver share must not be listed as a disk")
	}
	if d := mounts["/mnt/d"]; d.Kind != DiskHDD || !d.External || !strings.Contains(d.Note, "9P") || d.Label != "D: Storage" {
		t.Errorf("/mnt/d = %+v", d)
	}
	if d := mounts["/mnt/c"]; d.Kind != DiskNVMe || d.External {
		t.Errorf("/mnt/c = %+v", d)
	}
	if d := mounts["/"]; d.Filesystem != "ext4" || !strings.Contains(d.Note, "vhdx") {
		t.Errorf("/ = %+v", d)
	}
	if len(r.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", r.Warnings)
	}
}

func TestWindowsRTX5060Ti(t *testing.T) {
	r := detectFixture(t, "windows11-ryzen9600x-rtx5060ti")
	if r.CPU.LogicalCores != 12 || r.CPU.Model != "AMD Ryzen 5 9600X 6-Core Processor" || !r.CPU.Features.AVX512F {
		t.Errorf("cpu = %+v", r.CPU)
	}
	if r.Memory.TotalBytes < 31*gib {
		t.Errorf("memory = %+v", r.Memory)
	}
	if len(r.GPUs) != 2 || r.GPUs[0].Vendor != VendorNVIDIA || !r.GPUs[0].Usable ||
		r.GPUs[1].Vendor != VendorAMD || r.GPUs[1].Usable {
		t.Errorf("want usable RTX + unused iGPU, remote display ignored: %+v", r.GPUs)
	}
	if len(r.Disks) != 2 {
		t.Fatalf("want C: and D: (CD-ROM skipped), got %+v", r.Disks)
	}
	if c, d := r.Disks[0], r.Disks[1]; c.Mount != `C:\` || c.Kind != DiskNVMe || d.Kind != DiskHDD || !d.External {
		t.Errorf("disks = %+v", r.Disks)
	}
}

func TestMacBookAirM4(t *testing.T) {
	r := detectFixture(t, "macbook-air-m4")
	if r.CPU.Model != "Apple M4" || r.CPU.PerformanceCores != 4 || !r.CPU.Features.NEON {
		t.Errorf("cpu = %+v", r.CPU)
	}
	if r.Memory.TotalBytes != 16*gib || r.Memory.AvailableBytes == 0 {
		t.Errorf("memory = %+v", r.Memory)
	}
	if len(r.GPUs) != 1 || !r.GPUs[0].UnifiedMemory || !r.GPUs[0].Usable || r.GPUs[0].Cores != 10 {
		t.Errorf("gpus = %+v", r.GPUs)
	}
	if len(r.Disks) != 1 || r.Disks[0].Mount != "/System/Volumes/Data" {
		t.Errorf("want only the writable Data volume: %+v", r.Disks)
	}
}

func TestLinuxAMDGPU(t *testing.T) {
	r := detectFixture(t, "linux-ryzen7-rx7900xt")
	if r.CPU.PhysicalCores != 8 || r.CPU.LogicalCores != 16 {
		t.Errorf("cpu = %+v", r.CPU)
	}
	if len(r.GPUs) != 1 || r.GPUs[0].Vendor != VendorAMD || !r.GPUs[0].Usable || r.GPUs[0].MemoryBytes != 21458059264 ||
		r.GPUs[0].Driver != "amdgpu" || r.GPUs[0].RenderNode != "/dev/dri/renderD128" {
		t.Errorf("gpus = %+v", r.GPUs)
	}
	want := map[string]struct {
		kind     DiskKind
		external bool
	}{"/": {DiskNVMe, false}, "/srv/data": {DiskHDD, false}, "/media/user/T7 Shield": {DiskSSD, true}}
	if len(r.Disks) != len(want) {
		t.Fatalf("disks = %+v", r.Disks)
	}
	for _, d := range r.Disks {
		w, ok := want[d.Mount]
		if !ok || d.Kind != w.kind || d.External != w.external {
			t.Errorf("disk %+v, want %+v", d, w)
		}
	}
}

func TestLinuxNVIDIAWithoutDriver(t *testing.T) {
	r := detectFixture(t, "linux-nvidia-no-driver")
	if len(r.GPUs) != 1 || r.GPUs[0].Vendor != VendorNVIDIA || r.GPUs[0].Usable ||
		!strings.Contains(r.GPUs[0].Reason, "driver") {
		t.Errorf("gpus = %+v", r.GPUs)
	}
	if r.CPU.PhysicalCores != 1 || r.CPU.LogicalCores != 2 {
		t.Errorf("hyperthreaded single core: %+v", r.CPU)
	}
	// lsblk failed: disks still listed from df, with unknown media, and a warning.
	if len(r.Disks) != 1 || r.Disks[0].Kind != DiskUnknown {
		t.Errorf("disks = %+v", r.Disks)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "lsblk") {
		t.Errorf("warnings = %v", r.Warnings)
	}
}

func TestBlackwellOldDriverNote(t *testing.T) {
	d := detector{r: &Report{GPUs: []GPU{{Vendor: VendorNVIDIA, Model: "RTX 5060 Ti", ComputeCap: "12.0", CUDAVersion: "12.6"}}}}
	d.gpuNotes()
	if len(d.r.Notes) != 1 || !strings.Contains(d.r.Notes[0], "12.8") {
		t.Errorf("notes = %v", d.r.Notes)
	}
	d = detector{r: &Report{GPUs: []GPU{{Vendor: VendorNVIDIA, ComputeCap: "8.9", CUDAVersion: "12.2"}}}}
	if d.gpuNotes(); len(d.r.Notes) != 0 {
		t.Errorf("Ada with CUDA 12.2 is fine: %v", d.r.Notes)
	}
}

func TestUnsupportedOS(t *testing.T) {
	r := Detect(context.Background(), Sources{GOOS: "plan9"})
	if len(r.Warnings) != 1 || r.GPUs == nil || r.Disks == nil {
		t.Errorf("report = %+v", r)
	}
}

// TestDetectLive runs real detection on the machine running the tests (each
// CI runner OS), proving the probes and parsers agree with real tools.
func TestDetectLive(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real system tools")
	}
	r := Detect(context.Background(), DefaultSources())
	for _, w := range r.Warnings {
		t.Logf("warning: %s", w)
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	t.Logf("%s", b)
	if r.CPU.LogicalCores == 0 || r.CPU.Model == "" {
		t.Errorf("no CPU detected: %+v", r.CPU)
	}
	if r.Memory.TotalBytes == 0 || r.Memory.AvailableBytes == 0 {
		t.Errorf("no memory detected: %+v", r.Memory)
	}
	if len(r.Disks) == 0 {
		t.Error("no disks detected")
	}
}

func TestAMDUsable(t *testing.T) {
	ok := GPU{Vendor: VendorAMD, Driver: "amdgpu", RenderNode: "/dev/dri/renderD128", MemoryBytes: 8 << 30}
	if u, why := amdUsable(ok, "amd64"); !u || why != "" {
		t.Fatalf("%v %q", u, why)
	}
	for name, g := range map[string]GPU{
		"radeon driver": {Driver: "radeon", RenderNode: ok.RenderNode, MemoryBytes: ok.MemoryBytes},
		"no render":     {Driver: "amdgpu", MemoryBytes: ok.MemoryBytes},
		"no vram":       {Driver: "amdgpu", RenderNode: ok.RenderNode},
	} {
		if u, why := amdUsable(g, "amd64"); u || why == "" {
			t.Errorf("%s: usable", name)
		}
	}
	if u, _ := amdUsable(ok, "arm64"); u {
		t.Error("arm64: usable")
	}
}

func TestRenderNode(t *testing.T) {
	fsys := fstest.MapFS{
		"d/drm/renderD128/dev": {Data: []byte("226:128\n")},
		"d/drm/card1/dev":      {Data: []byte("226:1\n")},
		"e/drm/renderD129/dev": {Data: []byte("226:130\n")}, // name and number disagree
		"f/drm/renderD12/dev":  {Data: []byte("226:12\n")},
	}
	for dev, want := range map[string]string{"d": "/dev/dri/renderD128", "e": "", "f": "", "g": ""} {
		if got := renderNode(fsys, dev); got != want {
			t.Errorf("%s: %q, want %q", dev, got, want)
		}
	}
	if d := ueventDriver("PCI_ID=1002:744C\nDRIVER=amdgpu\n"); d != "amdgpu" {
		t.Errorf("driver %q", d)
	}
	if d := ueventDriver("DRIVER=../../x\n"); d != "" {
		t.Errorf("driver %q", d)
	}
}
