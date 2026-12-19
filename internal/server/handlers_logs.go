package server

import (
	"errors"
	"net/http"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// handlePodLogs отдаёт логи пода (мок k8s). Доступно только для своих сервисов.
func (s *Server) handlePodLogs(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	podID := r.PathValue("id")
	pod, err := s.store.GetPod(podID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "pod not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load pod")
		return
	}
	svc, err := s.store.GetService(pod.ServiceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load service")
		return
	}
	if acc := s.policy.AccessFor(user, ms, svc); !acc.CanViewFull {
		writeError(w, http.StatusForbidden, "logs are available only for your group's services")
		return
	}

	level := r.URL.Query().Get("level")
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, perr := time.Parse(time.RFC3339, v)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid since: expected RFC3339")
			return
		}
		since = t
	}
	logs, err := s.store.ListPodLogs(podID, level, since)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load logs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pod": pod, "logs": logs})
}
