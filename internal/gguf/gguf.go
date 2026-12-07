// Package gguf checks the structure of a GGUF model file before any runtime
// loads it. The checks mirror, and are stricter than, those in llama.cpp's
// gguf.cpp: every length is bounded, every count is limited, every tensor
// must lie inside the file, and arithmetic is overflow-checked. Nothing is
// interpreted beyond what the checks need; tensor data is never read.
//
// Format: https://github.com/ggml-org/ggml/blob/master/docs/gguf.md
package gguf

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"strings"
	"unicode/utf8"
)

// Limits bound what a file may declare. The defaults fit every model in
// the catalog with room to spare.
type Limits struct {
	MaxKV         uint64 // metadata pairs
	MaxTensors    uint64
	MaxKeyLen     uint64 // bytes
	MaxStringLen  uint64 // bytes, any one string value
	MaxArrayLen   uint64 // elements, any one array
	MaxHeaderSize int64  // bytes from the start of the file to the data section
}

// DefaultLimits are used when Check is given a zero Limits.
var DefaultLimits = Limits{
	MaxKV:         1 << 16,
	MaxTensors:    1 << 20,
	MaxKeyLen:     1 << 10,
	MaxStringLen:  1 << 20,
	MaxArrayLen:   1 << 24,
	MaxHeaderSize: 512 << 20,
}

const (
	magic            = "GGUF"
	maxVersion       = 3
	defaultAlignment = 32
	maxDims          = 4
	maxNameLen       = 63 // GGML_MAX_NAME 64, including the NUL
	// Keys whose values are chat templates: the default and named ones
	// (tokenizer.chat_template.tool_use and the like).
	templateKey = "tokenizer.chat_template"
)

// Value types.
const (
	tUint8 uint32 = iota
	tInt8
	tUint16
	tInt16
	tUint32
	tInt32
	tFloat32
	tBool
	tString
	tArray
	tUint64
	tInt64
	tFloat64
)

var fixedSize = map[uint32]uint64{
	tUint8: 1, tInt8: 1, tUint16: 2, tInt16: 2, tUint32: 4, tInt32: 4,
	tFloat32: 4, tBool: 1, tUint64: 8, tInt64: 8, tFloat64: 8,
}

// ggml tensor types: elements per block and bytes per block, from
// ggml.c type_traits and ggml-common.h. Removed and unknown types are
// refused.
var tensorTypes = map[uint32]struct{ block, size uint64 }{
	0: {1, 4}, 1: {1, 2}, 2: {32, 18}, 3: {32, 20}, 6: {32, 22}, 7: {32, 24},
	8: {32, 34}, 9: {32, 36}, 10: {256, 84}, 11: {256, 110}, 12: {256, 144},
	13: {256, 176}, 14: {256, 210}, 15: {256, 292}, 16: {256, 66}, 17: {256, 74},
	18: {256, 98}, 19: {256, 50}, 20: {32, 18}, 21: {256, 110}, 22: {256, 82},
	23: {256, 136}, 24: {1, 1}, 25: {1, 2}, 26: {1, 4}, 27: {1, 8}, 28: {1, 8},
	29: {256, 56}, 30: {1, 2}, 34: {256, 54}, 35: {256, 66}, 39: {32, 17},
	40: {64, 36}, 41: {128, 18}, 42: {64, 18}, 43: {1, 1},
}

// Info is what a successful Check learned.
type Info struct {
	Version      uint32
	Tensors      uint64
	KV           uint64
	Alignment    uint64
	DataOffset   int64
	DataSize     int64
	Architecture string
	// Templates maps each chat template key to the SHA-256 of its value,
	// and TemplateText to the value itself.
	Templates    map[string]string
	TemplateText map[string]string
}

// CheckFile runs Check on the file at path.
func CheckFile(path string, lim Limits) (*Info, error) {
	f, err := os.Open(path) // #nosec G304 -- the caller's model file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, bad("%s is not a regular file", path)
	}
	return Check(f, fi.Size(), lim)
}

// ErrInvalid wraps every structural problem.
var ErrInvalid = errors.New("invalid GGUF file")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

type reader struct {
	r   *bufio.Reader
	off int64
	end int64 // file size
	max int64 // header limit
}

