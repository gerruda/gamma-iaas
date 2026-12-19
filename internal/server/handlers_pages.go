package server

import (
	"errors"
	"net/http"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// CatalogGroup — группа с сервисами для страницы каталога.
type CatalogGroup struct {
	GroupView
	Services []ServiceCard
}

type catalogPageData struct {
	Title   string
	User    *domain.User
	Groups  []CatalogGroup
	IsAdmin bool
}

func (s *Server) handleCatalogPage(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	groupViews, err := s.groupViews(user, ms)
	if err != nil {
		http.Error(w, "failed to load groups", http.StatusInternalServerError)
		return
	}
	groupNames, err := s.groupNameMap()
	if err != nil {
		http.Error(w, "failed to load groups", http.StatusInternalServerError)
		return
	}
	services, err := s.store.ListServices()
	if err != nil {
		http.Error(w, "failed to load services", http.StatusInternalServerError)
		return
	}

	byGroup := make(map[string][]ServiceCard)
	for _, svc := range services {
		byGroup[svc.GroupID] = append(byGroup[svc.GroupID], s.buildServiceCard(user, ms, svc, groupNames))
	}

	groups := make([]CatalogGroup, 0, len(groupViews))
	for _, gv := range groupViews {
		groups = append(groups, CatalogGroup{GroupView: gv, Services: byGroup[gv.ID]})
	}

	u := user
	s.renderPage(w, "catalog.html", catalogPageData{
		Title:   "Каталог",
		User:    &u,
		Groups:  groups,
		IsAdmin: user.IsAdmin,
	})
}

type servicePageData struct {
	Title   string
	User    *domain.User
	Service ServiceDetail
}

func (s *Server) handleServicePage(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	id := r.PathValue("id")
	svc, err := s.store.GetService(id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "failed to load service", http.StatusInternalServerError)
		return
	}
	detail, err := s.buildServiceDetail(user, ms, svc)
	if err != nil {
		http.Error(w, "failed to load service details", http.StatusInternalServerError)
		return
	}
	u := user
	s.renderPage(w, "service.html", servicePageData{
		Title:   svc.Name,
		User:    &u,
		Service: detail,
	})
}
