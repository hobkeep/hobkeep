package edge

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/link"
	"github.com/hobkeep/hobkeep/internal/load"
)

// Server is a configured hobkeep-edge.
type Server struct {
	cfg    *Config
	log    *slog.Logger
	keys   *keySet
	lim    *limiter
	met    *metrics
	master string
	admin  string
	scrape string            // may only read /metrics
	hosts  map[string]string // host name -> sub

	link *link.Pool // nil when the runtime is a container

	chatProxy, apiProxy, adminProxy, dashProxy *httputil.ReverseProxy

	procNet string // /proc/net; tests replace it

	// Now is the clock; tests replace it.
	Now func() time.Time
}

// New builds a server from a validated config. Secrets are read once here.
func New(cfg *Config, log *slog.Logger) (*Server, error) {
	s := &Server{cfg: cfg, log: log, lim: newLimiter(), met: newMetrics(), Now: time.Now, hosts: map[string]string{}, procNet: "/proc/net"}
	tr := newTransport()
	var err error
	runtimeTr := tr
	if cfg.LinkTokenFile != "" {
		token, err := readSecret(cfg.LinkTokenFile)
		if err != nil {
			return nil, fmt.Errorf("link token: %w", err)
		}
		if s.link, err = link.NewPool(token); err != nil {
			return nil, err
		}
		runtimeTr = newTransport()
		runtimeTr.DialContext = retryDial(s.link.Dial, dialPatience)
		// Each request takes a fresh connection, which the link checks before
		// anything is sent. A kept one may have died with the runtime's side,
		// and a request that was sent on it cannot be repeated.
		runtimeTr.DisableKeepAlives = true
	}
	if cfg.ChatUpstream != "" {
		s.hosts[SubChat+"."+cfg.Domain] = SubChat
		if s.chatProxy, err = s.proxy(cfg.ChatUpstream, tr, true); err != nil {
			return nil, err
		}
	}
	if cfg.DashUpstream != "" {
		s.hosts[SubDash+"."+cfg.Domain] = SubDash
		if s.dashProxy, err = s.proxy(cfg.DashUpstream, tr, true); err != nil {
			return nil, err
		}
	}
	if cfg.APIUpstream != "" {
		s.hosts[SubAPI+"."+cfg.Domain] = SubAPI
		if s.master, err = readSecret(cfg.MasterKeyFile); err != nil {
			return nil, fmt.Errorf("master key: %w", err)
		}
		if s.apiProxy, err = s.proxy(cfg.APIUpstream, runtimeTr, false); err != nil {
			return nil, err
		}
		s.apiProxy.ModifyResponse = s.filterModels
		s.keys = newKeySet(cfg.KeysFile, log)
	}
	if cfg.AdminUpstream != "" || cfg.AdminTokenFile != "" {
		s.hosts[SubAdmin+"."+cfg.Domain] = SubAdmin
		if s.admin, err = readSecret(cfg.AdminTokenFile); err != nil {
			return nil, fmt.Errorf("admin token: %w", err)
		}
		if cfg.MetricsTokenFile != "" {
			if s.scrape, err = readSecret(cfg.MetricsTokenFile); err != nil {
				return nil, fmt.Errorf("metrics token: %w", err)
			}
		}
		if cfg.AdminUpstream != "" {
			if s.adminProxy, err = s.proxy(cfg.AdminUpstream, runtimeTr, false); err != nil {
				return nil, err
			}
		}
	}
	if len(s.hosts) == 0 {
		return nil, errors.New("no upstreams configured")
	}
	return s, nil
}

// newTransport talks only to upstreams inside the stack. It ignores
// HTTP(S)_PROXY on purpose: a proxy variable in the container must not
// divert model traffic.
func newTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           retryDial((&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext, dialPatience),
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute, // first token after a cold model load
		ExpectContinueTimeout: time.Second,
	}
}

// dialPatience is how long a request waits for an upstream that does not
// accept connections yet.
const dialPatience = 10 * time.Second

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// retryDial tries again for up to patience. An upstream that was just
// started, such as the runtime after game mode, listens a moment later.
// Nothing of the request has been sent yet, so a retry repeats nothing.
func retryDial(dial dialFunc, patience time.Duration) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		until := time.Now().Add(patience)
		for {
			c, err := dial(ctx, network, addr)
			if err == nil || ctx.Err() != nil || !time.Now().Before(until) {
				return c, err
			}
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
}

