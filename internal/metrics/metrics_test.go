package metrics

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// scrape снимает /metrics и возвращает тело ответа (проверяя статус и content-type).
func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	rr := httptest.NewRecorder()
	m.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /metrics: код %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain (формат Prometheus)", ct)
	}
	return rr.Body.String()
}

// wantMetric проверяет наличие строки/подстроки в выдаче /metrics.
func wantMetric(t *testing.T, body, want string) {
	t.Helper()
	if !strings.Contains(body, want) {
		t.Errorf("/metrics не содержит %q\n--- body ---\n%s", want, body)
	}
}

func TestNewWithStoreAndHandler(t *testing.T) {
	st := store.NewMemory()
	if err := store.SeedDemo(st); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	m := New(st)

	// operationCollector считает операции seed по типу и статусу:
	// create_service active: op-billing-api, op-billing-worker, op-trading-matching;
	// create_service error: op-trading-risk; add_resource active: op-billing-api-redis.
	// (CounterVec без единого наблюдения серий не отдаёт — http-метрики появятся
	// после первого запроса через Wrap, см. ниже.)
	body := scrape(t, m)
	for _, want := range []string{
		"# HELP gamma_operations",
		"# TYPE gamma_operations gauge",
		`gamma_operations{status="active",type="create_service"} 3`,
		`gamma_operations{status="error",type="create_service"} 1`,
		`gamma_operations{status="active",type="add_resource"} 1`,
	} {
		wantMetric(t, body, want)
	}
	// Несуществующих комбинаций быть не должно.
	if strings.Contains(body, `gamma_operations{status="deleted"`) {
		t.Errorf("неожиданная серия gamma_operations для deleted:\n%s", body)
	}

	// Один запрос через Wrap — в /metrics появляются семейства http-метрик.
	h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	body = scrape(t, m)
	for _, want := range []string{
		"# HELP gamma_http_requests_total",
		"# TYPE gamma_http_requests_total counter",
		"# HELP gamma_http_request_duration_seconds",
		"# TYPE gamma_http_request_duration_seconds histogram",
		`gamma_http_requests_total{code="200",method="GET",route="/"} 1`,
		`gamma_http_request_duration_seconds_count{method="GET",route="/"} 1`,
		`gamma_operations{status="active",type="create_service"} 3`,
	} {
		wantMetric(t, body, want)
	}

	// Повторный scrape отдаёт те же значения (коллектор читает store на месте).
	again := scrape(t, m)
	if !strings.Contains(again, `gamma_operations{status="active",type="create_service"} 3`) {
		t.Errorf("повторный scrape изменил счётчики:\n%s", again)
	}
}

func TestNewWithNilStore(t *testing.T) {
	m := New(nil)

	// Без Store коллектор операций не регистрируется; до первого запроса реестр пуст,
	// но /metrics отвечает 200 (валидная, хоть и пустая, выдача Prometheus).
	body := scrape(t, m)
	if strings.Contains(body, "gamma_operations") {
		t.Errorf("при Store=nil коллектор операций не должен регистрироваться:\n%s", body)
	}

	// После запроса через Wrap появляется gamma_http_requests_total.
	h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	body = scrape(t, m)
	for _, want := range []string{
		"# HELP gamma_http_requests_total",
		"# TYPE gamma_http_requests_total counter",
		`gamma_http_requests_total{code="200",method="GET",route="/"} 1`,
	} {
		wantMetric(t, body, want)
	}
	if strings.Contains(body, "gamma_operations") {
		t.Errorf("при Store=nil не должно быть gamma_operations:\n%s", body)
	}
}

