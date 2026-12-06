package hardware

import (
	"os"
	"path/filepath"
	"testing"
)

// Probe output is untrusted input. Every parser must return an error or a
// bounded value for any bytes, and never panic.

func seed(f *testing.F, machine, file string) {
	if b, err := os.ReadFile(filepath.Join("testdata", "machines", machine, file)); err == nil {
		f.Add(b)
	}
	f.Add([]byte{})
}

func FuzzParseCPUInfo(f *testing.F) {
	seed(f, "wsl2-ryzen9600x-rtx5060ti", "root/proc/cpuinfo")
	f.Fuzz(func(t *testing.T, b []byte) {
		if c, err := parseCPUInfo(b); err == nil && (c.LogicalCores <= 0 || c.PhysicalCores > c.LogicalCores) {
			t.Fatalf("inconsistent cores: %+v", c)
		}
	})
}

func FuzzParseMemInfo(f *testing.F) {
	seed(f, "wsl2-ryzen9600x-rtx5060ti", "root/proc/meminfo")
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := parseMemInfo(b); err == nil && m.AvailableBytes > m.TotalBytes {
			t.Fatalf("available > total: %+v", m)
		}
	})
}

func FuzzParseLsblk(f *testing.F) {
	seed(f, "linux-ryzen7-rx7900xt", "lsblk.out")
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = parseLsblk(b) })
}

func FuzzParseDf(f *testing.F) {
	seed(f, "wsl2-ryzen9600x-rtx5060ti", "df.out")
	f.Fuzz(func(_ *testing.T, b []byte) {
		if e, err := parseDf(b); err == nil {
			_ = linuxDisks(e, nil, true, nil)
		}
	})
}

func FuzzParseNvidiaQuery(f *testing.F) {
	seed(f, "wsl2-ryzen9600x-rtx5060ti", "nvidia-smi-query.out")
	f.Add([]byte("0, [N/A], [Not Supported], 1, x, y\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		gpus, err := parseNvidiaQuery(b)
		if err != nil {
			return
		}
		for _, g := range gpus {
			if g.FreeMemoryBytes > g.MemoryBytes || g.Model == "" {
				t.Fatalf("bad gpu: %+v", g)
			}
		}
	})
}

func FuzzParseSysctl(f *testing.F) {
	seed(f, "macbook-air-m4", "sysctl.out")
	f.Fuzz(func(_ *testing.T, b []byte) { _, _, _ = parseSysctl(b) })
}

func FuzzParseVMStat(f *testing.F) {
	seed(f, "macbook-air-m4", "vm_stat.out")
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = parseVMStat(b) })
}

func FuzzParseSPDisplays(f *testing.F) {
	seed(f, "macbook-air-m4", "system_profiler-displays.out")
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = parseSPDisplays(b) })
}

func FuzzParseSPStorage(f *testing.F) {
	seed(f, "macbook-air-m4", "system_profiler-storage.out")
	f.Fuzz(func(t *testing.T, b []byte) {
		disks, _ := parseSPStorage(b)
		for _, d := range disks {
			if d.FreeBytes > d.TotalBytes {
				t.Fatalf("free > total: %+v", d)
			}
		}
	})
}

func FuzzParseWindowsInventory(f *testing.F) {
	seed(f, "windows11-ryzen9600x-rtx5060ti", "powershell-inventory.out")
	seed(f, "wsl2-ryzen9600x-rtx5060ti", "powershell-inventory.out")
	f.Fuzz(func(_ *testing.T, b []byte) {
		inv, err := parseWindowsInventory(b)
		if err != nil {
			return
		}
		_, _ = inv.cpu()
		_, _ = inv.memory()
		_ = inv.disks()
		_ = inv.otherGPUs()
	})
}
