package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"gamma-iaas/internal/agent"
	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/etcdx"
	"gamma-iaas/internal/llm"
	portalserver "gamma-iaas/internal/server"
	"gamma-iaas/internal/store"
	"gamma-iaas/internal/workflow"
)

// ============================================================================
// Часть 1. PortalClient: юнит-тесты на httptest-фейке портала
// ============================================================================

// recordedRequest — запрос, увиденный фейковым порталом.
type recordedRequest struct {
	Method      string
	Path        string
	EscapedPath string
	Query       url.Values
	Body        string
	Cookie      string // значение cookie gamma_session ("" если нет)
	Accept      string
	ContentType string
}

// fakePortal — httptest-обработчик, записывающий запросы и отдающий JSON.
type fakePortal struct {
	mu      sync.Mutex
	reqs    []recordedRequest
	handler http.HandlerFunc // опционально: кастомная логика ответа
}

func (f *fakePortal) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	cookie := ""
	if c, err := r.Cookie("gamma_session"); err == nil {
		cookie = c.Value
	}
	rec := recordedRequest{
		Method:      r.Method,
		Path:        r.URL.Path,
		EscapedPath: r.URL.EscapedPath(),
		Query:       r.URL.Query(),
		Body:        string(body),
		Cookie:      cookie,
		Accept:      r.Header.Get("Accept"),
		ContentType: r.Header.Get("Content-Type"),
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, rec)
	f.mu.Unlock()

	if f.handler != nil {
		f.handler(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (f *fakePortal) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedRequest, len(f.reqs))
	copy(out, f.reqs)
	return out
}

func (f *fakePortal) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = nil
}

func newFakePortal(t *testing.T) (*fakePortal, *httptest.Server) {
	t.Helper()
	fp := &fakePortal{}
	ts := httptest.NewServer(fp)
	t.Cleanup(ts.Close)
	return fp, ts
}

func TestNewPortalClientDefaultsAndValidation(t *testing.T) {
	t.Run("default base url", func(t *testing.T) {
		pc, err := NewPortalClient(Config{Session: "sess"})
		if err != nil {
			t.Fatalf("NewPortalClient: %v", err)
		}
		if pc.baseURL != "http://127.0.0.1:8080" {
			t.Fatalf("baseURL = %q, want %q", pc.baseURL, DefaultBaseURL)
		}
	})
	t.Run("trailing slash trimmed and session kept", func(t *testing.T) {
		pc, err := NewPortalClient(Config{BaseURL: "http://portal.example/prefix/", Session: " sess-1 "})
		if err != nil {
			t.Fatalf("NewPortalClient: %v", err)
		}
		if pc.baseURL != "http://portal.example/prefix" {
			t.Fatalf("baseURL = %q, want без завершающего /", pc.baseURL)
		}
		if pc.session != "sess-1" {
			t.Fatalf("session = %q, want sess-1 (trim)", pc.session)
		}
	})
	t.Run("invalid base urls rejected", func(t *testing.T) {
		for _, bad := range []string{"://bad", "localhost:8080", "ftp://portal.example", "http://"} {
			if _, err := NewPortalClient(Config{BaseURL: bad, Session: "s"}); err == nil {
				t.Errorf("NewPortalClient(BaseURL=%q): want error", bad)
			}
		}
	})
}

func TestPortalClientNoSession(t *testing.T) {
	fp, ts := newFakePortal(t)
	ctx := context.Background()

	t.Run("no credentials at all", func(t *testing.T) {
		pc, err := NewPortalClient(Config{BaseURL: ts.URL})
		if err != nil {
			t.Fatalf("NewPortalClient без учётных данных: %v (клиент должен создаваться)", err)
		}
		calls := []struct {
			name string
			fn   func() error
		}{
			{"ListServices", func() error { _, err := pc.ListServices(ctx, ""); return err }},
			{"GetService", func() error { _, err := pc.GetService(ctx, "s-billing-api"); return err }},
			{"GetEtcd", func() error { _, err := pc.GetEtcd(ctx, "s-billing-api"); return err }},
			{"SetEtcd", func() error { _, err := pc.SetEtcd(ctx, "s-billing-api", "log.level", "debug"); return err }},
			{"OrderResource", func() error { _, err := pc.OrderResource(ctx, "s-billing-api", "memcached", "x"); return err }},
			{"ListOperations", func() error { _, err := pc.ListOperations(ctx, ""); return err }},
			{"GetOperation", func() error { _, err := pc.GetOperation(ctx, "op-1"); return err }},
			{"RetryOperation", func() error { _, err := pc.RetryOperation(ctx, "op-1"); return err }},
			{"GetPodLogs", func() error { _, err := pc.GetPodLogs(ctx, "pod-1", "", ""); return err }},
			{"AIChat", func() error { _, err := pc.AIChat(ctx, "g-billing", "привет"); return err }},
		}
		for _, c := range calls {
			err := c.fn()
			if !errors.Is(err, ErrNoSession) {
				t.Errorf("%s без сессии: err = %v, want ErrNoSession", c.name, err)
			}
			if err != nil && !strings.Contains(err.Error(), "нет сессии") {
				t.Errorf("%s: err = %q, want текст «нет сессии»", c.name, err)
			}
		}
		if reqs := fp.requests(); len(reqs) != 0 {
			t.Fatalf("без сессии не должно быть HTTP-запросов к порталу, а было %d: %+v", len(reqs), reqs)
		}
	})

	t.Run("only user or only password is not enough", func(t *testing.T) {
		pc, err := NewPortalClient(Config{BaseURL: ts.URL, User: "dev-billing"})
		if err != nil {
			t.Fatalf("NewPortalClient(User без Password): %v (не должен падать)", err)
		}
		if _, err := pc.ListServices(ctx, ""); !errors.Is(err, ErrNoSession) {
			t.Fatalf("ListServices(User без Password) err = %v, want ErrNoSession", err)
		}
		pc2, err := NewPortalClient(Config{BaseURL: ts.URL, Password: "demo"})
		if err != nil {
			t.Fatalf("NewPortalClient(Password без User): %v", err)
		}
		if _, err := pc2.ListServices(ctx, ""); !errors.Is(err, ErrNoSession) {
			t.Fatalf("ListServices(Password без User) err = %v, want ErrNoSession", err)
		}
		if reqs := fp.requests(); len(reqs) != 0 {
			t.Fatalf("без полной пары логин/пароль не должно быть запросов: %+v", reqs)
		}
	})
}