func (r *reader) take(n uint64) ([]byte, error) {
	if n > uint64(math.MaxInt64) || int64(n) > r.end-r.off {
		return nil, bad("read of %d bytes at offset %d runs past the end of the file", n, r.off)
	}
	if r.off+int64(n) > r.max {
		return nil, bad("header is larger than %d bytes", r.max)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r.r, b); err != nil {
		return nil, bad("read at offset %d: %v", r.off, err)
	}
	r.off += int64(n)
	return b, nil
}

func (r *reader) skip(n uint64) error {
	if n > uint64(math.MaxInt64) || int64(n) > r.end-r.off {
		return bad("skip of %d bytes at offset %d runs past the end of the file", n, r.off)
	}
	if r.off+int64(n) > r.max {
		return bad("header is larger than %d bytes", r.max)
	}
	if _, err := r.r.Discard(int(n)); err != nil {
		return bad("skip at offset %d: %v", r.off, err)
	}
	r.off += int64(n)
	return nil
}

func (r *reader) u32() (uint32, error) {
	b, err := r.take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (r *reader) u64() (uint64, error) {
	b, err := r.take(8)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b), nil
}

func (r *reader) str(limit uint64) (string, error) {
	n, err := r.u64()
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", bad("string of %d bytes at offset %d exceeds the limit of %d", n, r.off-8, limit)
	}
	b, err := r.take(n)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// skipStr skips a string value without holding it.
func (r *reader) skipStr(limit uint64) error {
	n, err := r.u64()
	if err != nil {
		return err
	}
	if n > limit {
		return bad("string of %d bytes at offset %d exceeds the limit of %d", n, r.off-8, limit)
	}
	return r.skip(n)
}

