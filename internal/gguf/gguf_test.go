package gguf

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
)

// builder writes GGUF files for tests.
type builder struct {
	bytes.Buffer
}

func (b *builder) u32(v uint32) *builder { _ = binary.Write(b, binary.LittleEndian, v); return b }
func (b *builder) u64(v uint64) *builder { _ = binary.Write(b, binary.LittleEndian, v); return b }
func (b *builder) str(s string) *builder { b.u64(uint64(len(s))); b.WriteString(s); return b }

type tensor struct {
	name string
	dims []uint64
	typ  uint32
	off  uint64
}

type kv struct {
	key string
	put func(*builder) // writes type and value
}

func strKV(k, v string) kv        { return kv{k, func(b *builder) { b.u32(tString).str(v) }} }
func u32KV(k string, v uint32) kv { return kv{k, func(b *builder) { b.u32(tUint32).u32(v) }} }

// file builds a GGUF v3 file with the given metadata and tensors, and
// enough zero data for them.
func file(kvs []kv, ts []tensor, data int) []byte {
	b := &builder{}
	b.WriteString("GGUF")
	b.u32(3).u64(uint64(len(ts))).u64(uint64(len(kvs)))
	for _, p := range kvs {
		b.str(p.key)
		p.put(b)
	}
	for _, t := range ts {
		b.str(t.name).u32(uint32(len(t.dims)))
		for _, d := range t.dims {
			b.u64(d)
		}
		b.u32(t.typ).u64(t.off)
	}
	if len(ts) > 0 {
		for b.Len()%32 != 0 {
			b.WriteByte(0)
		}
	}
	b.Write(make([]byte, data))
	return b.Bytes()
}

const tmpl = "{% for m in messages %}{{ m.content }}{% endfor %}"

func valid() []byte {
	return file(
		[]kv{
			strKV("general.architecture", "llama"),
			strKV("tokenizer.chat_template", tmpl),
			strKV("tokenizer.chat_template.tool_use", "tools"),
			{"tokenizer.ggml.tokens", func(b *builder) { b.u32(tArray).u32(tString).u64(3).str("a").str("b").str("c") }},
			{"tokenizer.ggml.scores", func(b *builder) { b.u32(tArray).u32(tFloat32).u64(3).u32(0).u32(0).u32(0) }},
			{"llama.context_length", func(b *builder) { b.u32(tUint64).u64(2048) }},
		},
		[]tensor{
			{"tok_embd.weight", []uint64{64, 3}, 0, 0}, // F32: 768 bytes
			{"output.weight", []uint64{32, 2}, 2, 768}, // Q4_0: 2 blocks = 36 → 64 padded
			{"norm.weight", []uint64{64}, 1, 768 + 64}, // F16: 128 bytes
		},
		768+64+128,
	)
}

func check(b []byte) (*Info, error) { return Check(bytes.NewReader(b), int64(len(b)), Limits{}) }

func TestValid(t *testing.T) {
	info, err := check(valid())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(tmpl))
	if info.Architecture != "llama" || info.Tensors != 3 || info.KV != 6 || info.DataSize != 960 ||
		info.Templates["tokenizer.chat_template"] != hex.EncodeToString(sum[:]) || len(info.Templates) != 2 {
		t.Fatalf("%+v", info)
	}
}

