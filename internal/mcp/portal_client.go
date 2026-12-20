// Package mcp реализует MCP-слой портала Gamma-IaaS: тонкий MCP-сервер
// (stdio и Streamable HTTP), который вызывает REST API портала и таким образом
// переиспользует его RBAC, квоты и валидацию настроек. Store напрямую не
// используется.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultBaseURL — адрес портала по умолчанию.
	DefaultBaseURL = "http://127.0.0.1:8080"
	// sessionCookie — имя cookie сессии портала.
	sessionCookie = "gamma_session"
	// maxErrorBody — сколько символов тела ошибки портала попадает в текст ошибки.
	maxErrorBody = 400
	// maxResponseBody — предел размера читаемого ответа портала.
	maxResponseBody = 8 << 20
	// defaultHTTPTimeout — per-request таймаут обычных запросов к порталу.
	defaultHTTPTimeout = 15 * time.Second
	// aiChatTimeout — per-request таймаут ai_chat: агент ждёт завершения операции.
	aiChatTimeout = 30 * time.Second
)

// ErrNoSession — у клиента нет сессии портала: не заданы ни GAMMA_SESSION,
// ни пара GAMMA_USER/GAMMA_PASSWORD.
var ErrNoSession = errors.New("нет сессии: задайте GAMMA_SESSION или GAMMA_USER/GAMMA_PASSWORD")

// Config — конфигурация клиента портала.
//
// Auth: если Session задан — используется как cookie gamma_session; иначе при
// заданных User и Password выполняется POST /api/login и сохраняется cookie
// gamma_session из ответа. Если не задано ничего — клиент создаётся, но его
// методы возвращают ErrNoSession.
type Config struct {
	BaseURL    string
	Session    string
	User       string
	Password   string
	HTTPClient *http.Client
}

// PortalClient — HTTP-клиент REST API портала Gamma-IaaS.
type PortalClient struct {
	baseURL  string
	session  string
	user     string
	password string
	http     *http.Client

	// reqTimeout — per-request таймаут обычных запросов; aiTimeout — для ai_chat.
	// Хранятся отдельно от http.Client.Timeout, чтобы общий клиентский таймаут
	// не обрезал длинный ai_chat (по умолчанию 15s / 30s).
	reqTimeout time.Duration
	aiTimeout  time.Duration
}

// NewPortalClient создаёт клиент портала.
//
// BaseURL по умолчанию — http://127.0.0.1:8080 (завершающий "/" отбрасывается).
// При заданных User/Password выполняется вход в портал (POST /api/login) и
// сохраняется cookie gamma_session; ошибка входа возвращается сразу.
func NewPortalClient(cfg Config) (*PortalClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("mcp: некорректный BaseURL %q (ожидается http(s)://host[:port], например %s)", cfg.BaseURL, DefaultBaseURL)
	}
	client := cfg.HTTPClient
	if client == nil {
		// Без глобального Timeout: таймауты задаются per-request в do()/AIChat,
		// иначе http.Client.Timeout (15s) обрезал бы ai_chat (30s).
		client = &http.Client{}
	}
	p := &PortalClient{
		baseURL:    base,
		session:    strings.TrimSpace(cfg.Session),
		user:       strings.TrimSpace(cfg.User),
		password:   cfg.Password,
		http:       client,
		reqTimeout: defaultHTTPTimeout,
		aiTimeout:  aiChatTimeout,
	}
	if p.session != "" {
		return p, nil
	}
	if p.user != "" && p.password != "" {
		loginCtx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()
		sid, err := p.login(loginCtx)
		if err != nil {
			return nil, err
		}
		p.session = sid
	}
	return p, nil
}

// login выполняет POST /api/login и возвращает значение cookie gamma_session.
func (p *PortalClient) login(ctx context.Context) (string, error) {
	body, err := json.Marshal(struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}{Login: p.user, Password: p.password})
	if err != nil {
		return "", fmt.Errorf("mcp: сериализация запроса входа: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/login", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("mcp: создание запроса входа: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("mcp: вход в портал: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return "", fmt.Errorf("mcp: вход в портал: чтение ответа: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("mcp: вход в портал: HTTP %d: %s", resp.StatusCode, truncateText(strings.TrimSpace(string(raw)), maxErrorBody))
	}
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c.Value, nil
		}
	}
	return "", fmt.Errorf("mcp: вход выполнен, но портал не вернул cookie %s", sessionCookie)
}