// Check reads the header of the GGUF file in src (size bytes long) and
// verifies its structure. A zero Limits means DefaultLimits.
func Check(src io.ReaderAt, size int64, lim Limits) (*Info, error) {
	if lim == (Limits{}) {
		lim = DefaultLimits
	}
	if size < 0 {
		return nil, bad("negative size")
	}
	r := &reader{r: bufio.NewReaderSize(io.NewSectionReader(src, 0, size), 1<<16), end: size, max: lim.MaxHeaderSize}
	m, err := r.take(4)
	if err != nil {
		return nil, err
	}
	if string(m) != magic {
		return nil, bad("not a GGUF file (magic %q)", m)
	}
	info := &Info{Alignment: defaultAlignment, Templates: map[string]string{}, TemplateText: map[string]string{}}
	if info.Version, err = r.u32(); err != nil {
		return nil, err
	}
	if info.Version < 2 || info.Version > maxVersion {
		return nil, bad("unsupported version %d", info.Version)
	}
	if info.Tensors, err = r.u64(); err != nil {
		return nil, err
	}
	if info.Tensors > lim.MaxTensors {
		return nil, bad("%d tensors exceeds the limit of %d", info.Tensors, lim.MaxTensors)
	}
	if info.KV, err = r.u64(); err != nil {
		return nil, err
	}
	if info.KV > lim.MaxKV {
		return nil, bad("%d metadata pairs exceeds the limit of %d", info.KV, lim.MaxKV)
	}

	seen := make(map[string]bool, min(info.KV, 4096))
	for i := uint64(0); i < info.KV; i++ {
		key, err := r.str(lim.MaxKeyLen)
		if err != nil {
			return nil, err
		}
		if key == "" || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
			return nil, bad("metadata key %d is empty or not valid text", i)
		}
		if seen[key] {
			return nil, bad("duplicate metadata key %q", key)
		}
		seen[key] = true
		typ, err := r.u32()
		if err != nil {
			return nil, err
		}
		switch {
		case key == "general.alignment":
			if typ != tUint32 {
				return nil, bad("general.alignment has type %d, want uint32", typ)
			}
			a, err := r.u32()
			if err != nil {
				return nil, err
			}
			if a == 0 || a&(a-1) != 0 || a > 1<<20 {
				return nil, bad("alignment %d is not a power of two up to 1 MiB", a)
			}
			info.Alignment = uint64(a)
		case key == "general.architecture" && typ == tString:
			if info.Architecture, err = r.str(256); err != nil {
				return nil, err
			}
		case (key == templateKey || strings.HasPrefix(key, templateKey+".")) && typ == tString:
			s, err := r.str(lim.MaxStringLen)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256([]byte(s))
			info.Templates[key] = hex.EncodeToString(sum[:])
			info.TemplateText[key] = s
		default:
			if err := r.skipValue(typ, lim, false); err != nil {
				return nil, fmt.Errorf("metadata %q: %w", key, err)
			}
		}
	}

	names := make(map[string]bool, min(info.Tensors, 4096))
	var running uint64 // expected offset of the next tensor
	for i := uint64(0); i < info.Tensors; i++ {
		name, err := r.str(maxNameLen)
		if err != nil {
			return nil, fmt.Errorf("tensor %d name: %w", i, err)
		}
		if strings.ContainsRune(name, 0) || names[name] {
			return nil, bad("tensor %d name %q is a duplicate or contains NUL", i, name)
		}
		names[name] = true
		nd, err := r.u32()
		if err != nil {
			return nil, err
		}
		if nd > maxDims {
			return nil, bad("tensor %q has %d dimensions, at most %d", name, nd, maxDims)
		}
		elems := uint64(1)
		var ne0 uint64 = 1
		for d := uint32(0); d < nd; d++ {
			n, err := r.u64()
			if err != nil {
				return nil, err
			}
			if n > math.MaxInt64 {
				return nil, bad("tensor %q dimension %d is negative", name, d)
			}
			if d == 0 {
				ne0 = n
			}
			hi, lo := bits.Mul64(elems, n)
			if hi != 0 || lo > math.MaxInt64 {
				return nil, bad("tensor %q has too many elements", name)
			}
			elems = lo
		}
		typ, err := r.u32()
		if err != nil {
			return nil, err
		}
		tt, ok := tensorTypes[typ]
		if !ok {
			return nil, bad("tensor %q has unknown or removed type %d", name, typ)
		}
		if ne0%tt.block != 0 {
			return nil, bad("tensor %q row of %d elements is not a multiple of the block size %d", name, ne0, tt.block)
		}
		hi, nbytes := bits.Mul64(elems/tt.block, tt.size)
		if hi != 0 || nbytes > math.MaxInt64 {
			return nil, bad("tensor %q is too large", name)
		}
		off, err := r.u64()
		if err != nil {
			return nil, err
		}
		if off != running {
			return nil, bad("tensor %q at offset %d, want %d (tensors must be contiguous)", name, off, running)
		}
		padded, ok := pad(nbytes, info.Alignment)
		if !ok {
			return nil, bad("tensor %q size overflows", name)
		}
		sum, carry := bits.Add64(running, padded, 0)
		if carry != 0 || sum > math.MaxInt64 {
			return nil, bad("data section size overflows")
		}
		running = sum
	}

	start, ok := pad(uint64(r.off), info.Alignment) // #nosec G115 -- r.off counts bytes read, never negative
	if !ok || start > uint64(size) {
		return nil, bad("data section starts past the end of the file")
	}
	info.DataOffset = int64(start) // #nosec G115 -- start <= size, an int64
	info.DataSize = int64(running) // #nosec G115 -- running <= MaxInt64, checked per tensor
	if info.Tensors > 0 && running > uint64(size)-start {
		return nil, bad("tensor data needs %d bytes after offset %d; the file has %d", running, start, uint64(size)-start)
	}
	if info.Tensors == 0 {
		info.DataOffset = r.off
	}
	return info, nil
}

func (r *reader) skipValue(typ uint32, lim Limits, inArray bool) error {
	if n, ok := fixedSize[typ]; ok {
		return r.skip(n)
	}
	switch typ {
	case tString:
		return r.skipStr(lim.MaxStringLen)
	case tArray:
		if inArray {
			return bad("nested arrays are not supported")
		}
		et, err := r.u32()
		if err != nil {
			return err
		}
		n, err := r.u64()
		if err != nil {
			return err
		}
		if n > lim.MaxArrayLen {
			return bad("array of %d elements exceeds the limit of %d", n, lim.MaxArrayLen)
		}
		if sz, ok := fixedSize[et]; ok {
			hi, total := bits.Mul64(n, sz)
			if hi != 0 {
				return bad("array size overflows")
			}
			return r.skip(total)
		}
		if et != tString {
			return bad("array of type %d is not supported", et)
		}
		for range n {
			if err := r.skipStr(lim.MaxStringLen); err != nil {
				return err
			}
		}
		return nil
	}
	return bad("unknown value type %d", typ)
}

// pad rounds n up to a multiple of align, a power of two.
func pad(n, align uint64) (uint64, bool) {
	s, carry := bits.Add64(n, align-1, 0)
	if carry != 0 {
		return 0, false
	}
	return s &^ (align - 1), true
}
