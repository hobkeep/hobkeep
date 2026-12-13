package engine

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func gameStatus(p *stack.Pause) api.GameStatus {
	if p == nil {
		return api.GameStatus{}
	}
	return api.GameStatus{Paused: true, Reason: p.Reason, Since: &p.Since}
}

func (s *Server) handleGame(w http.ResponseWriter, _ *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	p, err := stack.Paused(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, gameStatus(p))
}

func (s *Server) handleGamePause(w http.ResponseWriter, r *http.Request) {
	var req api.GamePauseRequest
	if !decodeBody(w, r, &req) {
		return
	}
	// The reason is printed in terminals and logs.
	if len(req.Reason) > api.MaxGameReason || strings.ContainsFunc(req.Reason, func(c rune) bool { return !unicode.IsPrint(c) }) {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "reason: at most 100 bytes of printable text"})
		return
	}
	s.changeGame(w, r, func(ctx context.Context, d stack.Docker, root string) (*stack.Pause, error) {
		return stack.StartPause(ctx, d, root, req.Reason)
	})
}

func (s *Server) handleGameResume(w http.ResponseWriter, r *http.Request) {
	if !decodeBody(w, r, &struct{}{}) {
		return
	}
	s.changeGame(w, r, func(ctx context.Context, d stack.Docker, root string) (*stack.Pause, error) {
		return nil, stack.EndPause(ctx, d, root)
	})
}

// changeGame runs change under the up/down lock. The change is finished
// even when the client goes away.
func (s *Server) changeGame(w http.ResponseWriter, r *http.Request, change func(context.Context, stack.Docker, string) (*stack.Pause, error)) {
	if !s.stack.busy.TryLock() {
		writeJSON(w, http.StatusConflict, api.ErrorResponse{Error: "the stack is starting or stopping"})
		return
	}
	defer s.stack.busy.Unlock()
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(3 * time.Minute))
	dctx, cancel := context.WithTimeout(r.Context(), dockerWait)
	defer cancel()
	d, err := s.stack.docker(dctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, api.ErrorResponse{Error: err.Error()})
		return
	}
	p, err := change(context.WithoutCancel(r.Context()), d, root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, gameStatus(p))
}
