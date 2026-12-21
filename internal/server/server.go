// Package server реализует HTTP-портал Gamma-IaaS demo.
package server

import (
	"context"
	"encoding/json"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"time"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/etcdx"
	"gamma-iaas/internal/metrics"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
	"gamma-iaas/web"
)

// Server — HTTP-сервер портала.
type Server struct {
	store    store.Store
	sessions SessionStore
	config   etcdx.ConfigStore
	policy   auth.Policy
	tmpl     *template.Template
	mux      *http.ServeMux
	staticFS http.Handler
	metrics  *metrics.Metrics

	// engine — движок провижининга (nil → операции/retry возвращают 503).
	engine workflow.Runner
	// aiChat — ИИ-помощник (nil → /api/ai/chat и gRPC AiService возвращают 503/Unimplemented).
	aiChat AIChatFunc
	// logAccessf — приёмник access-log (по умолчанию log.Printf → stderr/journald;
	// подменяется в тестах).
	logAccessf func(format string, args ...any)
}

// defaultAccessLogf — приёмник access-log по умолчанию.
var defaultAccessLogf = log.Printf

// AIChatResult — ответ ИИ-помощника для HTTP/gRPC.
type AIChatResult struct {
	Reply     string            `json:"reply"`
	Action    string            `json:"action,omitempty"`
	Operation *domain.Operation `json:"operation,omitempty"`
}

// AIChatFunc — обработчик запроса к ИИ-помощнику (подключается в main).
type AIChatFunc func(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (AIChatResult, error)

// Options — параметры создания сервера.
type Options struct {
	Store    store.Store
	Sessions SessionStore
	Config   etcdx.ConfigStore
	Engine   workflow.Runner
	AIChat   AIChatFunc
}

// New создаёт сервер и регистрирует маршруты.
func New(opts Options) *Server {
	if opts.Sessions == nil {
		opts.Sessions = NewMemorySessions()
	}
	if opts.Config == nil {
		opts.Config = etcdx.NewMemory()
	}
	tmpl := template.Must(template.ParseFS(web.FS, "templates/*.html"))
	sub, err := fs.Sub(web.FS, "static")
	if err != nil {
		panic(err)
	}
	s := &Server{
		store:    opts.Store,
		sessions: opts.Sessions,
		config:   opts.Config,
		tmpl:     tmpl,
		mux:      http.NewServeMux(),
		staticFS: http.StripPrefix("/static/", http.FileServer(http.FS(sub))),

		engine:     opts.Engine,
		aiChat:     opts.AIChat,
		logAccessf: defaultAccessLogf,
	}
	s.metrics = metrics.New(opts.Store)
	s.routes()
	return s
}

// Handler возвращает http.Handler для сервера: access-log (внешний) →
// Prometheus-метрики → mux.
func (s *Server) Handler() http.Handler { return s.accessLogMiddleware(s.metrics.Wrap(s.mux)) }

func (s *Server) routes() {
	m := s.mux
	m.Handle("GET /static/", s.staticFS)
	m.Handle("GET /metrics", s.metrics.Handler())
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	m.HandleFunc("GET /login", s.handleLoginPage)
	m.HandleFunc("POST /api/login", s.handleLogin)
	m.HandleFunc("POST /api/logout", s.handleLogout)

	m.HandleFunc("GET /api/me", s.withAuthAPI(s.handleMe))
	m.HandleFunc("GET /api/groups", s.withAuthAPI(s.handleGroups))
	m.HandleFunc("GET /api/services", s.withAuthAPI(s.handleListServices))
	m.HandleFunc("POST /api/services", s.withAuthAPI(s.handleCreateService))
	m.HandleFunc("GET /api/services/{id}", s.withAuthAPI(s.handleGetService))

	// etcd — типизированные настройки (только свои сервисы).
	m.HandleFunc("GET /api/services/{id}/etcd", s.withAuthAPI(s.handleGetEtcd))
	m.HandleFunc("PUT /api/services/{id}/etcd/{key}", s.withAuthAPI(s.handlePutEtcd))
	m.HandleFunc("DELETE /api/services/{id}/etcd/{key}", s.withAuthAPI(s.handleDeleteEtcd))
	m.HandleFunc("GET /api/services/{id}/etcd/watch", s.withAuthAPI(s.handleWatchEtcd))

	// Ресурсы и логи.
	m.HandleFunc("GET /api/pods/{id}/logs", s.withAuthAPI(s.handlePodLogs))

	// Ресурсы: заказ (через workflow) и удаление.
	m.HandleFunc("POST /api/services/{id}/resources", s.withAuthAPI(s.handleOrderResource))
	m.HandleFunc("DELETE /api/resources/{id}", s.withAuthAPI(s.handleDeleteResource))

	// Операции провижининга.
	m.HandleFunc("GET /api/operations", s.withAuthAPI(s.handleListOperations))
	m.HandleFunc("GET /api/operations/{id}", s.withAuthAPI(s.handleGetOperation))
	m.HandleFunc("POST /api/operations/{id}/retry", s.withAuthAPI(s.handleRetryOperation))
	m.HandleFunc("POST /api/reconcile", s.withAuthAPI(s.handleReconcile))

	// Обучающий тур.
	m.HandleFunc("GET /api/onboarding", s.withAuthAPI(s.handleOnboarding))

	// ИИ-помощник.
	m.HandleFunc("POST /api/ai/chat", s.withAuthAPI(s.handleAIChat))

	m.HandleFunc("GET /{$}", s.withAuthPage(s.handleCatalogPage))
	m.HandleFunc("GET /services/{id}", s.withAuthPage(s.handleServicePage))
}

type apiHandler func(http.ResponseWriter, *http.Request, domain.User, []domain.Membership)

// authenticate читает cookie-сессию и возвращает пользователя и его членства.
func (s *Server) authenticate(r *http.Request) (domain.User, []domain.Membership, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return domain.User{}, nil, false
	}
	sess, ok := s.sessions.Get(c.Value)
	if !ok {
		return domain.User{}, nil, false
	}
	user, err := s.store.GetUser(sess.UserID)
	if err != nil {
		return domain.User{}, nil, false
	}
	ms, err := s.store.ListMembershipsByUser(user.ID)
	if err != nil {
		log.Printf("memberships for %s: %v", user.ID, err)
		return domain.User{}, nil, false
	}
	return user, ms, true
}

func (s *Server) withAuthAPI(next apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ms, ok := s.authenticate(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r, user, ms)
	}
}

func (s *Server) withAuthPage(next apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ms, ok := s.authenticate(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r, user, ms)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) renderPage(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func nowUTC() time.Time { return time.Now().UTC() }

// requireManage проверяет право управления сервисом; при отказе пишет 403 и возвращает false.
func (s *Server) requireManage(w http.ResponseWriter, user domain.User, ms []domain.Membership, svc domain.Service) bool {
	acc := s.policy.AccessFor(user, ms, svc)
	if !acc.CanManage {
		writeError(w, http.StatusForbidden, "service is read-only for your group")
		return false
	}
	return true
}
