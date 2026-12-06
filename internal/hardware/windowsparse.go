package hardware

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type windowsInventory struct {
	CPU flexList[struct {
		Name    string   `json:"Name"`
		Cores   flexUint `json:"NumberOfCores"`
		Logical flexUint `json:"NumberOfLogicalProcessors"`
	}] `json:"cpu"`
	OS struct {
		TotalKB flexUint `json:"TotalVisibleMemorySize"`
		FreeKB  flexUint `json:"FreePhysicalMemory"`
	} `json:"os"`
	GPUs flexList[struct {
		Name   string `json:"Name"`
		Vendor string `json:"AdapterCompatibility"`
		Driver string `json:"DriverVersion"`
	}] `json:"gpus"`
	Disks flexList[struct {
		DeviceID     flexString `json:"DeviceId"`
		FriendlyName string     `json:"FriendlyName"`
		MediaType    flexString `json:"MediaType"`
		BusType      flexString `json:"BusType"`
	}] `json:"disks"`
	Volumes flexList[struct {
		Letter    flexString `json:"DriveLetter"`
		Label     string     `json:"FileSystemLabel"`
		FS        string     `json:"FileSystem"`
		Size      flexUint   `json:"Size"`
		Remaining flexUint   `json:"SizeRemaining"`
		DriveType flexString `json:"DriveType"`
	}] `json:"volumes"`
	Partitions flexList[struct {
		Letter flexString `json:"DriveLetter"`
		Disk   flexString `json:"DiskNumber"`
	}] `json:"partitions"`
}

// parseWindowsInventory reads the JSON emitted by windowsInventoryScript.
func parseWindowsInventory(data []byte) (*windowsInventory, error) {
	// powershell.exe may prefix a BOM or banner noise; JSON starts at '{'.
	if i := bytes.IndexByte(data, '{'); i >= 0 {
		data = data[i:]
	} else {
		return nil, errors.New("windows inventory: no JSON")
	}
	var inv windowsInventory
	if err := json.Unmarshal(data, &inv); err != nil {
		return nil, fmt.Errorf("windows inventory: %w", err)
	}
	return &inv, nil
}

func (inv *windowsInventory) cpu() (CPU, error) {
	if len(inv.CPU) == 0 {
		return CPU{}, errors.New("windows inventory: no processor")
	}
	cpu := CPU{Model: strings.TrimSpace(inv.CPU[0].Name)}
	for _, p := range inv.CPU { // multi-socket boards list one entry per socket
		cpu.PhysicalCores += clampInt(uint64(p.Cores))
		cpu.LogicalCores += clampInt(uint64(p.Logical))
	}
	if cpu.LogicalCores == 0 {
		return CPU{}, errors.New("windows inventory: no logical processors")
	}
	if cpu.PhysicalCores == 0 {
		cpu.PhysicalCores = cpu.LogicalCores
	}
	return cpu, nil
}

func (inv *windowsInventory) memory() (Memory, error) {
	m := Memory{TotalBytes: uint64(inv.OS.TotalKB) * 1024, AvailableBytes: uint64(inv.OS.FreeKB) * 1024}
	if m.TotalBytes == 0 || inv.OS.TotalKB > 1<<44 {
		return Memory{}, errors.New("windows inventory: no memory size")
	}
	if m.AvailableBytes > m.TotalBytes {
		m.AvailableBytes = m.TotalBytes
	}
	return m, nil
}

