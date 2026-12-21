package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// accessLogCapture — тестовый приёмник access-log.
type accessLogCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *accessLogCapture) printf(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *accessLogCapture) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func TestAccessLogRecordsRequests(t *testing.T) {
	srv, _ := newTestServer(t)
	var cap accessLogCapture
	srv.logAccessf = cap.printf

	// 1) Сканер: неизвестный путь + query (query не должен попасть в лог).
	rr := doReq(srv.Handler(), "GET", "/wp-login.php?secret=1", "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /wp-login.php: status=%d, want 404", rr.Code)
	}
	// 2) Логин (без сессии → user=-) и запрос с сессией (user=dev-billing).
	cookie := loginAs(t, srv, "dev-billing")
	rr = doReq(srv.Handler(), "GET", "/api/me", "", cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me: status=%d, want 200", rr.Code)
	}
	// 3) Служебные пути не логируются.
	doReq(srv.Handler(), "GET", "/healthz", "", nil)
	doReq(srv.Handler(), "GET", "/metrics", "", nil)

	lines := cap.all()
	var scan404, me, login string
	for _, l := range lines {
		switch {
		case strings.Contains(l, `path="/wp-login.php"`):
			scan404 = l
		case strings.Contains(l, `path="/api/me"`):
			me = l
		case strings.Contains(l, `path="/api/login"`):
			login = l
		}
	}
	if scan404 == "" || me == "" || login == "" {
		t.Fatalf("в access-log нет ожидаемых строк:\n%s", strings.Join(lines, "\n"))
	}
	for _, want := range []string{"access remote=192.0.2.1", "method=GET", "status=404", "user=-"} {
		if !strings.Contains(scan404, want) {
			t.Errorf("404-строка не содержит %q: %s", want, scan404)
		}
	}
	if strings.Contains(scan404, "secret=1") {
		t.Errorf("query попал в access-log: %s", scan404)
	}
	for _, want := range []string{"method=GET", "status=200", "user=dev-billing"} {
		if !strings.Contains(me, want) {
			t.Errorf("строка /api/me не содержит %q: %s", want, me)
		}
	}
	if !strings.Contains(login, "status=200") || !strings.Contains(login, "user=-") {
		t.Errorf("строка /api/login: %s", login)
	}
	for _, l := range lines {
		if strings.Contains(l, "/healthz") || strings.Contains(l, "/metrics") {
			t.Errorf("служебный путь попал в access-log: %s", l)
		}
	}
}

func TestAccessLogSanitizesUAAndPath(t *testing.T) {
	srv, _ := newTestServer(t)
	var cap accessLogCapture
	srv.logAccessf = cap.printf

	req := httptest.NewRequest(http.MethodGet, "/nope", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("User-Agent", "evil\nX-Injected: 1")
	srv.Handler().ServeHTTP(httptest.NewRecorder(), req)

	lines := cap.all()
	if len(lines) != 1 {
		t.Fatalf("получено %d строк, want 1: %v", len(lines), lines)
	}
	l := lines[0]
	if strings.Contains(l, "\n") {
		t.Errorf("в строке лога есть сырой перевод строки: %q", l)
	}
	if !strings.Contains(l, `remote=203.0.113.9`) || !strings.Contains(l, `status=404`) {
		t.Errorf("строка лога: %s", l)
	}
	if !strings.Contains(l, `ua="evil\nX-Injected: 1"`) {
		t.Errorf("UA не экранирован: %s", l)
	}
}

func TestAccessLogWriterFlusherAndStatus(t *testing.T) {
	var _ http.Flusher = (*accessLogResponseWriter)(nil)
	rr := httptest.NewRecorder()
	w := &accessLogResponseWriter{ResponseWriter: rr, status: http.StatusOK}
	w.WriteHeader(http.StatusCreated)
	if _, err := w.Write([]byte("abc")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	w.Flush()
	if w.status != http.StatusCreated || rr.Code != http.StatusCreated {
		t.Errorf("status: w=%d rr=%d, want 201", w.status, rr.Code)
	}
	if w.bytes != 3 {
		t.Errorf("bytes = %d, want 3", w.bytes)
	}
	if !rr.Flushed {
		t.Error("Flush не дошёл до underlying http.Flusher")
	}
}
