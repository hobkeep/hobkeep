package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/gguf/gguftest"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/stack"
)

// chatServer is an engine whose edge is the handler h, on the returned port.
func chatServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, string, int) {
	t.Helper()
	edgeKeyDelay = 0
	s, _, root := stackServer(t)
	if err := os.RemoveAll(root); err != nil { // PrepareHome wants to make it
		t.Fatal(err)
	}
	_, m, err := install.PrepareHome(root)
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Close()
	e := httptest.NewServer(h)
	t.Cleanup(e.Close)
	u, _ := url.Parse(e.URL)
	s.stack.status = func(context.Context, stack.Docker) ([]stack.ServiceStatus, error) {
		return []stack.ServiceStatus{{Service: stack.ServiceEdge, State: "running", Ports: "127.0.0.1:" + u.Port() + "->7000/tcp"}}, nil
	}
	front := httptest.NewServer(s.Handler())
	t.Cleanup(front.Close)
	port, _ := strconv.Atoi(u.Port())
	return front, root, port
}

func ask(t *testing.T, front *httptest.Server, body string) (int, string) {
	t.Helper()
	r, err := http.Post(front.URL+api.PathChat, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

const hi = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`

func TestChatGoesThroughTheEdgeWithItsOwnKey(t *testing.T) {
	var keys []string
	front, root, _ := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if !strings.HasPrefix(r.Host, "api.hobkeep.localhost:") {
			t.Errorf("host %s", r.Host)
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"a"},{"id":"b"}]}`)
			return
		}
		var v map[string]any
		_ = json.NewDecoder(r.Body).Decode(&v)
		if r.URL.Path != "/v1/chat/completions" || len(v) != 3 || v["stream"] != true || v["model"] != "m" {
			t.Errorf("%s %v", r.URL.Path, v)
		}
		fmt.Fprint(w, "data: {}\n\ndata: [DONE]\n\n")
	})
	r, err := http.Get(front.URL + api.PathChatModels)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if b, _ := io.ReadAll(r.Body); strings.TrimSpace(string(b)) != `[{"id":"a","can_think":false},{"id":"b","can_think":false}]` {
		t.Errorf("models: %s", b)
	}
	if code, body := ask(t, front, hi); code != 200 || body != "data: {}\n\ndata: [DONE]\n\n" {
		t.Errorf("%d %s", code, body)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] || keys[0] != stack.ReadChatKey(root) {
		t.Fatalf("keys %q", keys)
	}
	store := apikey.NewStore(home.At(root).EdgeKeys())
	recs, err := store.List()
	if err != nil || len(recs) != 1 || fmt.Sprint(recs[0].Routes) != "[chat models]" {
		t.Fatalf("%+v %v", recs, err)
	}
	// A revoked key is replaced, not used again.
	if _, err := store.Revoke(recs[0].ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := ask(t, front, hi); code != 200 || keys[2] == keys[0] {
		t.Errorf("after revoking: %d", code)
	}
}

func TestChatRefusals(t *testing.T) {
	front, _, _ := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(b), "game"):
			w.WriteHeader(503)
			fmt.Fprint(w, `{"error":{"message":"paused for game mode"}}`)
		case strings.Contains(string(b), "key"):
			w.WriteHeader(401)
		case strings.Contains(string(b), "move"):
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusTemporaryRedirect)
		default:
			t.Errorf("reached the edge: %.200s", b)
		}
	})
	msg := func(role, text string) string {
		return `{"model":"m","messages":[{"role":"` + role + `","content":"` + text + `"}]}`
	}
	for name, tc := range map[string]struct {
		body string
		code int
		say  string
	}{
		"game mode":     {msg("user", "game"), 503, "paused for game mode"},
		"key refused":   {msg("user", "key"), 502, "HTTP 401"},
		"redirect":      {msg("user", "move"), 502, "HTTP 307"},
		"no messages":   {`{"model":"m","messages":[]}`, 400, ""},
		"every model":   {strings.Replace(msg("user", "x"), `"m"`, `"*"`, 1), 400, ""},
		"system role":   {msg("system", "x"), 400, ""},
		"other options": {`{"model":"m","messages":[],"tools":[]}`, 400, ""},
		"too long":      {msg("user", strings.Repeat("x", api.MaxChatBytes)), 413, ""},
	} {
		if code, body := ask(t, front, tc.body); code != tc.code || !strings.Contains(body, tc.say) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

func TestChatStopsWhenThePageLeaves(t *testing.T) {
	stopped := make(chan struct{})
	front, _, _ := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "data: {}\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(stopped)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", front.URL+api.PathChat, strings.NewReader(hi))
	req.Header.Set("Content-Type", "application/json")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if _, err := r.Body.Read(make([]byte, 1)); err != nil {
		t.Fatal(err) // the first piece arrives before the answer ends
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the model kept going")
	}
}

