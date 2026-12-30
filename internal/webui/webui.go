// Package webui serves hobkeep's web dashboard to one browser tab of the
// person who ran hobkeep ui.
//
// It listens on 127.0.0.1 only while the command runs. Other accounts and
// programs on the machine can reach that port, and so can web pages through
// the browser, so every request needs a token. The command prints a link with
// a single-use code after the #, which browsers never send; the page trades it
// for the token, keeps that for the life of the tab and sends it in a header.
// There is no cookie, so no other site or local program can ride on it.
package webui

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/chats"
)

//go:embed static
var static embed.FS

// codeLife is how long the link works.
const codeLife = 5 * time.Minute

// allowed are the engine endpoints the page may use. Keys, downloads,
// starting and stopping stay with the command line.
var allowed = map[string]bool{
	"GET " + api.PathVersion:     true,
	"GET " + api.PathStackStatus: true,
	"GET " + api.PathModels:      true,
	"GET " + api.PathStorage:     true,
	"GET " + api.PathHardware:    true,
	"GET " + api.PathDoctor:      true,
	"GET " + api.PathEgress:      true,
	"GET " + api.PathLogs:        true,
	"GET " + api.PathGame:        true,
	"POST " + api.PathGamePause:  true,
	"POST " + api.PathGameResume: true,
	"GET " + api.PathChatModels:  true,
	"POST " + api.PathChat:       true,
}

var files = map[string]struct{ name, kind string }{
	"/":         {"index.html", "text/html; charset=utf-8"},
	"/app.js":   {"app.js", "text/javascript; charset=utf-8"},
	"/chat.js":  {"chat.js", "text/javascript; charset=utf-8"},
	"/app.css":  {"app.css", "text/css; charset=utf-8"},
	"/icon.svg": {"icon.svg", "image/svg+xml"},
}

// Handler serves the page and forwards its requests to the engine.
type Handler struct {
	host   string // the only Host header accepted
	engine http.Handler
	chats  *chats.Store
	token  string
	now    func() time.Time

	mu      sync.Mutex
	code    string // "" once used
	expires time.Time
}

// New returns a handler for the address host, such as "127.0.0.1:40123".
// Conversations are kept in store, with the rights of the person who ran
// hobkeep ui: the engine and its other users never see them.
func New(host string, engine http.Handler, store *chats.Store) *Handler {
	h := &Handler{host: host, engine: engine, chats: store, token: secret(), code: secret(), now: time.Now}
	h.expires = h.now().Add(codeLife)
	return h
}

// Link is what the person opens.
func (h *Handler) Link() string { return "http://" + h.host + "/#" + h.code }

func secret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Opener-Policy", "same-origin")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("Cache-Control", "no-store")

	// A page elsewhere whose name resolves to 127.0.0.1 sends its own name.
	if r.Host != h.host {
		fail(w, http.StatusMisdirectedRequest, "unknown host")
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+h.host {
		fail(w, http.StatusForbidden, "cross-origin request refused")
		return
	}
	if f, ok := files[r.URL.Path]; ok {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		b, err := static.ReadFile("static/" + f.name)
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		hd.Set("Content-Type", f.kind)
		_, _ = w.Write(b)
		return
	}
	if r.URL.Path == "/session" && r.Method == http.MethodPost {
		h.session(w, r)
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !same(tok, h.token) {
		fail(w, http.StatusUnauthorized, "open the link that hobkeep ui printed")
		return
	}
	if r.URL.Path == "/chats" || strings.HasPrefix(r.URL.Path, "/chats/") {
		h.serveChats(w, r)
		return
	}
	if !allowed[r.Method+" "+r.URL.Path] || r.URL.RawPath != "" {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	r.Header.Del("Authorization")
	r.Header.Del("Cookie")
	limit := int64(4 << 10)
	if r.URL.Path == api.PathChat {
		limit = api.MaxChatBytes
		// The server's read deadline would end a long answer.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	h.engine.ServeHTTP(w, r)
}

// serveChats lists, reads, saves and deletes conversations.
func (h *Handler) serveChats(w http.ResponseWriter, r *http.Request) {
	id, one := strings.CutPrefix(r.URL.Path, "/chats/")
	var v any = struct{}{}
	var err error
	switch {
	case !one && r.Method == http.MethodGet:
		v, err = h.chats.List()
	case !one && r.Method == http.MethodDelete:
		err = h.chats.DeleteAll()
	case one && r.Method == http.MethodGet:
		v, err = h.chats.Get(id)
	case one && r.Method == http.MethodPut:
		var c chats.Chat
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, chats.MaxBytes))
		dec.DisallowUnknownFields()
		if derr := dec.Decode(&c); derr != nil {
			fail(w, http.StatusBadRequest, "this chat could not be saved: "+derr.Error())
			return
		}
		err = h.chats.Put(id, c)
	case one && r.Method == http.MethodDelete:
		err = h.chats.Delete(id)
	default:
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if errors.Is(err, fs.ErrNotExist) {
		fail(w, http.StatusNotFound, "this chat no longer exists")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// session trades the code in the link for the token, once.
func (h *Handler) session(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 256))
	h.mu.Lock()
	ok := err == nil && h.code != "" && h.now().Before(h.expires) && same(string(b), h.code)
	if ok {
		h.code = ""
	}
	h.mu.Unlock()
	if !ok {
		fail(w, http.StatusUnauthorized, "this link was used already or is too old")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": h.token}) // #nosec G117 -- handing over the token is the point
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(api.ErrorResponse{Error: msg})
}
