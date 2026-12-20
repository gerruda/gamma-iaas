package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gamma-iaas/internal/auth"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// testStore — минимальный фейк Store для изолированных тестов сервера.
// Встраиваем интерфейс, чтобы не реализовывать все методы; неиспользуемые
// методы при вызове запаникуют — это намеренно.
type testStore struct {
	store.Store
	users       []domain.User
	groups      []domain.Group
	memberships []domain.Membership
	services    []domain.Service
	resources   []domain.Resource
	pods        []domain.Pod
	podLogs     []domain.PodLog
	operations  []domain.Operation
	audits      []domain.AuditLog
}

func newTestStore() *testStore {
	now := time.Now()
	ts := &testStore{}
	ts.groups = []domain.Group{
		{ID: "g-billing", Name: "Team Billing", Slug: "billing"},
		{ID: "g-trading", Name: "Team Trading", Slug: "trading"},
	}
	ts.users = []domain.User{
		{ID: "u-admin", Login: "admin", Name: "Admin", PasswordHash: auth.HashPassword("demo"), IsAdmin: true},
		{ID: "u-owner", Login: "dev-billing", Name: "Dev Billing", PasswordHash: auth.HashPassword("demo")},
		{ID: "u-foreign", Login: "dev-trading", Name: "Dev Trading", PasswordHash: auth.HashPassword("demo")},
	}
	ts.memberships = []domain.Membership{
		{UserID: "u-owner", GroupID: "g-billing", Role: domain.RoleMember},
		{UserID: "u-foreign", GroupID: "g-trading", Role: domain.RoleMember},
	}
	ts.services = []domain.Service{
		{
			ID: "svc-billing", GroupID: "g-billing", Name: "billing-api", Slug: "billing-api",
			Description: "Биллинг", Status: domain.ServiceActive,
			DocsURL: "https://docs/billing", GrafanaURL: "https://grafana/billing",
			EtcdPrefix: "/gamma/services/billing-api/config/",
			ProtoFiles: []string{"proto-examples/billing/billing-api.proto"},
			SettingsSchema: []domain.SettingSchema{
				{Key: "log.level", Type: domain.SettingString, Default: "info", Description: "Уровень логирования"},
				{Key: "http.port", Type: domain.SettingInt, Default: "8080", Description: "Порт"},
			},
			CreatedAt: now,
		},
		{
			ID: "svc-trading", GroupID: "g-trading", Name: "trading-matching", Slug: "trading-matching",
			Description: "Матчинг", Status: domain.ServiceActive,
			EtcdPrefix: "/gamma/services/trading-matching/config/",
			ProtoFiles: []string{"proto-examples/trading/trading-matching.proto"},
			SettingsSchema: []domain.SettingSchema{
				{Key: "engine.mode", Type: domain.SettingString, Default: "prod", Description: "Режим движка"},
			},
			CreatedAt: now,
		},
	}
	ts.resources = []domain.Resource{
		{ID: "res-1", ServiceID: "svc-billing", GroupID: "g-billing", Type: domain.ResourcePostgres, Name: "billing-db", Status: "active"},
	}
	ts.pods = []domain.Pod{
		{ID: "pod-1", ServiceID: "svc-billing", Name: "billing-api-0", Namespace: "billing", Status: "running", Image: "billing-api:v1"},
		{ID: "pod-2", ServiceID: "svc-trading", Name: "trading-matching-0", Namespace: "trading", Status: "running", Image: "trading-matching:v1"},
	}
	ts.podLogs = []domain.PodLog{
		{ID: "log-1", PodID: "pod-1", TS: now, Level: "info", Message: "billing-api started", Source: "app"},
		{ID: "log-2", PodID: "pod-1", TS: now, Level: "warn", Message: "slow query", Source: "app"},
		{ID: "log-3", PodID: "pod-2", TS: now, Level: "info", Message: "trading-matching started", Source: "app"},
	}
	ts.operations = []domain.Operation{
		{ID: "op-1", GroupID: "g-billing", ServiceID: "svc-billing", Type: "create_service", Status: domain.OpActive, CreatedAt: now},
		{ID: "op-2", GroupID: "g-trading", ServiceID: "svc-trading", Type: "create_service", Status: domain.OpActive, CreatedAt: now},
	}
	return ts
}

