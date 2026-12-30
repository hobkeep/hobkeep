package hardware

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// parseCPUInfo reads /proc/cpuinfo.
func parseCPUInfo(data []byte) (CPU, error) {
	var (
		cpu      CPU
		logical  int
		physical = map[string]struct{}{}
		physID   string
		flags    string
	)
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		key, val, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		switch key {
		case "processor":
			logical++
		case "model name":
			if cpu.Model == "" {
				cpu.Model = val
			}
		case "physical id":
			physID = val
		case "core id":
			physical[physID+"/"+val] = struct{}{}
		case "flags", "Features":
			if flags == "" {
				flags = val
			}
		}
	}
	if err := sc.Err(); err != nil {
		return CPU{}, err
	}
	if logical == 0 {
		return CPU{}, errors.New("cpuinfo: no processors listed")
	}
	cpu.LogicalCores = logical
	cpu.PhysicalCores = len(physical)
	if cpu.PhysicalCores == 0 || cpu.PhysicalCores > logical {
		cpu.PhysicalCores = logical
	}
	for _, f := range strings.Fields(flags) {
		switch f {
		case "avx2":
			cpu.Features.AVX2 = true
		case "avx512f":
			cpu.Features.AVX512F = true
		case "asimd", "neon":
			cpu.Features.NEON = true
		}
	}
	return cpu, nil
}

// parseMemInfo reads /proc/meminfo.
func parseMemInfo(data []byte) (Memory, error) {
	var m Memory
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		key, val, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(val)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || n > 1<<44 { // > 16 EiB in kB is nonsense
			continue
		}
		switch key {
		case "MemTotal":
			m.TotalBytes = n * 1024
		case "MemAvailable":
			m.AvailableBytes = n * 1024
		}
	}
	if m.TotalBytes == 0 {
		return Memory{}, errors.New("meminfo: no MemTotal")
	}
	if m.AvailableBytes > m.TotalBytes {
		m.AvailableBytes = m.TotalBytes
	}
	return m, nil
}

// isWSL reports whether /proc/sys/kernel/osrelease is a WSL2 kernel.
func isWSL(osrelease []byte) bool {
	s := strings.ToLower(string(osrelease))
	return strings.Contains(s, "microsoft") || strings.Contains(s, "wsl")
}

type lsblkDevice struct {
	Name       string        `json:"name"`
	PKName     flexString    `json:"pkname"`
	Type       string        `json:"type"`
	Rota       flexBool      `json:"rota"`
	Tran       flexString    `json:"tran"`
	RM         flexBool      `json:"rm"`
	Size       flexUint      `json:"size"`
	Mountpoint flexString    `json:"mountpoint"`
	Model      flexString    `json:"model"`
	Children   []lsblkDevice `json:"children"`
}

// blockInfo is what a mountpoint's underlying physical disk looks like.
type blockInfo struct {
	kind     DiskKind
	external bool
	model    string
}

// parseLsblk maps mountpoints to the physical disk underneath them.
func parseLsblk(data []byte) (map[string]blockInfo, error) {
	var doc struct {
		Blockdevices []lsblkDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	out := map[string]blockInfo{}
	var walk func(d lsblkDevice, root blockInfo, depth int)
	walk = func(d lsblkDevice, root blockInfo, depth int) {
		if depth > 16 {
			return
		}
		if mp := string(d.Mountpoint); mp != "" && mp != "[SWAP]" {
			out[mp] = root
		}
		for _, c := range d.Children {
			walk(c, root, depth+1)
		}
	}
	for _, d := range doc.Blockdevices {
		walk(d, diskInfo(d), 0)
	}
	return out, nil
}

var virtualDiskModel = regexp.MustCompile(`(?i)virtual|vbox|qemu|vmware`)

func diskInfo(d lsblkDevice) blockInfo {
	tran := strings.ToLower(string(d.Tran))
	bi := blockInfo{model: strings.TrimSpace(string(d.Model)), external: bool(d.RM) || tran == "usb"}
	switch {
	case tran == "nvme" || strings.HasPrefix(d.Name, "nvme"):
		bi.kind = DiskNVMe
	case virtualDiskModel.MatchString(bi.model):
		bi.kind = DiskUnknown // a VM disk: the medium underneath is hidden
	case bool(d.Rota):
		bi.kind = DiskHDD
	case d.Type == "disk":
		bi.kind = DiskSSD
	default:
		bi.kind = DiskUnknown
	}
	return bi
}

// Filesystems a model store could reasonably live on. Everything else
// (tmpfs, overlay, squashfs, proc, ...) is not a real disk.
var dataFilesystems = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true,
	"f2fs": true, "ntfs": true, "ntfs3": true, "fuseblk": true, "exfat": true, "vfat": true,
	"9p": true, "drvfs": true, "virtiofs": true,
}

var skipMountPrefixes = []string{"/boot", "/snap", "/run", "/dev", "/sys", "/proc", "/usr/lib/wsl", "/mnt/wsl", "/mnt/wslg", "/init", "/var/lib/docker"}

type dfEntry struct {
	source, fstype, mount string
	total, free           uint64
}