func TestWrapCountsMethodAndStatus(t *testing.T) {
	m := New(nil)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		case "/empty":
			// Ничего не пишем — статус по умолчанию должен считаться как 200.
		case "/created":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, "created")
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "fail")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	h := m.Wrap(next)

	do := func(method, path string) int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(method, path, nil))
		return rr.Code
	}

	if code := do(http.MethodGet, "/ok"); code != http.StatusOK {
		t.Fatalf("GET /ok: код %d, want 200 (ответ должен проходить без изменений)", code)
	}
	if code := do(http.MethodGet, "/empty"); code != http.StatusOK {
		t.Fatalf("GET /empty: код %d, want 200", code)
	}
	if code := do(http.MethodPost, "/created"); code != http.StatusCreated {
		t.Fatalf("POST /created: код %d, want 201", code)
	}
	if code := do(http.MethodPost, "/created"); code != http.StatusCreated {
		t.Fatalf("POST /created #2: код %d, want 201", code)
	}
	if code := do(http.MethodDelete, "/nocontent"); code != http.StatusNoContent {
		t.Fatalf("DELETE /nocontent: код %d, want 204", code)
	}
	if code := do(http.MethodPut, "/fail"); code != http.StatusInternalServerError {
		t.Fatalf("PUT /fail: код %d, want 500", code)
	}
	if code := do(http.MethodGet, "/missing"); code != http.StatusNotFound {
		t.Fatalf("GET /missing: код %d, want 404", code)
	}

	body := scrape(t, m)
	for _, want := range []string{
		`gamma_http_requests_total{code="200",method="GET",route="other"} 2`,
		`gamma_http_requests_total{code="404",method="GET",route="other"} 1`,
		`gamma_http_requests_total{code="201",method="POST",route="other"} 2`,
		`gamma_http_requests_total{code="204",method="DELETE",route="other"} 1`,
		`gamma_http_requests_total{code="500",method="PUT",route="other"} 1`,
		`gamma_http_request_duration_seconds_count{method="GET",route="other"} 3`,
		`gamma_http_request_duration_seconds_count{method="POST",route="other"} 2`,
		`gamma_http_request_duration_seconds_count{method="DELETE",route="other"} 1`,
		`gamma_http_request_duration_seconds_count{method="PUT",route="other"} 1`,
	} {
		wantMetric(t, body, want)
	}
}

// TestNormalizeRoute — нормализация маршрутов для метки route: ID/ключи
// сворачиваются в {id}/{key}, статика — в /static/*, неизвестное — "other".
func TestNormalizeRoute(t *testing.T) {
	cases := map[string]string{
		"/":                                "/",
		"/login":                           "/login",
		"/healthz":                         "/healthz",
		"/metrics":                         "/metrics",
		"/static/app.js":                   "/static/*",
		"/static/style.css":                "/static/*",
		"/static/favicon.svg":              "/static/*",
		"/services/svc-billing":            "/services/{id}",
		"/services/s-billing-api":          "/services/{id}",
		"/api/login":                       "/api/login",
		"/api/logout":                      "/api/logout",
		"/api/me":                          "/api/me",
		"/api/groups":                      "/api/groups",
		"/api/services":                    "/api/services",
		"/api/services/s-billing-api":      "/api/services/{id}",
		"/api/services/s-billing-api/etcd": "/api/services/{id}/etcd",
		"/api/services/s-billing-api/etcd/log.level": "/api/services/{id}/etcd/{key}",
		"/api/services/s-billing-api/etcd/watch":     "/api/services/{id}/etcd/watch",
		"/api/services/s-billing-api/resources":      "/api/services/{id}/resources",
		"/api/resources/res-1":                       "/api/resources/{id}",
		"/api/pods/s-billing-api-0/logs":             "/api/pods/{id}/logs",
		"/api/operations":                            "/api/operations",
		"/api/operations/op-123":                     "/api/operations/{id}",
		"/api/operations/op-123/retry":               "/api/operations/{id}/retry",
		"/api/ai/chat":                               "/api/ai/chat",
		"/api/reconcile":                             "/api/reconcile",
		"/api/onboarding":                            "/api/onboarding",
		"/wp-login.php":                              "other",
		"/api/unknown/thing":                         "other",
		"/services/a/b":                              "other",
		"/api/services/s-billing-api/unknown":        "other",
		"/api/pods/p1/other":                         "other",
		"/api/operations/op-1/other":                 "other",
	}
	for path, want := range cases {
		if got := normalizeRoute(path); got != want {
			t.Errorf("normalizeRoute(%q) = %q, want %q", path, got, want)
		}
	}
}

// plainResponseWriter — ResponseWriter БЕЗ http.Flusher (для проверки безопасного
// Flush-проксирования в statusRecorder).
type plainResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (w *plainResponseWriter) Header() http.Header         { return w.header }
func (w *plainResponseWriter) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *plainResponseWriter) WriteHeader(code int)        { w.code = code }

