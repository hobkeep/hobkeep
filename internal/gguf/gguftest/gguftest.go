// Package gguftest builds small, valid GGUF files for tests.
package gguftest

import (
	"bytes"
	"encoding/binary"
	"slices"
)

// File returns a GGUF v3 file with the given string metadata (in key
// order) and one F32 tensor of n elements.
func File(meta map[string]string, n int) []byte {
	var b bytes.Buffer
	u32 := func(v uint32) { _ = binary.Write(&b, binary.LittleEndian, v) }
	u64 := func(v uint64) { _ = binary.Write(&b, binary.LittleEndian, v) }
	str := func(s string) { u64(uint64(len(s))); b.WriteString(s) }
	b.WriteString("GGUF")
	u32(3)
	u64(1)
	u64(uint64(len(meta)))
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		str(k)
		u32(8) // string
		str(meta[k])
	}
	str("t.weight")
	u32(1)
	u64(uint64(n)) // #nosec G115 -- test sizes are small and positive
	u32(0)         // F32
	u64(0)
	for b.Len()%32 != 0 {
		b.WriteByte(0)
	}
	b.Write(make([]byte, 4*n))
	return b.Bytes()
}
