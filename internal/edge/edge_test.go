package edge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
)

// upstream records what reached it.
type upstream struct {
	*httptest.Server
	mu   sync.Mutex
	last *http.Request
	body []byte
	n    int
}

func newUpstream(t *testing.T, h http.HandlerFunc) *upstream {
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.last, u.body = r.Clone(context.Background()), b
		u.n++
		u.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) got() (*http.Request, []byte, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last, u.body, u.n
}

type fixture struct {
	t                      *testing.T
	srv                    *Server
	store                  *apikey.Store
	chat, api, admin, dash *upstream
	master, adminTok       string
	logs                   *syncBuffer
	url                    string // base URL of a running edge, when started
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, logs: &syncBuffer{}}
	f.master = "master-" + strings.Repeat("m", 40)
	f.adminTok = "admintok-" + strings.Repeat("a", 40)
	write := func(name, v string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	f.chat = newUpstream(t, nil)
	f.api = newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"small","object":"model"},{"id":"big","object":"model"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	f.admin = newUpstream(t, nil)
	f.dash = newUpstream(t, nil)
	keys := filepath.Join(dir, "edge", "keys.json")
	f.store = apikey.NewStore(keys)
	cfg := &Config{
		ChatUpstream:     f.chat.URL,
		APIUpstream:      f.api.URL,
		AdminUpstream:    f.admin.URL,
		DashUpstream:     f.dash.URL,
		KeysFile:         keys,
		MasterKeyFile:    write("master", f.master),
		AdminTokenFile:   write("admin", f.adminTok),
		MetricsTokenFile: write("scrape", strings.Repeat("s", 40)),
		PauseFile:        filepath.Join(dir, "paused.json"),
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, slog.New(slog.NewJSONHandler(f.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	return f
}

// start runs the edge on a real listener with key reloading.
func (f *fixture) start() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.srv.Serve(ctx, ln) }()
	f.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			f.t.Error(err)
		}
	})
	f.url = "http://" + ln.Addr().String()
}

func (f *fixture) key(o apikey.CreateOptions) string {
	f.t.Helper()
	tok, _, err := f.store.Create(o)
	if err != nil {
		f.t.Fatal(err)
	}
	f.srv.keys.reload()
	return tok.String()
}

type req struct {
	method, host, path, body string
	hdr                      map[string]string
}

func (f *fixture) do(r req) *httptest.ResponseRecorder {
	f.t.Helper()
	if r.method == "" {
		r.method = http.MethodGet
	}
	hr := httptest.NewRequest(r.method, "http://x"+r.path, strings.NewReader(r.body))
	hr.Host = r.host
	if r.body != "" {
		hr.Header.Set("Content-Type", "application/json")
	}
	for k, v := range r.hdr {
		hr.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, hr)
	return w
}

const (
	chatHost  = "chat.hobkeep.localhost:7000"
	apiHost   = "api.hobkeep.localhost:7000"
	adminHost = "admin.hobkeep.localhost:7000"
)

