package server

import (
	"errors"
	"net/http"
	"sort"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// handleListOperations отдаёт операции провижининга по своим группам
// (admin — по всем). Опциональный ?group= фильтрует по группе.
func (s *Server) handleListOperations(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	groupFilter := r.URL.Query().Get("group")
	var groupIDs []string

	if groupFilter != "" {
		if !user.IsAdmin && !auth.IsMember(ms, groupFilter) {
			writeError(w, http.StatusForbidden, "operations of a foreign group are not available")
			return
		}
		groupIDs = []string{groupFilter}
	} else if user.IsAdmin {
		groups, err := s.store.ListGroups()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load groups")
			return
		}
		for _, g := range groups {
			groupIDs = append(groupIDs, g.ID)
		}
	} else {
		for _, m := range ms {
			groupIDs = append(groupIDs, m.GroupID)
		}
	}

	var ops []domain.Operation
	for _, gid := range groupIDs {
		list, err := s.store.ListOperationsByGroup(gid)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load operations")
			return
		}
		ops = append(ops, list...)
	}
	sort.SliceStable(ops, func(i, j int) bool {
		if !ops[i].CreatedAt.Equal(ops[j].CreatedAt) {
			return ops[i].CreatedAt.After(ops[j].CreatedAt)
		}
		return ops[i].ID < ops[j].ID
	})
	if ops == nil {
		ops = []domain.Operation{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"operations": ops})
}

func (s *Server) handleGetOperation(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	id := r.PathValue("id")
	op, err := s.store.GetOperation(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "operation not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load operation")
		return
	}
	if !user.IsAdmin && !auth.IsMember(ms, op.GroupID) {
		writeError(w, http.StatusForbidden, "operation belongs to a foreign group")
		return
	}
	writeJSON(w, http.StatusOK, op)
}

// handleRetryOperation перезапускает операцию в статусе error (своя группа/admin).
func (s *Server) handleRetryOperation(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	id := r.PathValue("id")
	op, err := s.store.GetOperation(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "operation not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load operation")
		return
	}
	if !user.IsAdmin && !auth.IsMember(ms, op.GroupID) {
		writeError(w, http.StatusForbidden, "operation belongs to a foreign group")
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "provisioning engine is not configured")
		return
	}
	updated, err := s.engine.Retry(r.Context(), op.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// handleReconcile запускает реконсиляцию (только admin): зависшие в provisioning
// операции помечаются error. Для демо и фонового тикера в main.
func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	if !user.IsAdmin {
		writeError(w, http.StatusForbidden, "reconcile is available for admin only")
		return
	}
	if s.engine == nil {
		writeError(w, http.StatusServiceUnavailable, "provisioning engine is not configured")
		return
	}
	results, err := s.engine.Reconcile(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}
