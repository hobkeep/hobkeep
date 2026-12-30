// Package hardware detects the CPU, memory, GPUs and storage that drive
// model selection.
//
// Detection is split into probes (fixed commands and files, see probes.go)
// and pure parsers. Parsers are tested against real captured outputs in
// testdata/, and every parser treats its input as untrusted.
package hardware

// SchemaVersion is bumped on any incompatible change to Report.
const SchemaVersion = 1

// Report is everything hobkeep knows about the machine.
type Report struct {
	Schema      int         `json:"schema"`
	OS          string      `json:"os"`
	Arch        string      `json:"arch"`
	Environment Environment `json:"environment"`
	CPU         CPU         `json:"cpu"`
	Memory      Memory      `json:"memory"`
	GPUs        []GPU       `json:"gpus"`
	Disks       []Disk      `json:"disks"`
	// Notes are facts the user should know (e.g. WSL2 memory limits).
	Notes []string `json:"notes,omitempty"`
	// Warnings are probes that failed or returned unusable data. Detection
	// never fails as a whole because one probe did.
	Warnings []string `json:"warnings,omitempty"`
}

// Environment says where hobkeep is running.
type Environment string

// Environments.
const (
	EnvNative Environment = "native"
	EnvWSL2   Environment = "wsl2"
)

// CPU describes the processor.
type CPU struct {
	Model         string `json:"model"`
	PhysicalCores int    `json:"physical_cores"`
	LogicalCores  int    `json:"logical_cores"`
	// PerformanceCores is set on hybrid CPUs that report it (Apple Silicon).
	PerformanceCores int      `json:"performance_cores,omitempty"`
	Features         Features `json:"features"`
}

// Features are the instruction sets llama.cpp cares about.
type Features struct {
	AVX2    bool `json:"avx2"`
	AVX512F bool `json:"avx512f"`
	NEON    bool `json:"neon"`
}

// Memory is system RAM in bytes. On WSL2 this is the VM's view, which is
// what containers inside WSL can actually use.
type Memory struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
	// HostTotalBytes is the Windows host's RAM when running inside WSL2.
	HostTotalBytes uint64 `json:"host_total_bytes,omitempty"`
}

// GPU vendors.
const (
	VendorNVIDIA = "nvidia"
	VendorAMD    = "amd"
	VendorIntel  = "intel"
	VendorApple  = "apple"
)

// GPU describes one graphics processor.
type GPU struct {
	Vendor string `json:"vendor"`
	Model  string `json:"model"`
	// MemoryBytes is dedicated VRAM. Zero for unified-memory GPUs.
	MemoryBytes     uint64 `json:"memory_bytes,omitempty"`
	FreeMemoryBytes uint64 `json:"free_memory_bytes,omitempty"`
	// UnifiedMemory is true when the GPU shares system RAM (Apple Silicon).
	UnifiedMemory bool   `json:"unified_memory,omitempty"`
	Cores         int    `json:"cores,omitempty"`
	Driver        string `json:"driver,omitempty"`
	CUDAVersion   string `json:"cuda_version,omitempty"`
	ComputeCap    string `json:"compute_capability,omitempty"`
	Metal         string `json:"metal,omitempty"`
	// RenderNode is the GPU's DRM render node on Linux, such as
	// /dev/dri/renderD128: the unprivileged compute interface Vulkan uses.
	RenderNode string `json:"render_node,omitempty"`
	// Usable is false when the GPU was found but hobkeep cannot use it
	// (for example no driver); Reason says why.
	Usable bool   `json:"usable"`
	Reason string `json:"reason,omitempty"`
}

// DiskKind is the storage medium.
type DiskKind string

// Disk kinds.
const (
	DiskNVMe    DiskKind = "nvme"
	DiskSSD     DiskKind = "ssd"
	DiskHDD     DiskKind = "hdd"
	DiskUnknown DiskKind = "unknown"
)

// Disk is a writable volume a model store could live on.
type Disk struct {
	Mount      string   `json:"mount"`
	Label      string   `json:"label,omitempty"`
	Filesystem string   `json:"filesystem,omitempty"`
	TotalBytes uint64   `json:"total_bytes"`
	FreeBytes  uint64   `json:"free_bytes"`
	Kind       DiskKind `json:"kind"`
	External   bool     `json:"external"`
	Model      string   `json:"model,omitempty"`
	// Note flags volumes that work but are a poor home for models, such as
	// Windows drives seen through WSL2's 9P bridge.
	Note string `json:"note,omitempty"`
}