func TestChatNeedsARunningStack(t *testing.T) {
	s, _, _ := stackServer(t)
	front := httptest.NewServer(s.Handler())
	defer front.Close()
	if code, body := ask(t, front, hi); code != 503 || !strings.Contains(body, "hobkeep up") {
		t.Errorf("%d %s", code, body)
	}
}

// TestChatPassesTheRealEdge checks that the edge accepts what the engine
// sends: the host, the key and its routes.
func TestChatPassesTheRealEdge(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"object":"list","data":[{"id":"m","object":"model"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer model.Close()
	var real *edge.Server
	front, root, port := chatServer(t, func(w http.ResponseWriter, r *http.Request) { real.ServeHTTP(w, r) })
	secret := func(name string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(strings.Repeat(name, 20)), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The key has to be there first: the edge reads the file when it starts.
	key, err := stack.CreateChatKey(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &edge.Config{
		ChatUpstream: model.URL, APIUpstream: model.URL, AdminUpstream: model.URL,
		KeysFile: home.At(root).EdgeKeys(), MasterKeyFile: secret("master"),
		AdminTokenFile: secret("admin"), MetricsTokenFile: secret("scrape"),
		PublicPorts: []int{port}, PauseFile: filepath.Join(t.TempDir(), "paused.json"),
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if real, err = edge.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if code, body := ask(t, front, hi); code != 200 || body != "data: [DONE]\n\n" {
		t.Errorf("%d %s", code, body)
	}
	r, err := http.Get(front.URL + api.PathChatModels)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if b, _ := io.ReadAll(r.Body); strings.TrimSpace(string(b)) != `[{"id":"m","can_think":false}]` {
		t.Errorf("models: %s", b)
	}
	if stack.ReadChatKey(root) != key {
		t.Error("the key changed")
	}
}

func TestThinkSwitch(t *testing.T) {
	var got string
	front, root, _ := chatServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"thinker"},{"id":"plain"},{"id":"gone"}]}`)
			return
		}
		var v struct {
			Kwargs json.RawMessage `json:"chat_template_kwargs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&v)
		got = string(v.Kwargs)
	})
	for name, tmpl := range map[string]string{"thinker": "{% if enable_thinking is false %}", "plain": "{{ messages }}"} {
		b := gguftest.File(map[string]string{"general.architecture": "llama", "tokenizer.chat_template": tmpl}, 64)
		if err := os.WriteFile(filepath.Join(home.At(root).Models, name+".gguf"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := http.Get(front.URL + api.PathChatModels)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var ms []api.ChatModel
	if err := json.NewDecoder(r.Body).Decode(&ms); err != nil || len(ms) != 3 || !ms[0].CanThink || ms[1].CanThink || ms[2].CanThink {
		t.Errorf("%+v %v", ms, err)
	}
	for think, want := range map[string]string{"": "", `"think":false,`: `{"enable_thinking":false}`, `"think":true,`: `{"enable_thinking":true}`} {
		if code, body := ask(t, front, "{"+think+hi[1:]); code != 200 || got != want {
			t.Errorf("%q: %d %s, sent %q", think, code, body, got)
		}
	}
}
