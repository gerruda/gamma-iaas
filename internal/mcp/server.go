package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	// ServerName — имя MCP-сервера (возвращается клиенту в initialize).
	ServerName = "gamma-iaas-mcp"
	// ServerVersion — версия MCP-сервера.
	ServerVersion = "0.1.0"
	// ServicesResourceURI — URI конкретного ресурса «каталог сервисов».
	ServicesResourceURI = "gamma://services"
	// ServiceResourceTemplate — шаблон URI ресурса «карточка сервиса».
	ServiceResourceTemplate = "gamma://services/{id}"

	// servicesURIPrefix — префикс URI для разбора id из шаблона.
	servicesURIPrefix = "gamma://services/"
)

// allowedResourceTypes — типы ресурсов, допустимые к заказу через order_resource
// (совпадают с allowlist портала/движка провижининга).
var allowedResourceTypes = []string{"postgres_db", "kafka_topic", "redis", "memcached"}

// NewServer создаёт MCP-сервер Gamma-IaaS поверх REST API портала.
// Возможности: tools (10 инструментов) и resources (каталог сервисов и шаблон
// карточки сервиса). Авторизация — сессия портала, которую использует pc;
// RBAC, квоты и валидация настроек применяются самим порталом.
func NewServer(pc *PortalClient) *server.MCPServer {
	s := server.NewMCPServer(
		ServerName,
		ServerVersion,
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, true),
	)
	registerTools(s, pc)
	registerResources(s, pc)
	return s
}

// NewHTTPHandler возвращает http.Handler с MCP Streamable HTTP транспортом:
// endpoint /mcp, а на корне "/" — служебная JSON-информация о сервере.
func NewHTTPHandler(srv *server.MCPServer) http.Handler {
	streamable := server.NewStreamableHTTPServer(srv, server.WithEndpointPath("/mcp"))
	mux := http.NewServeMux()
	mux.Handle("/mcp", streamable)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"name":     ServerName,
			"version":  ServerVersion,
			"endpoint": "/mcp",
			"portal":   "REST API Gamma-IaaS (MCP — тонкий клиент, RBAC/квоты действуют)",
		})
	})
	return mux
}