func TestPortalClientSessionCookie(t *testing.T) {
	fp, ts := newFakePortal(t)
	ctx := context.Background()

	pc, err := NewPortalClient(Config{BaseURL: ts.URL, Session: "sess-xyz"})
	if err != nil {
		t.Fatalf("NewPortalClient: %v", err)
	}
	data, err := pc.ListServices(ctx, "")
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	if string(data) != `{"ok":true}` {
		t.Fatalf("ListServices вернул %q, want сырое тело ответа портала", data)
	}
	reqs := fp.requests()
	if len(reqs) != 1 {
		t.Fatalf("запросов = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.Method != http.MethodGet || r.Path != "/api/services" || len(r.Query) != 0 {
		t.Fatalf("запрос = %s %s?%v, want GET /api/services", r.Method, r.Path, r.Query)
	}
	if r.Cookie != "sess-xyz" {
		t.Fatalf("Cookie gamma_session = %q, want sess-xyz", r.Cookie)
	}
	if !strings.Contains(r.Accept, "application/json") {
		t.Fatalf("Accept = %q, want application/json", r.Accept)
	}
}

func TestPortalClientAutoLogin(t *testing.T) {
	ctx := context.Background()

	t.Run("login success stores gamma_session cookie", func(t *testing.T) {
		var loginBody map[string]string
		loginCalls := 0
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/login":
				loginCalls++
				_ = json.NewDecoder(r.Body).Decode(&loginBody)
				w.Header().Set("Content-Type", "application/json")
				if loginBody["login"] == "dev-billing" && loginBody["password"] == "demo" {
					http.SetCookie(w, &http.Cookie{Name: "gamma_session", Value: "auto-sess-1", Path: "/", HttpOnly: true})
					_, _ = io.WriteString(w, `{"user":{"id":"u-dev-billing","login":"dev-billing"}}`)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid login or password"}`)
			default:
				if c, err := r.Cookie("gamma_session"); err != nil || c.Value != "auto-sess-1" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
					return
				}
				_, _ = io.WriteString(w, `{"services":[]}`)
			}
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()

		pc, err := NewPortalClient(Config{BaseURL: ts.URL, User: "dev-billing", Password: "demo"})
		if err != nil {
			t.Fatalf("NewPortalClient(auto-login): %v", err)
		}
		if pc.session != "auto-sess-1" {
			t.Fatalf("session = %q, want auto-sess-1", pc.session)
		}
		if loginCalls != 1 {
			t.Fatalf("POST /api/login вызван %d раз, want 1", loginCalls)
		}
		if loginBody["login"] != "dev-billing" || loginBody["password"] != "demo" {
			t.Fatalf("login body = %v", loginBody)
		}
		// Последующий вызов использует полученную cookie (без повторного логина).
		data, err := pc.ListServices(ctx, "")
		if err != nil {
			t.Fatalf("ListServices после auto-login: %v", err)
		}
		if string(data) != `{"services":[]}` {
			t.Fatalf("ListServices = %q", data)
		}
		if loginCalls != 1 {
			t.Fatalf("повторный логин не ожидался: loginCalls=%d", loginCalls)
		}
		last := fp.requests()[len(fp.requests())-1]
		if last.Path != "/api/services" || last.Cookie != "auto-sess-1" {
			t.Fatalf("запрос после логина = %+v", last)
		}
	})

	t.Run("bad credentials fail at construction", func(t *testing.T) {
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid login or password"}`)
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()
		_, err := NewPortalClient(Config{BaseURL: ts.URL, User: "dev-billing", Password: "wrong"})
		if err == nil {
			t.Fatal("NewPortalClient с неверным паролем: want error")
		}
		if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid login or password") {
			t.Fatalf("err = %v, want код 401 и тело ответа", err)
		}
	})

	t.Run("login without cookie fails", func(t *testing.T) {
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"user":{"id":"u1"}}`)
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()
		_, err := NewPortalClient(Config{BaseURL: ts.URL, User: "u", Password: "p"})
		if err == nil {
			t.Fatal("NewPortalClient без Set-Cookie: want error")
		}
		if !strings.Contains(err.Error(), "gamma_session") {
			t.Fatalf("err = %v, want упоминание gamma_session", err)
		}
	})
}

func TestPortalClientErrorStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("non-2xx includes code and body", func(t *testing.T) {
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"etcd is available only for your group's services"}`)
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()
		pc, err := NewPortalClient(Config{BaseURL: ts.URL, Session: "s"})
		if err != nil {
			t.Fatalf("NewPortalClient: %v", err)
		}
		_, err = pc.GetEtcd(ctx, "s-trading-matching")
		if err == nil {
			t.Fatal("GetEtcd(403): want error")
		}
		if errors.Is(err, ErrNoSession) {
			t.Fatalf("ошибка 403 не должна быть ErrNoSession: %v", err)
		}
		for _, want := range []string{"403", "etcd is available only"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want содержит %q", err, want)
			}
		}
	})

	t.Run("long error body truncated to ~400", func(t *testing.T) {
		long := strings.Repeat("ж", 1200)
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, long)
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()
		pc, _ := NewPortalClient(Config{BaseURL: ts.URL, Session: "s"})
		_, err := pc.GetService(ctx, "x")
		if err == nil {
			t.Fatal("want error")
		}
		idx := strings.Index(err.Error(), "HTTP 500: ")
		if idx < 0 {
			t.Fatalf("err = %v, want «HTTP 500: <тело>»", err)
		}
		body := err.Error()[idx+len("HTTP 500: "):]
		runes := []rune(body)
		if len(runes) > 401 {
			t.Fatalf("тело ошибки не обрезано: %d рун", len(runes))
		}
		if !strings.HasSuffix(body, "…") {
			t.Fatalf("обрезанное тело должно заканчиваться многоточием: %q", body[len(body)-10:])
		}
		if strings.Contains(err.Error(), long) {
			t.Fatal("полное тело не должно попадать в ошибку")
		}
	})

	t.Run("empty error body", func(t *testing.T) {
		fp := &fakePortal{}
		fp.handler = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		ts := httptest.NewServer(fp)
		defer ts.Close()
		pc, _ := NewPortalClient(Config{BaseURL: ts.URL, Session: "s"})
		_, err := pc.ListServices(ctx, "")
		if err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("err = %v, want код 503", err)
		}
	})
}

func TestPortalClientMethods(t *testing.T) {
	fp, ts := newFakePortal(t)
	pc, err := NewPortalClient(Config{BaseURL: ts.URL, Session: "sess-m"})
	if err != nil {
		t.Fatalf("NewPortalClient: %v", err)
	}
	ctx := context.Background()

	cases := []struct {
		name       string
		call       func() ([]byte, error)
		wantMethod string
		wantPath   string
		wantQuery  url.Values
		wantBody   string
	}{
		{
			name:       "ListServices with group",
			call:       func() ([]byte, error) { return pc.ListServices(ctx, "g-billing") },
			wantMethod: http.MethodGet, wantPath: "/api/services",
			wantQuery: url.Values{"group": {"g-billing"}},
		},
		{
			name:       "ListServices all",
			call:       func() ([]byte, error) { return pc.ListServices(ctx, "") },
			wantMethod: http.MethodGet, wantPath: "/api/services",
		},
		{
			name:       "GetService",
			call:       func() ([]byte, error) { return pc.GetService(ctx, "s-billing-api") },
			wantMethod: http.MethodGet, wantPath: "/api/services/s-billing-api",
		},
		{
			name:       "GetEtcd",
			call:       func() ([]byte, error) { return pc.GetEtcd(ctx, "s-billing-api") },
			wantMethod: http.MethodGet, wantPath: "/api/services/s-billing-api/etcd",
		},
		{
			name:       "SetEtcd",
			call:       func() ([]byte, error) { return pc.SetEtcd(ctx, "s-billing-api", "log.level", "debug") },
			wantMethod: http.MethodPut, wantPath: "/api/services/s-billing-api/etcd/log.level",
			wantBody: `{"value":"debug"}`,
		},
		{
			name:       "OrderResource",
			call:       func() ([]byte, error) { return pc.OrderResource(ctx, "s-billing-api", "memcached", "extra-cache") },
			wantMethod: http.MethodPost, wantPath: "/api/services/s-billing-api/resources",
			wantBody: `{"type":"memcached","name":"extra-cache"}`,
		},
		{
			name:       "OrderResource without name",
			call:       func() ([]byte, error) { return pc.OrderResource(ctx, "s-billing-api", "redis", "") },
			wantMethod: http.MethodPost, wantPath: "/api/services/s-billing-api/resources",
			wantBody: `{"type":"redis","name":""}`,
		},
		{
			name:       "ListOperations with group",
			call:       func() ([]byte, error) { return pc.ListOperations(ctx, "g-billing") },
			wantMethod: http.MethodGet, wantPath: "/api/operations",
			wantQuery: url.Values{"group": {"g-billing"}},
		},
		{
			name:       "ListOperations all",
			call:       func() ([]byte, error) { return pc.ListOperations(ctx, "") },
			wantMethod: http.MethodGet, wantPath: "/api/operations",
		},
		{
			name:       "GetOperation",
			call:       func() ([]byte, error) { return pc.GetOperation(ctx, "op-1") },
			wantMethod: http.MethodGet, wantPath: "/api/operations/op-1",
		},
		{
			name:       "RetryOperation",
			call:       func() ([]byte, error) { return pc.RetryOperation(ctx, "op-1") },
			wantMethod: http.MethodPost, wantPath: "/api/operations/op-1/retry",
		},
		{
			name:       "GetPodLogs with filters",
			call:       func() ([]byte, error) { return pc.GetPodLogs(ctx, "pod-1", "error", "2026-12-19T10:00:00Z") },
			wantMethod: http.MethodGet, wantPath: "/api/pods/pod-1/logs",
			wantQuery: url.Values{"level": {"error"}, "since": {"2026-12-19T10:00:00Z"}},
		},
		{
			name:       "GetPodLogs without filters",
			call:       func() ([]byte, error) { return pc.GetPodLogs(ctx, "pod-1", "", "") },
			wantMethod: http.MethodGet, wantPath: "/api/pods/pod-1/logs",
		},
		{
			name:       "AIChat",
			call:       func() ([]byte, error) { return pc.AIChat(ctx, "g-billing", "привет") },
			wantMethod: http.MethodPost, wantPath: "/api/ai/chat",
			wantBody: `{"group_id":"g-billing","message":"привет"}`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fp.reset()
			data, err := c.call()
			if err != nil {
				t.Fatalf("вызов: %v", err)
			}
			if string(data) != `{"ok":true}` {
				t.Fatalf("ответ = %q, want сырое тело портала", data)
			}
			reqs := fp.requests()
			if len(reqs) != 1 {
				t.Fatalf("запросов = %d, want 1: %+v", len(reqs), reqs)
			}
			r := reqs[0]
			if r.Method != c.wantMethod {
				t.Errorf("method = %q, want %q", r.Method, c.wantMethod)
			}
			if r.Path != c.wantPath {
				t.Errorf("path = %q, want %q", r.Path, c.wantPath)
			}
			if len(c.wantQuery) == 0 {
				if len(r.Query) != 0 {
					t.Errorf("query = %v, want пусто", r.Query)
				}
			} else if r.Query.Encode() != c.wantQuery.Encode() {
				t.Errorf("query = %q, want %q", r.Query.Encode(), c.wantQuery.Encode())
			}
			if c.wantBody == "" {
				if r.Body != "" {
					t.Errorf("body = %q, want пустое тело", r.Body)
				}
			} else {
				if r.Body != c.wantBody {
					t.Errorf("body = %q, want %q", r.Body, c.wantBody)
				}
				if r.ContentType != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", r.ContentType)
				}
			}
			if r.Cookie != "sess-m" {
				t.Errorf("cookie = %q, want sess-m", r.Cookie)
			}
		})
	}
}