func TestStatusRecorderFlusher(t *testing.T) {
	// Компиляционная проверка: обёртка обязана реализовывать http.Flusher (SSE).
	var _ http.Flusher = (*statusRecorder)(nil)

	t.Run("flush proxied to underlying flusher", func(t *testing.T) {
		rr := httptest.NewRecorder() // реализует http.Flusher
		rec := &statusRecorder{ResponseWriter: rr, status: http.StatusOK}
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.Write([]byte("event: ping\ndata: 1\n\n"))
		rec.Flush()
		if !rr.Flushed {
			t.Fatal("Flush не дошёл до underlying http.Flusher")
		}
		if rec.status != http.StatusOK {
			t.Fatalf("rec.status = %d, want 200", rec.status)
		}
		if got := rr.Body.String(); got != "event: ping\ndata: 1\n\n" {
			t.Fatalf("body = %q", got)
		}
	})

	t.Run("underlying without flusher does not panic", func(t *testing.T) {
		pw := &plainResponseWriter{header: http.Header{}}
		if _, ok := any(pw).(http.Flusher); ok {
			t.Fatal("plainResponseWriter не должен реализовывать http.Flusher")
		}
		rec := &statusRecorder{ResponseWriter: pw, status: http.StatusOK}
		rec.WriteHeader(http.StatusTeapot)
		_, _ = rec.Write([]byte("x"))
		rec.Flush() // no-op, без паники
		if rec.status != http.StatusTeapot || pw.code != http.StatusTeapot {
			t.Fatalf("статус: rec=%d underlying=%d, want 418", rec.status, pw.code)
		}
		if pw.body.String() != "x" {
			t.Fatalf("body = %q, want x", pw.body.String())
		}
	})

	t.Run("WriteHeader remembers last status", func(t *testing.T) {
		pw := &plainResponseWriter{header: http.Header{}}
		rec := &statusRecorder{ResponseWriter: pw, status: http.StatusOK}
		rec.WriteHeader(http.StatusCreated)
		if rec.status != http.StatusCreated {
			t.Fatalf("rec.status = %d, want 201", rec.status)
		}
	})

	t.Run("SSE through Wrap keeps http.Flusher", func(t *testing.T) {
		m := New(nil)
		var handlerSawFlusher bool
		h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f, ok := w.(http.Flusher)
			if !ok {
				t.Error("обёрнутый ResponseWriter не поддерживает http.Flusher (сломан SSE)")
				return
			}
			handlerSawFlusher = true
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: tick\ndata: 1\n\n")
			f.Flush()
			_, _ = io.WriteString(w, "event: tick\ndata: 2\n\n")
			f.Flush()
		}))

		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/services/s-billing-api/etcd/watch", nil))
		if !handlerSawFlusher {
			t.Fatal("обработчик не увидел http.Flusher")
		}
		if !rr.Flushed {
			t.Fatal("SSE-поток не флашился через Wrap")
		}
		body := rr.Body.String()
		if !strings.Contains(body, "data: 1") || !strings.Contains(body, "data: 2") {
			t.Fatalf("SSE body = %q, want оба события", body)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("Content-Type = %q, want text/event-stream", ct)
		}
		// Запрос учтён в метриках (SSE-watch — отдельный маршрут).
		wantMetric(t, scrape(t, m), `gamma_http_requests_total{code="200",method="GET",route="/api/services/{id}/etcd/watch"} 1`)
	})
}

// fakeOpsStore — минимальный fake Store для проверки веток operationCollector:
// ошибка ListOperationsByStatus и операция с пустым Type.
type fakeOpsStore struct {
	store.Store
	byStatus map[domain.OperationStatus][]domain.Operation
	errFor   domain.OperationStatus
}

func (f *fakeOpsStore) ListOperationsByStatus(st domain.OperationStatus) ([]domain.Operation, error) {
	if st == f.errFor {
		return nil, errors.New("boom")
	}
	return f.byStatus[st], nil
}

func TestOperationCollectorErrorsAndUnknownType(t *testing.T) {
	fake := &fakeOpsStore{
		byStatus: map[domain.OperationStatus][]domain.Operation{
			domain.OpActive: {
				{ID: "op-1", Type: "create_service", Status: domain.OpActive},
				{ID: "op-2", Type: "create_service", Status: domain.OpActive},
			},
			domain.OpError: {
				{ID: "op-3", Type: "", Status: domain.OpError}, // пустой тип → "unknown"
				{ID: "op-4", Type: "add_resource", Status: domain.OpError},
			},
		},
		errFor: domain.OpProvisioning, // этот статус «падает» — коллектор должен продолжить
	}
	m := New(fake)
	body := scrape(t, m)

	for _, want := range []string{
		`gamma_operations{status="active",type="create_service"} 2`,
		`gamma_operations{status="error",type="unknown"} 1`,
		`gamma_operations{status="error",type="add_resource"} 1`,
	} {
		wantMetric(t, body, want)
	}
	if strings.Contains(body, `status="provisioning"`) {
		t.Errorf("для «падающего» статуса не должно быть серий:\n%s", body)
	}
}
