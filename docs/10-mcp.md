# 10. MCP-сервер Gamma-IaaS (`gamma-mcp`)

**MCP** (Model Context Protocol) — открытый протокол, по которому LLM-клиенты
(Claude Desktop, Cursor и др.) подключают внешние инструменты и ресурсы.
`gamma-mcp` — **тонкий MCP-слой** над порталом Gamma-IaaS: отдельный бинарь
`cmd/gamma-mcp` + пакет `internal/mcp`.

```
MCP-клиент (Claude Desktop / Cursor / …)
        │  stdio (JSON-RPC)  или  Streamable HTTP: http://host:8090/mcp
        ▼
   gamma-mcp  (internal/mcp: 10 tools + 2 resources)
        │  HTTP + cookie gamma_session (REST API портала)
        ▼
   портал Gamma-IaaS (internal/server)
        │  RBAC · квоты · валидация настроек · workflow · агент · аудит
        ▼
   store (memory/…) · etcdx · ИИ-помощник · метрики
```

Важно: MCP-сервер **не работает с `store` напрямую** — он вызывает REST API
портала. Поэтому для MCP-клиента действуют ровно те же права **RBAC**, **квоты**,
**валидация etcd-настроек** (`oneof`/`range`/`min`/`max`), идемпотентность
операций и аудит, что и для веб-интерфейса. Нужного пользователя задаёт
**сессия портала**, переданная в `gamma-mcp`.

## Быстрый старт

1. Запустите портал (memory-режим, без внешних сервисов):

   ```bash
   go run ./cmd/portal            # HTTP :8080, gRPC :50051
   ```

2. Соберите MCP-сервер:

   ```bash
   go build -o bin/gamma-mcp ./cmd/gamma-mcp
   ```

3. Задайте доступ к порталу (см. «Конфигурация» ниже) и запустите `gamma-mcp`
   в нужном транспорте:
   - **stdio** — для Claude Desktop / Cursor: `bin/gamma-mcp` (без флагов);
   - **Streamable HTTP** — для удалённых/веб-клиентов:
     `bin/gamma-mcp --http :8090` → endpoint `http://<host>:8090/mcp`.

> В stdio-режиме **stdout занят JSON-RPC протоколом**: `gamma-mcp` пишет логи
> только в `stderr`. Не добавляйте в stdout посторонний вывод (не оборачивайте
> команду в скрипты, печатающие в stdout).

## Конфигурация

| Переменная / флаг | Назначение | По умолчанию |
|---|---|---|
| `GAMMA_BASE_URL` / `--base-url` | Базовый URL портала REST API | `http://127.0.0.1:8080` |
| `GAMMA_SESSION` | Готовая cookie-сессия портала (`gamma_session`) | — |
| `GAMMA_USER` + `GAMMA_PASSWORD` | Логин/пароль демо-аккаунта: `gamma-mcp` сам выполнит `POST /api/login` и сохранит cookie | — |
| `--http` | Адрес Streamable HTTP (например, `:8090`); пусто — stdio | `""` (stdio) |

- `--base-url` переопределяет `GAMMA_BASE_URL`.
- Авторизация: если задан `GAMMA_SESSION` — используется он; иначе при заданных
  `GAMMA_USER` и `GAMMA_PASSWORD` выполняется вход в портал. Если не задано
  ничего — `gamma-mcp` запустится, но вызовы портала будут возвращать
  понятную ошибку: `нет сессии: задайте GAMMA_SESSION или GAMMA_USER/GAMMA_PASSWORD`.
- Пример переменных — в [`.env.example`](../.env.example). `gamma-mcp` читает
  окружение процесса, `.env`-файл сам не загружает (используйте `export`,
  `env $(cat .env | xargs) bin/gamma-mcp` или конфиг MCP-клиента).

Как получить `GAMMA_SESSION` вручную (cookie живёт 24 часа):

```bash
curl -s -c .cookie -H 'Content-Type: application/json' \
  -d '{"login":"dev-billing","password":"demo"}' http://127.0.0.1:8080/api/login >/dev/null
awk '/gamma_session/{print $7}' .cookie        # → значение для GAMMA_SESSION
```

Демо-аккаунты (пароль `demo`): `admin`, `lead-billing`, `dev-billing`,
`lead-trading`, `dev-trading`. Для `add_resource` и управления нужны сервисы
своей группы; чужие доступны только как базовая карточка.

## Транспорт 1: stdio (Claude Desktop / Cursor)

