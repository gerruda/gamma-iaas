package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestPortalClientTimeouts: обычные запросы используют reqTimeout (15s по
// умолчанию), а ai_chat — отдельный aiTimeout (30s); глобальный Timeout
// http.Client не должен обрезать длинный ai_chat.
func TestPortalClientTimeouts(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer slow.Close()

	pc, err := NewPortalClient(Config{BaseURL: slow.URL, Session: "test-session"})
	if err != nil {
		t.Fatalf("NewPortalClient: %v", err)
	}
	if pc.http.Timeout != 0 {
		t.Fatalf("дефолтный http.Client.Timeout = %v, want 0 (per-request таймауты)", pc.http.Timeout)
	}
	if pc.reqTimeout != defaultHTTPTimeout || pc.aiTimeout != aiChatTimeout {
		t.Fatalf("timeouts = %v/%v, want %v/%v", pc.reqTimeout, pc.aiTimeout, defaultHTTPTimeout, aiChatTimeout)
	}

	// Для быстрого теста уменьшаем per-request таймауты.
	pc.reqTimeout = 40 * time.Millisecond
	pc.aiTimeout = 400 * time.Millisecond
	ctx := context.Background()

	// Обычный запрос должен упасть по reqTimeout (~40ms), хотя сервер отвечает 120ms.
	start := time.Now()
	if _, err := pc.ListServices(ctx, ""); err == nil {
		t.Fatal("ListServices: want ошибку таймаута (40ms < 120ms)")
	} else if elapsed := time.Since(start); elapsed > 110*time.Millisecond {
		t.Fatalf("ListServices занял %v, want ~40ms (reqTimeout)", elapsed)
	}

	// ai_chat должен пережить reqTimeout и завершиться за aiTimeout (120ms < 400ms).
	if _, err := pc.AIChat(ctx, "g-billing", "привет"); err != nil {
		t.Fatalf("AIChat: %v (должен использовать aiTimeout, а не reqTimeout)", err)
	}
}