// do выполняет запрос к порталу с cookie сессии и возвращает сырое тело ответа.
// При не-2xx возвращается ошибка с кодом и телом, обрезанным до maxErrorBody рун.
func (p *PortalClient) do(ctx context.Context, method, path string, query url.Values, body any, timeout time.Duration) ([]byte, error) {
	if p.session == "" {
		return nil, ErrNoSession
	}
	if timeout <= 0 {
		timeout = p.reqTimeout
		if timeout <= 0 {
			timeout = defaultHTTPTimeout
		}
	}
	target := p.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("mcp: сериализация тела запроса: %w", err)
		}
		reader = bytes.NewReader(payload)
	}
	reqCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, method, target, reader)
	if err != nil {
		return nil, fmt.Errorf("mcp: создание запроса %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Cookie", sessionCookie+"="+p.session)

	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mcp: запрос %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return nil, fmt.Errorf("mcp: чтение ответа %s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := truncateText(strings.TrimSpace(string(raw)), maxErrorBody)
		if detail == "" {
			return nil, fmt.Errorf("mcp: портал вернул HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("mcp: портал вернул HTTP %d: %s", resp.StatusCode, detail)
	}
	return raw, nil
}

// truncateText обрезает строку до n рун, добавляя многоточие.
func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ListServices возвращает карточки сервисов (GET /api/services[?group=]).
func (p *PortalClient) ListServices(ctx context.Context, groupID string) ([]byte, error) {
	q := url.Values{}
	if groupID != "" {
		q.Set("group", groupID)
	}
	return p.do(ctx, http.MethodGet, "/api/services", q, nil, 0)
}

// GetService возвращает карточку сервиса (GET /api/services/{id}).
func (p *PortalClient) GetService(ctx context.Context, id string) ([]byte, error) {
	return p.do(ctx, http.MethodGet, "/api/services/"+url.PathEscape(id), nil, nil, 0)
}

// GetEtcd возвращает типизированные настройки сервиса (GET /api/services/{id}/etcd).
func (p *PortalClient) GetEtcd(ctx context.Context, serviceID string) ([]byte, error) {
	return p.do(ctx, http.MethodGet, "/api/services/"+url.PathEscape(serviceID)+"/etcd", nil, nil, 0)
}

// SetEtcd записывает значение настройки (PUT /api/services/{id}/etcd/{key}).
func (p *PortalClient) SetEtcd(ctx context.Context, serviceID, key, value string) ([]byte, error) {
	path := "/api/services/" + url.PathEscape(serviceID) + "/etcd/" + url.PathEscape(key)
	body := struct {
		Value string `json:"value"`
	}{Value: value}
	return p.do(ctx, http.MethodPut, path, nil, body, 0)
}

// OrderResource заказывает ресурс для сервиса (POST /api/services/{id}/resources).
// Возвращает операцию провижининга (202 Accepted).
func (p *PortalClient) OrderResource(ctx context.Context, serviceID, typ, name string) ([]byte, error) {
	path := "/api/services/" + url.PathEscape(serviceID) + "/resources"
	body := struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}{Type: typ, Name: name}
	return p.do(ctx, http.MethodPost, path, nil, body, 0)
}

// ListOperations возвращает операции провижининга (GET /api/operations[?group=]).
func (p *PortalClient) ListOperations(ctx context.Context, groupID string) ([]byte, error) {
	q := url.Values{}
	if groupID != "" {
		q.Set("group", groupID)
	}
	return p.do(ctx, http.MethodGet, "/api/operations", q, nil, 0)
}

// GetOperation возвращает операцию провижининга (GET /api/operations/{id}).
func (p *PortalClient) GetOperation(ctx context.Context, id string) ([]byte, error) {
	return p.do(ctx, http.MethodGet, "/api/operations/"+url.PathEscape(id), nil, nil, 0)
}

// RetryOperation перезапускает операцию в статусе error (POST /api/operations/{id}/retry).
func (p *PortalClient) RetryOperation(ctx context.Context, id string) ([]byte, error) {
	return p.do(ctx, http.MethodPost, "/api/operations/"+url.PathEscape(id)+"/retry", nil, nil, 0)
}

// GetPodLogs возвращает логи пода (GET /api/pods/{id}/logs[?level=&since=]).
// level — фильтр уровня (пусто — все), since — RFC3339 (пусто — без ограничения).
func (p *PortalClient) GetPodLogs(ctx context.Context, podID, level, since string) ([]byte, error) {
	q := url.Values{}
	if level != "" {
		q.Set("level", level)
	}
	if since != "" {
		q.Set("since", since)
	}
	return p.do(ctx, http.MethodGet, "/api/pods/"+url.PathEscape(podID)+"/logs", q, nil, 0)
}

// AIChat отправляет сообщение ИИ-помощнику (POST /api/ai/chat).
// Агент синхронно ждёт завершения операции (до ~10 с), поэтому у запроса
// отдельный таймаут aiChatTimeout (~30 с).
func (p *PortalClient) AIChat(ctx context.Context, groupID, message string) ([]byte, error) {
	body := struct {
		GroupID string `json:"group_id"`
		Message string `json:"message"`
	}{GroupID: groupID, Message: message}
	return p.do(ctx, http.MethodPost, "/api/ai/chat", nil, body, p.aiTimeout)
}
