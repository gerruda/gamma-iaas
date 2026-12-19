package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

var managedResourceTypes = map[domain.ResourceType]bool{
	domain.ResourcePostgres:  true,
	domain.ResourceKafka:     true,
	domain.ResourceRedis:     true,
	domain.ResourceMemcached: true,
}

type orderResourceRequest struct {
	Type   domain.ResourceType `json:"type"`
	Name   string              `json:"name"`
	Params map[string]any      `json:"params,omitempty"`
}

// handleOrderResource заказывает ресурс для своего сервиса: создаёт операцию
// add_resource через workflow. Сама проверка квоты выполняется шагом check_quota
// (при превышении операция завершится error с понятным сообщением).
func (s *Server) handleOrderResource(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	svc := s.loadServiceForManage(w, r, user, ms)
	if svc == nil {
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "provisioning engine is not configured")
		return
	}
	var req orderResourceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !managedResourceTypes[req.Type] {
		writeError(w, http.StatusBadRequest, "unsupported resource type: use postgres_db, kafka_topic, redis or memcached")
		return
	}
	idem := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	op, err := s.engine.Submit(r.Context(), workflow.Request{
		IdempotencyKey: idem,
		GroupID:        svc.GroupID,
		UserID:         user.ID,
		Type:           "add_resource",
		ServiceID:      svc.ID,
		Resources:      []workflow.ResourceSpec{{Type: req.Type, Name: strings.TrimSpace(req.Name), Params: req.Params}},
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, op)
}

// handleDeleteResource удаляет ресурс своего сервиса (в рамках RBAC).
func (s *Server) handleDeleteResource(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	id := r.PathValue("id")
	res, err := s.store.GetResource(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "resource not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load resource")
		return
	}
	svc, err := s.store.GetService(res.ServiceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load service")
		return
	}
	if !s.requireManage(w, user, ms, svc) {
		return
	}
	if err := s.store.DeleteResource(id); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete resource")
		return
	}
	_ = s.store.AppendAudit(domain.AuditLog{
		ID:      newID("aud"),
		TS:      nowUTC(),
		UserID:  user.ID,
		GroupID: res.GroupID,
		Action:  "resource.delete",
		Target:  id,
		Detail:  string(res.Type) + " " + res.Name,
	})
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": "deleted"})
}