func chatBody(model string) string {
	return `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
}

func auth(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func TestUnknownHostIs421(t *testing.T) {
	f := newFixture(t)
	for _, h := range []string{
		"", "evil.example", "evil.example:7000", "127.0.0.1:7000", "localhost:7000",
		"[::1]:7000", "api.hobkeep.localhost:8080", "api.hobkeep.localhost.:7000",
		"api.hobkeep.localhost.evil.example", "xapi.hobkeep.localhost", "api.hobkeep.localhost:7000:7000",
	} {
		w := f.do(req{host: h, path: "/v1/models"})
		if w.Code != http.StatusMisdirectedRequest {
			t.Errorf("Host %q: got %d", h, w.Code)
		}
	}
	_, _, n := f.api.got()
	if n != 0 {
		t.Fatal("an unknown host reached the upstream")
	}
	// Host matching ignores case and accepts a missing port.
	if w := f.do(req{host: "CHAT.hobkeep.localhost", path: "/"}); w.Code != http.StatusOK {
		t.Fatalf("case-folded host: %d", w.Code)
	}
}

func TestAPIKeySwappedForMasterKey(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "cli"})
	h := auth(tok)
	h["Cookie"] = "owui=session"
	h["X-Api-Key"] = "sk-other"
	h["X-Forwarded-For"] = "6.6.6.6"
	w := f.do(req{method: "POST", host: apiHost, path: "/v1/chat/completions", body: chatBody("small"), hdr: h})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	r, body, _ := f.api.got()
	if got := r.Header.Get("Authorization"); got != "Bearer "+f.master {
		t.Fatalf("upstream auth = %q", got)
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			if strings.Contains(v, tok) || strings.Contains(v, "sk-other") || strings.Contains(v, "owui") || strings.Contains(v, "6.6.6.6") {
				t.Fatalf("client credential or spoofed header reached upstream in %s", k)
			}
		}
	}
	if string(body) != chatBody("small") {
		t.Fatalf("body altered: %s", body)
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("CORS headers passed through")
	}
	if strings.Contains(f.logs.String(), tok[len(apikey.Prefix)+13:]) || strings.Contains(f.logs.String(), f.master) {
		t.Fatal("secret in access log")
	}
}

func TestAPIAuthFailures(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "cli"})
	p, _ := apikey.Parse(tok)
	wrong := apikey.Token{ID: p.ID, Secret: strings.Repeat("Z", len(p.Secret))}.String()
	for name, h := range map[string]map[string]string{
		"none":      nil,
		"malformed": auth("sk-123"),
		"wrong":     auth(wrong),
		"basic":     {"Authorization": "Basic " + tok},
		"master":    auth(f.master),
		"admin":     auth(f.adminTok),
	} {
		w := f.do(req{method: "POST", host: apiHost, path: "/v1/chat/completions", body: chatBody("small"), hdr: h})
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
	if _, _, n := f.api.got(); n != 0 {
		t.Fatal("unauthenticated request reached upstream")
	}
}

func TestScopes(t *testing.T) {
	f := newFixture(t)
	small := f.key(apikey.CreateOptions{Label: "small-only", Models: []string{"small"}})
	embedOnly := f.key(apikey.CreateOptions{Label: "embed", Routes: []string{apikey.RouteEmbeddings}})

	post := func(tok, path, body string) int {
		return f.do(req{method: "POST", host: apiHost, path: path, body: body, hdr: auth(tok)}).Code
	}
	if c := post(small, "/v1/chat/completions", chatBody("small")); c != 200 {
		t.Fatalf("in scope: %d", c)
	}
	if c := post(small, "/v1/chat/completions", chatBody("big")); c != 403 {
		t.Fatalf("model out of scope: %d", c)
	}
	if c := post(embedOnly, "/v1/chat/completions", chatBody("small")); c != 403 {
		t.Fatalf("route out of scope: %d", c)
	}
	if c := post(embedOnly, "/v1/embeddings", `{"model":"big","input":"x"}`); c != 200 {
		t.Fatalf("embeddings: %d", c)
	}

	// The model list is filtered to the key's scope.
	w := f.do(req{host: apiHost, path: "/v1/models", hdr: map[string]string{"Authorization": "Bearer " + small, "Accept-Encoding": "gzip"}})
	var list struct{ Data []struct{ ID string } }
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 {
		t.Fatalf("models: %d %v %s", w.Code, err, w.Body)
	}
	if len(list.Data) != 1 || list.Data[0].ID != "small" {
		t.Fatalf("models not filtered: %+v", list.Data)
	}
	if c := f.do(req{host: apiHost, path: "/v1/models/big", hdr: auth(small)}).Code; c != 404 {
		t.Fatalf("model detail out of scope: %d", c)
	}

	// Unknown routes and methods are refused before auth matters.
	if c := f.do(req{host: apiHost, path: "/v1/fine_tuning/jobs", hdr: auth(small)}).Code; c != 404 {
		t.Fatalf("unknown route: %d", c)
	}
	if c := f.do(req{host: apiHost, path: "/key/generate", method: "POST", body: "{}", hdr: auth(small)}).Code; c != 404 {
		t.Fatalf("gateway admin route: %d", c)
	}
	if c := f.do(req{host: apiHost, path: "/v1/chat/completions", hdr: auth(small)}).Code; c != 405 {
		t.Fatalf("GET on POST route: %d", c)
	}
}

func TestBodyTricks(t *testing.T) {
	f := newFixture(t)
	small := f.key(apikey.CreateOptions{Label: "small-only", Models: []string{"small"}})
	cases := map[string]struct {
		body string
		ct   string
		want int
	}{
		"duplicate model":   {`{"model":"small","model":"big"}`, "", 400},
		"escaped duplicate": {`{"model":"small","model":"big"}`, "", 400},
		"case variant":      {`{"Model":"big","model":"small"}`, "", 400},
		"no model":          {`{"messages":[]}`, "", 400},
		"model not string":  {`{"model":["big"]}`, "", 400},
		"wildcard model":    {`{"model":"*"}`, "", 400},
		"fallbacks":         {`{"model":"small","fallbacks":["big"]}`, "", 400},
		"api_base":          {`{"model":"small","api_base":"http://evil.example"}`, "", 400},
		"litellm prefix":    {`{"model":"small","litellm_metadata":{}}`, "", 400},
		"array":             {`[{"model":"small"}]`, "", 400},
		"invalid json":      {`{"model":"small"`, "", 400},
		"trailing data":     {`{"model":"small"} {"model":"big"}`, "", 400},
		"form content type": {`{"model":"small"}`, "application/x-www-form-urlencoded", 415},
		"too large":         {`{"model":"small","x":"` + strings.Repeat("a", DefaultMaxBody) + `"}`, "", 413},
		"fine":              {`{"model":"small","temperature":0.2}`, "", 200},
		"json with charset": {`{"model":"small"}`, "application/json; charset=utf-8", 200},
	}
	for name, c := range cases {
		h := auth(small)
		if c.ct != "" {
			h["Content-Type"] = c.ct
		}
		w := f.do(req{method: "POST", host: apiHost, path: "/v1/chat/completions", body: c.body, hdr: h})
		if w.Code != c.want {
			t.Errorf("%s: got %d, want %d", name, w.Code, c.want)
		}
	}
}

func TestRateLimit(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	f.srv.Now = func() time.Time { return now }
	tok := f.key(apikey.CreateOptions{Label: "slow", RatePerMin: 3})
	get := func() *httptest.ResponseRecorder {
		return f.do(req{host: apiHost, path: "/v1/models", hdr: auth(tok)})
	}
	for i := range 3 {
		if c := get().Code; c != 200 {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	w := get()
	if w.Code != 429 || w.Header().Get("Retry-After") != "20" {
		t.Fatalf("over limit: %d retry-after %q", w.Code, w.Header().Get("Retry-After"))
	}
	now = now.Add(20 * time.Second)
	if c := get().Code; c != 200 {
		t.Fatalf("after refill: %d", c)
	}
}

func TestRevocationWithinOneSecond(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "leaky"})
	f.start()
	call := func() int {
		r, _ := http.NewRequest("GET", f.url+"/v1/models", nil)
		r.Host = apiHost
		r.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := call(); c != 200 {
		t.Fatalf("before revoke: %d", c)
	}
	if _, err := f.store.Revoke("leaky"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for call() != 401 {
		if time.Since(start) > time.Second {
			t.Fatal("revoked key still accepted after 1s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBrokenKeyFileFailsClosed(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	good, _ := os.ReadFile(f.store.Path)
	if err := os.WriteFile(f.store.Path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.keys.reload()
	if c := f.do(req{host: apiHost, path: "/v1/models", hdr: auth(tok)}).Code; c != 401 {
		t.Fatalf("broken file: %d", c)
	}
	if err := os.WriteFile(f.store.Path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.keys.reload()
	if c := f.do(req{host: apiHost, path: "/v1/models", hdr: auth(tok)}).Code; c != 200 {
		t.Fatalf("restored file: %d", c)
	}
}

func TestOriginPolicy(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	cases := []struct {
		name string
		r    req
		want int
	}{
		{"chat page load", req{host: chatHost, path: "/"}, 200},
		{"chat POST same origin", req{method: "POST", host: chatHost, path: "/api/chat", body: "{}", hdr: map[string]string{"Origin": "http://" + chatHost}}, 200},
		{"chat POST no origin", req{method: "POST", host: chatHost, path: "/api/chat", body: "{}"}, 403},
		{"chat POST foreign origin", req{method: "POST", host: chatHost, path: "/api/chat", body: "{}", hdr: map[string]string{"Origin": "http://evil.example"}}, 403},
		{"chat POST null origin", req{method: "POST", host: chatHost, path: "/api/chat", body: "{}", hdr: map[string]string{"Origin": "null"}}, 403},
		{"chat POST sibling origin", req{method: "POST", host: chatHost, path: "/api/chat", body: "{}", hdr: map[string]string{"Origin": "http://" + apiHost}}, 403},
		{"chat link from elsewhere", req{host: chatHost, path: "/", hdr: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 200},
		{"chat cross-site subresource", req{host: chatHost, path: "/api/v1/chats", hdr: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}}, 403},
		{"websocket foreign origin", req{host: chatHost, path: "/ws/socket.io/", hdr: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Origin": "http://evil.example"}}, 403},
		{"websocket no origin", req{host: chatHost, path: "/ws/socket.io/", hdr: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}}, 403},
		{"api from curl", req{host: apiHost, path: "/v1/models", hdr: auth(tok)}, 200},
		{"api from hostile page", req{method: "POST", host: apiHost, path: "/v1/chat/completions", body: chatBody("small"), hdr: map[string]string{"Authorization": "Bearer " + tok, "Origin": "http://evil.example"}}, 403},
		{"api cross-site", req{host: apiHost, path: "/v1/models", hdr: map[string]string{"Authorization": "Bearer " + tok, "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 403},
		{"dot segment", req{host: chatHost, path: "/static/../api"}, 400},
		{"trace", req{method: "TRACE", host: chatHost, path: "/"}, 405},
	}
	for _, c := range cases {
		if w := f.do(c.r); w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
	}
}

func TestChatKeepsHostAndStripsForwarded(t *testing.T) {
	f := newFixture(t)
	f.do(req{host: chatHost, path: "/", hdr: map[string]string{"X-Forwarded-For": "6.6.6.6", "X-Forwarded-Host": "evil.example"}})
	r, _, _ := f.chat.got()
	if r.Host != chatHost {
		t.Fatalf("Host = %q", r.Host)
	}
	if strings.Contains(r.Header.Get("X-Forwarded-For"), "6.6.6.6") || r.Header.Get("X-Forwarded-Host") == "evil.example" {
		t.Fatal("spoofed forwarding headers passed through")
	}
}

func TestAdmin(t *testing.T) {
	f := newFixture(t)
	if w := f.do(req{host: adminHost, path: "/running"}); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := f.do(req{host: adminHost, path: "/running", hdr: auth(f.adminTok + "x")}); w.Code != 401 {
		t.Fatalf("wrong token: %d", w.Code)
	}
	tok := f.key(apikey.CreateOptions{Label: "a"})
	if w := f.do(req{host: adminHost, path: "/running", hdr: auth(tok)}); w.Code != 401 {
		t.Fatalf("API key on admin: %d", w.Code)
	}
	if _, _, n := f.admin.got(); n != 0 {
		t.Fatal("unauthenticated admin request reached upstream")
	}
	if w := f.do(req{method: "POST", host: adminHost, path: "/models/unload", body: "{}", hdr: auth(f.adminTok)}); w.Code != 200 {
		t.Fatalf("admin: %d", w.Code)
	}
	r, _, _ := f.admin.got()
	if got := r.Header.Get("Authorization"); got != "Bearer "+f.master {
		t.Fatalf("admin upstream auth = %q; the admin token must be swapped for the upstream key", got)
	}

	f.do(req{host: "evil.example", path: "/"})
	w := f.do(req{host: adminHost, path: "/metrics", hdr: auth(f.adminTok)})
	m := w.Body.String()
	if w.Code != 200 || !strings.Contains(m, `hobkeep_edge_rejected_total{host="unknown",reason="unknown_host"} 1`) ||
		!strings.Contains(m, `hobkeep_edge_rejected_total{host="admin",reason="admin_auth"} 3`) {
		t.Fatalf("metrics:\n%s", m)
	}
	if strings.Contains(m, "evil") {
		t.Fatal("client-controlled value became a metric label")
	}
}

func TestAccessLogShape(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	f.do(req{host: apiHost, path: "/v1/models?token=" + tok, hdr: auth(tok)})
	var last map[string]any
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		_ = json.Unmarshal([]byte(line), &last)
	}
	p, _ := apikey.Parse(tok)
	if last["key"] != p.ID || last["host"] != "api" || last["path"] != "/v1/models" || last["status"] != float64(200) {
		t.Fatalf("log entry: %v", last)
	}
	if strings.Contains(f.logs.String(), p.Secret) {
		t.Fatal("secret (from the query string) logged")
	}
}

func TestStreamingAndUpgrade(t *testing.T) {
	f := newFixture(t)
	// Replace the chat upstream with one that streams and upgrades.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			c, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			line, _ := rw.ReadString('\n')
			_, _ = rw.WriteString("echo:" + line)
			_ = rw.Flush()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n\n", i)
			_ = http.NewResponseController(w).Flush()
		}
	}))
	defer up.Close()
	p, err := f.srv.proxy(up.URL, newTransport(), true)
	if err != nil {
		t.Fatal(err)
	}
	f.srv.chatProxy = p
	f.start()

	c, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nOrigin: http://%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", chatHost, chatHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	fmt.Fprint(c, "ping\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if got, _ := br.ReadString('\n'); got != "echo:ping\n" {
		t.Fatalf("websocket echo = %q", got)
	}

	r, _ := http.NewRequest("GET", f.url+"/events", nil)
	r.Host = chatHost
	sresp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(sresp.Body)
	sresp.Body.Close()
	if string(b) != "data: 0\n\ndata: 1\n\ndata: 2\n\n" {
		t.Fatalf("stream = %q", b)
	}
}

func TestConfigValidation(t *testing.T) {
	bad := []Config{
		{Listen: "nope"},
		{Domain: "hobkeep.example.com"},
		{PublicPorts: []int{0}},
		{ChatUpstream: "ftp://x"},
		{ChatUpstream: "http://user:pw@x"},
		{APIUpstream: "http://litellm:4000"},
		{AdminUpstream: "http://llama-swap:8080"},
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	dir := t.TempDir()
	weak := filepath.Join(dir, "weak")
	_ = os.WriteFile(weak, []byte("short\n"), 0o600)
	c := Config{AdminTokenFile: weak}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(&c, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("weak admin token accepted")
	}
}

func TestGameMode(t *testing.T) {
	f := newFixture(t)
	key := f.key(apikey.CreateOptions{Label: "t", Models: []string{apikey.All}, Routes: []apikey.Route{apikey.RouteChat}})
	call := func(host, path, key string) *httptest.ResponseRecorder {
		r := req{method: http.MethodPost, host: host + "." + DefaultDomain, path: path, body: `{"model":"small","messages":[]}`}
		if key != "" {
			r.hdr = map[string]string{"Authorization": "Bearer " + key}
		}
		if host == "chat" {
			r.hdr = map[string]string{"Origin": "http://" + r.host}
		}
		return f.do(r)
	}
	if w := call("api", "/v1/chat/completions", key); w.Code != http.StatusOK {
		t.Fatalf("before: %d %s", w.Code, w.Body)
	}
	if err := os.WriteFile(f.srv.cfg.PauseFile, []byte(`{"reason":"cs2.exe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ host, path, key string }{
		{"api", "/v1/chat/completions", key}, {"chat", "/api/chat/completions", ""},
	} {
		w := call(c.host, c.path, c.key)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "paused while a game is running") {
			t.Errorf("%s while paused: %d %s", c.host, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "cs2") {
			t.Errorf("%s names the game to its client", c.host)
		}
	}
	// Without a key, a client does not learn about the pause.
	if w := call("api", "/v1/chat/completions", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no key while paused: %d", w.Code)
	}
	// The rest of the chat app keeps working.
	if w := f.do(req{host: "chat." + DefaultDomain, path: "/"}); w.Code != http.StatusOK {
		t.Errorf("chat page while paused: %d", w.Code)
	}
	if err := os.Remove(f.srv.cfg.PauseFile); err != nil {
		t.Fatal(err)
	}
	if w := call("api", "/v1/chat/completions", key); w.Code != http.StatusOK {
		t.Errorf("after: %d", w.Code)
	}
}

func TestRetryDial(t *testing.T) {
	n := 0
	refused := errors.New("connection refused")
	flaky := func(context.Context, string, string) (net.Conn, error) {
		if n++; n < 3 {
			return nil, refused
		}
		c, _ := net.Pipe()
		return c, nil
	}
	if c, err := retryDial(flaky, time.Minute)(context.Background(), "tcp", "x:1"); err != nil || c == nil || n != 3 {
		t.Errorf("after %d tries: %v", n, err)
	}
	down := func(context.Context, string, string) (net.Conn, error) { return nil, refused }
	if _, err := retryDial(down, 0)(context.Background(), "tcp", "x:1"); !errors.Is(err, refused) {
		t.Errorf("out of patience: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := retryDial(down, time.Minute)(ctx, "tcp", "x:1"); !errors.Is(err, refused) {
		t.Errorf("client gone: %v", err)
	}
}

func TestDashboardsHost(t *testing.T) {
	f := newFixture(t)
	host := "dash." + DefaultDomain
	if w := f.do(req{host: host, path: "/login"}); w.Code != http.StatusOK {
		t.Errorf("page: %d", w.Code)
	}
	own := map[string]string{"Origin": "http://" + host}
	if w := f.do(req{method: http.MethodPost, host: host, path: "/login", body: "{}", hdr: own}); w.Code != http.StatusOK {
		t.Errorf("own origin: %d", w.Code)
	}
	for name, hdr := range map[string]map[string]string{
		"no origin": nil, "the chat app's origin": {"Origin": "http://chat." + DefaultDomain}, "another site": {"Origin": "http://evil.example"},
	} {
		if w := f.do(req{method: http.MethodPost, host: host, path: "/login", body: "{}", hdr: hdr}); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// A key file that is missing for a moment (an atomic replace seen over
// virtiofs) keeps the keys for goneGrace reloads; after that it counts.
func TestKeyFileGoneForAMoment(t *testing.T) {
	f := newFixture(t)
	tok := f.key(apikey.CreateOptions{Label: "a"})
	good, _ := os.ReadFile(f.store.Path)
	if err := os.Remove(f.store.Path); err != nil {
		t.Fatal(err)
	}
	for i := range goneGrace {
		f.srv.keys.reload()
		if c := f.do(req{host: apiHost, path: "/v1/models", hdr: auth(tok)}).Code; c != 200 {
			t.Fatalf("reload %d with the file gone: %d", i, c)
		}
	}
	if err := os.WriteFile(f.store.Path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.keys.reload()
	if err := os.Remove(f.store.Path); err != nil {
		t.Fatal(err)
	}
	for range goneGrace + 1 {
		f.srv.keys.reload()
	}
	if c := f.do(req{host: apiHost, path: "/v1/models", hdr: auth(tok)}).Code; c != 401 {
		t.Fatalf("file gone for good: %d", c)
	}
}
