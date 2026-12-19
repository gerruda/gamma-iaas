package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
)

type aiChatRequest struct {
	GroupID string `json:"group_id"`
	Message string `json:"message"`
}

// handleAIChat — запрос к ИИ-помощнику для своей группы.
func (s *Server) handleAIChat(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	var req aiChatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if req.GroupID == "" || req.Message == "" {
		writeError(w, http.StatusBadRequest, "group_id and message are required")
		return
	}
	if !user.IsAdmin && !auth.IsMember(ms, req.GroupID) {
		writeError(w, http.StatusForbidden, "cannot use AI assistant for a foreign group")
		return
	}
	if s.aiChat == nil {
		writeError(w, http.StatusServiceUnavailable, "AI assistant is not configured")
		return
	}
	res, err := s.aiChat(r.Context(), user, ms, req.GroupID, req.Message)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