func TestInvalid(t *testing.T) {
	v := valid()
	for _, tc := range []struct {
		name string
		b    []byte
		want string
	}{
		{"empty", nil, "past the end"},
		{"magic", append([]byte("GGUX"), v[4:]...), "magic"},
		{"v1", func() []byte { c := bytes.Clone(v); c[4] = 1; return c }(), "version"},
		{"big endian", func() []byte { c := bytes.Clone(v); c[4], c[7] = 0, 3; return c }(), "version"},
		{"truncated header", v[:100], "past the end"},
		{"truncated data", v[:len(v)-1], "tensor data"},
		{"tensor count", func() []byte { c := bytes.Clone(v); binary.LittleEndian.PutUint64(c[8:], 1<<40); return c }(), "tensors exceeds"},
		{"kv count", func() []byte { c := bytes.Clone(v); binary.LittleEndian.PutUint64(c[16:], 1<<40); return c }(), "metadata pairs exceeds"},
		{"huge string", file([]kv{{"k", func(b *builder) { b.u32(tString).u64(1 << 62) }}}, nil, 0), "exceeds the limit"},
		{"string past end", file([]kv{{"k", func(b *builder) { b.u32(tString).u64(100) }}}, nil, 0), "past the end"},
		{"huge array", file([]kv{{"k", func(b *builder) { b.u32(tArray).u32(tUint8).u64(1 << 40) }}}, nil, 0), "exceeds the limit"},
		{"array overflow", file([]kv{{"k", func(b *builder) { b.u32(tArray).u32(tUint64).u64(1 << 23) }}}, nil, 0), "past the end"},
		{"nested array", file([]kv{{"k", func(b *builder) { b.u32(tArray).u32(tArray).u64(1).u32(tUint8).u64(0) }}}, nil, 0), "array"},
		{"unknown type", file([]kv{{"k", func(b *builder) { b.u32(99) }}}, nil, 0), "unknown value type"},
		{"duplicate key", file([]kv{strKV("a", "x"), strKV("a", "y")}, nil, 0), "duplicate"},
		{"empty key", file([]kv{strKV("", "x")}, nil, 0), "empty"},
		{"bad alignment", file([]kv{u32KV("general.alignment", 24)}, nil, 0), "power of two"},
		{"alignment type", file([]kv{strKV("general.alignment", "32")}, nil, 0), "uint32"},
		{"dims", file(nil, []tensor{{"t", []uint64{1, 1, 1, 1, 1}, 0, 0}}, 32), "dimensions"},
		{"negative dim", file(nil, []tensor{{"t", []uint64{1 << 63}, 0, 0}}, 32), "negative"},
		{"elements overflow", file(nil, []tensor{{"t", []uint64{1 << 32, 1 << 32}, 0, 0}}, 32), "too many elements"},
		{"removed type", file(nil, []tensor{{"t", []uint64{32}, 4, 0}}, 32), "unknown or removed"},
		{"unknown tensor type", file(nil, []tensor{{"t", []uint64{32}, 999, 0}}, 32), "unknown or removed"},
		{"row not a block", file(nil, []tensor{{"t", []uint64{33}, 2, 0}}, 64), "multiple of the block"},
		{"gap", file(nil, []tensor{{"t", []uint64{8}, 0, 32}}, 64), "contiguous"},
		{"overlap", file(nil, []tensor{{"a", []uint64{8}, 0, 0}, {"b", []uint64{8}, 0, 0}}, 64), "contiguous"},
		{"duplicate tensor", file(nil, []tensor{{"a", []uint64{8}, 0, 0}, {"a", []uint64{8}, 0, 32}}, 64), "duplicate"},
		{"long name", file(nil, []tensor{{strings.Repeat("n", 64), []uint64{8}, 0, 0}}, 32), "exceeds the limit"},
		{"past end", file(nil, []tensor{{"t", []uint64{1 << 20}, 0, 0}}, 32), "tensor data"},
	} {
		_, err := check(tc.b)
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestHeaderLimit(t *testing.T) {
	b := valid()
	if _, err := Check(bytes.NewReader(b), int64(len(b)), Limits{MaxKV: 10, MaxTensors: 10, MaxKeyLen: 64, MaxStringLen: 1 << 10, MaxArrayLen: 10, MaxHeaderSize: 64}); err == nil || !strings.Contains(err.Error(), "header is larger") {
		t.Fatal(err)
	}
}

// TestRealFile checks a real model when HOBKEEP_TEST_GGUF names one.
func TestRealFile(t *testing.T) {
	p := os.Getenv("HOBKEEP_TEST_GGUF")
	if p == "" {
		t.Skip("HOBKEEP_TEST_GGUF not set")
	}
	f, err := os.Open(p) // #nosec G304 -- test input path
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, _ := f.Stat()
	info, err := Check(f, fi.Size(), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", info)
}

func FuzzCheck(f *testing.F) {
	f.Add(valid())
	f.Add(file([]kv{u32KV("general.alignment", 64)}, []tensor{{"t", []uint64{256}, 12, 0}}, 144))
	f.Add([]byte("GGUF"))
	f.Fuzz(func(t *testing.T, b []byte) {
		info, err := Check(bytes.NewReader(b), int64(len(b)), Limits{MaxKV: 64, MaxTensors: 64, MaxKeyLen: 64, MaxStringLen: 1 << 12, MaxArrayLen: 1 << 12, MaxHeaderSize: 1 << 20})
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error not wrapped: %v", err)
			}
			return
		}
		if info.DataOffset < 0 || info.DataOffset > int64(len(b)) || info.DataSize < 0 || info.DataOffset+info.DataSize > int64(len(b)) {
			t.Fatalf("accepted out-of-bounds layout %+v for %d bytes", info, len(b))
		}
	})
}
