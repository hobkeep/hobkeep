package hardware

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// parseSysctl reads `sysctl -i <keys>` ("key: value" lines).
func parseSysctl(data []byte) (CPU, Memory, error) {
	var (
		cpu CPU
		mem Memory
	)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		n, _ := strconv.ParseUint(v, 10, 64)
		switch k {
		case "hw.memsize":
			mem.TotalBytes = n
		case "hw.physicalcpu":
			cpu.PhysicalCores = clampInt(n)
		case "hw.logicalcpu":
			cpu.LogicalCores = clampInt(n)
		case "hw.perflevel0.physicalcpu":
			cpu.PerformanceCores = clampInt(n)
		case "machdep.cpu.brand_string":
			cpu.Model = v
		case "hw.optional.neon":
			cpu.Features.NEON = n == 1
		case "hw.optional.avx2_0":
			cpu.Features.AVX2 = n == 1
		case "hw.optional.avx512f":
			cpu.Features.AVX512F = n == 1
		}
	}
	if mem.TotalBytes == 0 || cpu.LogicalCores == 0 {
		return CPU{}, Memory{}, errors.New("sysctl: missing hw.memsize or hw.logicalcpu")
	}
	if cpu.PhysicalCores == 0 {
		cpu.PhysicalCores = cpu.LogicalCores
	}
	if cpu.PerformanceCores > cpu.PhysicalCores {
		cpu.PerformanceCores = 0
	}
	return cpu, mem, nil
}

func clampInt(n uint64) int {
	if n > 1<<16 {
		return 0
	}
	return int(n)
}

var vmPageSize = regexp.MustCompile(`page size of ([0-9]+) bytes`)

// parseVMStat estimates available memory from `vm_stat`: free, inactive and
// speculative pages can all be handed to a new process without swapping.
func parseVMStat(data []byte) (uint64, error) {
	m := vmPageSize.FindSubmatch(data)
	if m == nil {
		return 0, errors.New("vm_stat: no page size")
	}
	page, err := strconv.ParseUint(string(m[1]), 10, 64)
	if err != nil || page == 0 || page > 1<<20 {
		return 0, errors.New("vm_stat: bad page size")
	}
	var pages uint64
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Pages free", "Pages inactive", "Pages speculative":
			n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(v), "."), 10, 64)
			if err == nil && n < 1<<40 {
				pages += n
			}
		}
	}
	return pages * page, nil
}

type spDisplay struct {
	Name   string     `json:"_name"`
	Model  string     `json:"sppci_model"`
	Vendor string     `json:"spdisplays_vendor"`
	Cores  flexString `json:"sppci_cores"`
	Metal  string     `json:"spdisplays_mtlgpufamilysupport"`
	VRAM   string     `json:"spdisplays_vram"`
	VRAM2  string     `json:"_spdisplays_vram"`
}

// parseSPDisplays reads `system_profiler SPDisplaysDataType -json`.
func parseSPDisplays(data []byte) ([]GPU, error) {
	var doc struct {
		Items []spDisplay `json:"SPDisplaysDataType"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("system_profiler displays: %w", err)
	}
	var gpus []GPU
	for _, it := range doc.Items {
		g := GPU{Model: firstNonEmpty(it.Model, it.Name)}
		if g.Model == "" {
			continue
		}
		g.Cores, _ = strconv.Atoi(string(it.Cores))
		g.Metal = strings.TrimPrefix(it.Metal, "spdisplays_")
		vendor := strings.ToLower(it.Vendor)
		switch {
		case strings.Contains(vendor, "apple") || strings.HasPrefix(g.Model, "Apple "):
			g.Vendor, g.UnifiedMemory, g.Usable = VendorApple, true, true
		case strings.Contains(vendor, "amd") || strings.Contains(vendor, "ati"):
			g.Vendor = VendorAMD
		case strings.Contains(vendor, "intel"):
			g.Vendor = VendorIntel
		case strings.Contains(vendor, "nvidia"):
			g.Vendor = VendorNVIDIA
		default:
			g.Vendor = strings.TrimPrefix(vendor, "sppci_vendor_")
		}
		if !g.Usable {
			g.MemoryBytes = parseSize(firstNonEmpty(it.VRAM, it.VRAM2))
			g.Reason = "only Apple Silicon GPUs are supported on macOS"
		}
		gpus = append(gpus, g)
	}
	return gpus, nil
}

type spVolume struct {
	Name     string   `json:"_name"`
	Mount    string   `json:"mount_point"`
	FS       string   `json:"file_system"`
	Free     flexUint `json:"free_space_in_bytes"`
	Size     flexUint `json:"size_in_bytes"`
	Writable string   `json:"writable"`
	Physical struct {
		Device   string `json:"device_name"`
		Internal string `json:"is_internal_disk"`
		Medium   string `json:"medium_type"`
		Protocol string `json:"protocol"`
	} `json:"physical_drive"`
}

// parseSPStorage reads `system_profiler SPStorageDataType -json` and keeps
// writable volumes (on macOS "/" is a read-only sealed system snapshot; user
// data lives on the Data volume).
func parseSPStorage(data []byte) ([]Disk, error) {
	var doc struct {
		Items []spVolume `json:"SPStorageDataType"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("system_profiler storage: %w", err)
	}
	var disks []Disk
	for _, v := range doc.Items {
		if v.Writable != "yes" || v.Mount == "" || v.Size == 0 {
			continue
		}
		d := Disk{
			Mount: v.Mount, Label: v.Name, Filesystem: v.FS,
			TotalBytes: uint64(v.Size), FreeBytes: uint64(v.Free),
			External: v.Physical.Internal == "no",
			Model:    v.Physical.Device,
			Kind:     DiskUnknown,
		}
		proto := strings.ToLower(v.Physical.Protocol)
		switch {
		case strings.Contains(proto, "nvme") || strings.Contains(proto, "pci") || proto == "apple fabric":
			d.Kind = DiskNVMe
		case v.Physical.Medium == "ssd":
			d.Kind = DiskSSD
		case v.Physical.Medium == "rotational":
			d.Kind = DiskHDD
		}
		if d.FreeBytes > d.TotalBytes {
			d.FreeBytes = d.TotalBytes
		}
		disks = append(disks, d)
	}
	return disks, nil
}

var sizeRe = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s*(MB|GB|TB)\s*$`)

// parseSize reads system_profiler sizes such as "8 GB" (binary units).
func parseSize(s string) uint64 {
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil || f <= 0 || f > 1<<20 {
		return 0
	}
	mult := map[string]float64{"MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40}[m[2]]
	return uint64(f * mult)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