// parseDf reads `df --portability --print-type --block-size=1`.
func parseDf(data []byte) ([]dfEntry, error) {
	var out []dfEntry
	sc := bufio.NewScanner(bytes.NewReader(data))
	header := true
	for sc.Scan() {
		if header {
			header = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 7 {
			continue
		}
		total, err1 := strconv.ParseUint(f[2], 10, 64)
		avail, err2 := strconv.ParseUint(f[4], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, dfEntry{
			source: f[0], fstype: f[1], total: total, free: avail,
			mount: strings.Join(f[6:], " "), // mountpoints may contain spaces
		})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("df: no filesystems listed")
	}
	return out, nil
}

var wslDrive = regexp.MustCompile(`^/mnt/([a-zA-Z])$`)

// linuxDisks joins df (sizes) with lsblk (media) and, on WSL2, with the
// Windows host's view of its own drives.
func linuxDisks(df []dfEntry, blocks map[string]blockInfo, wsl bool, win *windowsInventory) []Disk {
	var disks []Disk
	seen := map[string]bool{}
	for _, e := range df {
		if !dataFilesystems[e.fstype] || e.total == 0 || seen[e.mount] || skipMount(e.mount) {
			continue
		}
		seen[e.mount] = true
		d := Disk{Mount: e.mount, Filesystem: e.fstype, TotalBytes: e.total, FreeBytes: e.free, Kind: DiskUnknown}
		if bi, ok := blocks[e.mount]; ok {
			d.Kind, d.External, d.Model = bi.kind, bi.external, bi.model
		}
		if wsl {
			if m := wslDrive.FindStringSubmatch(e.mount); m != nil && (e.fstype == "9p" || e.fstype == "drvfs") {
				d.Label = strings.ToUpper(m[1]) + ":"
				d.Note = "Windows drive seen through WSL2's 9P bridge: slow for loading models"
				if win != nil {
					if wd, ok := win.diskForLetter(m[1]); ok {
						d.Kind, d.External, d.Model = wd.Kind, wd.External, wd.Model
						if wd.Label != "" {
							d.Label += " " + wd.Label
						}
					}
				}
			} else if e.mount == "/" {
				d.Note = "WSL2 virtual disk (ext4.vhdx stored on a Windows drive)"
			}
		}
		disks = append(disks, d)
	}
	return disks
}

func skipMount(m string) bool {
	for _, p := range skipMountPrefixes {
		if m == p || strings.HasPrefix(m, p+"/") {
			return true
		}
	}
	return false
}

var (
	drmCard   = regexp.MustCompile(`^card[0-9]+$`)
	drmRender = regexp.MustCompile(`^renderD(12[89]|1[3-9][0-9]|2[0-5][0-9])$`)
	// render nodes are DRM's major 226, minors 128 to 255.
	drmRenderDev = regexp.MustCompile(`^226:(12[89]|1[3-9][0-9]|2[0-5][0-9])$`)
	driverName   = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

// ueventDriver is the kernel driver named in a device's uevent file.
func ueventDriver(uevent string) string {
	for _, l := range strings.Split(uevent, "\n") {
		if v, ok := strings.CutPrefix(l, "DRIVER="); ok && driverName.MatchString(v) {
			return v
		}
	}
	return ""
}

// renderNode finds the render node of a DRM card: its device/drm folder
// lists it, and its dev file must say it is one (major 226, minor 128+).
func renderNode(fsys fs.FS, dev string) string {
	entries, err := fs.ReadDir(fsys, path.Join(dev, "drm"))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !drmRender.MatchString(e.Name()) {
			continue
		}
		b, err := fs.ReadFile(fsys, path.Join(dev, "drm", e.Name(), "dev"))
		if err != nil || len(b) > 16 {
			continue
		}
		minor := strings.TrimPrefix(e.Name(), "renderD")
		if m := drmRenderDev.FindStringSubmatch(strings.TrimSpace(string(b))); m != nil && m[1] == minor {
			return "/dev/dri/" + e.Name()
		}
	}
	return ""
}

// sysfsGPUs lists display controllers from /sys/class/drm. It sees GPUs
// even when no driver tooling is installed, which is how hobkeep can say
// "you have an NVIDIA GPU but no driver" instead of silently using the CPU.
func sysfsGPUs(fsys fs.FS) []GPU {
	if fsys == nil {
		return nil
	}
	entries, err := fs.ReadDir(fsys, "sys/class/drm")
	if err != nil {
		return nil
	}
	var gpus []GPU
	for _, e := range entries {
		if !drmCard.MatchString(e.Name()) {
			continue
		}
		dev := path.Join("sys/class/drm", e.Name(), "device")
		read := func(name string) string {
			b, err := fs.ReadFile(fsys, path.Join(dev, name))
			if err != nil || len(b) > 256 {
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		if class := read("class"); class != "" && !strings.HasPrefix(class, "0x03") {
			continue // not a display controller
		}
		g := GPU{Model: "device " + read("device"), Driver: ueventDriver(read("uevent"))}
		switch read("vendor") {
		case "0x10de":
			g.Vendor = VendorNVIDIA
		case "0x1002":
			g.Vendor = VendorAMD
			g.Model = "AMD GPU (" + g.Model + ")"
			if n, err := strconv.ParseUint(read("mem_info_vram_total"), 10, 64); err == nil {
				g.MemoryBytes = n
			}
			if used, err := strconv.ParseUint(read("mem_info_vram_used"), 10, 64); err == nil && used <= g.MemoryBytes {
				g.FreeMemoryBytes = g.MemoryBytes - used
			}
			g.RenderNode = renderNode(fsys, dev)
		case "0x8086":
			g.Vendor = VendorIntel
			if c, ok := arcCards[read("device")]; ok {
				g.Model = c.Name
				res, _ := fs.ReadFile(fsys, path.Join(dev, "resource"))
				if len(res) > 4096 {
					res = nil
				}
				g.MemoryBytes = arcMemory(c, string(res))
				g.RenderNode = renderNode(fsys, dev)
			} else {
				g.Model = "Intel GPU (" + g.Model + ")"
			}
		default:
			continue
		}
		gpus = append(gpus, g)
	}
	return gpus
}