func (s *Server) proxy(target string, tr http.RoundTripper, keepHost bool) (*httputil.ReverseProxy, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.SetXForwarded()
			if keepHost {
				// Open WebUI builds absolute URLs from Host.
				pr.Out.Host = pr.In.Host
			}
		},
		Transport:     tr,
		FlushInterval: -1, // stream tokens as they arrive
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			info(r).reason = "upstream_error"
			s.log.Warn("upstream error", "host", info(r).host, "err", err)
			writeError(w, http.StatusBadGateway, "upstream unavailable")
		},
	}, nil
}

// reqInfo collects what the access log records about a request.
type reqInfo struct {
	host   string
	key    string
	reason string
	scope  *apikey.Record // set for /v1/models filtering
}

type ctxKey struct{}

func info(r *http.Request) *reqInfo {
	if v, ok := r.Context().Value(ctxKey{}).(*reqInfo); ok {
		return v
	}
	return &reqInfo{}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := s.Now()
	in := &reqInfo{host: "unknown"}
	r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, in))
	rec := &recorder{ResponseWriter: w}
	defer func() {
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		if in.reason != "" && status >= 400 {
			s.met.reject(in.host, in.reason)
		} else {
			s.met.request(in.host, in.key, status, rec.bytes)
		}
		s.log.Info("request",
			"host", in.host,
			"method", r.Method,
			"path", logPath(r.URL.Path),
			"status", status,
			"bytes", rec.bytes,
			"dur_ms", s.Now().Sub(start).Milliseconds(),
			"key", in.key,
			"reason", in.reason,
			"remote", r.RemoteAddr,
		)
	}()

	sub, ok := s.matchHost(r.Host)
	if !ok {
		s.deny(rec, in, http.StatusMisdirectedRequest, "unknown_host", "unknown host")
		return
	}
	in.host = sub
	if s.cfg.RequireOffline {
		// Read every time: a container restart brings the route back.
		if err := checkOffline(s.procNet); err != nil {
			s.log.Error("refusing requests: the container is not offline", "err", err)
			rec.Header().Set(link.NotOfflineHeader, "1")
			s.deny(rec, in, http.StatusServiceUnavailable, "not_offline", "hobkeep-edge has a way to the internet and refuses to work until it is closed")
			return
		}
	}
	if r.Method == http.MethodConnect || r.Method == http.MethodTrace {
		s.deny(rec, in, http.StatusMethodNotAllowed, "bad_method", "method not allowed")
		return
	}
	if hasDotSegment(r.URL.Path) || !strings.HasPrefix(r.URL.Path, "/") {
		s.deny(rec, in, http.StatusBadRequest, "bad_path", "bad path")
		return
	}
	if reason := s.checkOrigin(r, sub); reason != "" {
		s.deny(rec, in, http.StatusForbidden, reason, "cross-origin request refused")
		return
	}
	switch sub {
	case SubChat:
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions") && s.paused() {
			// Open WebUI's page shows the "detail" of a failed request.
			in.reason = "game_mode"
			h := rec.Header()
			h.Set("Content-Type", "application/json")
			h.Set("Cache-Control", "no-store")
			h.Set("Retry-After", "60")
			rec.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(rec).Encode(map[string]string{"detail": pausedMessage})
			return
		}
		s.chatProxy.ServeHTTP(rec, r)
	case SubDash:
		s.dashProxy.ServeHTTP(rec, r)
	case SubAPI:
		s.serveAPI(rec, r, in)
	case SubAdmin:
		s.serveAdmin(rec, r, in)
	}
}

func (s *Server) deny(w http.ResponseWriter, in *reqInfo, code int, reason, msg string) {
	in.reason = reason
	writeError(w, code, msg)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": msg, "code": code}})
}

// matchHost maps a Host header to a served sub-host. The name must match
// exactly (no trailing dot, no IP literal) and any port must be a public
// port. Everything else is a rebinding attempt or a misconfigured client.
func (s *Server) matchHost(h string) (string, bool) {
	h = strings.ToLower(h)
	name, port := h, ""
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		if strings.Contains(h, "]") || strings.Count(h, ":") > 1 {
			return "", false
		}
		name, port = h[:i], h[i+1:]
		p, err := strconv.Atoi(port)
		if err != nil || !slices.Contains(s.cfg.PublicPorts, p) {
			return "", false
		}
	}
	sub, ok := s.hosts[name]
	return sub, ok
}

