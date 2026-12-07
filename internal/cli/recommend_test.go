package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/recommend"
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