// registerTools регистрирует 10 MCP-инструментов поверх PortalClient.
func registerTools(s *server.MCPServer, pc *PortalClient) {
	s.AddTool(mcp.NewTool("list_services",
		mcp.WithDescription("Список карточек сервисов портала Gamma-IaaS (свои и чужие; признак is_own и права — в поле access). Опционально — фильтр по группе."),
		mcp.WithString("group_id", mcp.Description("ID группы (например, g-billing); пусто — все доступные сервисы")),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		data, err := pc.ListServices(ctx, strings.TrimSpace(request.GetString("group_id", "")))
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("get_service",
		mcp.WithDescription("Карточка сервиса по ID: для своих — полная (ресурсы, поды, etcd-схема, proto), для чужих — только базовая (read-only)."),
		mcp.WithString("id", mcp.Description("ID сервиса (например, s-billing-api)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, terr := requiredArg(request, "id")
		if terr != nil {
			return terr, nil
		}
		data, err := pc.GetService(ctx, id)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("get_etcd_settings",
		mcp.WithDescription("Типизированные настройки etcd сервиса (ключ, тип, значение, дефолт, правила валидации, источник). Только для своих сервисов."),
		mcp.WithString("service_id", mcp.Description("ID сервиса (например, s-billing-api)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		serviceID, terr := requiredArg(request, "service_id")
		if terr != nil {
			return terr, nil
		}
		data, err := pc.GetEtcd(ctx, serviceID)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("set_etcd_setting",
		mcp.WithDescription("Изменить настройку сервиса в etcd. Значение валидируется схемой и правилами сервиса (тип, oneof, range, min/max). Только для своих сервисов."),
		mcp.WithString("service_id", mcp.Description("ID сервиса (например, s-billing-api)"), mcp.Required()),
		mcp.WithString("key", mcp.Description("Ключ настройки из схемы сервиса (например, log.level, http.port)"), mcp.Required()),
		mcp.WithString("value", mcp.Description("Новое значение (строка; будет проверено и нормализовано порталом)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		serviceID, terr := requiredArg(request, "service_id")
		if terr != nil {
			return terr, nil
		}
		key, terr := requiredArg(request, "key")
		if terr != nil {
			return terr, nil
		}
		value := request.GetString("value", "")
		if value == "" {
			return mcp.NewToolResultError(`параметр "value" обязателен`), nil
		}
		data, err := pc.SetEtcd(ctx, serviceID, key, value)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("order_resource",
		mcp.WithDescription("Заказать ресурс для своего сервиса (создаёт операцию провижининга add_resource; квота группы проверяется порталом/движком)."),
		mcp.WithString("service_id", mcp.Description("ID сервиса (например, s-billing-api)"), mcp.Required()),
		mcp.WithString("type", mcp.Description("Тип ресурса: postgres_db, kafka_topic, redis или memcached"), mcp.Required(), mcp.Enum(allowedResourceTypes...)),
		mcp.WithString("name", mcp.Description("Имя ресурса; пусто — будет подставлено <slug>-db/-topic/-cache/-memcached")),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		serviceID, terr := requiredArg(request, "service_id")
		if terr != nil {
			return terr, nil
		}
		typ := strings.TrimSpace(request.GetString("type", ""))
		if !isAllowedResourceType(typ) {
			return mcp.NewToolResultError(fmt.Sprintf("type должен быть одним из: %s", strings.Join(allowedResourceTypes, ", "))), nil
		}
		name := strings.TrimSpace(request.GetString("name", ""))
		data, err := pc.OrderResource(ctx, serviceID, typ, name)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("list_operations",
		mcp.WithDescription("Операции провижининга своих групп (статус, шаги, ошибка, результат). Опционально — фильтр по группе."),
		mcp.WithString("group_id", mcp.Description("ID группы (например, g-billing); пусто — все свои группы (admin — все)")),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		data, err := pc.ListOperations(ctx, strings.TrimSpace(request.GetString("group_id", "")))
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("get_operation",
		mcp.WithDescription("Операция провижининга по ID: статус, шаги, ошибка и отчёт (result) для своих групп."),
		mcp.WithString("id", mcp.Description("ID операции (например, op-billing-api)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, terr := requiredArg(request, "id")
		if terr != nil {
			return terr, nil
		}
		data, err := pc.GetOperation(ctx, id)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("retry_operation",
		mcp.WithDescription("Перезапустить операцию в статусе error (продолжит с места падения, done-шаги не переделываются). Только для своих групп."),
		mcp.WithString("id", mcp.Description("ID операции в статусе error (например, op-trading-risk)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, terr := requiredArg(request, "id")
		if terr != nil {
			return terr, nil
		}
		data, err := pc.RetryOperation(ctx, id)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("get_pod_logs",
		mcp.WithDescription("Логи пода сервиса (мок k8s). Доступно только для своих сервисов. Можно фильтровать по уровню и времени."),
		mcp.WithString("pod_id", mcp.Description("ID пода (например, pod-billing-api-1; список подов — в get_service)"), mcp.Required()),
		mcp.WithString("level", mcp.Description("Фильтр уровня: info, warn, error (пусто — все)")),
		mcp.WithString("since", mcp.Description("Начало периода в формате RFC3339 (например, 2026-01-02T15:04:05Z); пусто — без ограничения")),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		podID, terr := requiredArg(request, "pod_id")
		if terr != nil {
			return terr, nil
		}
		level := strings.TrimSpace(request.GetString("level", ""))
		since := strings.TrimSpace(request.GetString("since", ""))
		if since != "" {
			if _, err := time.Parse(time.RFC3339, since); err != nil {
				return mcp.NewToolResultError("since должен быть в формате RFC3339 (например, 2026-01-02T15:04:05Z)"), nil
			}
		}
		data, err := pc.GetPodLogs(ctx, podID, level, since)
		return toolResult(data, err), nil
	})

	s.AddTool(mcp.NewTool("ai_chat",
		mcp.WithDescription("Запрос ИИ-помощнику портала: создать сервис, добавить ресурсы или получить подсказку. Агент выполняет провижининг и возвращает отчёт (адрес, ручки, ссылки)."),
		mcp.WithString("group_id", mcp.Description("ID группы, в которой действует помощник (своя группа или любая для admin)"), mcp.Required()),
		mcp.WithString("message", mcp.Description("Сообщение пользователя (например, «нужен новый сервис с постгресом» или «добавь billing-api memcached»)"), mcp.Required()),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		groupID, terr := requiredArg(request, "group_id")
		if terr != nil {
			return terr, nil
		}
		message := strings.TrimSpace(request.GetString("message", ""))
		if message == "" {
			return mcp.NewToolResultError(`параметр "message" обязателен`), nil
		}
		data, err := pc.AIChat(ctx, groupID, message)
		return toolResult(data, err), nil
	})
}

// registerResources регистрирует ресурсы: каталог сервисов (конкретный URI) и
// шаблон карточки сервиса gamma://services/{id}.
func registerResources(s *server.MCPServer, pc *PortalClient) {
	s.AddResource(mcp.NewResource(
		ServicesResourceURI,
		"Каталог сервисов",
		mcp.WithMIMEType("application/json"),
		mcp.WithResourceDescription("Каталог сервисов портала Gamma-IaaS (JSON из GET /api/services; RBAC-флаги в access)"),
	), func(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		data, err := pc.ListServices(ctx, "")
		if err != nil {
			return nil, err
		}
		return []mcp.ResourceContents{mcp.TextResourceContents{
			URI:      request.Params.URI,
			MIMEType: "application/json",
			Text:     strings.TrimSpace(string(data)),
		}}, nil
	})

	s.AddResourceTemplate(mcp.NewResourceTemplate(
		ServiceResourceTemplate,
		"Карточка сервиса",
		mcp.WithTemplateMIMEType("application/json"),
		mcp.WithTemplateDescription("Карточка сервиса Gamma-IaaS по ID (JSON из GET /api/services/{id}): своя — полная, чужая — базовая read-only"),
	), func(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		id, err := serviceIDFromResourceURI(request.Params.URI)
		if err != nil {
			return nil, err
		}
		data, err := pc.GetService(ctx, id)
		if err != nil {
			return nil, err
		}
		return []mcp.ResourceContents{mcp.TextResourceContents{
			URI:      request.Params.URI,
			MIMEType: "application/json",
			Text:     strings.TrimSpace(string(data)),
		}}, nil
	})
}

// toolResult превращает ответ/ошибку PortalClient в результат MCP-tool:
// ошибка → isError=true с текстом ошибки, успех → сырой JSON портала.
func toolResult(data []byte, err error) *mcp.CallToolResult {
	if err != nil {
		return mcp.NewToolResultError(err.Error())
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		text = "{}"
	}
	return mcp.NewToolResultText(text)
}

// requiredArg читает обязательный строковый аргумент (с trim); пустое значение
// возвращает готовый tool-результат с ошибкой.
func requiredArg(request mcp.CallToolRequest, name string) (string, *mcp.CallToolResult) {
	val := strings.TrimSpace(request.GetString(name, ""))
	if val == "" {
		return "", mcp.NewToolResultError(fmt.Sprintf("параметр %q обязателен", name))
	}
	return val, nil
}

// isAllowedResourceType проверяет тип ресурса по allowlist.
func isAllowedResourceType(typ string) bool {
	for _, allowed := range allowedResourceTypes {
		if typ == allowed {
			return true
		}
	}
	return false
}

// serviceIDFromResourceURI извлекает ID сервиса из URI вида gamma://services/{id}.
func serviceIDFromResourceURI(uri string) (string, error) {
	if !strings.HasPrefix(uri, servicesURIPrefix) {
		return "", fmt.Errorf("некорректный URI ресурса %q: ожидается %s", uri, ServiceResourceTemplate)
	}
	raw := strings.TrimPrefix(uri, servicesURIPrefix)
	id, err := url.PathUnescape(raw)
	if err != nil {
		return "", fmt.Errorf("некорректный URI ресурса %q: %w", uri, err)
	}
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, "/?#") {
		return "", fmt.Errorf("некорректный URI ресурса %q: ожидается %s", uri, ServiceResourceTemplate)
	}
	return id, nil
}
