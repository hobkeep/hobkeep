package engine

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/game"
	"github.com/hobkeep/hobkeep/internal/stack"
)

// writeGame answers with the state of game mode.
func writeGame(w http.ResponseWriter, root string) {
	st, err := GameStatus(root)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// GameStatus reads the state of game mode from the hobkeep directory.
func GameStatus(root string) (api.GameStatus, error) {
	games, err := game.Games(root)
	if err != nil {
		return api.GameStatus{}, err
	}
	st := api.GameStatus{Games: games}
	p, err := stack.Paused(root)
	if err != nil || p == nil {
		return st, err
	}
	st.Paused, st.Reason, st.Since, st.Auto = true, p.Reason, &p.Since, p.Auto
	return st, nil
}

func (s *Server) handleGame(w http.ResponseWriter, _ *http.Request) {
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeGame(w, root)
}

func (s *Server) handleGameList(w http.ResponseWriter, r *http.Request) {
	var req api.GameListRequest
	if !decodeBody(w, r, &req) {
		return
	}
	root, err := s.stack.home()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	change, name := game.Add, req.Add
	if req.Remove != "" {
		change, name = game.Remove, req.Remove
	}
	if req.Add != "" && req.Remove != "" {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: "add or remove, not both"})
		return
	}
	s.stack.games.Lock()
	defer s.stack.games.Unlock()
	if _, err := change(root, name); err != nil {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeGame(w, root)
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
	s.changeGame(w, r, func(ctx context.Context, d stack.Docker, root string) error {
		_, err := stack.StartPause(ctx, d, root, req.Reason, req.Auto)
		return err
	})
}

func (s *Server) handleGameResume(w http.ResponseWriter, r *http.Request) {
	if !decodeBody(w, r, &struct{}{}) {
		return
	}
	s.changeGame(w, r, stack.EndPause)
}

// changeGame runs change under the up/down lock. The change is finished
// even when the client goes away.
func (s *Server) changeGame(w http.ResponseWriter, r *http.Request, change func(context.Context, stack.Docker, string) error) {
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
	if err := change(context.WithoutCancel(r.Context()), d, root); err != nil {
		writeJSON(w, http.StatusInternalServerError, api.ErrorResponse{Error: err.Error()})
		return
	}
	writeGame(w, root)
}
