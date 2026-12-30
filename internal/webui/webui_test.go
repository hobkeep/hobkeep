package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/chats"
)

const host = "127.0.0.1:40123"

type env struct {
	h    *Handler
	dir  string   // where the chats are
	seen []string // requests that reached the engine
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{dir: filepath.Join(t.TempDir(), "chats")}
	e.h = New(host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.seen = append(e.seen, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization")+r.Header.Get("Cookie"))
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	}), chats.At(e.dir))
	return e
}

func (e *env) do(method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	for i := 0; i < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			r.Host = hdr[i+1]
		} else {
			r.Header.Set(hdr[i], hdr[i+1])
		}
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *env) login(t *testing.T) string {
	t.Helper()
	_, code, _ := strings.Cut(e.h.Link(), "#")
	w := e.do("POST", "/session", code)
	var v struct{ Token string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.Token == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return "Bearer " + v.Token
}

func TestCodeWorksOnce(t *testing.T) {
	e := newEnv(t)
	_, code, _ := strings.Cut(e.h.Link(), "#")
	for _, bad := range []string{"", "x", code[:len(code)-1], code + "x"} {
		if w := e.do("POST", "/session", bad); w.Code != 401 {
			t.Errorf("code %q: %d", bad, w.Code)
		}
	}
	e.login(t)
	for _, again := range []string{code, ""} {
		if w := e.do("POST", "/session", again); w.Code != 401 {
			t.Errorf("used code %q: %d", again, w.Code)
		}
	}
	e = newEnv(t)
	e.h.now = func() time.Time { return time.Now().Add(codeLife + time.Second) }
	_, code, _ = strings.Cut(e.h.Link(), "#")
	if w := e.do("POST", "/session", code); w.Code != 401 {
		t.Errorf("old code: %d", w.Code)
	}
}

func TestOnlyTheTabReachesTheEngine(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	for name, tc := range map[string]struct {
		method, path string
		hdr          []string
		code         int
	}{
		"no token":         {"GET", "/v1/stack/status", nil, 401},
		"wrong token":      {"GET", "/v1/stack/status", []string{"Authorization", tok + "x"}, 401},
		"empty token":      {"GET", "/v1/stack/status", []string{"Authorization", "Bearer "}, 401},
		"token in query":   {"GET", "/v1/stack/status?token=" + tok[7:], nil, 401},
		"rebinding":        {"GET", "/v1/stack/status", []string{"Authorization", tok, "Host", "evil.example:40123"}, 421},
		"localhost name":   {"GET", "/", []string{"Host", "localhost:40123"}, 421},
		"another site":     {"POST", "/v1/game/pause", []string{"Authorization", tok, "Origin", "http://evil.example"}, 403},
		"another port":     {"POST", "/v1/game/pause", []string{"Authorization", tok, "Origin", "http://127.0.0.1:1"}, 403},
		"API keys":         {"GET", "/v1/keys", []string{"Authorization", tok}, 404},
		"new API key":      {"POST", "/v1/keys", []string{"Authorization", tok}, 404},
		"stop the stack":   {"POST", "/v1/stack/down", []string{"Authorization", tok}, 404},
		"move the models":  {"POST", "/v1/storage/models-dir", []string{"Authorization", tok}, 404},
		"dot segments":     {"GET", "/v1/game/../keys", []string{"Authorization", tok}, 404},
		"encoded path":     {"GET", "/v1%2Fkeys", []string{"Authorization", tok}, 404},
		"chats, no token":  {"GET", "/chats", nil, 401},
		"delete, no token": {"DELETE", "/chats", nil, 401},
		"chat, no token":   {"POST", "/v1/chat", nil, 401},
		"wrong method":     {"DELETE", "/v1/game", []string{"Authorization", tok}, 404},
	} {
		if w := e.do(tc.method, tc.path, "", tc.hdr...); w.Code != tc.code {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.code)
		}
	}
	if len(e.seen) != 0 {
		t.Fatalf("reached the engine: %q", e.seen)
	}
	if w := e.do("GET", "/v1/logs?lines=5", "", "Authorization", tok, "Cookie", "a=b", "Origin", "http://"+host); w.Code != 200 {
		t.Errorf("the tab itself: %d", w.Code)
	}
	if len(e.seen) != 1 || e.seen[0] != "GET /v1/logs?lines=5 " {
		t.Errorf("engine got %q", e.seen)
	}
}

func TestPage(t *testing.T) {
	e := newEnv(t)
	for p := range files {
		w := e.do("GET", p, "")
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Errorf("%s: %d", p, w.Code)
		}
		if c := w.Header().Get("Content-Security-Policy"); !strings.Contains(c, "default-src 'none'") || strings.Contains(c, "unsafe") {
			t.Errorf("%s: CSP %q", p, c)
		}
		// Text from containers and models must never become HTML.
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "https://", "<style", "style="} {
			if strings.Contains(w.Body.String(), bad) {
				t.Errorf("%s contains %s", p, bad)
			}
		}
	}
	if strings.Contains(e.do("GET", "/", "").Body.String(), e.h.token) {
		t.Error("the page holds the token")
	}
}

func TestChats(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	const id = "/chats/0123456789abcdef0123456789abcdef"
	body := `{"title":"<b>t</b>","model":"m","messages":[{"role":"user","content":"hi"}]}`
	for _, s := range []struct {
		method, path, body string
		code               int
		say                string
	}{
		{"GET", "/chats", "", 200, "[]"},
		{"GET", id, "", 404, "no longer exists"},
		{"PUT", id, body, 200, ""},
		{"GET", id, "", 200, `"content":"hi"`},
		{"GET", "/chats", "", 200, `"id":"0123456789abcdef0123456789abcdef"`},
		{"PUT", id, `{"title":1}`, 400, ""},
		{"PUT", id, `{"other":1}`, 400, ""},
		{"PUT", "/chats/..%2f..%2fx", body, 404, ""},
		{"PUT", "/chats", body, 405, ""},
		{"POST", id, body, 405, ""},
		{"DELETE", id, "", 200, ""},
		{"DELETE", id, "", 404, ""},
		{"PUT", id, body, 200, ""},
		{"DELETE", "/chats", "", 200, ""},
		{"GET", "/chats", "", 200, "[]"},
	} {
		if w := e.do(s.method, s.path, s.body, "Authorization", tok); w.Code != s.code || !strings.Contains(w.Body.String(), s.say) {
			t.Errorf("%s %s: %d %s", s.method, s.path, w.Code, w.Body)
		}
	}
	if len(e.seen) != 0 {
		t.Errorf("the engine saw the chats: %q", e.seen)
	}
	if _, err := os.Stat(e.dir); err != nil {
		t.Error(err)
	}
}

func TestOnlyChatMayBeLong(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	long := strings.Repeat("x", 100<<10)
	for path, code := range map[string]int{"/v1/chat": 200, "/v1/game/pause": 413} {
		if w := e.do("POST", path, long, "Authorization", tok); w.Code != code {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