// otherGPUs lists non-NVIDIA display adapters (NVIDIA ones come from
// nvidia-smi, which knows their VRAM; Win32_VideoController caps it at 4 GB).
func (inv *windowsInventory) otherGPUs() []GPU {
	var gpus []GPU
	for _, g := range inv.GPUs {
		name := strings.TrimSpace(g.Name)
		vendor := strings.ToLower(g.Vendor + " " + name)
		switch {
		case name == "", strings.Contains(vendor, "nvidia"),
			strings.Contains(vendor, "microsoft"), strings.Contains(vendor, "remote"),
			strings.Contains(vendor, "virtual"), strings.Contains(vendor, "parsec"):
			continue
		case strings.Contains(vendor, "amd") || strings.Contains(vendor, "advanced micro") || strings.Contains(vendor, "radeon"):
			gpus = append(gpus, GPU{Vendor: VendorAMD, Model: name, Driver: g.Driver})
		case strings.Contains(vendor, "intel"):
			gpus = append(gpus, GPU{Vendor: VendorIntel, Model: name, Driver: g.Driver})
		}
	}
	return gpus
}

// hasNVIDIA reports whether Windows sees an NVIDIA adapter at all.
func (inv *windowsInventory) hasNVIDIA() bool {
	for _, g := range inv.GPUs {
		if strings.Contains(strings.ToLower(g.Vendor+" "+g.Name), "nvidia") {
			return true
		}
	}
	return false
}

// MSFT_PhysicalDisk enums, which PowerShell prints as numbers or names.
var (
	winMediaType = map[string]DiskKind{"3": DiskHDD, "hdd": DiskHDD, "4": DiskSSD, "ssd": DiskSSD}
	winBusNVMe   = map[string]bool{"17": true, "nvme": true}
	winBusUSB    = map[string]bool{"7": true, "usb": true}
	// MSFT_Volume.DriveType: 2 = removable.
	winRemovable = map[string]bool{"2": true, "removable": true}
)

// driveLetter normalises a DriveLetter value: PowerShell prints [char] as
// "C" in some versions and as its code point (67) in others.
func driveLetter(v flexString) string {
	s := strings.ToUpper(strings.TrimSpace(string(v)))
	if n, err := strconv.Atoi(s); err == nil && n >= 'A' && n <= 'Z' {
		return string(rune(n))
	}
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' {
		return s
	}
	return ""
}

// diskForLetter describes the physical disk behind a drive letter.
func (inv *windowsInventory) diskForLetter(letter string) (Disk, bool) {
	letter = strings.ToUpper(letter)
	var d Disk
	found := false
	for _, v := range inv.Volumes {
		if driveLetter(v.Letter) == letter {
			d = Disk{
				Mount: letter + `:\`, Label: v.Label, Filesystem: v.FS,
				TotalBytes: uint64(v.Size), FreeBytes: uint64(v.Remaining),
				Kind: DiskUnknown, External: winRemovable[strings.ToLower(string(v.DriveType))],
			}
			found = true
			break
		}
	}
	if !found {
		return Disk{}, false
	}
	diskNum := ""
	for _, p := range inv.Partitions {
		if driveLetter(p.Letter) == letter {
			diskNum = string(p.Disk)
		}
	}
	for _, pd := range inv.Disks {
		if diskNum == "" || string(pd.DeviceID) != diskNum {
			continue
		}
		bus, media := strings.ToLower(string(pd.BusType)), strings.ToLower(string(pd.MediaType))
		d.Model = strings.TrimSpace(pd.FriendlyName)
		switch {
		case winBusNVMe[bus]:
			d.Kind = DiskNVMe
		case winMediaType[media] != "":
			d.Kind = winMediaType[media]
		}
		if winBusUSB[bus] {
			d.External = true
		}
	}
	if d.FreeBytes > d.TotalBytes {
		d.FreeBytes = d.TotalBytes
	}
	return d, true
}

func (inv *windowsInventory) disks() []Disk {
	var disks []Disk
	for _, v := range inv.Volumes {
		dt := strings.ToLower(string(v.DriveType))
		letter := driveLetter(v.Letter)
		if letter == "" || v.Size == 0 || !(dt == "3" || dt == "fixed" || winRemovable[dt]) {
			continue
		}
		if d, ok := inv.diskForLetter(letter); ok {
			disks = append(disks, d)
		}
	}
	return disks
}
