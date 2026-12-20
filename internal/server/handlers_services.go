package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,48}[a-z0-9]$`)

const (
	// Лимиты пользовательских полей сервиса (гигиена ввода; имя сервиса
	// попадает в groupContext ИИ-помощника).
	maxServiceNameLen        = 120
	maxServiceDescriptionLen = 2000
	maxServiceURLLen         = 512
)

func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	groupFilter := r.URL.Query().Get("group")

	groupNames, err := s.groupNameMap()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load groups")
		return
	}
	services, err := s.store.ListServices()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load services")
		return
	}
	cards := make([]ServiceCard, 0, len(services))
	for _, svc := range services {
		if groupFilter != "" && svc.GroupID != groupFilter {
			continue
		}
		cards = append(cards, s.buildServiceCard(user, ms, svc, groupNames))
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": cards})
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	id := r.PathValue("id")
	svc, err := s.store.GetService(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "service not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load service")
		return
	}
	detail, err := s.buildServiceDetail(user, ms, svc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load service details")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

type createServiceRequest struct {
	GroupID     string   `json:"group_id"`
	Name        string   `json:"name"`
	Slug        string   `json:"slug"`
	Description string   `json:"description"`
	DocsURL     string   `json:"docs_url"`
	GrafanaURL  string   `json:"grafana_url"`
	RepoURL     string   `json:"repo_url"`
	ProtoFiles  []string `json:"proto_files"`
}

func (s *Server) handleCreateService(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	var req createServiceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Slug = strings.TrimSpace(req.Slug)
	if req.Name == "" || req.Slug == "" || req.GroupID == "" {
		writeError(w, http.StatusBadRequest, "group_id, name and slug are required")
		return
	}
	if utf8.RuneCountInString(req.Name) > maxServiceNameLen {
		writeError(w, http.StatusBadRequest, "name is too long")
		return
	}
	if utf8.RuneCountInString(req.Description) > maxServiceDescriptionLen {
		writeError(w, http.StatusBadRequest, "description is too long")
		return
	}
	if len(req.DocsURL) > maxServiceURLLen || len(req.GrafanaURL) > maxServiceURLLen || len(req.RepoURL) > maxServiceURLLen {
		writeError(w, http.StatusBadRequest, "url is too long")
		return
	}
	if !slugRe.MatchString(req.Slug) {
		writeError(w, http.StatusBadRequest, "slug must match ^[a-z0-9][a-z0-9-]{1,48}[a-z0-9]$")
		return
	}
	if _, err := s.store.GetGroup(req.GroupID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "group not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load group")
		return
	}
	if !user.IsAdmin && !auth.IsMember(ms, req.GroupID) {
		writeError(w, http.StatusForbidden, "cannot create service in a foreign group")
		return
	}

	all, err := s.store.ListServices()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to check slug uniqueness")
		return
	}
	for _, x := range all {
		if x.Slug == req.Slug {
			writeError(w, http.StatusConflict, "slug already exists")
			return
		}
	}

	now := time.Now()
	svc := domain.Service{
		ID:             newID("svc"),
		GroupID:        req.GroupID,
		Name:           req.Name,
		Slug:           req.Slug,
		Description:    req.Description,
		RepoURL:        req.RepoURL,
		DocsURL:        req.DocsURL,
		GrafanaURL:     req.GrafanaURL,
		EtcdPrefix:     "/gamma/services/" + req.Slug + "/config/",
		Status:         domain.ServicePending,
		ProtoFiles:     req.ProtoFiles,
		SettingsSchema: defaultSettingsSchema(),
		CreatedAt:      now,
	}
	created, err := s.store.CreateService(svc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create service")
		return
	}
	_ = s.store.AppendAudit(domain.AuditLog{
		ID:      newID("aud"),
		TS:      now,
		UserID:  user.ID,
		GroupID: req.GroupID,
		Action:  "service.create",
		Target:  created.ID,
		Detail:  created.Name,
	})

	detail, err := s.buildServiceDetail(user, ms, created)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build response")
		return
	}
	writeJSON(w, http.StatusCreated, detail)
}

// defaultSettingsSchema — типизированные настройки по умолчанию для сервиса,
// созданного вручную (у seed/AI-сервисов схема задаётся отдельно).
func defaultSettingsSchema() []domain.SettingSchema {
	return []domain.SettingSchema{
		{Key: "log.level", Type: domain.SettingString, Default: "info", Description: "Уровень логирования", Validation: "oneof:debug,info,warn,error"},
		{Key: "http.port", Type: domain.SettingInt, Default: "8080", Description: "Порт HTTP-сервера", Validation: "range:1024..65535"},
		{Key: "http.timeout", Type: domain.SettingDuration, Default: "30s", Description: "Таймаут обработки HTTP-запроса", Validation: "duration"},
		{Key: "cache.max_size", Type: domain.SettingSize, Default: "128Mi", Description: "Максимальный размер кэша", Validation: "size"},
	}
}