func (t *testStore) GetUserByLogin(login string) (domain.User, error) {
	for _, u := range t.users {
		if u.Login == login {
			return u, nil
		}
	}
	return domain.User{}, store.ErrNotFound
}

func (t *testStore) GetUser(id string) (domain.User, error) {
	for _, u := range t.users {
		if u.ID == id {
			return u, nil
		}
	}
	return domain.User{}, store.ErrNotFound
}

func (t *testStore) ListMembershipsByUser(userID string) ([]domain.Membership, error) {
	var out []domain.Membership
	for _, m := range t.memberships {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}

func (t *testStore) ListGroups() ([]domain.Group, error) { return t.groups, nil }

func (t *testStore) GetGroup(id string) (domain.Group, error) {
	for _, g := range t.groups {
		if g.ID == id {
			return g, nil
		}
	}
	return domain.Group{}, store.ErrNotFound
}

func (t *testStore) GetService(id string) (domain.Service, error) {
	for _, s := range t.services {
		if s.ID == id {
			return s, nil
		}
	}
	return domain.Service{}, store.ErrNotFound
}

func (t *testStore) ListServices() ([]domain.Service, error) { return t.services, nil }

func (t *testStore) CreateService(s domain.Service) (domain.Service, error) {
	t.services = append(t.services, s)
	return s, nil
}

func (t *testStore) ListResourcesByService(serviceID string) ([]domain.Resource, error) {
	var out []domain.Resource
	for _, r := range t.resources {
		if r.ServiceID == serviceID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (t *testStore) ListPodsByService(serviceID string) ([]domain.Pod, error) {
	var out []domain.Pod
	for _, p := range t.pods {
		if p.ServiceID == serviceID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (t *testStore) GetPod(id string) (domain.Pod, error) {
	for _, p := range t.pods {
		if p.ID == id {
			return p, nil
		}
	}
	return domain.Pod{}, store.ErrNotFound
}

func (t *testStore) ListPodLogs(podID, level string, since time.Time) ([]domain.PodLog, error) {
	var out []domain.PodLog
	for _, l := range t.podLogs {
		if l.PodID != podID {
			continue
		}
		if level != "" && !strings.EqualFold(l.Level, level) {
			continue
		}
		if !since.IsZero() && l.TS.Before(since) {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

func (t *testStore) ListOperationsByGroup(groupID string) ([]domain.Operation, error) {
	var out []domain.Operation
	for _, op := range t.operations {
		if op.GroupID == groupID {
			out = append(out, op)
		}
	}
	return out, nil
}

func (t *testStore) ListOperationsByStatus(status domain.OperationStatus) ([]domain.Operation, error) {
	var out []domain.Operation
	for _, op := range t.operations {
		if op.Status == status {
			out = append(out, op)
		}
	}
	return out, nil
}

func (t *testStore) GetOperation(id string) (domain.Operation, error) {
	for _, op := range t.operations {
		if op.ID == id {
			return op, nil
		}
	}
	return domain.Operation{}, store.ErrNotFound
}

func (t *testStore) GetResource(id string) (domain.Resource, error) {
	for _, r := range t.resources {
		if r.ID == id {
			return r, nil
		}
	}
	return domain.Resource{}, store.ErrNotFound
}

func (t *testStore) DeleteResource(id string) error {
	for i, r := range t.resources {
		if r.ID == id {
			t.resources = append(t.resources[:i], t.resources[i+1:]...)
			return nil
		}
	}
	return store.ErrNotFound
}

func (t *testStore) AppendAudit(a domain.AuditLog) error {
	t.audits = append(t.audits, a)
	return nil
}

// fakeRunner — заглушка workflow.Runner для тестов серверного слоя.
type fakeRunner struct {
	submitted []workflow.Request
	retried   []string
	reconcile []workflow.ReconcileResult
	submitOp  domain.Operation
	retryOp   domain.Operation
	err       error
}

func (f *fakeRunner) Submit(ctx context.Context, req workflow.Request) (domain.Operation, error) {
	f.submitted = append(f.submitted, req)
	if f.err != nil {
		return domain.Operation{}, f.err
	}
	op := f.submitOp
	if op.ID == "" {
		op.ID = "op-new"
	}
	if op.Type == "" {
		op.Type = req.Type
	}
	if op.GroupID == "" {
		op.GroupID = req.GroupID
	}
	if op.ServiceID == "" {
		op.ServiceID = req.ServiceID
	}
	if op.Status == "" {
		op.Status = domain.OpPending
	}
	return op, nil
}

func (f *fakeRunner) Retry(ctx context.Context, opID string) (domain.Operation, error) {
	f.retried = append(f.retried, opID)
	if f.err != nil {
		return domain.Operation{}, f.err
	}
	op := f.retryOp
	if op.ID == "" {
		op.ID = opID
	}
	if op.Status == "" {
		op.Status = domain.OpActive
	}
	return op, nil
}

func (f *fakeRunner) Reconcile(ctx context.Context) ([]workflow.ReconcileResult, error) {
	return f.reconcile, f.err
}

func newTestServerWithRunner(t *testing.T) (*Server, *testStore, *fakeRunner) {
	t.Helper()
	ts := newTestStore()
	fr := &fakeRunner{}
	return New(Options{Store: ts, Engine: fr}), ts, fr
}

func newTestServer(t *testing.T) (*Server, *testStore) {
	t.Helper()
	srv, ts, _ := newTestServerWithRunner(t)
	return srv, ts
}

func doReq(h http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func loginAs(t *testing.T, srv *Server, login string) *http.Cookie {
	t.Helper()
	rr := doReq(srv.Handler(), "POST", "/api/login", `{"login":"`+login+`","password":"demo"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("login %s: status=%d body=%s", login, rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatalf("login %s: no session cookie", login)
	return nil
}

func TestLogin(t *testing.T) {
	srv, _ := newTestServer(t)

	t.Run("valid credentials", func(t *testing.T) {
		rr := doReq(srv.Handler(), "POST", "/api/login", `{"login":"dev-billing","password":"demo"}`, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		var resp struct {
			User domain.User `json:"user"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.User.Login != "dev-billing" {
			t.Fatalf("user login=%q", resp.User.Login)
		}
		if strings.Contains(rr.Body.String(), "password") {
			t.Fatal("password hash leaked in response")
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		rr := doReq(srv.Handler(), "POST", "/api/login", `{"login":"dev-billing","password":"wrong"}`, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", rr.Code)
		}
	})

	t.Run("unknown user", func(t *testing.T) {
		rr := doReq(srv.Handler(), "POST", "/api/login", `{"login":"nobody","password":"demo"}`, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", rr.Code)
		}
	})
}

func TestUnauthorized(t *testing.T) {
	srv, _ := newTestServer(t)

	if rr := doReq(srv.Handler(), "GET", "/api/services", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/services without cookie: status=%d, want 401", rr.Code)
	}
	if rr := doReq(srv.Handler(), "GET", "/api/services/svc-billing", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/services/{id} without cookie: status=%d, want 401", rr.Code)
	}
	rr := doReq(srv.Handler(), "GET", "/", "", nil)
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/login" {
		t.Fatalf("GET / anonymous: status=%d location=%q, want 303 /login", rr.Code, rr.Header().Get("Location"))
	}
}

func TestOwnVsForeignCatalog(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	rr := doReq(srv.Handler(), "GET", "/api/services", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Services []ServiceCard `json:"services"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]ServiceCard{}
	for _, s := range resp.Services {
		byID[s.ID] = s
	}
	if !byID["svc-billing"].Access.CanManage {
		t.Fatal("own service billing-api must be manageable")
	}
	if byID["svc-trading"].Access.CanManage {
		t.Fatal("foreign service trading-matching must not be manageable")
	}
	if !byID["svc-trading"].Access.CanViewBasic {
		t.Fatal("foreign service basic card must be viewable")
	}
}

func TestServiceDetailRBAC(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("own service returns full details", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/services/svc-billing", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		var d ServiceDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !d.Access.CanManage || !d.Access.CanViewFull {
			t.Fatalf("own access=%+v, want full", d.Access)
		}
		if len(d.Resources) != 1 {
			t.Fatalf("resources=%d, want 1", len(d.Resources))
		}
		if len(d.Pods) != 1 {
			t.Fatalf("pods=%d, want 1", len(d.Pods))
		}
		if d.EtcdPrefix == "" {
			t.Fatal("expected etcd prefix for own service")
		}
	})

	t.Run("foreign service returns only basic card", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/services/svc-trading", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "resources") || strings.Contains(rr.Body.String(), "etcd_prefix") {
			t.Fatalf("foreign response leaks management fields: %s", rr.Body.String())
		}
		var d ServiceDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if d.Access.CanManage || d.Access.CanViewFull {
			t.Fatalf("foreign access=%+v, want basic only", d.Access)
		}
		if !d.Access.CanViewBasic {
			t.Fatal("foreign basic view must be allowed")
		}
	})
}

func TestAdminSeesAllManageable(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "admin")

	for _, id := range []string{"svc-billing", "svc-trading"} {
		rr := doReq(srv.Handler(), "GET", "/api/services/"+id, "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s status=%d", id, rr.Code)
		}
		var d ServiceDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !d.Access.CanManage {
			t.Fatalf("admin must manage %s", id)
		}
	}
}

func TestCreateServiceRBAC(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("own group allowed", func(t *testing.T) {
		body := `{"group_id":"g-billing","name":"billing-worker","slug":"billing-worker","description":"Воркер"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, cookie)
		if rr.Code != http.StatusCreated {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		var d ServiceDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if d.Status != "pending" {
			t.Fatalf("status=%q, want pending", d.Status)
		}
		if d.EtcdPrefix != "/gamma/services/billing-worker/config/" {
			t.Fatalf("etcd_prefix=%q", d.EtcdPrefix)
		}
	})

	t.Run("foreign group forbidden", func(t *testing.T) {
		body := `{"group_id":"g-trading","name":"trading-x","slug":"trading-x"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, cookie)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403", rr.Code)
		}
	})

	t.Run("duplicate slug conflict", func(t *testing.T) {
		body := `{"group_id":"g-billing","name":"dup","slug":"billing-api"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, cookie)
		if rr.Code != http.StatusConflict {
			t.Fatalf("status=%d, want 409", rr.Code)
		}
	})

	t.Run("invalid slug bad request", func(t *testing.T) {
		body := `{"group_id":"g-billing","name":"x","slug":"Bad Slug!"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rr.Code)
		}
	})

	t.Run("admin can create in any group", func(t *testing.T) {
		adminCookie := loginAs(t, srv, "admin")
		body := `{"group_id":"g-trading","name":"trading-new","slug":"trading-new"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, adminCookie)
		if rr.Code != http.StatusCreated {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
	})

	t.Run("overlong name rejected", func(t *testing.T) {
		body := `{"group_id":"g-billing","name":"` + strings.Repeat("a", 200) + `","slug":"long-name"}`
		rr := doReq(srv.Handler(), "POST", "/api/services", body, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rr.Code)
		}
	})
}

func TestPagesRender(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("catalog page", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		for _, want := range []string{
			"billing-api", "trading-matching", "моя группа", "чужая группа", "Обучающий тур",
			"catalog-ai", "ai-open-btn", "catalog-ai-group", `data-ai-preset="добавь billing-api memcached"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("catalog page missing %q", want)
			}
		}
		// Вся карточка кликабельна: растянутая ссылка на каждый сервис
		// (в тестовой фикстуре 2 сервиса: billing-api и trading-matching).
		if got := strings.Count(body, `class="card-link"`); got != 2 {
			t.Errorf(`catalog page: card-link count = %d, want 2`, got)
		}
		// Прямая кнопка «Открыть»/«Карточка» больше не нужна — карточка кликабельна целиком.
		for _, old := range []string{`class="btn btn-primary btn-sm" href="/services/`, `>Карточка</a>`} {
			if strings.Contains(body, old) {
				t.Errorf("catalog page must not contain old open button %q", old)
			}
		}
	})

	t.Run("own service page shows management", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/services/svc-billing", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		for _, want := range []string{"Ресурсы", "etcd", "ИИ-помощник", "billing-db", "billing-api-0", `data-ai-preset="добавь billing-api memcached"`} {
			if !strings.Contains(body, want) {
				t.Errorf("own service page missing %q", want)
			}
		}
	})

	t.Run("foreign service page shows read-only", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/services/svc-trading", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		if !strings.Contains(body, "только просмотр") && !strings.Contains(body, "чужой группы") {
			t.Errorf("foreign service page must show read-only notice")
		}
		if strings.Contains(body, "ai-form") {
			t.Errorf("foreign service page must not render AI assistant form")
		}
	})
}

func TestEtcdTypedSettings(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("get etcd returns schema with defaults", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/services/svc-billing/etcd", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		var resp struct {
			Settings []etcdSettingView `json:"settings"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Settings) != 2 {
			t.Fatalf("settings=%d, want 2", len(resp.Settings))
		}
		if resp.Settings[0].Key != "log.level" || resp.Settings[0].Value != "info" {
			t.Fatalf("unexpected first setting: %+v", resp.Settings[0])
		}
	})

	t.Run("put valid value and read it back", func(t *testing.T) {
		rr := doReq(srv.Handler(), "PUT", "/api/services/svc-billing/etcd/log.level", `{"value":"debug"}`, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		rr = doReq(srv.Handler(), "GET", "/api/services/svc-billing/etcd", "", cookie)
		var resp struct {
			Settings []etcdSettingView `json:"settings"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		for _, s := range resp.Settings {
			if s.Key == "log.level" {
				if s.Value != "debug" || s.Source != "etcd" || s.IsDefault {
					t.Fatalf("log.level view = %+v", s)
				}
			}
		}
	})

	t.Run("put invalid int value rejected", func(t *testing.T) {
		rr := doReq(srv.Handler(), "PUT", "/api/services/svc-billing/etcd/http.port", `{"value":"not-a-port"}`, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rr.Code)
		}
	})

	t.Run("unknown key rejected", func(t *testing.T) {
		rr := doReq(srv.Handler(), "PUT", "/api/services/svc-billing/etcd/nope", `{"value":"x"}`, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rr.Code)
		}
	})

	t.Run("foreign service etcd forbidden", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/services/svc-trading/etcd", "", cookie)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("GET foreign etcd: status=%d, want 403", rr.Code)
		}
		rr = doReq(srv.Handler(), "PUT", "/api/services/svc-trading/etcd/engine.mode", `{"value":"paper"}`, cookie)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("PUT foreign etcd: status=%d, want 403", rr.Code)
		}
	})

	t.Run("delete resets to default", func(t *testing.T) {
		rr := doReq(srv.Handler(), "DELETE", "/api/services/svc-billing/etcd/log.level", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		rr = doReq(srv.Handler(), "GET", "/api/services/svc-billing/etcd", "", cookie)
		var resp struct {
			Settings []etcdSettingView `json:"settings"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		for _, s := range resp.Settings {
			if s.Key == "log.level" && (s.Value != "info" || s.Source != "default") {
				t.Fatalf("after delete log.level view = %+v", s)
			}
		}
	})
}

func TestPodLogsRBAC(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("own pod logs available", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/pods/pod-1/logs", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		var resp struct {
			Logs []domain.PodLog `json:"logs"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Logs) != 2 {
			t.Fatalf("logs=%d, want 2", len(resp.Logs))
		}
	})

	t.Run("level filter", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/pods/pod-1/logs?level=warn", "", cookie)
		var resp struct {
			Logs []domain.PodLog `json:"logs"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		if len(resp.Logs) != 1 || resp.Logs[0].Level != "warn" {
			t.Fatalf("filtered logs = %+v", resp.Logs)
		}
	})

	t.Run("foreign pod logs forbidden", func(t *testing.T) {
		rr := doReq(srv.Handler(), "GET", "/api/pods/pod-2/logs", "", cookie)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403", rr.Code)
		}
	})
}

func TestOperationsRBAC(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	rr := doReq(srv.Handler(), "GET", "/api/operations", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Operations []domain.Operation `json:"operations"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Operations) != 1 || resp.Operations[0].ID != "op-1" {
		t.Fatalf("operations = %+v, want only op-1", resp.Operations)
	}

	if rr := doReq(srv.Handler(), "GET", "/api/operations/op-2", "", cookie); rr.Code != http.StatusForbidden {
		t.Fatalf("foreign operation: status=%d, want 403", rr.Code)
	}
	if rr := doReq(srv.Handler(), "GET", "/api/operations/op-1", "", cookie); rr.Code != http.StatusOK {
		t.Fatalf("own operation: status=%d, want 200", rr.Code)
	}
	adminCookie := loginAs(t, srv, "admin")
	rr = doReq(srv.Handler(), "GET", "/api/operations", "", adminCookie)
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Operations) != 2 {
		t.Fatalf("admin operations=%d, want 2", len(resp.Operations))
	}
}