// checkOrigin applies a resource isolation policy:
//   - an Origin header, if present, must be this exact host;
//   - a state-changing or WebSocket request to the chat host must carry
//     one (browsers always send it for those);
//   - Sec-Fetch-Site: cross-site is refused, except a top-level GET
//     navigation to the chat host (a link to the UI from elsewhere).
//
// API and admin clients are usually not browsers and send neither header.
func (s *Server) checkOrigin(r *http.Request, sub string) string {
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	upgrade := isUpgrade(r)
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "http" || !strings.EqualFold(u.Host, r.Host) || u.Path != "" {
			return "bad_origin"
		}
	} else if browserApp(sub) && (!safe || upgrade) {
		return "missing_origin"
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		nav := browserApp(sub) && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.Header.Get("Sec-Fetch-Mode") == "navigate" && !upgrade
		if !nav {
			return "cross_site"
		}
	}
	return ""
}

// browserApp reports whether a host serves web pages with a login cookie.
func browserApp(sub string) bool { return sub == SubChat || sub == SubDash }

func isUpgrade(r *http.Request) bool {
	for _, v := range r.Header.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

func hasDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func logPath(p string) string {
	if len(p) > 256 {
		return p[:256] + "..."
	}
	return p
}

// bearer returns the token from "Authorization: Bearer <token>".
func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const p = "bearer "
	if len(h) > len(p) && strings.EqualFold(h[:len(p)], p) {
		return strings.TrimSpace(h[len(p):])
	}
	return ""
}

// stripClientAuth removes every credential a client could send, so
// nothing from the outside reaches an upstream.
func stripClientAuth(h http.Header) {
	for _, k := range []string{"Authorization", "Proxy-Authorization", "X-Api-Key", "Api-Key", "Cookie"} {
		h.Del(k)
	}
}

func (s *Server) serveAdmin(w http.ResponseWriter, r *http.Request, in *reqInfo) {
	if r.URL.RawPath != "" {
		s.deny(w, in, http.StatusBadRequest, "bad_path", "bad path")
		return
	}
	if s.link != nil && r.URL.Path == link.Path {
		// The link has its own proof instead of a bearer token.
		in.key = "link"
		if err := s.link.Accept(w, r); err != nil {
			in.reason = "link_refused"
			s.log.Warn("link refused", "err", err)
		}
		return
	}
	tok := bearer(r)
	scrape := r.URL.Path == "/metrics" && r.Method == http.MethodGet
	if scrape && s.scrape != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.scrape)) == 1 {
		in.key = "metrics"
		s.writeMetrics(w)
		return
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(s.admin)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hobkeep-admin"`)
		s.deny(w, in, http.StatusUnauthorized, "admin_auth", "unauthorized")
		return
	}
	in.key = "admin"
	if scrape {
		s.writeMetrics(w)
		return
	}
	if s.adminProxy == nil {
		s.deny(w, in, http.StatusNotFound, "unknown_route", "not found")
		return
	}
	stripClientAuth(r.Header)
	if s.master != "" {
		// The runtime checks the same upstream key on every route.
		r.Header.Set("Authorization", "Bearer "+s.master)
	}
	s.adminProxy.ServeHTTP(w, r)
}

func (s *Server) writeMetrics(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	s.met.write(w, s.paused())
	if s.cfg.LoadFile != "" {
		if l, ok := load.Read(s.cfg.LoadFile, s.Now()); ok {
			l.WriteMetrics(w)
		}
	}
}