Запуск: `bin/gamma-mcp` с переменными окружения. Пример для Claude Desktop
(`claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "gamma-iaas": {
      "command": "/opt/gamma-iaas/bin/gamma-mcp",
      "args": [],
      "env": {
        "GAMMA_BASE_URL": "http://127.0.0.1:8080",
        "GAMMA_USER": "dev-billing",
        "GAMMA_PASSWORD": "demo"
      }
    }
  }
}
```

Для Cursor — аналогичный блок `mcpServers` в `.cursor/mcp.json` (или
`~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "gamma-iaas": {
      "command": "/opt/gamma-iaas/bin/gamma-mcp",
      "args": ["--base-url", "http://127.0.0.1:8080"],
      "env": { "GAMMA_SESSION": "<значение cookie gamma_session>" }
    }
  }
}
```

Альтернатива с уже полученной сессией: `GAMMA_SESSION` вместо
`GAMMA_USER`/`GAMMA_PASSWORD`.

## Транспорт 2: Streamable HTTP

```bash
GAMMA_BASE_URL=http://127.0.0.1:8080 \
GAMMA_USER=dev-billing GAMMA_PASSWORD=demo \
bin/gamma-mcp --http :8090
# MCP endpoint: http://<host>:8090/mcp   (GET / — служебная JSON-информация)
```

Подключение в MCP-клиенте, поддерживающем Streamable HTTP (например, Cursor):

```json
{
  "mcpServers": {
    "gamma-iaas-http": { "url": "http://127.0.0.1:8090/mcp" }
  }
}
```

Если портал и `gamma-mcp` на разных хостах, укажите `--base-url` (или
`GAMMA_BASE_URL`) на адрес портала, доступный с машины `gamma-mcp`, и
откройте `:8090` только в доверенной сети (см. «Ограничения»).

## Tools (10 инструментов)

Все инструменты возвращают **сырой JSON портала** в текстовом содержимом
результата; ошибки портала (4xx/5xx, сеть, отсутствие сессии) возвращаются как
результат MCP-инструмента с `isError: true` и текстом ошибки (код + тело ответа
портала, обрезанное до ~400 символов).

| Tool | Аргументы | Что делает (REST API портала) |
|---|---|---|
| `list_services` | `group_id` (опц.) | `GET /api/services[?group=]` — каталог карточек: свои и чужие (`is_own`, `access`) |
| `get_service` | `id` (обяз.) | `GET /api/services/{id}` — своя карточка полностью (ресурсы, поды, схема etcd, proto), чужая — базовая read-only |
| `get_etcd_settings` | `service_id` (обяз.) | `GET /api/services/{id}/etcd` — типизированные настройки: ключ, тип, значение, дефолт, правила, источник |
| `set_etcd_setting` | `service_id`, `key`, `value` (обяз.) | `PUT /api/services/{id}/etcd/{key}` — значение проверяется схемой и правилами (`oneof`/`range`/`min`/`max`), нормализуется и пишется в etcd |
| `order_resource` | `service_id`, `type` (обяз.), `name` (опц.) | `POST /api/services/{id}/resources` — заказ ресурса (`postgres_db`/`kafka_topic`/`redis`/`memcached`), создаёт операцию `add_resource`; квота группы проверяется движком |
| `list_operations` | `group_id` (опц.) | `GET /api/operations[?group=]` — операции провижининга своих групп |
| `get_operation` | `id` (обяз.) | `GET /api/operations/{id}` — статус, шаги, ошибка, `result` (адрес/ручки/ссылки) |
| `retry_operation` | `id` (обяз.) | `POST /api/operations/{id}/retry` — перезапуск операции в статусе `error` (продолжает с места падения) |
| `get_pod_logs` | `pod_id` (обяз.), `level`, `since` (опц.) | `GET /api/pods/{id}/logs[?level=&since=]` — логи пода (мок k8s); `since` — RFC3339 |
| `ai_chat` | `group_id`, `message` (обяз.) | `POST /api/ai/chat` — ИИ-помощник: создать сервис / добавить ресурсы / подсказка; агент ждёт завершения операции и возвращает отчёт |

`order_resource`: `type` ограничен enum `postgres_db | kafka_topic | redis |
memcached` (как в портале и workflow). Пустое `name` — движок подставит имя по
умолчанию: `<slug>-db`, `<slug>-topic`, `<slug>-cache`, `<slug>-memcached`.

`get_pod_logs`: `since` проверяется на формат RFC3339 (`2026-01-02T15:04:05Z`)
до запроса; `level` — точное совпадение (`info`, `warn`, `error`).

### Примеры сценариев

- **Каталог и карточка:** `list_services {"group_id":"g-billing"}` →
  `get_service {"id":"s-billing-api"}` (в ответе — `resources`, `pods`,
  `settings_schema`).
- **Настройка etcd:** `set_etcd_setting {"service_id":"s-billing-api","key":"log.level","value":"debug"}`
  → `get_etcd_settings {"service_id":"s-billing-api"}` (значение `debug`,
  `source: "etcd"`). Невалидное значение (`verbose` для `oneof`-правила,
  `http.port=80` для `range`) вернёт ошибку 400 с понятным текстом.
- **Заказ ресурса:** `order_resource {"service_id":"s-billing-api","type":"memcached"}`
  → в ответе операция (`id`, `status`); далее `get_operation {"id":"<id>"}`
  до `active` — ресурс появится в `get_service` и `list_operations`.
- **Логи:** `get_pod_logs {"pod_id":"pod-billing-api-1","level":"warn"}`.
- **ИИ-помощник:** `ai_chat {"group_id":"g-billing","message":"нужен новый сервис с постгресом"}`
  → в ответе `action: "create_service"`, `operation` (статус `active`) и `reply`
  с адресом, ручками (`http://…`, `grpc://…`) и ссылками.
- **Retry:** под `dev-trading` → `retry_operation {"id":"op-trading-risk"}` —
  seeded-операция продолжится с шага `ansible_bootstrap` и станет `active`.

## Resources (2 точки)

| URI | Имя | MIME | Источник |
|---|---|---|---|
| `gamma://services` | Каталог сервисов | `application/json` | JSON из `GET /api/services` (все доступные карточки с `access`-флагами) |
| `gamma://services/{id}` | Карточка сервиса | `application/json` | JSON из `GET /api/services/{id}`; для чужих сервисов — базовая read-only карточка |

Ресурсы читаются по MCP `resources/read` и возвращают `TextResourceContents` с
`uri` запроса, `mimeType: "application/json"` и сырым JSON портала. Неизвестный
`id` или ошибка портала (в т.ч. `403`/`404`) — ошибка чтения ресурса.

## Авторизация, RBAC и квоты

- MCP-сервер работает от имени пользователя, чья сессия задана в
  `GAMMA_SESSION` (или получена входом по `GAMMA_USER`/`GAMMA_PASSWORD`).
  Один запущенный `gamma-mcp` = один пользователь.
- **Свои сервисы** (группа пользователя): полный доступ — etcd, ресурсы, логи,
  операции, retry, ИИ-помощник.
- **Чужие сервисы**: `get_service` / `gamma://services/{id}` отдают только
  базовую карточку (`is_own: false`, `access.can_manage: false`, без ресурсов,
  подов и etcd); `get_etcd_settings`, `set_etcd_setting`, `order_resource`,
  `get_pod_logs`, `retry_operation`/`get_operation` чужой группы возвращают
  ошибку портала **403** (в MCP — `isError: true`, текст содержит `HTTP 403`).
- **admin** видит и управляет всеми группами.
- **Квоты**: `order_resource` и `ai_chat` создают операции workflow; при
  превышении квоты группы операция завершается `error` с понятным сообщением
  (`превышение квоты <тип>: использовано …, запрошено …, лимит …`), артефакты
  откатываются движком.
- **Валидация etcd**: правила `SettingSchema.Validation` (`oneof`, `range`,
  `min`/`max`) и типы (`string/int/float/bool/json/duration/size`) применяются
  порталом; MCP лишь передаёт значение.

## Ограничения (демо)

- **Только демо-уровень безопасности**: портал использует sha256-пароли демо-
  аккаунтов, cookie без `Secure`, без CSRF/rate-limit, TLS нет. `gamma-mcp` по
  HTTP-транспорту сам не аутентифицирует клиентов MCP — он действует от имени
  сессии из окружения. Не выставляйте `:8090` в открытый интернет: держите в
  доверенной сети или за nginx с TLS/авторизацией; для удалённого доступа
  используйте stdio-запуск на машине пользователя.
- **Сессия**: cookie портала живёт 24 часа; при истечении перезапустите
  `gamma-mcp` (или задайте новую `GAMMA_SESSION`). Авто-перелогина при 401 нет.
- **Один пользователь на процесс**: многопользовательский/OAuth-сценарий MCP
  не реализован (в демо это не требуется).
- **Инструменты точечные**: нет создания/удаления сервисов и ресурсов через
  отдельные tools (создание сервиса — через `ai_chat`; удаление ресурса —
  через портал/API), нет watch-подписки на etcd (SSE остаётся в REST API/UI).
- **Ответы — сырой JSON портала** (не структурированный `structuredContent`):
  удобно для LLM, но схема ответа не валидируется MCP-слоем.
- **Prod-адаптеры не подключены**: портал в рабочем режиме — `memory`
  (Postgres/etcd/Redis-адаптеры — следующий этап). Qwen/Ansible — как в портале
  (`LLM_PROVIDER`, `ANSIBLE_PLAYBOOK`).
- `ai_chat` синхронный: агент ждёт завершения операции до ~10 с; у клиента
  портала **per-request таймауты**: обычные запросы — 15 с, `ai_chat` — 30 с
  (глобальный `http.Client.Timeout` не задаётся). При долгой операции в `reply`
  будет «операция выполняется, id …», а статус можно получить через
  `get_operation`.

## Тесты и проверка

```bash
go test ./internal/mcp/... ./cmd/gamma-mcp/... -v
go test ./...
go vet ./...
```

`internal/mcp/mcp_test.go` покрывает:

- **`PortalClient`** (юнит-тесты на httptest-фейке портала): дефолтный
  `BaseURL`, обрезка `/`, валидация URL, cookie `gamma_session`, авто-логин
  `POST /api/login` (успех/неверный пароль/отсутствие cookie), ошибка «нет
  сессии» для всех 10 методов без HTTP-запросов, не-2xx с кодом и обрезанным
  телом (~400 символов), экранирование сегментов URL, методы/пути/query/тела
  всех методов, отмена контекста в `AIChat`;
- **интеграцию с настоящим порталом in-process** (`store.SeedDemo` +
  `workflow.New` + `agent.New(StubLLM)` + `server.New` на `httptest`):
  `ListServices` (свои/чужие), `GetService` (ресурсы/поды/схема), `GetEtcd` →
  `SetEtcd(log.level=debug)` → `GetEtcd`, отклонение невалидных значений
  (400), `OrderResource(memcached)` → операция → `active` → ресурс в карточке,
  `ListOperations`/`GetOperation`, `GetPodLogs` (фильтры level/since), `AIChat`
  (`info` и `create_service` с отчётом), RBAC (чужие etcd/операции/логи/группа
  → 403; чужая карточка read-only; retry seeded-операции под своей группой);
- **MCP-протокол** (in-process MCP-клиент mcp-go): `initialize`, `tools/list`
  (все 10 tools, required/enum в схемах), `tools/call` (успешные вызовы и
  ошибки 403/404/невалидный тип/`since`), `resources/list`,
  `resources/templates/list`, `resources/read` (`gamma://services`,
  `gamma://services/{id}`, чужая карточка, несуществующий id), работа без
  сессии;
- **Streamable HTTP**: `NewHTTPHandler` (`/mcp` + служебный `GET /`),
  подключение `mcp-go` Streamable HTTP клиентом, `ListTools`/`CallTool`/
  `ReadResource` через HTTP.

`cmd/gamma-mcp` — тесты разбора конфигурации (`GAMMA_*`, `--http`,
`--base-url`, переопределение env флагом, неизвестный флаг).

## Диагностика

| Симптом | Причина / решение |
|---|---|
| `нет сессии: задайте GAMMA_SESSION или GAMMA_USER/GAMMA_PASSWORD` | не заданы учётные данные; задайте `GAMMA_SESSION` или пару `GAMMA_USER`/`GAMMA_PASSWORD` |
| `mcp: вход в портал: HTTP 401: …` | неверный логин/пароль в `GAMMA_USER`/`GAMMA_PASSWORD` |
| `mcp: запрос …: connection refused` | портал не запущен или неверный `GAMMA_BASE_URL`/`--base-url` |
| `HTTP 403` в результате tool | действие над чужим сервисом/группой (RBAC портала) |
| `HTTP 404` | несуществующий сервис/операция/под |
| `HTTP 400` при `set_etcd_setting` | значение не прошло тип/правило схемы (`oneof`, `range`, `min`/`max`) или ключа нет в схеме |
| stdout испорчен / клиент не видит сервер (stdio) | в stdout попал посторонний вывод; `gamma-mcp` логирует только в stderr — уберите обёртки, печатающие в stdout |
| `--http` порт занят | выберите другой адрес, например `--http :8091` |
