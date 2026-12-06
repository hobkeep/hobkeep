package hardware

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// parseNvidiaQuery reads
// `nvidia-smi --query-gpu=index,name,memory.total,memory.free,driver_version,compute_cap --format=csv,noheader,nounits`.
// Memory is reported in MiB.
func parseNvidiaQuery(data []byte) ([]GPU, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.TrimLeadingSpace = true
	r.FieldsPerRecord = -1
	var gpus []GPU
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("nvidia-smi: %w", err)
		}
		if len(rec) < 6 {
			return nil, fmt.Errorf("nvidia-smi: expected 6 fields, got %d", len(rec))
		}
		g := GPU{
			Vendor:     VendorNVIDIA,
			Model:      nvValue(rec[1]),
			Driver:     nvValue(rec[4]),
			ComputeCap: nvValue(rec[5]),
			Usable:     true,
		}
		g.MemoryBytes = mibToBytes(rec[2])
		g.FreeMemoryBytes = mibToBytes(rec[3])
		if g.FreeMemoryBytes > g.MemoryBytes {
			g.FreeMemoryBytes = g.MemoryBytes
		}
		if g.Model == "" {
			return nil, errors.New("nvidia-smi: GPU without a name")
		}
		gpus = append(gpus, g)
	}
	if len(gpus) == 0 {
		return nil, errors.New("nvidia-smi: no GPUs listed")
	}
	return gpus, nil
}

// nvValue maps nvidia-smi's placeholders ("[N/A]", "[Not Supported]") to "".
func nvValue(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") {
		return ""
	}
	return s
}

func mibToBytes(s string) uint64 {
	n, err := strconv.ParseUint(nvValue(s), 10, 64)
	if err != nil || n > 1<<30 { // over 1 PiB of VRAM is not a real reading
		return 0
	}
	return n << 20
}

// parseNvidiaVersion reads the CUDA version from `nvidia-smi --version`.
func parseNvidiaVersion(data []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "CUDA Version") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// versionAtLeast compares dotted numeric versions ("12.8" >= "12.0").
func versionAtLeast(v, min string) bool {
	vp, mp := strings.Split(v, "."), strings.Split(min, ".")
	for i := range mp {
		var a, b int
		if i < len(vp) {
			a, _ = strconv.Atoi(vp[i])
		}
		b, _ = strconv.Atoi(mp[i])
		if a != b {
			return a > b
		}
	}
	return true
}
