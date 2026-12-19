package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/etcdx"
	"gamma-iaas/internal/settings"
	"gamma-iaas/internal/store"
)

// etcdSettingView — типизированная настройка сервиса для UI/API.
type etcdSettingView struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Value       string `json:"value"`
	Default     string `json:"default"`
	Description string `json:"description"`
	Validation  string `json:"validation,omitempty"`
	IsDefault   bool   `json:"is_default"`
	Source      string `json:"source"` // "etcd" | "default"
}

// etcdBasePrefix возвращает префикс etcd для сервиса (с завершающим "/").
func etcdBasePrefix(svc domain.Service) string {
	p := svc.EtcdPrefix
	if p == "" {
		p = "/gamma/services/" + svc.Slug + "/config/"
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// loadServiceForManage достаёт сервис и проверяет право управления.
// При отказе сам пишет HTTP-ошибку и возвращает nil.
func (s *Server) loadServiceForManage(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) *domain.Service {
	id := r.PathValue("id")
	svc, err := s.store.GetService(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "service not found")
		return nil
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load service")
		return nil
	}
	if !s.requireManage(w, user, ms, svc) {
		return nil
	}
	return &svc
}

func findSettingSchema(schema []domain.SettingSchema, key string) (domain.SettingSchema, bool) {
	for _, sc := range schema {
		if sc.Key == key {
			return sc, true
		}
	}
	return domain.SettingSchema{}, false
}

func (s *Server) handleGetEtcd(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	svc := s.loadServiceForManage(w, r, user, ms)
	if svc == nil {
		return
	}
	prefix := etcdBasePrefix(*svc)
	stored, err := s.config.List(r.Context(), prefix)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load etcd keys")
		return
	}

	views := make([]etcdSettingView, 0, len(svc.SettingsSchema))
	for _, sc := range svc.SettingsSchema {
		fullKey := prefix + sc.Key
		val, ok := stored[fullKey]
		source := "etcd"
		if !ok {
			val = sc.Default
			source = "default"
		}
		views = append(views, etcdSettingView{
			Key:         sc.Key,
			Type:        string(sc.Type),
			Value:       val,
			Default:     sc.Default,
			Description: sc.Description,
			Validation:  sc.Validation,
			IsDefault:   val == sc.Default,
			Source:      source,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"prefix":   prefix,
		"settings": views,
	})
}

type putEtcdRequest struct {
	Value string `json:"value"`
}

func (s *Server) handlePutEtcd(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	svc := s.loadServiceForManage(w, r, user, ms)
	if svc == nil {
		return
	}
	key := r.PathValue("key")
	sc, ok := findSettingSchema(svc.SettingsSchema, key)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown setting key: "+key)
		return
	}
	var req putEtcdRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	normalized, err := settings.Normalize(sc, req.Value)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prefix := etcdBasePrefix(*svc)
	fullKey := prefix + key
	if err := s.config.Set(r.Context(), fullKey, normalized); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to write etcd key")
		return
	}
	_ = s.store.AppendAudit(domain.AuditLog{
		ID:      newID("aud"),
		TS:      nowUTC(),
		UserID:  user.ID,
		GroupID: svc.GroupID,
		Action:  "etcd.set",
		Target:  fullKey,
		Detail:  normalized,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"key":    key,
		"value":  normalized,
		"type":   string(sc.Type),
		"prefix": prefix,
	})
}

func (s *Server) handleDeleteEtcd(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	svc := s.loadServiceForManage(w, r, user, ms)
	if svc == nil {
		return
	}
	key := r.PathValue("key")
	if _, ok := findSettingSchema(svc.SettingsSchema, key); !ok {
		writeError(w, http.StatusBadRequest, "unknown setting key: "+key)
		return
	}
	prefix := etcdBasePrefix(*svc)
	fullKey := prefix + key
	err := s.config.Delete(r.Context(), fullKey)
	if err != nil && !errors.Is(err, etcdx.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "failed to delete etcd key")
		return
	}
	_ = s.store.AppendAudit(domain.AuditLog{
		ID:      newID("aud"),
		TS:      nowUTC(),
		UserID:  user.ID,
		GroupID: svc.GroupID,
		Action:  "etcd.delete",
		Target:  fullKey,
	})
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "status": "reset"})
}

// handleWatchEtcd — SSE-поток изменений etcd по префиксу сервиса.
func (s *Server) handleWatchEtcd(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	svc := s.loadServiceForManage(w, r, user, ms)
	if svc == nil {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	prefix := etcdBasePrefix(*svc)
	ch, err := s.config.Watch(r.Context(), prefix)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to watch etcd")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// Начальный комментарий, чтобы клиент сразу получил поток.
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			// Наружу отдаём ключ относительно префикса.
			out := ev
			out.Key = strings.TrimPrefix(ev.Key, prefix)
			data, err := json.Marshal(out)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}
