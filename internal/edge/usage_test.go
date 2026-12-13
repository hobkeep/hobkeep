package edge

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/apikey"
)

func TestFindTimings(t *testing.T) {
	const real = `"timings":{"cache_n":3,"prompt_n":12,"prompt_ms":40.5,"predicted_n":16,"predicted_ms":500.0}`
	stream := `data: {"choices":[{"delta":{"content":"hi"}}]}` + "\n\n" + `data: {"choices":[],` + real + "}\n\ndata: [DONE]\n\n"
	for name, in := range map[string]string{"stream": stream, "json": `{"choices":[],` + real + `}`} {
		if got, ok := findTimings([]byte(in)); !ok || got != (timings{12, 16, 500}) {
			t.Errorf("%s: %+v %v", name, got, ok)
		}
	}
	for name, in := range map[string]string{
		"none":             `{"choices":[]}`,
		"written by model": `{"content":"\"timings\":{\"prompt_n\":9}"}`,
		"negative":         `"timings":{"prompt_n":-1}`,
		"huge":             `"timings":{"prompt_n":1e300}`,
		"cut off":          `"timings":{"prompt_n":1`,
	} {
		if got, ok := findTimings([]byte(in)); ok {
			t.Errorf("%s: %+v", name, got)
		}
	}
	var tail []byte
	for range 5000 {
		tail = keepTail(tail, []byte("abcdefg"))
	}
	tail = keepTail(tail, []byte("END"))
	if len(tail) != tailSize || !strings.HasSuffix(string(tail), "abcdefgEND") {
		t.Errorf("tail of %d bytes", len(tail))
	}
	if tail = keepTail(tail, []byte(strings.Repeat("x", 3*tailSize)+"END")); len(tail) != tailSize || !strings.HasSuffix(string(tail), "xEND") {
		t.Errorf("tail after a large write: %d bytes", len(tail))
	}
}

func TestModelMetrics(t *testing.T) {
	f := newFixture(t)
	key := f.key(apikey.CreateOptions{Label: "t", Models: []string{apikey.All}, Routes: []apikey.Route{apikey.RouteChat}})
	f.api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "made-up") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"secret answer"}}],"timings":{"prompt_n":12,"predicted_n":16,"predicted_ms":500}}`)
	})
	for _, m := range []string{"small", "small", "made-up"} {
		f.do(req{method: http.MethodPost, host: "api." + DefaultDomain, path: "/v1/chat/completions", body: `{"model":"` + m + `","messages":[]}`, hdr: auth(key)})
	}
	scrape := auth(strings.Repeat("s", 40))
	adminHost := "admin." + DefaultDomain
	w := f.do(req{host: adminHost, path: "/metrics", hdr: scrape})
	m := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("metrics: %d", w.Code)
	}
	for _, want := range []string{
		`hobkeep_model_prompt_tokens_total{model="small"} 24`, `hobkeep_model_output_tokens_total{model="small"} 32`,
		`hobkeep_model_output_seconds_total{model="small"} 1`, `hobkeep_model_request_seconds_count{model="small"} 2`,
		`hobkeep_model_first_byte_seconds_bucket{model="small",le="+Inf"} 2`, "hobkeep_model_requests_in_flight 0", "hobkeep_game_mode 0",
	} {
		if !strings.Contains(m, want+"\n") {
			t.Errorf("no %s in\n%s", want, m)
		}
	}
	if strings.Contains(m, "made-up") || strings.Contains(m, "secret") {
		t.Errorf("a client's or a model's text is in the metrics:\n%s", m)
	}
	// The scrape token reads metrics and nothing else.
	for _, r := range []req{
		{host: adminHost, path: "/api/models", hdr: scrape}, {method: http.MethodPost, host: adminHost, path: "/metrics", hdr: scrape},
		{host: "api." + DefaultDomain, path: "/v1/models", hdr: scrape},
	} {
		if w := f.do(r); w.Code != http.StatusUnauthorized {
			t.Errorf("scrape token on %s %s%s: %d", r.method, r.host, r.path, w.Code)
		}
	}
}