func TestMetricsEndpoint(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")
	_ = doReq(srv.Handler(), "GET", "/api/services", "", cookie)

	rr := doReq(srv.Handler(), "GET", "/metrics", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{"gamma_http_requests_total", "gamma_http_request_duration_seconds", "gamma_operations"} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics missing %q", want)
		}
	}
	if strings.Contains(body, "gamma_session") || strings.Contains(body, "password") {
		t.Errorf("/metrics leaks sensitive data")
	}
}

func TestOnboarding(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	rr := doReq(srv.Handler(), "GET", "/api/onboarding", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Steps []struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Text   string `json:"text"`
			Target string `json:"target"`
			Route  string `json:"route"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Steps) < 5 {
		t.Fatalf("steps=%d, want >= 5", len(resp.Steps))
	}
	seen := map[string]bool{}
	for _, s := range resp.Steps {
		if s.ID == "" || s.Title == "" || s.Text == "" || s.Target == "" || s.Route == "" {
			t.Errorf("incomplete step: %+v", s)
		}
		seen[s.ID] = true
	}
	for _, want := range []string{"etcd", "logs", "ai"} {
		if !seen[want] {
			t.Errorf("onboarding missing step %q", want)
		}
	}
	if rr := doReq(srv.Handler(), "GET", "/api/onboarding", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous onboarding: status=%d, want 401", rr.Code)
	}
}

func TestProtoContracts(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := loginAs(t, srv, "dev-billing")

	rr := doReq(srv.Handler(), "GET", "/api/services/svc-billing", "", cookie)
	var d ServiceDetail
	if err := json.Unmarshal(rr.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(d.ProtoContracts) != 1 || d.ProtoContracts[0].Content == "" {
		t.Fatalf("own proto contracts = %+v", d.ProtoContracts)
	}
	if !strings.Contains(d.ProtoContracts[0].Content, "service BillingApi") {
		t.Fatalf("unexpected proto content: %q", d.ProtoContracts[0].Content)
	}

	// proto-контракт — часть базовой карточки, виден и для чужого сервиса.
	rr = doReq(srv.Handler(), "GET", "/api/services/svc-trading", "", cookie)
	var fd ServiceDetail
	if err := json.Unmarshal(rr.Body.Bytes(), &fd); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(fd.ProtoContracts) != 1 || fd.ProtoContracts[0].Content == "" {
		t.Fatalf("foreign proto contracts = %+v", fd.ProtoContracts)
	}
}

func TestAuthLifecycle(t *testing.T) {
	srv, _ := newTestServer(t)

	// Страница входа доступна анонимно.
	rr := doReq(srv.Handler(), "GET", "/login", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Войти") {
		t.Fatalf("login page: status=%d", rr.Code)
	}

	cookie := loginAs(t, srv, "dev-billing")

	rr = doReq(srv.Handler(), "GET", "/api/me", "", cookie)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"login":"dev-billing"`) {
		t.Fatalf("me: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "password") {
		t.Fatal("me leaks password data")
	}

	rr = doReq(srv.Handler(), "GET", "/api/groups", "", cookie)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Team Billing") {
		t.Fatalf("groups: status=%d body=%s", rr.Code, rr.Body.String())
	}

	rr = doReq(srv.Handler(), "POST", "/api/logout", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("logout: status=%d", rr.Code)
	}
	if rr := doReq(srv.Handler(), "GET", "/api/me", "", cookie); rr.Code != http.StatusUnauthorized {
		t.Fatalf("after logout me: status=%d, want 401", rr.Code)
	}
}