func TestPortalClientPathEscaping(t *testing.T) {
	fp, ts := newFakePortal(t)
	pc, _ := NewPortalClient(Config{BaseURL: ts.URL, Session: "s"})
	ctx := context.Background()

	if _, err := pc.GetService(ctx, "s/1 2"); err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if _, err := pc.SetEtcd(ctx, "svc 1", "key/two", "v"); err != nil {
		t.Fatalf("SetEtcd: %v", err)
	}
	if _, err := pc.GetPodLogs(ctx, "pod 1", "", ""); err != nil {
		t.Fatalf("GetPodLogs: %v", err)
	}
	reqs := fp.requests()
	if len(reqs) != 3 {
		t.Fatalf("запросов = %d, want 3", len(reqs))
	}
	if reqs[0].Path != "/api/services/s/1 2" {
		t.Errorf("GetService path = %q", reqs[0].Path)
	}
	if !strings.Contains(reqs[0].EscapedPath, "/api/services/s%2F1%202") {
		t.Errorf("GetService escaped path = %q, want сегмент экранирован (s%%2F1%%202)", reqs[0].EscapedPath)
	}
	if reqs[1].Path != "/api/services/svc 1/etcd/key/two" {
		t.Errorf("SetEtcd path = %q", reqs[1].Path)
	}
	if !strings.Contains(reqs[1].EscapedPath, "/api/services/svc%201/etcd/key%2Ftwo") {
		t.Errorf("SetEtcd escaped path = %q, want svc%%201 и key%%2Ftwo", reqs[1].EscapedPath)
	}
	if reqs[2].Path != "/api/pods/pod 1/logs" {
		t.Errorf("GetPodLogs path = %q", reqs[2].Path)
	}
}

func TestPortalClientAIChatCanceledContext(t *testing.T) {
	fp := &fakePortal{}
	release := make(chan struct{})
	defer close(release)
	fp.handler = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(3 * time.Second):
		}
	}
	ts := httptest.NewServer(fp)
	defer ts.Close()
	pc, _ := NewPortalClient(Config{BaseURL: ts.URL, Session: "s"})

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := pc.AIChat(ctx, "g-billing", "нужен новый сервис")
	if err == nil {
		t.Fatal("AIChat с отменённым ctx: want error")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("AIChat не уважает ctx: занял %v", elapsed)
	}
}

// ============================================================================
// Часть 2. Интеграция с настоящим порталом in-process
// ============================================================================

// portalHarness — настоящий портал (seed + workflow + agent + server) на httptest.
type portalHarness struct {
	ts     *httptest.Server
	store  store.Store
	engine *workflow.Engine
}

