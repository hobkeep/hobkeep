package edge

import (
	"encoding/json"
	"strings"
	"testing"
)

// FuzzModelFromBody checks that whenever the edge accepts a body, a plain
// JSON decode of it sees the same model and no other key folding to it.
func FuzzModelFromBody(f *testing.F) {
	for _, s := range []string{
		`{"model":"small"}`, `{"model":"a","model":"b"}`, `{"Model":"a"}`,
		`{"model":"a"}`, `{"model":"a","fallbacks":[]}`, `[]`, `{}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		model, code, _, _ := modelFromBody(b)
		if code != 0 {
			return
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("accepted a body encoding/json rejects: %v", err)
		}
		n := 0
		for k := range m {
			if strings.EqualFold(k, "model") {
				n++
			}
			if controlField(k) {
				t.Fatalf("accepted control field %q", k)
			}
		}
		var got string
		if n != 1 || json.Unmarshal(m["model"], &got) != nil || got != model {
			t.Fatalf("edge saw %q, decoder saw %q (%d model keys)", model, got, n)
		}
	})
}
