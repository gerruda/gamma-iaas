// Package llm описывает LLM-клиент для ИИ-помощника Gamma-IaaS: разбор
// сообщения пользователя в Intent (действие + сервис + ресурсы).
//
// Реализации: StubLLM (детерминированные правила, офлайн-демо по умолчанию)
// и QwenLLM (OpenAI-совместимый HTTP API Qwen).
package llm

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// ResourceRequest — ресурс, запрошенный пользователем в сообщении.
type ResourceRequest struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

// Intent — результат разбора сообщения пользователя.
// Action: "create_service" | "add_resource" | "info".
type Intent struct {
	Action      string            `json:"action"`
	ServiceName string            `json:"service_name,omitempty"`
	RepoURL     string            `json:"repo_url,omitempty"`
	Resources   []ResourceRequest `json:"resources,omitempty"`
	Reply       string            `json:"reply,omitempty"`
}

// Client — интерфейс LLM-клиента: разбор намерения пользователя и имя реализации.
type Client interface {
	ParseIntent(ctx context.Context, groupContext, message string) (Intent, error)
	Name() string
}

// Config — конфигурация LLM-клиента.
//
// Provider: "stub" (офлайн-правила; значение по умолчанию) или "qwen".
// BaseURL/APIKey/Model/HTTPClient используются только для QwenLLM.
type Config struct {
	Provider   string
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

// New создаёт клиент по конфигурации: "stub" → StubLLM, "qwen" → QwenLLM
// (пустой APIKey — ошибка). Пустой Provider трактуется как "stub"
// (офлайн-демо по умолчанию).
func New(cfg Config) (Client, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "", "stub":
		return NewStub(), nil
	case "qwen":
		return NewQwen(cfg)
	default:
		return nil, fmt.Errorf("llm: неизвестный провайдер %q (поддерживаются: stub, qwen)", cfg.Provider)
	}
}
