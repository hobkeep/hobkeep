package edge

import (
	"fmt"
	"io"
	"sort"
	"sync"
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
}

func newMetrics() *metrics {
	return &metrics{
		requests: map[[3]string]uint64{},
		rejected: map[[2]string]uint64{},
		bytesOut: map[[2]string]uint64{},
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

func (m *metrics) write(w io.Writer) {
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
