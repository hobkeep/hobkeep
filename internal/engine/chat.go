package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/edge"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// The chat page talks to the models like any other app: through the edge,
// with a per-app key. So game mode, limits and metrics apply to it too. The
// key stays in the engine.

// maxChatMessages bounds one conversation.
const maxChatMessages = 1000

var edgePort = regexp.MustCompile(`(?:^|[ ,])127\.0\.0\.1:(\d{1,5})->`)

// chatClient calls the edge on this computer. No proxy, no redirects: the
// key and the conversation go nowhere else. No timeout either, as loading a
// model and a long answer take minutes; the caller's context ends it.
var chatClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableCompression: true, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// errChat is a failure with the status to answer.
type errChat struct {
	code int
	msg  string
}

func (e errChat) Error() string { return e.msg }

// askEdge sends one request to the edge's API host.
func (s *Server) askEdge(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	root, err := s.stack.home()
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, dockerWait)
	defer cancel()
	d, err := s.stack.docker(dctx)
	if err != nil {
		return nil, errChat{http.StatusServiceUnavailable, err.Error()}
	}
	rows, err := s.stack.status(dctx, d)
	if err != nil {
		return nil, err
	}
	port := ""
	for _, r := range rows {
		if m := edgePort.FindStringSubmatch(r.Ports); r.Service == stack.ServiceEdge && r.State == "running" && m != nil {
			port = m[1]
		}
	}
	if port == "" {
		return nil, errChat{http.StatusServiceUnavailable, "hobkeep is not running. Start it with: hobkeep up"}
	}
	key, err := s.chatKey(root)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+port+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Host = edge.SubAPI + "." + edge.DefaultDomain + ":" + port
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := chatClient.Do(req) // #nosec G704 -- always 127.0.0.1, at the port Docker reports for our own container
	if err != nil {
		return nil, errChat{http.StatusBadGateway, "hobkeep-edge does not answer"}
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, edgeError(resp)
	}
	return resp, nil
}

// edgeError passes on what the edge or the model runner said, which is
// about the request: game mode, a full context, a model that is gone.
func edgeError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var v struct {
		Error json.RawMessage `json:"error"`
	}
	var in struct {
		Message string `json:"message"`
	}
	msg := ""
	if json.Unmarshal(b, &v) == nil && json.Unmarshal(v.Error, &in) == nil {
		msg = in.Message
	} else {
		_ = json.Unmarshal(v.Error, &msg)
	}
	if msg == "" {
		msg = fmt.Sprintf("the model did not answer (HTTP %d)", resp.StatusCode)
	}
	code := resp.StatusCode
	if code < 400 || code == http.StatusUnauthorized {
		// 401 means something else to the page: that its own link ended.
		code = http.StatusBadGateway
	}
	return errChat{code, msg}
}

// chatKey returns the chat page's key, and makes it on first use.
func (s *Server) chatKey(root string) (string, error) {
	s.stack.chatKey.Lock()
	defer s.stack.chatKey.Unlock()
	if k := stack.ReadChatKey(root); k != "" {
		return k, nil
	}
	if !s.stack.busy.TryLock() {
		return "", errChat{http.StatusConflict, "hobkeep is starting or stopping; try again in a moment"}
	}
	defer s.stack.busy.Unlock()
	k, err := stack.CreateChatKey(root)
	if err != nil {
		return "", err
	}
	// The edge reads the key file every 250 ms.
	time.Sleep(edgeKeyDelay)
	return k, nil
}

var edgeKeyDelay = 600 * time.Millisecond

func chatFail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var e errChat
	if errors.As(err, &e) {
		code = e.code
	}
	writeJSON(w, code, api.ErrorResponse{Error: err.Error()})
}

func (s *Server) handleChatModels(w http.ResponseWriter, r *http.Request) {
	resp, err := s.askEdge(r.Context(), http.MethodGet, "/v1/models", nil)
	if err != nil {
		chatFail(w, err)
		return
	}
	defer resp.Body.Close()
	var v struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&v); err != nil {
		chatFail(w, errChat{http.StatusBadGateway, "the list of models could not be read"})
		return
	}
	think := s.thinkers()
	out := []api.ChatModel{}
	for _, m := range v.Data {
		out = append(out, api.ChatModel{ID: m.ID, CanThink: think[m.ID]})
	}
	writeJSON(w, http.StatusOK, out)
}

// thinkers returns the models that can be told whether to reason. What
// cannot be read counts as no: the page then leaves out the switch.
func (s *Server) thinkers() map[string]bool {
	out := map[string]bool{}
	root, err := s.stack.home()
	if err != nil {
		return out
	}
	dir, err := storage.ModelsDir(root)
	if err != nil {
		return out
	}
	ms, err := stack.ScanModels(dir)
	if err != nil {
		return out
	}
	in, err := models.LoadInstalled(root)
	if err != nil {
		return out
	}
	for _, m := range ms {
		out[m.Name] = in.CanThink(dir, m.File)
	}
	return out
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	req, err := readChat(w, r)
	if err != nil {
		chatFail(w, err)
		return
	}
	// Only these fields reach the model runner, whatever the page sent.
	up := map[string]any{"model": req.Model, "messages": req.Messages, "stream": true}
	if req.Think != nil {
		up["chat_template_kwargs"] = map[string]bool{"enable_thinking": *req.Think}
	}
	body, err := json.Marshal(up)
	if err != nil {
		chatFail(w, err)
		return
	}
	rc := http.NewResponseController(w)
	// A model may take minutes to load. The read deadline would end the
	// request too, although its body has been read.
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})
	resp, err := s.askEdge(r.Context(), http.MethodPost, "/v1/chat/completions", body)
	if err != nil {
		chatFail(w, err)
		return
	}
	defer resp.Body.Close()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	buf := make([]byte, 16<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			// Each write gets its own deadline, so a page that stopped
			// reading does not keep the model busy.
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

// readChat reads a conversation, which may be longer than other requests.
func readChat(w http.ResponseWriter, r *http.Request) (api.ChatRequest, error) {
	var req api.ChatRequest
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return req, errChat{http.StatusUnsupportedMediaType, "Content-Type must be application/json"}
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.MaxChatBytes))
	if err != nil {
		return req, errChat{http.StatusRequestEntityTooLarge, "this chat is too long; start a new one"}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, errChat{http.StatusBadRequest, "bad request body: " + err.Error()}
	}
	if err := checkChat(req); err != nil {
		return req, errChat{http.StatusBadRequest, err.Error()}
	}
	return req, nil
}

func checkChat(req api.ChatRequest) error {
	if req.Model == apikey.All || !apikey.ValidModel(req.Model) {
		return errors.New("model: not a valid model name")
	}
	if n := len(req.Messages); n == 0 || n > maxChatMessages {
		return fmt.Errorf("messages: 1 to %d", maxChatMessages)
	}
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return errors.New("messages: role must be user or assistant")
		}
	}
	return nil
}