func TestOnboardingDynamicService(t *testing.T) {
	srv, _ := newTestServer(t)

	check := func(login, wantService string) {
		t.Helper()
		cookie := loginAs(t, srv, login)
		rr := doReq(srv.Handler(), "GET", "/api/onboarding", "", cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status=%d", login, rr.Code)
		}
		var resp struct {
			Steps []struct {
				ID     string `json:"id"`
				Target string `json:"target"`
				Route  string `json:"route"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		found := false
		for _, s := range resp.Steps {
			if s.ID != "etcd" {
				continue
			}
			found = true
			if s.Route != "/services/"+wantService {
				t.Fatalf("%s: etcd step route=%q, want /services/%s", login, s.Route, wantService)
			}
		}
		if !found {
			t.Fatalf("%s: etcd step not found", login)
		}
	}

	check("dev-billing", "svc-billing")
	check("dev-trading", "svc-trading")
}

func TestServiceHTMLXSSEscaped(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := loginAs(t, srv, "dev-billing")

	payload := `{"group_id":"g-billing","name":"<img src=x onerror=alert(1)>","slug":"xss-test",` +
		`"description":"</p><script>alert(document.cookie)</script>",` +
		`"docs_url":"javascript:alert(1)","grafana_url":"https://grafana.example/d/1"}`
	rr := doReq(srv.Handler(), "POST", "/api/services", payload, owner)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: status=%d body=%s", rr.Code, rr.Body.String())
	}
	var created ServiceDetail
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Смотрим глазами другого пользователя (чужой сервис).
	other := loginAs(t, srv, "dev-trading")
	for _, path := range []string{"/", "/services/" + created.ID} {
		page := doReq(srv.Handler(), "GET", path, "", other)
		if page.Code != http.StatusOK {
			t.Fatalf("%s: status=%d", path, page.Code)
		}
		body := page.Body.String()
		for _, bad := range []string{
			"<img src=x onerror=",
			"<script>alert(document.cookie)</script>",
			`href="javascript:alert(1)"`,
		} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: raw XSS payload leaked: %q", path, bad)
			}
		}
	}

	// Легитимная https-ссылка сохраняется.
	svcPage := doReq(srv.Handler(), "GET", "/services/"+created.ID, "", other)
	if !strings.Contains(svcPage.Body.String(), "https://grafana.example/d/1") {
		t.Errorf("legit https link must remain in service page")
	}
}

func TestOrderResourceRBAC(t *testing.T) {
	srv, _, fr := newTestServerWithRunner(t)
	cookie := loginAs(t, srv, "dev-billing")

	t.Run("own service accepted and forwarded to workflow", func(t *testing.T) {
		body := `{"type":"memcached","name":"billing-memcached"}`
		rr := doReq(srv.Handler(), "POST", "/api/services/svc-billing/resources", body, cookie)
		if rr.Code != http.StatusAccepted {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		if len(fr.submitted) != 1 {
			t.Fatalf("submitted=%d, want 1", len(fr.submitted))
		}
		req := fr.submitted[0]
		if req.Type != "add_resource" || req.ServiceID != "svc-billing" || req.GroupID != "g-billing" {
			t.Fatalf("unexpected workflow request: %+v", req)
		}
		if req.UserID != "u-owner" {
			t.Fatalf("user_id=%q, want u-owner", req.UserID)
		}
		if len(req.Resources) != 1 || req.Resources[0].Type != domain.ResourceMemcached || req.Resources[0].Name != "billing-memcached" {
			t.Fatalf("unexpected resources: %+v", req.Resources)
		}
	})

	t.Run("foreign service forbidden", func(t *testing.T) {
		rr := doReq(srv.Handler(), "POST", "/api/services/svc-trading/resources", `{"type":"redis"}`, cookie)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status=%d, want 403", rr.Code)
		}
	})

	t.Run("unsupported type rejected", func(t *testing.T) {
		rr := doReq(srv.Handler(), "POST", "/api/services/svc-billing/resources", `{"type":"cpu"}`, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rr.Code)
		}
	})

	t.Run("Idempotency-Key is forwarded", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/services/svc-billing/resources", strings.NewReader(`{"type":"redis"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "my-idem-key")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusAccepted {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		if got := fr.submitted[len(fr.submitted)-1].IdempotencyKey; got != "my-idem-key" {
			t.Fatalf("idempotency key=%q", got)
		}
	})
}

func TestDeleteResourceRBAC(t *testing.T) {
	srv, ts, _ := newTestServerWithRunner(t)
	billing := loginAs(t, srv, "dev-billing")
	trading := loginAs(t, srv, "dev-trading")

	// Чужой не может удалить ресурс.
	rr := doReq(srv.Handler(), "DELETE", "/api/resources/res-1", "", trading)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("foreign delete: status=%d, want 403", rr.Code)
	}
	if len(ts.resources) != 1 {
		t.Fatal("resource must remain after forbidden delete")
	}

	// Свой — удаляет.
	rr = doReq(srv.Handler(), "DELETE", "/api/resources/res-1", "", billing)
	if rr.Code != http.StatusOK {
		t.Fatalf("own delete: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(ts.resources) != 0 {
		t.Fatal("resource must be deleted")
	}

	// Повторно — 404.
	if rr := doReq(srv.Handler(), "DELETE", "/api/resources/res-1", "", billing); rr.Code != http.StatusNotFound {
		t.Fatalf("repeat delete: status=%d, want 404", rr.Code)
	}
}

func TestRetryAndReconcileRBAC(t *testing.T) {
	srv, _, fr := newTestServerWithRunner(t)
	billing := loginAs(t, srv, "dev-billing")
	admin := loginAs(t, srv, "admin")

	// Retry своей операции.
	rr := doReq(srv.Handler(), "POST", "/api/operations/op-1/retry", "", billing)
	if rr.Code != http.StatusOK {
		t.Fatalf("own retry: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(fr.retried) != 1 || fr.retried[0] != "op-1" {
		t.Fatalf("retried=%v, want [op-1]", fr.retried)
	}

	// Retry чужой — 403.
	if rr := doReq(srv.Handler(), "POST", "/api/operations/op-2/retry", "", billing); rr.Code != http.StatusForbidden {
		t.Fatalf("foreign retry: status=%d, want 403", rr.Code)
	}

	// Reconcile — только admin.
	if rr := doReq(srv.Handler(), "POST", "/api/reconcile", "", billing); rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin reconcile: status=%d, want 403", rr.Code)
	}
	fr.reconcile = []workflow.ReconcileResult{{OperationID: "op-x", Action: "marked_error", Message: "stuck"}}
	rr = doReq(srv.Handler(), "POST", "/api/reconcile", "", admin)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "marked_error") {
		t.Fatalf("admin reconcile: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestAIChatEndpoint(t *testing.T) {
	ts := newTestStore()
	called := 0
	srv := New(Options{Store: ts, AIChat: func(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (AIChatResult, error) {
		called++
		if groupID != "g-billing" || message != "нужен сервис" {
			t.Errorf("unexpected hook args: group=%q message=%q", groupID, message)
		}
		return AIChatResult{
			Reply:  "Виртуалка поднялась, адрес http://10.10.0.9:8080",
			Action: "create_service",
			Operation: &domain.Operation{
				ID: "op-ai", ServiceID: "svc-new", Status: domain.OpActive,
				Result: map[string]any{"address": "http://10.10.0.9:8080"},
			},
		}, nil
	}})
	cookie := loginAs(t, srv, "dev-billing")

	rr := doReq(srv.Handler(), "POST", "/api/ai/chat", `{"group_id":"g-billing","message":"нужен сервис"}`, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if called != 1 {
		t.Fatalf("hook called %d times, want 1", called)
	}
	body := rr.Body.String()
	for _, want := range []string{"http://10.10.0.9:8080", `"action":"create_service"`, `"id":"op-ai"`} {
		if !strings.Contains(body, want) {
			t.Errorf("response missing %q: %s", want, body)
		}
	}

	// Чужая группа — 403, хук не вызывается.
	if rr := doReq(srv.Handler(), "POST", "/api/ai/chat", `{"group_id":"g-trading","message":"x"}`, cookie); rr.Code != http.StatusForbidden {
		t.Fatalf("foreign group: status=%d, want 403", rr.Code)
	}
	if called != 1 {
		t.Fatalf("hook must not be called for foreign group (called=%d)", called)
	}

	// Пустое сообщение — 400.
	if rr := doReq(srv.Handler(), "POST", "/api/ai/chat", `{"group_id":"g-billing","message":"   "}`, cookie); rr.Code != http.StatusBadRequest {
		t.Fatalf("empty message: status=%d, want 400", rr.Code)
	}

	// Без подключённого ассистента — 503.
	noAI := New(Options{Store: ts})
	noAICookie := loginAs(t, noAI, "dev-billing")
	if rr := doReq(noAI.Handler(), "POST", "/api/ai/chat", `{"group_id":"g-billing","message":"hi"}`, noAICookie); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("no AI hook: status=%d, want 503", rr.Code)
	}
}
