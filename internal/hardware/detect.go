package hardware

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"

	"golang.org/x/sys/cpu"
)

// Sources is everything detection reads. DefaultSources reads the live
// machine; tests point it at captured fixtures.
type Sources struct {
	GOOS, GOARCH string
	Runner       Runner
	// FS is the root filesystem ("/"), used for /proc and /sys on Linux.
	FS fs.FS
	// HostFeatures reports CPU features of the running process. Used on
	// Windows, where there is no cpuinfo to parse.
	HostFeatures func() Features
}

// DefaultSources returns sources for the machine hobkeep is running on.
func DefaultSources() Sources {
	s := Sources{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Runner: ExecRunner{}, HostFeatures: hostFeatures}
	if runtime.GOOS == "linux" {
		s.FS = os.DirFS("/")
	}
	return s
}

func hostFeatures() Features {
	return Features{AVX2: cpu.X86.HasAVX2, AVX512F: cpu.X86.HasAVX512F, NEON: cpu.ARM64.HasASIMD}
}

// Linux files detection reads (paths relative to Sources.FS).
const (
	fileCPUInfo   = "proc/cpuinfo"
	fileMemInfo   = "proc/meminfo"
	fileOSRelease = "proc/sys/kernel/osrelease"
)

// Detect inspects the machine. It always returns a report: a probe that
// fails adds a warning instead of failing detection.
func Detect(ctx context.Context, src Sources) Report {
	r := Report{Schema: SchemaVersion, OS: src.GOOS, Arch: src.GOARCH, Environment: EnvNative, GPUs: []GPU{}, Disks: []Disk{}}
	d := detector{ctx: ctx, src: src, r: &r}
	switch src.GOOS {
	case "linux":
		d.linux()
	case "darwin":
		d.darwin()
	case "windows":
		d.windows()
	default:
		r.Warnings = append(r.Warnings, "hardware detection is not supported on "+src.GOOS)
	}
	d.gpuNotes()
	return r
}

type detector struct {
	ctx context.Context
	src Sources
	r   *Report
}

func (d *detector) warn(format string, args ...any) {
	d.r.Warnings = append(d.r.Warnings, fmt.Sprintf(format, args...))
}

func (d *detector) run(p Probe) ([]byte, bool) {
	out, err := d.src.Runner.Run(d.ctx, p)
	if err != nil {
		if !errors.Is(err, ErrProbeUnavailable) {
			d.warn("%v", err)
		}
		return nil, false
	}
	return out, true
}

func (d *detector) readFile(name string) ([]byte, bool) {
	if d.src.FS == nil {
		return nil, false
	}
	b, err := fs.ReadFile(d.src.FS, name)
	if err != nil {
		d.warn("read /%s: %v", name, err)
		return nil, false
	}
	return b, true
}

func (d *detector) linux() {
	if b, ok := d.readFile(fileOSRelease); ok && isWSL(b) {
		d.r.Environment = EnvWSL2
	}
	if b, ok := d.readFile(fileCPUInfo); ok {
		if c, err := parseCPUInfo(b); err == nil {
			d.r.CPU = c
		} else {
			d.warn("%v", err)
		}
	}
	if b, ok := d.readFile(fileMemInfo); ok {
		if m, err := parseMemInfo(b); err == nil {
			d.r.Memory = m
		} else {
			d.warn("%v", err)
		}
	}

	var win *windowsInventory
	if d.r.Environment == EnvWSL2 {
		win = d.windowsInventory()
		if win != nil {
			if m, err := win.memory(); err == nil {
				d.r.Memory.HostTotalBytes = m.TotalBytes
			}
		}
		d.r.Notes = append(d.r.Notes,
			"Running inside WSL2: memory is the WSL VM's limit (set memory= in %UserProfile%\\.wslconfig), which is what models in WSL can use.")
	}

	d.nvidia()
	if d.r.Environment != EnvWSL2 { // WSL2 has no /sys/class/drm cards; nvidia-smi is the source of truth
		d.mergeSysfsGPUs(sysfsGPUs(d.src.FS))
	}

	var blocks map[string]blockInfo
	if out, ok := d.run(probeLsblk); ok {
		if b, err := parseLsblk(out); err == nil {
			blocks = b
		} else {
			d.warn("%v", err)
		}
	}
	if out, ok := d.run(probeDf); ok {
		if df, err := parseDf(out); err == nil {
			d.r.Disks = linuxDisks(df, blocks, d.r.Environment == EnvWSL2, win)
		} else {
			d.warn("%v", err)
		}
	}
}

// mergeSysfsGPUs adds GPUs that sysfs sees but nvidia-smi did not report.
func (d *detector) mergeSysfsGPUs(found []GPU) {
	haveNVIDIA := len(d.r.GPUs) > 0
	for _, g := range found {
		switch g.Vendor {
		case VendorNVIDIA:
			if haveNVIDIA {
				continue
			}
			g.Model = "NVIDIA GPU (" + g.Model + ")"
			g.Reason = "NVIDIA driver not installed (nvidia-smi not found)"
		case VendorAMD:
			g.Usable, g.Reason = amdUsable(g, d.src.GOARCH)
		case VendorIntel:
			g.Reason = "Intel GPUs are not supported yet; models will run on the CPU"
		}
		d.r.GPUs = append(d.r.GPUs, g)
	}
}