func newPortalHarness(t *testing.T) *portalHarness {
	t.Helper()
	st := store.NewMemory()
	if err := store.SeedDemo(st); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	eng := workflow.New(workflow.Options{Store: st, StuckAfter: time.Minute, RunTimeout: 10 * time.Second})
	ai := agent.New(agent.Options{
		Store:       st,
		Engine:      eng,
		LLM:         llm.NewStub(),
		Fallback:    nil,
		WaitTimeout: 10 * time.Second,
	})
	srv := portalserver.New(portalserver.Options{
		Store:  st,
		Config: etcdx.NewMemory(),
		Engine: eng,
		AIChat: func(ctx context.Context, user domain.User, ms []domain.Membership, groupID, message string) (portalserver.AIChatResult, error) {
			res, err := ai.Handle(ctx, user, ms, groupID, message)
			if err != nil {
				return portalserver.AIChatResult{}, err
			}
			return portalserver.AIChatResult{Reply: res.Reply, Action: res.Intent.Action, Operation: res.Operation}, nil
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &portalHarness{ts: ts, store: st, engine: eng}
}

// client создаёт PortalClient с auto-login под указанным демо-пользователем.
func (h *portalHarness) client(t *testing.T, user, password string) *PortalClient {
	t.Helper()
	pc, err := NewPortalClient(Config{BaseURL: h.ts.URL, User: user, Password: password})
	if err != nil {
		t.Fatalf("NewPortalClient(%s): %v", user, err)
	}
	return pc
}

// waitOperationActive опрашивает операцию до терминального статуса (через PortalClient).
func waitOperationActive(t *testing.T, pc *PortalClient, opID string) domain.Operation {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		raw, err := pc.GetOperation(context.Background(), opID)
		if err != nil {
			t.Fatalf("GetOperation(%s): %v", opID, err)
		}
		var op domain.Operation
		if err := json.Unmarshal(raw, &op); err != nil {
			t.Fatalf("unmarshal operation: %v", err)
		}
		switch op.Status {
		case domain.OpActive, domain.OpError, domain.OpDeleted:
			return op
		}
		if time.Now().After(deadline) {
			t.Fatalf("операция %s не завершилась за 10s (status=%q, error=%q)", opID, op.Status, op.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPortalClientIntegration(t *testing.T) {
	h := newPortalHarness(t)
	pc := h.client(t, "dev-billing", "demo")
	ctx := context.Background()

	// --- ListServices: свои и чужие карточки ---
	raw, err := pc.ListServices(ctx, "g-billing")
	if err != nil {
		t.Fatalf("ListServices(g-billing): %v", err)
	}
	var list struct {
		Services []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Slug    string `json:"slug"`
			GroupID string `json:"group_id"`
			IsOwn   bool   `json:"is_own"`
			Access  struct {
				CanViewBasic bool `json:"can_view_basic"`
				CanViewFull  bool `json:"can_view_full"`
				CanManage    bool `json:"can_manage"`
			} `json:"access"`
		} `json:"services"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("unmarshal services: %v", err)
	}
	var billingCard *struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Slug    string `json:"slug"`
		GroupID string `json:"group_id"`
		IsOwn   bool   `json:"is_own"`
		Access  struct {
			CanViewBasic bool `json:"can_view_basic"`
			CanViewFull  bool `json:"can_view_full"`
			CanManage    bool `json:"can_manage"`
		} `json:"access"`
	}
	for i := range list.Services {
		if list.Services[i].ID == "s-billing-api" {
			billingCard = &list.Services[i]
		}
		if list.Services[i].GroupID != "g-billing" {
			t.Errorf("ListServices(g-billing) вернул сервис чужой группы: %+v", list.Services[i])
		}
	}
	if billingCard == nil {
		t.Fatalf("ListServices(g-billing) не содержит s-billing-api: %s", raw)
	}
	if billingCard.Slug != "billing-api" || billingCard.Name != "Billing API" || !billingCard.IsOwn || !billingCard.Access.CanManage {
		t.Fatalf("карточка s-billing-api = %+v", billingCard)
	}

	// Без фильтра видны и чужие сервисы (только базовая карточка, can_manage=false).
	raw, err = pc.ListServices(ctx, "")
	if err != nil {
		t.Fatalf("ListServices(all): %v", err)
	}
	var allList struct {
		Services []struct {
			ID     string `json:"id"`
			IsOwn  bool   `json:"is_own"`
			Access struct {
				CanManage bool `json:"can_manage"`
			} `json:"access"`
		} `json:"services"`
	}
	if err := json.Unmarshal(raw, &allList); err != nil {
		t.Fatalf("unmarshal all services: %v", err)
	}
	seenBilling, seenTrading := false, false
	for _, s := range allList.Services {
		switch s.ID {
		case "s-billing-api":
			seenBilling = true
		case "s-trading-matching":
			seenTrading = true
			if s.IsOwn || s.Access.CanManage {
				t.Errorf("чужой сервис s-trading-matching: is_own=%v can_manage=%v, want false", s.IsOwn, s.Access.CanManage)
			}
		}
	}
	if !seenBilling || !seenTrading {
		t.Fatalf("ListServices(all): billing=%v trading=%v, want оба", seenBilling, seenTrading)
	}

	// --- GetService: полная карточка своего сервиса (ресурсы, поды, схема) ---
	raw, err = pc.GetService(ctx, "s-billing-api")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	var detail struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Status  string `json:"status"`
		GroupID string `json:"group_id"`
		IsOwn   bool   `json:"is_own"`
		Access  struct {
			CanManage bool `json:"can_manage"`
		} `json:"access"`
		Resources []struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"resources"`
		Pods []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"pods"`
		SettingsSchema []struct {
			Key        string `json:"key"`
			Type       string `json:"type"`
			Default    string `json:"default"`
			Validation string `json:"validation"`
		} `json:"settings_schema"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("unmarshal service detail: %v", err)
	}
	if detail.ID != "s-billing-api" || detail.Name != "Billing API" || detail.Status != "active" || detail.GroupID != "g-billing" {
		t.Fatalf("GetService = %+v", detail)
	}
	if !detail.IsOwn || !detail.Access.CanManage {
		t.Fatalf("GetService(свой сервис): is_own=%v can_manage=%v", detail.IsOwn, detail.Access.CanManage)
	}
	if len(detail.Resources) != 3 {
		t.Fatalf("resources = %d, want 3: %+v", len(detail.Resources), detail.Resources)
	}
	if len(detail.Pods) == 0 {
		t.Fatalf("pods пуст: %+v", detail.Pods)
	}
	podID := detail.Pods[0].ID
	if len(detail.SettingsSchema) == 0 {
		t.Fatalf("settings_schema пуст")
	}
	schemaKeys := map[string]bool{}
	for _, sc := range detail.SettingsSchema {
		schemaKeys[sc.Key] = sc.Type != ""
	}
	for _, k := range []string{"log.level", "http.port", "http.timeout", "cache.max_size"} {
		if !schemaKeys[k] {
			t.Errorf("в settings_schema нет ключа %q", k)
		}
	}

	// --- GetEtcd / SetEtcd ---
	raw, err = pc.GetEtcd(ctx, "s-billing-api")
	if err != nil {
		t.Fatalf("GetEtcd: %v", err)
	}
	type etcdSetting struct {
		Key    string `json:"key"`
		Type   string `json:"type"`
		Value  string `json:"value"`
		Source string `json:"source"`
	}
	var etcdResp struct {
		Prefix   string        `json:"prefix"`
		Settings []etcdSetting `json:"settings"`
	}
	if err := json.Unmarshal(raw, &etcdResp); err != nil {
		t.Fatalf("unmarshal etcd: %v", err)
	}
	if etcdResp.Prefix != "/gamma/services/billing-api/config/" {
		t.Errorf("etcd prefix = %q", etcdResp.Prefix)
	}
	findSetting := func(settings []etcdSetting, key string) (etcdSetting, bool) {
		for _, s := range settings {
			if s.Key == key {
				return s, true
			}
		}
		return etcdSetting{}, false
	}
	logLevel, ok := findSetting(etcdResp.Settings, "log.level")
	if !ok || logLevel.Value != "info" || logLevel.Source != "default" {
		t.Fatalf("log.level до изменения = %+v (ok=%v), want info/default", logLevel, ok)
	}

	raw, err = pc.SetEtcd(ctx, "s-billing-api", "log.level", "debug")
	if err != nil {
		t.Fatalf("SetEtcd(log.level=debug): %v", err)
	}
	var putResp struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &putResp); err != nil {
		t.Fatalf("unmarshal SetEtcd: %v", err)
	}
	if putResp.Key != "log.level" || putResp.Value != "debug" {
		t.Fatalf("SetEtcd ответ = %+v", putResp)
	}
	raw, err = pc.GetEtcd(ctx, "s-billing-api")
	if err != nil {
		t.Fatalf("GetEtcd после SetEtcd: %v", err)
	}
	etcdResp.Settings = nil
	if err := json.Unmarshal(raw, &etcdResp); err != nil {
		t.Fatalf("unmarshal etcd #2: %v", err)
	}
	logLevel, _ = findSetting(etcdResp.Settings, "log.level")
	if logLevel.Value != "debug" || logLevel.Source != "etcd" {
		t.Fatalf("log.level после SetEtcd = %+v, want debug/etcd", logLevel)
	}

	// Валидация настроек порталом действует и через MCP-клиент: oneof/range.
	if _, err := pc.SetEtcd(ctx, "s-billing-api", "log.level", "verbose"); err == nil {
		t.Fatal("SetEtcd(log.level=verbose): want error (правило oneof)")
	} else if !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "log.level") {
		t.Fatalf("SetEtcd(verbose) err = %v, want 400 и упоминание ключа", err)
	}
	if _, err := pc.SetEtcd(ctx, "s-billing-api", "http.port", "80"); err == nil {
		t.Fatal("SetEtcd(http.port=80): want error (правило range)")
	}

	// --- OrderResource → операция → active ---
	raw, err = pc.OrderResource(ctx, "s-billing-api", "memcached", "mcp-test-cache")
	if err != nil {
		t.Fatalf("OrderResource: %v", err)
	}
	var ordered domain.Operation
	if err := json.Unmarshal(raw, &ordered); err != nil {
		t.Fatalf("unmarshal ordered operation: %v", err)
	}
	if ordered.ID == "" || ordered.Type != workflow.TypeAddResource || ordered.ServiceID != "s-billing-api" || ordered.GroupID != "g-billing" {
		t.Fatalf("OrderResource вернул операцию %+v", ordered)
	}
	op := waitOperationActive(t, pc, ordered.ID)
	if op.Status != domain.OpActive {
		t.Fatalf("операция add_resource: status=%q error=%q, want active", op.Status, op.Error)
	}
	if op.Type != workflow.TypeAddResource || op.ServiceID != "s-billing-api" {
		t.Fatalf("операция = %+v", op)
	}

	// Ресурс появился в карточке сервиса.
	raw, err = pc.GetService(ctx, "s-billing-api")
	if err != nil {
		t.Fatalf("GetService после OrderResource: %v", err)
	}
	detail.Resources = nil
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("unmarshal detail #2: %v", err)
	}
	foundMC := false
	for _, r := range detail.Resources {
		if r.Type == "memcached" && r.Name == "mcp-test-cache" && r.Status == "active" {
			foundMC = true
		}
	}
	if !foundMC {
		t.Fatalf("ресурс memcached mcp-test-cache не появился: %+v", detail.Resources)
	}

	// --- ListOperations / GetOperation ---
	raw, err = pc.ListOperations(ctx, "g-billing")
	if err != nil {
		t.Fatalf("ListOperations: %v", err)
	}
	var opsResp struct {
		Operations []domain.Operation `json:"operations"`
	}
	if err := json.Unmarshal(raw, &opsResp); err != nil {
		t.Fatalf("unmarshal operations: %v", err)
	}
	foundNew, foundSeed := false, false
	for _, o := range opsResp.Operations {
		if o.GroupID != "g-billing" {
			t.Errorf("ListOperations(g-billing): операция чужой группы %+v", o)
		}
		if o.ID == ordered.ID {
			foundNew = true
		}
		if o.ID == "op-billing-api" {
			foundSeed = true
		}
	}
	if !foundNew || !foundSeed {
		t.Fatalf("ListOperations(g-billing): новая=%v seed=%v, want обе", foundNew, foundSeed)
	}
	raw, err = pc.GetOperation(ctx, ordered.ID)
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	var single domain.Operation
	if err := json.Unmarshal(raw, &single); err != nil {
		t.Fatalf("unmarshal single operation: %v", err)
	}
	if single.ID != ordered.ID || single.Status != domain.OpActive {
		t.Fatalf("GetOperation = %+v", single)
	}

	// --- GetPodLogs ---
	raw, err = pc.GetPodLogs(ctx, podID, "", "")
	if err != nil {
		t.Fatalf("GetPodLogs(%s): %v", podID, err)
	}
	var logsResp struct {
		Pod struct {
			ID string `json:"id"`
		} `json:"pod"`
		Logs []struct {
			ID      string `json:"id"`
			Level   string `json:"level"`
			Message string `json:"message"`
		} `json:"logs"`
	}
	if err := json.Unmarshal(raw, &logsResp); err != nil {
		t.Fatalf("unmarshal logs: %v", err)
	}
	if logsResp.Pod.ID != podID || len(logsResp.Logs) == 0 {
		t.Fatalf("GetPodLogs: pod=%q logs=%d, want непустые логи пода %s", logsResp.Pod.ID, len(logsResp.Logs), podID)
	}
	raw, err = pc.GetPodLogs(ctx, podID, "warn", "")
	if err != nil {
		t.Fatalf("GetPodLogs(level=warn): %v", err)
	}
	logsResp.Logs = nil
	if err := json.Unmarshal(raw, &logsResp); err != nil {
		t.Fatalf("unmarshal logs #2: %v", err)
	}
	if len(logsResp.Logs) == 0 {
		t.Fatalf("GetPodLogs(level=warn): пусто, want хотя бы один warn-лог пода %s", podID)
	}
	for _, l := range logsResp.Logs {
		if l.Level != "warn" {
			t.Errorf("GetPodLogs(level=warn) вернул лог уровня %q", l.Level)
		}
	}
	// since в будущем → логов нет; невалидный since → 400 портала.
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	raw, err = pc.GetPodLogs(ctx, podID, "", future)
	if err != nil {
		t.Fatalf("GetPodLogs(since=future): %v", err)
	}
	logsResp.Logs = nil
	if err := json.Unmarshal(raw, &logsResp); err != nil {
		t.Fatalf("unmarshal logs #3: %v", err)
	}
	if len(logsResp.Logs) != 0 {
		t.Errorf("GetPodLogs(since=future): %d логов, want 0", len(logsResp.Logs))
	}
	if _, err := pc.GetPodLogs(ctx, podID, "", "not-a-date"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("GetPodLogs(since=невалидный) err = %v, want 400", err)
	}

	// --- AIChat: info ---
	raw, err = pc.AIChat(ctx, "g-billing", "привет")
	if err != nil {
		t.Fatalf("AIChat(привет): %v", err)
	}
	var aiResp struct {
		Reply     string            `json:"reply"`
		Action    string            `json:"action"`
		Operation *domain.Operation `json:"operation"`
	}
	if err := json.Unmarshal(raw, &aiResp); err != nil {
		t.Fatalf("unmarshal AI info: %v", err)
	}
	if aiResp.Action != "info" || aiResp.Reply == "" || aiResp.Operation != nil {
		t.Fatalf("AIChat(привет) = %+v", aiResp)
	}

	// --- AIChat: create_service (агент ждёт завершения операции и возвращает отчёт) ---
	raw, err = pc.AIChat(ctx, "g-billing", "нужен новый сервис с постгресом")
	if err != nil {
		t.Fatalf("AIChat(create_service): %v", err)
	}
	aiResp = struct {
		Reply     string            `json:"reply"`
		Action    string            `json:"action"`
		Operation *domain.Operation `json:"operation"`
	}{}
	if err := json.Unmarshal(raw, &aiResp); err != nil {
		t.Fatalf("unmarshal AI create: %v", err)
	}
	if aiResp.Action != "create_service" {
		t.Fatalf("AIChat(create_service): action = %q", aiResp.Action)
	}
	if aiResp.Operation == nil {
		t.Fatalf("AIChat(create_service): operation = nil, reply = %q", aiResp.Reply)
	}
	if aiResp.Operation.Status != domain.OpActive || aiResp.Operation.Type != workflow.TypeCreateService {
		t.Fatalf("AIChat(create_service): operation = %+v, want active create_service", aiResp.Operation)
	}
	for _, want := range []string{"Виртуалка поднялась", "http://", "grpc://"} {
		if !strings.Contains(aiResp.Reply, want) {
			t.Errorf("Reply не содержит %q:\n%s", want, aiResp.Reply)
		}
	}
	// Новый сервис виден в каталоге.
	raw, err = pc.ListServices(ctx, "g-billing")
	if err != nil {
		t.Fatalf("ListServices после AI: %v", err)
	}
	if !strings.Contains(string(raw), `"id":"`+aiResp.Operation.ServiceID+`"`) {
		t.Errorf("новый сервис %s не найден в ListServices", aiResp.Operation.ServiceID)
	}
}

// TestPortalClientSessionAuthIntegration — режим готовой GAMMA_SESSION против
// настоящего портала: cookie из /api/login используется как есть; неверная
// сессия даёт 401.
func TestPortalClientSessionAuthIntegration(t *testing.T) {
	h := newPortalHarness(t)
	ctx := context.Background()

	// Логинимся вручную, как это делает пользователь для GAMMA_SESSION.
	loginBody := strings.NewReader(`{"login":"dev-billing","password":"demo"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.ts.URL+"/api/login", loginBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/login: код %d", resp.StatusCode)
	}
	var sid string
	for _, c := range resp.Cookies() {
		if c.Name == "gamma_session" {
			sid = c.Value
		}
	}
	if sid == "" {
		t.Fatal("портал не вернул cookie gamma_session")
	}

	// Клиент с готовой сессией (без GAMMA_USER/GAMMA_PASSWORD): логин не выполняется.
	pc, err := NewPortalClient(Config{BaseURL: h.ts.URL, Session: sid})
	if err != nil {
		t.Fatalf("NewPortalClient(Session): %v", err)
	}
	raw, err := pc.ListServices(ctx, "g-billing")
	if err != nil {
		t.Fatalf("ListServices с готовой сессией: %v", err)
	}
	if !strings.Contains(string(raw), "s-billing-api") {
		t.Fatalf("ListServices = %s", raw)
	}
	// Под этой сессией доступны и операции своих сервисов.
	if _, err := pc.GetEtcd(ctx, "s-billing-api"); err != nil {
		t.Fatalf("GetEtcd с готовой сессией: %v", err)
	}

	// Неверная/просроченная сессия: запрос доходит до портала и получает 401.
	bad, err := NewPortalClient(Config{BaseURL: h.ts.URL, Session: "dead-session"})
	if err != nil {
		t.Fatalf("NewPortalClient(bad session): %v", err)
	}
	if _, err := bad.ListServices(ctx, ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("ListServices с неверной сессией err = %v, want 401", err)
	}
}

func TestPortalClientRBAC(t *testing.T) {
	h := newPortalHarness(t)
	pc := h.client(t, "dev-billing", "demo")
	ctx := context.Background()

	// Чужие сервисы/операции/логи недоступны для управления через API → ошибка 403.
	forbidden := []struct {
		name string
		call func() ([]byte, error)
	}{
		{"GetEtcd чужого сервиса", func() ([]byte, error) { return pc.GetEtcd(ctx, "s-trading-matching") }},
		{"SetEtcd чужого сервиса", func() ([]byte, error) { return pc.SetEtcd(ctx, "s-trading-matching", "log.level", "debug") }},
		{"OrderResource чужого сервиса", func() ([]byte, error) { return pc.OrderResource(ctx, "s-trading-matching", "redis", "x") }},
		{"GetOperation чужой операции", func() ([]byte, error) { return pc.GetOperation(ctx, "op-trading-risk") }},
		{"RetryOperation чужой операции", func() ([]byte, error) { return pc.RetryOperation(ctx, "op-trading-risk") }},
		{"GetPodLogs чужого пода", func() ([]byte, error) { return pc.GetPodLogs(ctx, "pod-trading-matching-1", "", "") }},
		{"ListOperations чужой группы", func() ([]byte, error) { return pc.ListOperations(ctx, "g-trading") }},
		{"AIChat чужой группы", func() ([]byte, error) { return pc.AIChat(ctx, "g-trading", "привет") }},
	}
	for _, c := range forbidden {
		t.Run(c.name, func(t *testing.T) {
			_, err := c.call()
			if err == nil {
				t.Fatalf("%s: want error 403", c.name)
			}
			if !strings.Contains(err.Error(), "403") {
				t.Fatalf("%s: err = %v, want код 403", c.name, err)
			}
			if errors.Is(err, ErrNoSession) {
				t.Fatalf("%s: err = %v, не должен быть ErrNoSession", c.name, err)
			}
		})
	}

	// Базовая карточка чужого сервиса всё же доступна (read-only), без ресурсов/подов.
	raw, err := pc.GetService(ctx, "s-trading-matching")
	if err != nil {
		t.Fatalf("GetService(чужой): %v", err)
	}
	var foreign struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		IsOwn  bool   `json:"is_own"`
		Access struct {
			CanViewBasic bool `json:"can_view_basic"`
			CanViewFull  bool `json:"can_view_full"`
			CanManage    bool `json:"can_manage"`
		} `json:"access"`
		Resources []any `json:"resources"`
		Pods      []any `json:"pods"`
	}
	if err := json.Unmarshal(raw, &foreign); err != nil {
		t.Fatalf("unmarshal foreign card: %v", err)
	}
	if foreign.ID != "s-trading-matching" || foreign.Name != "Trading Matching" {
		t.Fatalf("foreign card = %+v", foreign)
	}
	if foreign.IsOwn || foreign.Access.CanViewFull || foreign.Access.CanManage || !foreign.Access.CanViewBasic {
		t.Fatalf("foreign access = %+v, want только базовая карточка", foreign)
	}
	if len(foreign.Resources) != 0 || len(foreign.Pods) != 0 {
		t.Fatalf("чужая карточка не должна содержать ресурсы/поды: resources=%d pods=%d", len(foreign.Resources), len(foreign.Pods))
	}

	// Свой сервис своей группой: retry seeded error-операции под lead-trading.
	pcTrading := h.client(t, "lead-trading", "demo")
	raw, err = pcTrading.RetryOperation(ctx, "op-trading-risk")
	if err != nil {
		t.Fatalf("RetryOperation(op-trading-risk) под lead-trading: %v", err)
	}
	var retried domain.Operation
	if err := json.Unmarshal(raw, &retried); err != nil {
		t.Fatalf("unmarshal retried operation: %v", err)
	}
	if retried.ID != "op-trading-risk" || retried.Status != domain.OpActive {
		t.Fatalf("RetryOperation = %+v, want active (error=%q)", retried, retried.Error)
	}
}

// ============================================================================
// Часть 3. MCP-сервер: tools/resources через протокол (in-process и HTTP)
// ============================================================================

// newMCPClient создаёт in-process MCP-клиент к NewServer(pc) и выполняет initialize.
func newMCPClient(t *testing.T, pc *PortalClient) *mcpclient.Client {
	t.Helper()
	srv := NewServer(pc)
	c, err := mcpclient.NewInProcessClient(srv)
	if err != nil {
		t.Fatalf("NewInProcessClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatalf("MCP client Start: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "gamma-mcp-test", Version: "1.0.0"}
	initReq.Params.Capabilities = mcp.ClientCapabilities{}
	initRes, err := c.Initialize(ctx, initReq)
	if err != nil {
		t.Fatalf("MCP initialize: %v", err)
	}
	if initRes.ServerInfo.Name != ServerName || initRes.ServerInfo.Version != ServerVersion {
		t.Fatalf("ServerInfo = %+v, want %s/%s", initRes.ServerInfo, ServerName, ServerVersion)
	}
	return c
}

func toolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, cnt := range res.Content {
		if tc, ok := cnt.(mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// callTool вызывает MCP-tool и возвращает (текст ответа, isError).
func callTool(t *testing.T, c *mcpclient.Client, name string, args map[string]any) (string, bool) {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := c.CallTool(ctx, req)
	if err != nil {
		t.Fatalf("CallTool(%s, %v): %v", name, args, err)
	}
	return toolText(t, res), res.IsError
}

func TestServerToolsAndResourcesInProcess(t *testing.T) {
	h := newPortalHarness(t)
	pc := h.client(t, "dev-billing", "demo")
	c := newMCPClient(t, pc)
	ctx := context.Background()

	// --- tools/list: все 10 tools + схемы ---
	toolsRes, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	wantTools := []string{
		"list_services", "get_service", "get_etcd_settings", "set_etcd_setting",
		"order_resource", "list_operations", "get_operation", "retry_operation",
		"get_pod_logs", "ai_chat",
	}
	byName := map[string]mcp.Tool{}
	for _, tool := range toolsRes.Tools {
		byName[tool.Name] = tool
	}
	for _, name := range wantTools {
		if _, ok := byName[name]; !ok {
			t.Errorf("в tools/list нет tool %q", name)
		}
	}
	if len(toolsRes.Tools) != len(wantTools) {
		t.Errorf("tools/list = %d инструментов, want %d", len(toolsRes.Tools), len(wantTools))
	}
	for name, tool := range byName {
		if tool.Description == "" {
			t.Errorf("tool %s: пустое описание", name)
		}
	}
	hasRequired := func(tool mcp.Tool, arg string) bool {
		for _, r := range tool.InputSchema.Required {
			if r == arg {
				return true
			}
		}
		return false
	}
	if hasRequired(byName["list_services"], "group_id") {
		t.Error("list_services: group_id должен быть необязательным")
	}
	if !hasRequired(byName["get_service"], "id") {
		t.Error("get_service: id должен быть обязательным")
	}
	if !hasRequired(byName["set_etcd_setting"], "service_id") || !hasRequired(byName["set_etcd_setting"], "key") || !hasRequired(byName["set_etcd_setting"], "value") {
		t.Error("set_etcd_setting: service_id/key/value должны быть обязательными")
	}
	if !hasRequired(byName["order_resource"], "service_id") || !hasRequired(byName["order_resource"], "type") {
		t.Error("order_resource: service_id/type должны быть обязательными")
	}
	if hasRequired(byName["order_resource"], "name") {
		t.Error("order_resource: name должен быть необязательным")
	}
	if !hasRequired(byName["get_pod_logs"], "pod_id") {
		t.Error("get_pod_logs: pod_id должен быть обязательным")
	}
	// enum типов ресурсов у order_resource.
	typeProp, ok := byName["order_resource"].InputSchema.Properties["type"].(map[string]any)
	if !ok {
		t.Fatalf("order_resource: properties.type = %#v", byName["order_resource"].InputSchema.Properties["type"])
	}
	enumVals, ok := typeProp["enum"].([]any)
	if !ok {
		t.Fatalf("order_resource: enum = %#v, want массив", typeProp["enum"])
	}
	enumSet := map[string]bool{}
	for _, v := range enumVals {
		if s, ok := v.(string); ok {
			enumSet[s] = true
		}
	}
	for _, rt := range []string{"postgres_db", "kafka_topic", "redis", "memcached"} {
		if !enumSet[rt] {
			t.Errorf("order_resource enum не содержит %q: %v", rt, enumVals)
		}
	}

	// --- tools/call: успешные сценарии ---
	t.Run("list_services", func(t *testing.T) {
		text, isErr := callTool(t, c, "list_services", map[string]any{"group_id": "g-billing"})
		if isErr {
			t.Fatalf("isError: %s", text)
		}
		if !strings.Contains(text, "s-billing-api") || !strings.Contains(text, "Billing API") {
			t.Fatalf("текст = %s", text)
		}
		var parsed struct {
			Services []struct {
				ID string `json:"id"`
			} `json:"services"`
		}
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			t.Fatalf("ответ не JSON: %v (%s)", err, text)
		}
		if len(parsed.Services) == 0 {
			t.Fatal("services пуст")
		}
	})
	t.Run("get_service", func(t *testing.T) {
		text, isErr := callTool(t, c, "get_service", map[string]any{"id": "s-billing-api"})
		if isErr {
			t.Fatalf("isError: %s", text)
		}
		if !strings.Contains(text, `"id":"s-billing-api"`) || !strings.Contains(text, "settings_schema") {
			t.Fatalf("текст = %s", text)
		}
	})
	t.Run("get_etcd_settings and set_etcd_setting", func(t *testing.T) {
		text, isErr := callTool(t, c, "get_etcd_settings", map[string]any{"service_id": "s-billing-api"})
		if isErr {
			t.Fatalf("isError: %s", text)
		}
		if !strings.Contains(text, `"log.level"`) || !strings.Contains(text, `"prefix":"/gamma/services/billing-api/config/"`) {
			t.Fatalf("get_etcd_settings = %s", text)
		}
		text, isErr = callTool(t, c, "set_etcd_setting", map[string]any{"service_id": "s-billing-api", "key": "log.level", "value": "warn"})
		if isErr {
			t.Fatalf("set_etcd_setting isError: %s", text)
		}
		if !strings.Contains(text, `"value":"warn"`) {
			t.Fatalf("set_etcd_setting = %s", text)
		}
		text, isErr = callTool(t, c, "get_etcd_settings", map[string]any{"service_id": "s-billing-api"})
		if isErr {
			t.Fatalf("get_etcd_settings #2 isError: %s", text)
		}
		var resp struct {
			Settings []struct {
				Key    string `json:"key"`
				Value  string `json:"value"`
				Source string `json:"source"`
			} `json:"settings"`
		}
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatalf("unmarshal etcd: %v", err)
		}
		found := false
		for _, s := range resp.Settings {
			if s.Key == "log.level" {
				found = true
				if s.Value != "warn" || s.Source != "etcd" {
					t.Fatalf("log.level после set = %+v", s)
				}
			}
		}
		if !found {
			t.Fatalf("log.level не найден: %s", text)
		}
		// Невалидное значение отклоняется порталом → tool error с 400.
		text, isErr = callTool(t, c, "set_etcd_setting", map[string]any{"service_id": "s-billing-api", "key": "log.level", "value": "verbose"})
		if !isErr || !strings.Contains(text, "400") {
			t.Fatalf("set_etcd_setting(verbose) = (%q, isError=%v), want isError с 400", text, isErr)
		}
	})
	t.Run("order_resource then get_operation until active", func(t *testing.T) {
		text, isErr := callTool(t, c, "order_resource", map[string]any{"service_id": "s-billing-api", "type": "memcached"})
		if isErr {
			t.Fatalf("order_resource isError: %s", text)
		}
		var op domain.Operation
		if err := json.Unmarshal([]byte(text), &op); err != nil {
			t.Fatalf("order_resource ответ не операция: %v (%s)", err, text)
		}
		if op.ID == "" || op.Type != workflow.TypeAddResource {
			t.Fatalf("order_resource = %+v", op)
		}
		// get_operation до active (имя ресурса не задано → workflow подставит billing-api-memcached).
		deadline := time.Now().Add(10 * time.Second)
		var last domain.Operation
		for {
			txt, isErr := callTool(t, c, "get_operation", map[string]any{"id": op.ID})
			if isErr {
				t.Fatalf("get_operation isError: %s", txt)
			}
			if err := json.Unmarshal([]byte(txt), &last); err != nil {
				t.Fatalf("get_operation ответ не операция: %v", err)
			}
			if last.Status == domain.OpActive || last.Status == domain.OpError {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("операция %s не завершилась: %q", op.ID, last.Status)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if last.Status != domain.OpActive {
			t.Fatalf("операция = %+v, want active (error=%q)", last, last.Error)
		}
		// list_operations содержит операцию.
		txt, isErr := callTool(t, c, "list_operations", map[string]any{"group_id": "g-billing"})
		if isErr || !strings.Contains(txt, op.ID) {
			t.Fatalf("list_operations = (%q, isError=%v), want операцию %s", txt, isErr, op.ID)
		}
		// В карточке сервиса появился memcached с именем по умолчанию.
		txt, isErr = callTool(t, c, "get_service", map[string]any{"id": "s-billing-api"})
		if isErr {
			t.Fatalf("get_service isError: %s", txt)
		}
		var detail struct {
			Resources []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"resources"`
		}
		if err := json.Unmarshal([]byte(txt), &detail); err != nil {
			t.Fatalf("unmarshal detail: %v", err)
		}
		found := false
		for _, r := range detail.Resources {
			if r.Type == "memcached" && r.Name == "billing-api-memcached" {
				found = true
			}
		}
		if !found {
			t.Fatalf("ресурс billing-api-memcached не появился: %+v", detail.Resources)
		}
	})
	t.Run("get_pod_logs", func(t *testing.T) {
		text, isErr := callTool(t, c, "get_pod_logs", map[string]any{"pod_id": "pod-billing-api-1", "level": "warn"})
		if isErr {
			t.Fatalf("get_pod_logs isError: %s", text)
		}
		var resp struct {
			Pod struct {
				ID string `json:"id"`
			} `json:"pod"`
			Logs []struct {
				Level   string `json:"level"`
				Message string `json:"message"`
			} `json:"logs"`
		}
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatalf("unmarshal logs: %v (%s)", err, text)
		}
		if resp.Pod.ID != "pod-billing-api-1" || len(resp.Logs) == 0 {
			t.Fatalf("get_pod_logs = %+v", resp)
		}
		for _, l := range resp.Logs {
			if l.Level != "warn" {
				t.Errorf("лог уровня %q при level=warn", l.Level)
			}
		}
		// Некорректный since отклоняется с понятной ошибкой (RFC3339).
		txt, isErr := callTool(t, c, "get_pod_logs", map[string]any{"pod_id": "pod-billing-api-1", "since": "not-a-date"})
		if !isErr || !strings.Contains(txt, "RFC3339") {
			t.Fatalf("get_pod_logs(bad since) = (%q, isError=%v), want isError про RFC3339", txt, isErr)
		}
	})
	t.Run("ai_chat", func(t *testing.T) {
		text, isErr := callTool(t, c, "ai_chat", map[string]any{"group_id": "g-billing", "message": "привет"})
		if isErr {
			t.Fatalf("ai_chat isError: %s", text)
		}
		var resp struct {
			Reply  string `json:"reply"`
			Action string `json:"action"`
		}
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatalf("ai_chat ответ не JSON: %v (%s)", err, text)
		}
		if resp.Action != "info" || resp.Reply == "" {
			t.Fatalf("ai_chat(привет) = %+v", resp)
		}
	})
	t.Run("ai_chat create_service", func(t *testing.T) {
		text, isErr := callTool(t, c, "ai_chat", map[string]any{"group_id": "g-billing", "message": "нужен новый сервис с постгресом"})
		if isErr {
			t.Fatalf("ai_chat(create) isError: %s", text)
		}
		var resp struct {
			Reply     string            `json:"reply"`
			Action    string            `json:"action"`
			Operation *domain.Operation `json:"operation"`
		}
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatalf("ai_chat ответ не JSON: %v (%s)", err, text)
		}
		if resp.Action != "create_service" || resp.Operation == nil || resp.Operation.Status != domain.OpActive {
			t.Fatalf("ai_chat(create) = %+v", resp)
		}
		if !strings.Contains(resp.Reply, "http://") || !strings.Contains(resp.Reply, "grpc://") {
			t.Errorf("Reply без адреса/ручек: %s", resp.Reply)
		}
	})

	// --- tools/call: ошибки ---
	t.Run("tool errors", func(t *testing.T) {
		// RBAC: чужой etcd → 403 в тексте ошибки tool.
		text, isErr := callTool(t, c, "get_etcd_settings", map[string]any{"service_id": "s-trading-matching"})
		if !isErr || !strings.Contains(text, "403") {
			t.Fatalf("get_etcd_settings(чужой) = (%q, isError=%v), want isError с 403", text, isErr)
		}
		text, isErr = callTool(t, c, "retry_operation", map[string]any{"id": "op-trading-risk"})
		if !isErr || !strings.Contains(text, "403") {
			t.Fatalf("retry_operation(чужой) = (%q, isError=%v), want isError с 403", text, isErr)
		}
		// Неизвестный сервис → 404.
		text, isErr = callTool(t, c, "get_service", map[string]any{"id": "no-such-service"})
		if !isErr || !strings.Contains(text, "404") {
			t.Fatalf("get_service(нет сервиса) = (%q, isError=%v), want isError с 404", text, isErr)
		}
		// Неизвестный тип ресурса: либо ошибка схемы (mcp-go), либо ошибка tool.
		req := mcp.CallToolRequest{}
		req.Params.Name = "order_resource"
		req.Params.Arguments = map[string]any{"service_id": "s-billing-api", "type": "oracle"}
		res, err := c.CallTool(ctx, req)
		if err == nil && (res == nil || !res.IsError) {
			t.Fatalf("order_resource(type=oracle): want ошибку (err=%v, res=%+v)", err, res)
		}
		// Отсутствие обязательного аргумента: ошибка протокола или tool-ошибка.
		req = mcp.CallToolRequest{}
		req.Params.Name = "get_service"
		req.Params.Arguments = map[string]any{}
		res2, err2 := c.CallTool(ctx, req)
		if err2 == nil && (res2 == nil || !res2.IsError) {
			t.Fatalf("get_service без id: want ошибку (err=%v, res=%+v)", err2, res2)
		}
	})

	// --- resources/list, resources/templates/list, resources/read ---
	t.Run("resources", func(t *testing.T) {
		resList, err := c.ListResources(ctx, mcp.ListResourcesRequest{})
		if err != nil {
			t.Fatalf("ListResources: %v", err)
		}
		var servicesRes *mcp.Resource
		for i := range resList.Resources {
			r := resList.Resources[i]
			if r.URI == ServicesResourceURI {
				servicesRes = &r
			}
		}
		if servicesRes == nil {
			t.Fatalf("ListResources не содержит %s: %+v", ServicesResourceURI, resList.Resources)
		}
		if servicesRes.Name != "Каталог сервисов" || servicesRes.MIMEType != "application/json" {
			t.Fatalf("ресурс gamma://services = %+v", servicesRes)
		}

		tplList, err := c.ListResourceTemplates(ctx, mcp.ListResourceTemplatesRequest{})
		if err != nil {
			t.Fatalf("ListResourceTemplates: %v", err)
		}
		if len(tplList.ResourceTemplates) != 1 {
			t.Fatalf("templates = %+v, want 1", tplList.ResourceTemplates)
		}
		tpl := tplList.ResourceTemplates[0]
		if tpl.URITemplate == nil || tpl.URITemplate.Raw() != ServiceResourceTemplate {
			t.Fatalf("template URI = %v, want %s", tpl.URITemplate, ServiceResourceTemplate)
		}
		if tpl.Name == "" || tpl.MIMEType != "application/json" {
			t.Fatalf("template = %+v", tpl)
		}

		read := func(uri string) (string, error) {
			rr, err := c.ReadResource(ctx, mcp.ReadResourceRequest{Params: mcp.ReadResourceParams{URI: uri}})
			if err != nil {
				return "", err
			}
			if len(rr.Contents) != 1 {
				return "", fmt.Errorf("contents = %d, want 1", len(rr.Contents))
			}
			tc, ok := rr.Contents[0].(mcp.TextResourceContents)
			if !ok {
				return "", fmt.Errorf("content type = %T, want TextResourceContents", rr.Contents[0])
			}
			if tc.URI != uri {
				return "", fmt.Errorf("content URI = %q, want %q", tc.URI, uri)
			}
			if tc.MIMEType != "application/json" {
				return "", fmt.Errorf("MIMEType = %q, want application/json", tc.MIMEType)
			}
			return tc.Text, nil
		}

		// Конкретный ресурс: каталог сервисов (JSON из ListServices).
		text, err := read(ServicesResourceURI)
		if err != nil {
			t.Fatalf("ReadResource(gamma://services): %v", err)
		}
		if !json.Valid([]byte(text)) {
			t.Fatalf("ресурс gamma://services — невалидный JSON: %s", text)
		}
		if !strings.Contains(text, "s-billing-api") || !strings.Contains(text, "s-trading-matching") {
			t.Fatalf("ресурс gamma://services не содержит сервисы: %s", text)
		}

		// Шаблон: карточка сервиса.
		text, err = read("gamma://services/s-billing-api")
		if err != nil {
			t.Fatalf("ReadResource(gamma://services/s-billing-api): %v", err)
		}
		if !json.Valid([]byte(text)) {
			t.Fatalf("ресурс карточки — невалидный JSON: %s", text)
		}
		if !strings.Contains(text, `"id":"s-billing-api"`) || !strings.Contains(text, "Billing API") {
			t.Fatalf("ресурс карточки = %s", text)
		}

		// Чужая карточка читается как базовая (read-only).
		text, err = read("gamma://services/s-trading-matching")
		if err != nil {
			t.Fatalf("ReadResource(чужая карточка): %v", err)
		}
		if !strings.Contains(text, "Trading Matching") || strings.Contains(text, `"resources"`) {
			t.Fatalf("чужая карточка в ресурсе = %s", text)
		}

		// Несуществующий сервис → ошибка чтения ресурса.
		if _, err := read("gamma://services/no-such-service"); err == nil {
			t.Fatal("ReadResource(несуществующий сервис): want error")
		}
	})
}