// apiRoute maps an API path to a key-scope route and its one method.
func apiRoute(p string) (apikey.Route, string, string, bool) {
	switch p {
	case "/v1/chat/completions":
		return apikey.RouteChat, http.MethodPost, "", true
	case "/v1/completions":
		return apikey.RouteCompletions, http.MethodPost, "", true
	case "/v1/embeddings":
		return apikey.RouteEmbeddings, http.MethodPost, "", true
	case "/v1/models":
		return apikey.RouteModels, http.MethodGet, "", true
	}
	if id, ok := strings.CutPrefix(p, "/v1/models/"); ok && id != "" {
		return apikey.RouteModels, http.MethodGet, id, true
	}
	return "", "", "", false
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, in *reqInfo) {
	if r.URL.RawPath != "" {
		s.deny(w, in, http.StatusBadRequest, "bad_path", "bad path")
		return
	}
	route, method, modelID, ok := apiRoute(r.URL.Path)
	if !ok {
		s.deny(w, in, http.StatusNotFound, "unknown_route", "not found")
		return
	}
	if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
		w.Header().Set("Allow", method)
		s.deny(w, in, http.StatusMethodNotAllowed, "bad_method", "method not allowed")
		return
	}
	now := s.Now()
	rec, id, err := s.keys.verifier().Verify(bearer(r), now)
	in.key = id
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hobkeep", error="invalid_token"`)
		s.deny(w, in, http.StatusUnauthorized, authReason(err), "invalid API key")
		return
	}
	if !rec.AllowsRoute(route) {
		s.deny(w, in, http.StatusForbidden, "route_scope", "this key may not call "+route)
		return
	}
	if ok, wait := s.lim.allow(rec.ID, rec.RatePerMin, now); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		s.deny(w, in, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded")
		return
	}

	// After the key checks, so only a valid key learns about the pause.
	if s.paused() {
		w.Header().Set("Retry-After", "60")
		s.deny(w, in, http.StatusServiceUnavailable, "game_mode", pausedMessage)
		return
	}

	switch {
	case modelID != "":
		if !rec.AllowsModel(modelID) {
			s.deny(w, in, http.StatusNotFound, "model_scope", "not found")
			return
		}
	case method == http.MethodGet:
		if !rec.AllowsModel(apikey.All) {
			in.scope = &rec
			// Get an identity body back so the list can be filtered.
			r.Header.Del("Accept-Encoding")
		}
	default:
		model, code, reason, msg := s.checkBody(r, rec)
		if code != 0 {
			s.deny(w, in, code, reason, msg)
			return
		}
		// Get an uncompressed answer back: its end carries the timings.
		r.Header.Del("Accept-Encoding")
		aw := &answerWriter{ResponseWriter: w, now: s.Now}
		start := s.Now()
		s.met.begin()
		defer func() {
			s.met.end()
			// Not when the client left early: those times mean nothing.
			if aw.status == http.StatusOK && !aw.first.IsZero() && r.Context().Err() == nil {
				t, _ := findTimings(aw.tail)
				s.met.answer(model, aw.first.Sub(start), s.Now().Sub(start), t)
			}
		}()
		w = aw
	}

	stripClientAuth(r.Header)
	r.Header.Set("Authorization", "Bearer "+s.master)
	s.apiProxy.ServeHTTP(w, r)
}

// answerWriter times an answer and keeps its end, for the metrics. No text
// of an answer is logged or kept after the request.
type answerWriter struct {
	http.ResponseWriter
	now    func() time.Time
	status int
	first  time.Time
	tail   []byte
}

func (a *answerWriter) WriteHeader(code int) {
	if a.status == 0 && code >= 200 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *answerWriter) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.first.IsZero() && len(b) > 0 {
		a.first = a.now()
	}
	a.tail = keepTail(a.tail, b)
	return a.ResponseWriter.Write(b)
}

func (a *answerWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

const pausedMessage = "hobkeep is paused while a game is running; try again later"

// paused reports whether game mode is on. It only words the refusal: the
// runtime is stopped, so nothing could answer. The file is checked on each
// request because that always works on a bind mount and costs little.
func (s *Server) paused() bool {
	if s.cfg.PauseFile == "" {
		return false
	}
	_, err := os.Lstat(s.cfg.PauseFile)
	return err == nil
}

func authReason(err error) string {
	switch {
	case errors.Is(err, apikey.ErrRevoked):
		return "key_revoked"
	case errors.Is(err, apikey.ErrExpired):
		return "key_expired"
	case errors.Is(err, apikey.ErrMalformed):
		return "key_missing_or_malformed"
	default:
		return "key_invalid"
	}
}

// filterModels trims GET /v1/models to the key's model scope.
func (s *Server) filterModels(resp *http.Response) error {
	sanitiseAPIResponse(resp.Header)
	in := info(resp.Request)
	if in.scope == nil || resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := readLimited(resp.Body, 8<<20)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("models list: %w", err)
	}
	var data []map[string]json.RawMessage
	if err := json.Unmarshal(doc["data"], &data); err != nil {
		return fmt.Errorf("models list: %w", err)
	}
	kept := data[:0]
	for _, m := range data {
		var id string
		if json.Unmarshal(m["id"], &id) == nil && in.scope.AllowsModel(id) {
			kept = append(kept, m)
		}
	}
	if doc["data"], err = json.Marshal(kept); err != nil {
		return err
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	resp.Body = ioNopCloser(out)
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	resp.Header.Del("Content-Encoding")
	return nil
}

// sanitiseAPIResponse stops a web page from reading API responses even if
// the gateway sends permissive CORS headers.
func sanitiseAPIResponse(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "access-control-") {
			h.Del(k)
		}
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
}

// recorder captures status and size and passes Flush and Hijack through
// for streaming and WebSockets.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Flush() {
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return http.NewResponseController(r.ResponseWriter).Hijack()
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