func (d *detector) nvidia() {
	out, ok := d.run(probeNvidiaQuery)
	if !ok {
		return
	}
	gpus, err := parseNvidiaQuery(out)
	if err != nil {
		d.warn("%v", err)
		return
	}
	if v, ok := d.run(probeNvidiaVersion); ok {
		cuda := parseNvidiaVersion(v)
		for i := range gpus {
			gpus[i].CUDAVersion = cuda
		}
	}
	d.r.GPUs = append(d.r.GPUs, gpus...)
}

func (d *detector) windowsInventory() *windowsInventory {
	out, ok := d.run(probeWindows)
	if !ok {
		return nil
	}
	inv, err := parseWindowsInventory(out)
	if err != nil {
		d.warn("%v", err)
		return nil
	}
	return inv
}

func (d *detector) darwin() {
	if out, ok := d.run(probeSysctl); ok {
		if c, m, err := parseSysctl(out); err == nil {
			d.r.CPU, d.r.Memory = c, m
		} else {
			d.warn("%v", err)
		}
	}
	if out, ok := d.run(probeVMStat); ok {
		if avail, err := parseVMStat(out); err == nil && avail <= d.r.Memory.TotalBytes {
			d.r.Memory.AvailableBytes = avail
		} else if err != nil {
			d.warn("%v", err)
		}
	}
	if out, ok := d.run(probeSPDisplays); ok {
		if g, err := parseSPDisplays(out); err == nil {
			d.r.GPUs = append(d.r.GPUs, g...)
		} else {
			d.warn("%v", err)
		}
	}
	if out, ok := d.run(probeSPStorage); ok {
		if disks, err := parseSPStorage(out); err == nil {
			d.r.Disks = disks
		} else {
			d.warn("%v", err)
		}
	}
}

func (d *detector) windows() {
	if d.src.HostFeatures != nil {
		defer func() { d.r.CPU.Features = d.src.HostFeatures() }()
	}
	inv := d.windowsInventory()
	if inv != nil {
		if c, err := inv.cpu(); err == nil {
			d.r.CPU = c
		} else {
			d.warn("%v", err)
		}
		if m, err := inv.memory(); err == nil {
			d.r.Memory = m
		} else {
			d.warn("%v", err)
		}
		d.r.Disks = inv.disks()
	}
	d.nvidia()
	if inv != nil {
		if len(d.r.GPUs) == 0 && inv.hasNVIDIA() {
			d.r.GPUs = append(d.r.GPUs, GPU{Vendor: VendorNVIDIA, Model: "NVIDIA GPU",
				Reason: "nvidia-smi not found; install or update the NVIDIA driver"})
		}
		others := inv.otherGPUs()
		for i := range others {
			if others[i].Vendor == VendorAMD {
				others[i].Reason = "AMD GPUs are not supported yet; models will run on the CPU"
			} else {
				others[i].Reason = "integrated GPU; models will run on the CPU"
			}
		}
		d.r.GPUs = append(d.r.GPUs, others...)
	}
}

// amdUsable says whether the stack can run models on an AMD GPU on Linux:
// through Vulkan, which needs the amdgpu driver, a render node, a known
// amount of VRAM, and an x86-64 machine (the Vulkan runtime image is amd64
// only). Experimental: not yet run on a real card.
func amdUsable(g GPU, arch string) (bool, string) {
	switch {
	case g.Driver != "amdgpu":
		return false, "the amdgpu driver is not loaded; models will run on the CPU"
	case g.RenderNode == "":
		return false, "no render node in /dev/dri; models will run on the CPU"
	case g.MemoryBytes == 0:
		return false, "the driver does not report its VRAM; models will run on the CPU"
	case arch != "amd64":
		return false, "the Vulkan runtime image is x86-64 only; models will run on the CPU"
	}
	return true, ""
}

// gpuNotes flags driver/toolkit mismatches hobkeep already knows about.
func (d *detector) gpuNotes() {
	for _, g := range d.r.GPUs {
		// Blackwell (RTX 50xx, compute capability 12.x) needs CUDA 12.8+.
		if g.Vendor == VendorNVIDIA && g.ComputeCap != "" && versionAtLeast(g.ComputeCap, "12.0") &&
			g.CUDAVersion != "" && !versionAtLeast(g.CUDAVersion, "12.8") {
			d.r.Notes = append(d.r.Notes, fmt.Sprintf(
				"%s needs a driver supporting CUDA 12.8 or newer (this driver supports %s). Update the NVIDIA driver.",
				g.Model, g.CUDAVersion))
		}
	}
}