func TestServerNoSession(t *testing.T) {
	h := newPortalHarness(t)
	pc, err := NewPortalClient(Config{BaseURL: h.ts.URL}) // без сессии и без логина/пароля
	if err != nil {
		t.Fatalf("NewPortalClient: %v", err)
	}
	c := newMCPClient(t, pc)
	ctx := context.Background()

	// Tool возвращает понятную ошибку «нет сессии» (isError=true), а не падает.
	text, isErr := callTool(t, c, "list_services", map[string]any{})
	if !isErr || !strings.Contains(text, "нет сессии") {
		t.Fatalf("list_services без сессии = (%q, isError=%v), want isError «нет сессии»", text, isErr)
	}
	// Чтение ресурса — ошибка с тем же текстом.
	if _, err := c.ReadResource(ctx, mcp.ReadResourceRequest{Params: mcp.ReadResourceParams{URI: ServicesResourceURI}}); err == nil || !strings.Contains(err.Error(), "нет сессии") {
		t.Fatalf("ReadResource без сессии err = %v, want «нет сессии»", err)
	}
}

// TestServerStreamableHTTP — Streamable HTTP транспорт: /mcp на NewHTTPHandler.
func TestServerStreamableHTTP(t *testing.T) {
	h := newPortalHarness(t)
	pc := h.client(t, "dev-billing", "demo")
	srv := NewServer(pc)
	ts := httptest.NewServer(NewHTTPHandler(srv))
	defer ts.Close()
	ctx := context.Background()

	// Корень отдаёт служебную информацию о сервере.
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	rootBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: код %d, want 200", resp.StatusCode)
	}
	var rootInfo map[string]string
	if err := json.Unmarshal(rootBody, &rootInfo); err != nil {
		t.Fatalf("GET /: не JSON: %v (%s)", err, rootBody)
	}
	if rootInfo["name"] != ServerName || rootInfo["endpoint"] != "/mcp" {
		t.Fatalf("GET / = %v, want name=%s endpoint=/mcp", rootInfo, ServerName)
	}

	// Полноценный Streamable HTTP MCP-клиент на endpoint /mcp.
	c, err := mcpclient.NewStreamableHttpClient(ts.URL + "/mcp")
	if err != nil {
		t.Fatalf("NewStreamableHttpClient: %v", err)
	}
	defer c.Close()
	startCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Start(startCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "gamma-mcp-http-test", Version: "1.0.0"}
	initReq.Params.Capabilities = mcp.ClientCapabilities{}
	initRes, err := c.Initialize(ctx, initReq)
	if err != nil {
		t.Fatalf("Initialize по HTTP: %v", err)
	}
	if initRes.ServerInfo.Name != ServerName {
		t.Fatalf("ServerInfo = %+v", initRes.ServerInfo)
	}

	toolsRes, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools по HTTP: %v", err)
	}
	if len(toolsRes.Tools) != 10 {
		t.Fatalf("tools/list по HTTP = %d, want 10", len(toolsRes.Tools))
	}

	text, isErr := callTool(t, c, "list_services", map[string]any{"group_id": "g-billing"})
	if isErr {
		t.Fatalf("list_services по HTTP isError: %s", text)
	}
	if !strings.Contains(text, "s-billing-api") {
		t.Fatalf("list_services по HTTP = %s", text)
	}

	rr, err := c.ReadResource(ctx, mcp.ReadResourceRequest{Params: mcp.ReadResourceParams{URI: ServicesResourceURI}})
	if err != nil {
		t.Fatalf("ReadResource по HTTP: %v", err)
	}
	if len(rr.Contents) == 0 {
		t.Fatal("ReadResource по HTTP: пустые contents")
	}
	tc, ok := rr.Contents[0].(mcp.TextResourceContents)
	if !ok || !strings.Contains(tc.Text, "s-billing-api") {
		t.Fatalf("ReadResource по HTTP: %+v", rr.Contents[0])
	}
}
