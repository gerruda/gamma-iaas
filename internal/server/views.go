package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	protoexamples "gamma-iaas/proto-examples"
)

// AccessView — права текущего пользователя на сервис (для API/UI).
type AccessView struct {
	CanViewBasic bool `json:"can_view_basic"`
	CanViewFull  bool `json:"can_view_full"`
	CanManage    bool `json:"can_manage"`
}

// GroupView — группа с признаками членства/управления для текущего пользователя.
type GroupView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsMember  bool   `json:"is_member"`
	CanManage bool   `json:"can_manage"`
}

// ServiceCard — базовая карточка сервиса (доступна всем авторизованным).
type ServiceCard struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Slug        string     `json:"slug"`
	GroupID     string     `json:"group_id"`
	GroupName   string     `json:"group_name"`
	Description string     `json:"description"`
	Status      string     `json:"status"`
	DocsURL     string     `json:"docs_url,omitempty"`
	GrafanaURL  string     `json:"grafana_url,omitempty"`
	ProtoFiles  []string   `json:"proto_files,omitempty"`
	IsOwn       bool       `json:"is_own"`
	Access      AccessView `json:"access"`
}

// ResourceView — ресурс для отображения.
type ResourceView struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Params string `json:"params,omitempty"`
}

// PodView — под для отображения.
type PodView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
	Image     string `json:"image"`
	Restarts  int    `json:"restarts"`
}

// ProtoContract — proto-контракт сервиса (путь + содержимое файла).
type ProtoContract struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ServiceDetail — полная карточка (для своих) либо усечённая (для чужих).
type ServiceDetail struct {
	ServiceCard
	RepoURL        string                 `json:"repo_url,omitempty"`
	EtcdPrefix     string                 `json:"etcd_prefix,omitempty"`
	SettingsSchema []domain.SettingSchema `json:"settings_schema,omitempty"`
	ProtoContracts []ProtoContract        `json:"proto_contracts,omitempty"`
	Resources      []ResourceView         `json:"resources,omitempty"`
	Pods           []PodView              `json:"pods,omitempty"`
}

// loadProtoContracts читает встроенные .proto-файлы, на которые ссылается карточка.
func loadProtoContracts(files []string) []ProtoContract {
	if len(files) == 0 {
		return nil
	}
	out := make([]ProtoContract, 0, len(files))
	for _, f := range files {
		pc := ProtoContract{Path: f}
		// В seed пути вида proto-examples/billing/x.proto, во встроенной ФС — billing/x.proto.
		embedded := strings.TrimPrefix(f, "proto-examples/")
		if data, err := fs.ReadFile(protoexamples.FS, embedded); err == nil {
			pc.Content = string(data)
		} else {
			pc.Content = "// контракт не найден во встроенной ФС: " + f
		}
		out = append(out, pc)
	}
	return out
}

func (s *Server) groupNameMap() (map[string]string, error) {
	groups, err := s.store.ListGroups()
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, len(groups))
	for _, g := range groups {
		m[g.ID] = g.Name
	}
	return m, nil
}

func (s *Server) groupViews(user domain.User, ms []domain.Membership) ([]GroupView, error) {
	groups, err := s.store.ListGroups()
	if err != nil {
		return nil, err
	}
	out := make([]GroupView, 0, len(groups))
	for _, g := range groups {
		member := auth.IsMember(ms, g.ID)
		out = append(out, GroupView{
			ID:        g.ID,
			Name:      g.Name,
			Slug:      g.Slug,
			IsMember:  member,
			CanManage: user.IsAdmin || member,
		})
	}
	return out, nil
}

func (s *Server) buildServiceCard(user domain.User, ms []domain.Membership, svc domain.Service, groupNames map[string]string) ServiceCard {
	acc := s.policy.AccessFor(user, ms, svc)
	return ServiceCard{
		ID:          svc.ID,
		Name:        svc.Name,
		Slug:        svc.Slug,
		GroupID:     svc.GroupID,
		GroupName:   groupNames[svc.GroupID],
		Description: svc.Description,
		Status:      string(svc.Status),
		DocsURL:     svc.DocsURL,
		GrafanaURL:  svc.GrafanaURL,
		ProtoFiles:  svc.ProtoFiles,
		IsOwn:       acc.CanManage,
		Access: AccessView{
			CanViewBasic: acc.CanViewBasic,
			CanViewFull:  acc.CanViewFull,
			CanManage:    acc.CanManage,
		},
	}
}

func (s *Server) buildServiceDetail(user domain.User, ms []domain.Membership, svc domain.Service) (ServiceDetail, error) {
	groupNames, err := s.groupNameMap()
	if err != nil {
		return ServiceDetail{}, err
	}
	card := s.buildServiceCard(user, ms, svc, groupNames)
	d := ServiceDetail{ServiceCard: card}
	// proto-контракт — часть основной карточки (виден и для чужих сервисов).
	d.ProtoContracts = loadProtoContracts(svc.ProtoFiles)
	if !card.Access.CanViewFull {
		return d, nil
	}

	d.RepoURL = svc.RepoURL
	d.EtcdPrefix = svc.EtcdPrefix
	d.SettingsSchema = svc.SettingsSchema

	res, err := s.store.ListResourcesByService(svc.ID)
	if err != nil {
		return ServiceDetail{}, err
	}
	for _, r := range res {
		d.Resources = append(d.Resources, ResourceView{
			ID:     r.ID,
			Type:   string(r.Type),
			Name:   r.Name,
			Status: r.Status,
			Params: formatParams(r.Params),
		})
	}

	pods, err := s.store.ListPodsByService(svc.ID)
	if err != nil {
		return ServiceDetail{}, err
	}
	for _, p := range pods {
		d.Pods = append(d.Pods, PodView{
			ID:        p.ID,
			Name:      p.Name,
			Namespace: p.Namespace,
			Status:    p.Status,
			Image:     p.Image,
			Restarts:  p.Restarts,
		})
	}
	return d, nil
}

func formatParams(params map[string]any) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, params[k]))
	}
	return strings.Join(parts, ", ")
}

// newID генерирует короткий уникальный идентификатор с префиксом.
func newID(prefix string) string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(buf)
}
