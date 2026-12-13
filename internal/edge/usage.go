package edge

import (
	"bytes"
	"encoding/json"
	"math"
)

// timings is what llama.cpp reports at the end of every answer: how many
// tokens it read and wrote, and how long that took.
type timings struct {
	PromptN     float64 `json:"prompt_n"`
	PredictedN  float64 `json:"predicted_n"`
	PredictedMS float64 `json:"predicted_ms"`
}

// tailSize is how much of the end of an answer is kept to find the timings
// in. They are a few hundred bytes in the last or second-last event.
const tailSize = 8 << 10

// keepTail appends b to tail and keeps the last tailSize bytes.
func keepTail(tail, b []byte) []byte {
	if len(b) >= tailSize {
		return append(tail[:0], b[len(b)-tailSize:]...)
	}
	if over := len(tail) + len(b) - tailSize; over > 0 {
		tail = tail[:copy(tail, tail[over:])]
	}
	return append(tail, b...)
}

// findTimings reads the numbers from the end of an answer. A model cannot
// fake them by writing the same text: inside an answer its quotes are
// escaped, so the marker does not match there.
func findTimings(tail []byte) (timings, bool) {
	marker := []byte(`"timings":`)
	i := bytes.LastIndex(tail, marker)
	if i < 0 {
		return timings{}, false
	}
	var t timings
	if err := json.NewDecoder(bytes.NewReader(tail[i+len(marker):])).Decode(&t); err != nil {
		return timings{}, false
	}
	for _, v := range []float64{t.PromptN, t.PredictedN, t.PredictedMS} {
		if v < 0 || v > 1e12 || math.IsNaN(v) {
			return timings{}, false
		}
	}
	return t, true
}
