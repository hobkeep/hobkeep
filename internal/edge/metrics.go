package edge

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
)

// metrics are counters in Prometheus text format. Label values are limited
// to hobkeep's own vocabularies (host names, key ids, status classes,
// reasons), so no escaping beyond the format's basics is needed and no
// client-controlled string becomes a label.
type metrics struct {
	mu       sync.Mutex
	requests map[[3]string]uint64 // host, key, code class
	rejected map[[2]string]uint64 // host, reason
	bytesOut map[[2]string]uint64 // host, key
	models   map[string]*modelStats
	inFlight int
}

// modelStats are the numbers of one model. A model gets its own only after
// it answered a request, so a client cannot create series with made-up
// names.
type modelStats struct {
	firstByte, total  histogram
	promptTokens      float64
	predictedTokens   float64
	predictingSeconds float64
}

// maxModels caps the number of model series. Later ones count as "other".
const maxModels = 64

// buckets are seconds: from a short answer on a GPU to a long one on a CPU.
var buckets = []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}

type histogram struct {
	counts [13]uint64 // one per bucket, then +Inf
	sum    float64
}

func (h *histogram) observe(v float64) {
	i := sort.SearchFloat64s(buckets, v)
	h.counts[i]++
	h.sum += v
}

func (h *histogram) write(w io.Writer, name, model string) {
	var n uint64
	for i, b := range buckets {
		n += h.counts[i]
		fmt.Fprintf(w, "%s_bucket{model=%q,le=\"%g\"} %d\n", name, model, b, n)
	}
	n += h.counts[len(buckets)]
	fmt.Fprintf(w, "%s_bucket{model=%q,le=\"+Inf\"} %d\n", name, model, n)
	fmt.Fprintf(w, "%s_sum{model=%q} %g\n%s_count{model=%q} %d\n", name, model, h.sum, name, model, n)
}

// begin and end count model requests that are being answered.
func (m *metrics) begin() { m.mu.Lock(); m.inFlight++; m.mu.Unlock() }
func (m *metrics) end()   { m.mu.Lock(); m.inFlight--; m.mu.Unlock() }

// answer records a model's successful answer.
func (m *metrics) answer(model string, firstByte, total time.Duration, t timings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.models[model]
	if st == nil {
		if len(m.models) >= maxModels {
			model = "other"
		}
		if st = m.models[model]; st == nil {
			st = &modelStats{}
			m.models[model] = st
		}
	}
	st.firstByte.observe(firstByte.Seconds())
	st.total.observe(total.Seconds())
	st.promptTokens += t.PromptN
	st.predictedTokens += t.PredictedN
	st.predictingSeconds += t.PredictedMS / 1000
}

func newMetrics() *metrics {
	return &metrics{
		requests: map[[3]string]uint64{},
		rejected: map[[2]string]uint64{},
		bytesOut: map[[2]string]uint64{},
		models:   map[string]*modelStats{},
	}
}

func (m *metrics) request(host, key string, status int, n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[[3]string{host, key, fmt.Sprintf("%dxx", status/100)}]++
	if n > 0 {
		m.bytesOut[[2]string{host, key}] += uint64(n)
	}
}

func (m *metrics) reject(host, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rejected[[2]string{host, reason}]++
}

func (m *metrics) write(w io.Writer, paused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprintln(w, "# HELP hobkeep_edge_requests_total Requests proxied or answered by hobkeep-edge.")
	fmt.Fprintln(w, "# TYPE hobkeep_edge_requests_total counter")
	for _, k := range sortedKeys3(m.requests) {
		fmt.Fprintf(w, "hobkeep_edge_requests_total{host=%q,key=%q,code=%q} %d\n", k[0], k[1], k[2], m.requests[k])
	}
	fmt.Fprintln(w, "# HELP hobkeep_edge_response_bytes_total Response body bytes sent to clients.")
	fmt.Fprintln(w, "# TYPE hobkeep_edge_response_bytes_total counter")
	for _, k := range sortedKeys2(m.bytesOut) {
		fmt.Fprintf(w, "hobkeep_edge_response_bytes_total{host=%q,key=%q} %d\n", k[0], k[1], m.bytesOut[k])
	}
	fmt.Fprintln(w, "# HELP hobkeep_edge_rejected_total Requests refused by hobkeep-edge, by reason.")
	fmt.Fprintln(w, "# TYPE hobkeep_edge_rejected_total counter")
	for _, k := range sortedKeys2(m.rejected) {
		fmt.Fprintf(w, "hobkeep_edge_rejected_total{host=%q,reason=%q} %d\n", k[0], k[1], m.rejected[k])
	}
	head := func(name, kind, help string) { fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind) }
	head("hobkeep_model_requests_in_flight", "gauge", "Model requests being answered now.")
	fmt.Fprintf(w, "hobkeep_model_requests_in_flight %d\n", m.inFlight)
	head("hobkeep_game_mode", "gauge", "1 while game mode is on.")
	on := 0
	if paused {
		on = 1
	}
	fmt.Fprintf(w, "hobkeep_game_mode %d\n", on)
	names := make([]string, 0, len(m.models))
	for n := range m.models {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, h := range []struct {
		name, help string
		of         func(*modelStats) *histogram
	}{
		{"hobkeep_model_first_byte_seconds", "Time until an answer starts, loading the model included.", func(s *modelStats) *histogram { return &s.firstByte }},
		{"hobkeep_model_request_seconds", "Time until an answer is complete.", func(s *modelStats) *histogram { return &s.total }},
	} {
		head(h.name, "histogram", h.help)
		for _, n := range names {
			h.of(m.models[n]).write(w, h.name, n)
		}
	}
	for _, c := range []struct {
		name, help string
		of         func(*modelStats) float64
	}{
		{"hobkeep_model_prompt_tokens_total", "Prompt tokens processed (cached ones are not counted).", func(s *modelStats) float64 { return s.promptTokens }},
		{"hobkeep_model_output_tokens_total", "Tokens written by the model.", func(s *modelStats) float64 { return s.predictedTokens }},
		{"hobkeep_model_output_seconds_total", "Time the model spent writing tokens.", func(s *modelStats) float64 { return s.predictingSeconds }},
	} {
		head(c.name, "counter", c.help)
		for _, n := range names {
			fmt.Fprintf(w, "%s{model=%q} %g\n", c.name, n, c.of(m.models[n]))
		}
	}
}

func sortedKeys3(m map[[3]string]uint64) [][3]string {
	out := make([][3]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		if a[1] != b[1] {
			return a[1] < b[1]
		}
		return a[2] < b[2]
	})
	return out
}

func sortedKeys2(m map[[2]string]uint64) [][2]string {
	out := make([][2]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}
