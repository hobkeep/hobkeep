package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

func TestPrintHardwareWSL2(t *testing.T) {
	src, err := hardware.FixtureSources(filepath.Join("..", "hardware", "testdata", "machines", "wsl2-ryzen9600x-rtx5060ti"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printHardware(&out, hardware.Detect(context.Background(), src)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"linux/amd64 (wsl2)",
		"AMD Ryzen 5 9600X 6-Core Processor",
		"6 cores / 12 threads",
		"AVX2 AVX-512",
		"(Windows host: 31.1 GiB)",
		"NVIDIA GeForce RTX 5060 Ti",
		"15.9 GiB VRAM",
		"CUDA 13.0",
		"/mnt/d (D: Storage)",
		"3.6 TiB",
		"hdd, external",
		"9P bridge",
		"Note: Running inside WSL2",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestHardwareLocalJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real system tools")
	}
	out := run(t, "--socket", filepath.Join(t.TempDir(), "none.sock"), "hardware", "--json")
	if !strings.Contains(out, `"schema": 1`) {
		t.Fatalf("unexpected output:\n%s", out)
	}
}
