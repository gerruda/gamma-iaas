# Review F — task-18: MCP-слой (stdio + Streamable HTTP, tools + resources)

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/mcp/` (`portal_client.go`, `server.go`, `mcp_test.go`), `cmd/gamma-mcp/` (`main.go`, `main_test.go`), `docs/10-mcp.md`, `.env.example`, `README.md` (раздел MCP), `go.mod`/`go.sum`
- **Связанная review-задача:** task-19
- **Дата:** 2026-12-20

## Вердикт: **APPROVE**

MCP-слой сделан аккуратно и полно: `PortalClient` корректно работает с REST API портала (auto-login по `gamma_session`, `GAMMA_SESSION`, `ErrNoSession`, не-2xx с кодом и усечённым телом, экранирование сегментов URL), зарегистрированы все 10 tools и обе ресурсные точки (`gamma://services`, шаблон `gamma://services/{id}`), RBAC/квоты/валидация переиспользуются через API и не обходятся, stdio чист (stdout — только JSON-RPC, логи в stderr), Streamable HTTP работает на `/mcp` (initialize/session/tools/resources/DELETE-терминация). Тесты (19 в `internal/mcp` + 5 в `cmd/gamma-mcp`, покрытие 90.5% / 23.8%) плюс независимый smoke на реальных бинарях подтверждают всё перечисленное; `go test -count=1 ./...`, `go vet ./...`, `-race` для mcp — зелёные.

Блокирующих замечаний нет. Есть одно **P2-замечание** (F1): заявленный таймаут `ai_chat` «~30 с» фактически ограничен **15 с** таймаутом HTTP-клиента по умолчанию (воспроизведено). В демо-режиме (StubLLM, ожидание агента ≤10 с) это не проявляется, но при медленном Qwen MCP-вызов оборвётся на 15-й секунде вместо 30-й, а `docs/10` утверждает «30 с». Рекомендую поправить до финального коммита (или скорректировать формулировку в docs) — правка небольшая. Остальное — неблокирующие наблюдения (§4).

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0, модуль `gamma-iaas`):

| Команда | Результат |
|---|---|
| `go test -count=1 ./internal/mcp/... ./cmd/gamma-mcp/...` | **ok** — mcp 0.805–1.342s, cmd/gamma-mcp 0.039–0.153s |
| `go test -count=1 ./...` | **ok все 16 тестируемых пакетов** (mcp, cmd/gamma-mcp, cmd/portal, agent, ansible, auth, config, etcdx, llm, metrics, onboarding, server, settings, store, workflow, `reviews/judge_checks`) — FAIL нет |
| `go vet ./...` | **чисто** (exit 0) |
| `go test -race -count=1 ./internal/mcp/... ./cmd/gamma-mcp/...` | **ok** — mcp 2.268s, cmd/gamma-mcp 1.161s; гонок нет |
| Покрытие | `internal/mcp` **90.5%**, `cmd/gamma-mcp` **23.8%** (только `parseConfig`; `serveHTTP`/`main` — smoke) |
| `gofmt -l internal/mcp cmd/gamma-mcp` | пусто |
| Smoke на бинарях (портал memory + `gamma-mcp`, stdio и `--http`) | см. §3 — все сценарии прошли |
| `git status` | чисто (MCP-файлы, `.env.example`, `go.mod`/`go.sum`, README уже в коммите) |

**Состав:** новые `internal/mcp/` (portal_client.go 279 строк, server.go 304, mcp_test.go 1790), `cmd/gamma-mcp/` (main.go 106, main_test.go 112), `docs/10-mcp.md` (293), дополнения в `.env.example` (`GAMMA_*`, строки 26–34) и README (MCP-раздел: строки 79–81, 104–105, 117, 153–168). `github.com/mark3labs/mcp-go v1.10.0` стал прямой зависимостью; версия не менялась.

---

## 2. Что проверено и подтверждено

### 2.1. `PortalClient` (portal_client.go)
- **Конфиг/дефолты** (`NewPortalClient`, :67-100): `BaseURL` по умолчанию `http://127.0.0.1:8080`, обрезка завершающего `/`, валидация схемы `http(s)://host` (:72-75, некорректный URL → ошибка); `HTTPClient` по умолчанию `&http.Client{Timeout: 15s}` (:76-79); `Session`/`User` тримятся; приоритет `GAMMA_SESSION` над `GAMMA_USER`/`GAMMA_PASSWORD` (:87-98); при заданных `User+Password` — синхронный `POST /api/login` с таймаутом 15 с, ошибка входа возвращается сразу. Тест `TestNewPortalClientDefaultsAndValidation` (mcp_test.go:104), `TestPortalClientAutoLogin` (:225) — успех/неверный пароль/отсутствие cookie; `TestPortalClientSessionCookie` (:194) — использование готовой сессии.
- **`ErrNoSession`** (:37, :140-142): клиент без сессии создаётся, но все методы возвращают `ErrNoSession` **без HTTP-запроса** (`do` проверяет сессию до запроса); сообщение — «нет сессии: задайте GAMMA_SESSION или GAMMA_USER/GAMMA_PASSWORD». Тест `TestPortalClientNoSession` (:135) — по всем 10 методам.
- **Не-2xx → ошибка с кодом и телом** (:180-186): `mcp: портал вернул HTTP <code>: <тело>`, тело обрезается `truncateText` до 400 рун + `…` (:25-26, :190-197); пустое тело → `mcp: портал вернул HTTP <code>`. Формат `HTTP NNN: ...` удобен для MCP (`isError: true`). Тест `TestPortalClientErrorStatus` (:321) — 403 с телом, длинное тело 1200 рун → ≤401 руна с `…` (полное тело не попадает), пустое тело 503.
- **Методы и пути** (:199-279): `ListServices` (`GET /api/services[?group=]`), `GetService` (`/api/services/{id}`), `GetEtcd`, `SetEtcd` (`PUT .../etcd/{key}` `{"value":...}`), `OrderResource` (`POST .../resources` `{"type","name"}`), `ListOperations` (`/api/operations[?group=]`), `GetOperation`, `RetryOperation` (`POST .../retry`), `GetPodLogs` (`/api/pods/{id}/logs[?level=&since=]`), `AIChat` (`POST /api/ai/chat` `{"group_id","message"}`). Query через `url.Values.Encode()`; нигде не формируется URL конкатенацией неэкранированных значений. Тест `TestPortalClientMethods` (:396) проверяет методы/пути/query/тела.
- **Экранирование URL** (:210, :215, :220, :230, :249, :254, :267): `url.PathEscape` для id/key/podID. Тест `TestPortalClientPathEscaping` (:538): `s/1 2` → `EscapedPath` содержит `/api/services/s%2F1%202`; `svc 1`/`key/two` → `svc%201`/`key%2Ftwo`.
- **Таймаут AIChat** (:31-32, :155-160, :273-279): в `AIChat` передаётся `aiChatTimeout` 30 с, который оборачивает `ctx` через `context.WithTimeout`. Контекстная отмена уважается (`TestPortalClientAIChatCanceledContext`, :573 — 60 мс ctx, ответ <2 с). **Но см. F1:** при клиенте по умолчанию эффективный таймаут — 15 с из `http.Client.Timeout`.
- **Лимит ответа** `maxResponseBody = 8 MiB` (:28, :176) — защита от раздувания; `Accept: application/json`, `Content-Type` при теле, `Cookie: gamma_session=<session>` (:165-169). Ошибки не содержат сессию/пароль: в тексте только метод/путь и тело ответа портала; логин-ошибка — код + тело (без пароля). Утечек секретов в результатах tools нет — возвращается сырой JSON портала (в нём нет password_hash/сессии).

### 2.2. Tools и resources (server.go)
- **10 tools** (:70-212): `list_services` (group_id опц.), `get_service` (id обяз.), `get_etcd_settings` (service_id), `set_etcd_setting` (service_id, key, value), `order_resource` (service_id, type enum `postgres_db|kafka_topic|redis|memcached`, name опц.), `list_operations` (group_id опц.), `get_operation` (id), `retry_operation` (id), `get_pod_logs` (pod_id, level/since опц.), `ai_chat` (group_id, message). Описания, `mcp.Required()`, `mcp.Enum` для `type` (:127, :32); дублирующая проверка обязательных аргументов `requiredArg` (:269-277) и `isAllowedResourceType` (:280-287) — пустые/недопустимые значения → `isError: true` с понятным текстом (`параметр "id" обязателен`, `type должен быть одним из: ...`). `set_etcd_setting` отклоняет пустой `value` (:116-119) — согласовано со схемой (string непустой); `get_pod_logs` валидирует `since` как RFC3339 до запроса (:187-191); `ai_chat` отклоняет пустое `message` (:205-208). Тесты: `TestServerToolsAndResourcesInProcess` (:1275) — `tools/list` (ровно 10, required/enum в схемах), успешные вызовы каждого tool, ошибки (403/404/невалидный тип/`since`/без id), `resources/list`, `resources/templates/list`, `resources/read`.
- **Resources** (:216-254): concrete `gamma://services` (`AddResource`, MIME `application/json`, имя «Каталог сервисов») → `ListServices(ctx, "")`; шаблон `gamma://services/{id}` (`AddResourceTemplate`, MIME `application/json`, имя «Карточка сервиса») → `GetService`. Оба возвращают `mcp.TextResourceContents{URI: request.Params.URI, MIMEType: "application/json", Text: …}` (TrimSpace). Разбор URI `serviceIDFromResourceURI` (:289-304): проверка префикса, `url.PathUnescape`, запрет пустого id и `/ ? #` (нельзя выйти за пределы `services/`), ошибки — понятные. Ошибки чтения (404/403/нет сессии) возвращаются как ошибка MCP-ресурса. Тесты: `resources` subtest (:1598-1650+): список содержит `gamma://services`, шаблон ровно 1 с URI `gamma://services/{id}`, чтение обоих, чужая карточка — базовая (без `"resources"`), несуществующий id → ошибка.
- **Преобразование результата** `toolResult` (:258-267): ошибка → `mcp.NewToolResultError(err.Error())` (`isError: true`), успех → сырой JSON портала текстом (`{}` при пустом). Tool-хендлеры всегда возвращают `(result, nil)` — ошибки идут как MCP tool error (правильно для LLM-клиентов).
- **Возможности сервера** (:38-48): `NewMCPServer("gamma-iaas-mcp", "0.1.0", WithToolCapabilities(true), WithResourceCapabilities(true, true))`; `ServerName`/`ServerVersion` совпадают с ожиданиями (smoke: `initialize` → `{'name': 'gamma-iaas-mcp', 'version': '0.1.0'}`).
- **HTTP-обработчик** `NewHTTPHandler` (:52-66): `StreamableHTTPServer` на `/mcp`, `GET /{$}` — служебный JSON (`name`, `version`, `endpoint`, `portal`), без секретов; прочие пути/методы — стандартные 404/405.

### 2.3. `cmd/gamma-mcp` (main.go)
- `parseConfig` (:41-59): `--http` (пусто → stdio), `--base-url` (переопределяет `GAMMA_BASE_URL`), `GAMMA_SESSION`/`GAMMA_USER`/`GAMMA_PASSWORD` (трим, пароль без трима); `flag.ContinueOnError` + `io.Discard`; неизвестный флаг → ошибка. Тесты `main_test.go` (5): env, override флагами, пустое окружение, трим/`--http=`, неизвестный флаг.
- `main` (:78-106): **логи только в stderr** (`log.SetOutput(os.Stderr)` до всего); предупреждение, если не заданы ни `GAMMA_SESSION`, ни пара `GAMMA_USER`/`GAMMA_PASSWORD` (:91-93); stdio — `server.ServeStdio(srv)` (:103-105) (stdout занят JSON-RPC); HTTP — `serveHTTP` (:64-76): `http.Server{ReadHeaderTimeout: 10s, IdleTimeout: 120s}`, `WriteTimeout` не задан (потоки), `ErrServerClosed` не считается ошибкой; лог в stderr.
- Smoke подтвердил: в stdio `stdout` — только JSON-RPC (0 не-JSON строк), `stderr` — одна строка лога; процесс завершается по EOF stdin. В HTTP-режиме `stdout` пуст, лог в `stderr`.

### 2.4. RBAC, квоты, валидация — через API (не обходятся)
MCP-слой не импортирует `store`/`workflow`/`agent` — только HTTP-клиент к порталу (`internal/mcp` зависит от `mcp-go` и stdlib). Значит права = права пользователя сессии. Подтверждено тестами (`TestPortalClientRBAC` :1138, `TestPortalClientIntegration` :676, `TestServerToolsAndResourcesInProcess` :1275) и live smoke:
- своя группа (`dev-billing`): `get_etcd_settings` 200; `set_etcd_setting log.level=verbose` → 400 (oneof), `=debug` → 200 и GET показывает `debug`; `order_resource memcached` → операция `add_resource`, `list_operations` содержит её, затем `active`; `get_pod_logs` свои; `ai_chat` («нужен новый сервис с постгресом» / «добавь billing-api redis») → `create_service`/`add_resource`, отчёт с адресом/ручками; `retry_operation op-trading-risk` под `dev-trading` → `active`;
- чужие: `get_etcd_settings s-trading-matching` → `isError` `mcp: портал вернул HTTP 403: {"error":"service is read-only for your group"}`; `get_pod_logs` чужого пода → 403; `retry_operation op-trading-risk` под `dev-billing` → 403; `order_resource` чужого сервиса → 403; `get_service`/`resources/read` чужого сервиса → **базовая карточка** (без `resources`, `is_own:false`), как в REST;
- `list_operations` чужой `group_id` → 403 (API); `order_resource` невалидный тип → ошибка (enum + `isAllowedResourceType`); без сессии — `ErrNoSession` в tool-ошибке (тест `TestServerNoSession` :1693).
- Квоты — движком портала (при превышении операция `error` с текстом про квоту); аудит — порталом; `set_etcd_setting` нормализуется/валидируется порталом (C2) — MCP лишь передаёт значение. Т.е. MCP не создаёт новых путей обхода RBAC.

### 2.5. Документация и конфиг
- `docs/10-mcp.md` (293 строки): схема слоя, быстрый старт, таблица конфигурации (`GAMMA_*`, `--base-url`, `--http`), как получить `GAMMA_SESSION`, примеры для Claude Desktop и Cursor, Streamable HTTP, таблица 10 tools с аргументами и REST-маппингом, 2 resources, RBAC/квоты/валидация, **честные ограничения** (HTTP-транспорт сам не аутентифицирует клиентов — один пользователь на процесс; cookie 24 ч, авто-перелогина при 401 нет; многопользовательский/OAuth не реализован; сырой JSON без structuredContent; prod-адаптеры не подключены; `ai_chat` синхронный), тесты/что покрыто, диагностика типовых ошибок. Соответствует коду (кроме F2 — см. ниже).
- `.env.example`: добавлены `GAMMA_BASE_URL`, `GAMMA_SESSION`, `GAMMA_USER`, `GAMMA_PASSWORD` с комментариями о приоритете session и auto-login (строки 26–34); демо-пароль `demo` — как и остальные демо-аккаунты.
- `README.md`: раздел «MCP-сервер (для AI-клиентов)» (:153-168) с командами сборки/запуска (stdio и `--http :8090`), списком tools/resources, ссылкой на `docs/10-mcp.md`; упоминания в списке возможностей и структуре (:79-81, :104-105, :117).
- `go.mod`: `github.com/mark3labs/mcp-go v1.10.0` — прямая зависимость; `go.sum` согласован; `go mod tidy`-состояние чистое (git status пуст).

---

## 3. Smoke на реальных бинарях (портал memory + `gamma-mcp`)

Собраны `cmd/portal` и `cmd/gamma-mcp`; портал на `127.0.0.1:18081` (`/healthz` 200), `gamma-mcp` — с `GAMMA_USER=dev-billing GAMMA_PASSWORD=demo`.

**stdio** (JSON-RPC через stdin/stdout, 10 tools-call):
- `initialize` → `{'name': 'gamma-iaas-mcp', 'version': '0.1.0'}`; `tools/list` → **10** tools (`ai_chat, get_etcd_settings, get_operation, get_pod_logs, get_service, list_operations, list_services, order_resource, retry_operation, set_etcd_setting`).
- `stdout`: 10 строк — все валидный JSON-RPC, **не-JSON строк 0**; `stderr`: только `gamma-mcp: stdio-режим …`; после EOF stdin процесс завершился.
- `list_services g-billing` → свои; `get_etcd_settings s-billing-api` → 200 (после `set_etcd_setting log.level=debug` GET показывает `"value":"debug"`); `set_etcd_setting log.level=verbose` → `isError` 400 (oneof); `get_etcd_settings s-trading-matching` → `isError` 403; `get_service s-trading-matching` → базовая (без `resources`); `get_pod_logs pod-billing-api-1 level=info since=2020-…` → логи; `get_pod_logs` чужого пода → 403; `get_pod_logs since=bad-date` → `isError` про RFC3339; `retry_operation op-trading-risk` (dev-billing) → 403; `get_operation op-billing-api` → 200; `order_resource memcached` (свой) → операция `add_resource` pending; `order_resource oracle` → ошибка; `order_resource` чужого сервиса → 403; `ai_chat` «привет» → info; `ai_chat` «добавь billing-api redis» → `add_resource` active с отчётом; `resources/list` → `gamma://services`; `resources/templates/list` → `gamma://services/{id}`; `resources/read gamma://services` → JSON с `s-billing-api`; `resources/read gamma://services/s-trading-matching` → базовая (без `"resources"`); `resources/read` несуществующего → JSON-RPC error `mcp: портал вернул HTTP 404: {"error":"service not found"}`.
- Один ранний прогон показал «пропуск» ответа на 20-й вызов — это артефакт моего тест-харнесса (select+буферизованный `readline`), повторный прогон с потоковым читателем получил все 10/10 ответов; к `gamma-mcp` отношения не имеет.

**Streamable HTTP** (`--http 127.0.0.1:18090`):
- `GET /` → 200 `{"endpoint":"/mcp","name":"gamma-iaas-mcp","portal":"REST API Gamma-IaaS …","version":"0.1.0"}` (без секретов);
- `POST /mcp` `initialize` → 200, `Mcp-Session-Id` выдан, `serverInfo` корректный; `notifications/initialized` → 202; `tools/list` с session → 200, 10 tools; `tools/call get_etcd_settings` чужого → 200 + `isError:true`, текст с `HTTP 403`; `resources/read gamma://services` → 200 с `s-billing-api`; `DELETE /mcp` с session → **200** (терминация сессии работает);
- `stdout` бинаря — 0 байт, лог в `stderr` (`gamma-mcp: Streamable HTTP MCP на …`).

---

## 4. Замечания (не блокируют приёмку)

### F1 (P2 — рекомендую поправить до финального коммита). Заявленный таймаут `ai_chat` 30 с фактически ограничен 15 с
`NewPortalClient` при отсутствии `HTTPClient` создаёт `&http.Client{Timeout: 15s}` (portal_client.go:30, :78). `AIChat` оборачивает запрос в `context.WithTimeout(ctx, 30s)` (portal_client.go:32, :155-160, :273-279), но `http.Client.Timeout` действует на весь запрос и **сильнее** контекста: эффективный предел — 15 с. Воспроизведено зондом: фейковый портал отвечает на `/api/ai/chat` через 16 с; `AIChat(context.Background())` с клиентом по умолчанию завершается через **15.0 с** ошибкой `mcp: запрос POST /api/ai/chat: Post "…": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, тогда как по спеке task-18/`docs/10:241-242` должно ждать ~30 с. `main.go` `HTTPClient` не задаёт → в бинаре действует тот же 15-секундный предел.
- Влияние: в демо (StubLLM + `WaitTimeout` агента 10 с) ответ приходит быстро (<15 с) — smoke подтвердил; но при реальном Qwen с медленным ответом (LLM-вызов до 30 с + ожидание операции до 10 с) MCP-вызов оборвётся на 15-й секунде, хотя портал мог бы ответить до ~30-40 с; пользователь получит ошибку таймаута вместо отчёта/статуса.
- Исправление (небольшое): для клиента по умолчанию не ставить `Timeout` (или ставить ≥ `aiChatTimeout` + запас, например 35 с) и задавать per-request таймауты в `do`: для не-AI методов — `defaultHTTPTimeout` (15 с), для `AIChat` — `aiChatTimeout` (30 с); либо отдельный `aiClient` для `AIChat`. Добавить тест (например, зафиксировать, что у клиента по умолчанию `Timeout == 0` или ≥ `aiChatTimeout`, и/или тест с `HTTPClient` без Timeout + контекстом). После этого `docs/10:241-242` («30 с») станет правдой.
- Если решите не менять код — поправьте формулировку в `docs/10` («эффективный таймаут — 15 с по умолчанию; 30-секундный контекст действует при кастомном HTTPClient без Timeout») и в комментарии `aiChatTimeout`.

### F2 (P3). `docs/10-mcp.md:241-242` расходится с фактическим поведением
См. F1: «таймаут HTTP-запроса клиента портала — 30 с» сейчас неверно для клиента по умолчанию. Поправить после F1 (или синхронно с ним).

### F3 (P3). Нет graceful shutdown в HTTP-режиме
`serveHTTP` (cmd/gamma-mcp/main.go:64-76) использует `http.Server` с `ReadHeaderTimeout`/`IdleTimeout` (хорошо), но без обработки SIGINT/SIGTERM и `Shutdown`: процесс завершается жёстко, активные MCP-стримы обрываются. Для демо приемлемо; «корректное завершение» на уровне протокола проверено: `DELETE /mcp` с session → 200, stdio завершается по EOF stdin, `ErrServerClosed` обработан. Если нужен аккуратный shutdown — `signal.NotifyContext` + `httpSrv.Shutdown(ctx)` (и, при желании, лог).

### F4 (P3, косметика). Лог HTTP-адреса при `--http host:port`
`log.Printf("… endpoint http://<host>%s/mcp", addr, addr)` (main.go:71): при `--http 127.0.0.1:18090` печатается `http://<host>127.0.0.1:18090/mcp` (дублируется host); при `--http :8090` — корректно `http://<host>:8090/mcp`. Можно печатать `http://127.0.0.1:18090/mcp` при явном host или оставить `<host>` только для `:port`.

### F5 (P3). Покрытие `cmd/gamma-mcp` 23.8%
Тестами покрыт только `parseConfig`; `serveHTTP`/`main` проверяются smoke'ом (я прогнал оба транспорта). Для полноты можно вынести запуск HTTP-сервера в тестируемую функцию (listener/Handler) и добавить тест на `serveHTTP` с `httptest`-портом; не обязательно.

### F6 (P3, наблюдения по дизайну)
- Нет авто-перелогина при 401 (сессия 24 ч) — осознанно, описано в `docs/10` «Ограничения»; при истечении сессии tool-ошибка `HTTP 401`, нужно перезапустить `gamma-mcp`/обновить `GAMMA_SESSION`. Ок для демо.
- HTTP-транспорт MCP не аутентифицирует клиентов и действует от имени одной сессии из окружения — это явно и заметно описано в `docs/10` («Не выставляйте :8090 в открытый интернет…»), в `GET /` секретов нет, session не логируется и не возвращается. Для демо приемлемо; для прода — OAuth/прокси с аутентификацией.
- `list_services` с чужим `group_id` возвращает базовые карточки (как REST-каталог) — не обход RBAC (read-only), но в docs/10 стоит явно упомянуть, что каталог чужих сервисов виден как read-only; сейчас там сказано «list_services — свои и чужие (is_own, access)» — фактически верно.
- `get_pod_logs` `level` не ограничен списком info/warn/error на стороне MCP (портал просто фильтрует точным совпадением); docs/10 так и пишет («точное совпадение»). Ок.
- `maxResponseBody = 8 MiB` (`io.LimitReader`): при превышении тело молча обрежется — tool вернёт невалидный JSON-текст; для демо-объёмов не достижимо; при желании — явная ошибка «ответ портала слишком большой».
- `list_operations`/`get_operation` возвращают `params`/`result` операции в сыром JSON (включая `params.request` с описанием сервиса) — own/admin only (RBAC портала), секретов/сессий там нет. Ок.

---

## 5. Чек-лист task-18 / task-19

| Требование | Статус |
|---|---|
| `PortalClient`: `Config`, `NewPortalClient`, дефолтный `BaseURL` + trim `/`, валидация URL | ✅ (portal_client.go:45-100) |
| Auth: `GAMMA_SESSION` / auto-login `POST /api/login` + cookie `gamma_session`; иначе `ErrNoSession` | ✅ (:87-135, :140-142; тесты :135, :194, :225; smoke auto-login) |
| Не-2xx → ошибка с кодом и телом, обрезанным до ~400; экранирование URL; таймаут AIChat ~30 с | ✅/⚠️ код+тело и escaping — ✅; **таймаут AIChat фактически 15 с — F1** |
| 10 tools + аргументы/схемы (required/enum), ответы/ошибки (isError), без утечек секретов | ✅ (server.go:70-212; тесты :1275; smoke) |
| Resources: `gamma://services` + шаблон `gamma://services/{id}`, MIME `application/json`, ошибки | ✅ (server.go:216-254, :289-304; тесты; smoke) |
| RBAC не обходится: чужие etcd/logs/retry/order → ошибка 403/isError; чужая карточка read-only | ✅ (тесты :1138, :1275; smoke stdio+HTTP) |
| stdio: stdout только JSON-RPC, логи в stderr | ✅ (main.go:78-105; smoke: 0 не-JSON строк stdout, лог в stderr) |
| HTTP: Streamable HTTP на `/mcp`, session, `DELETE`-терминация, `GET /` info, без логов в stdout | ✅ (server.go:52-66; main.go:64-76; smoke: initialize/tools/resources/DELETE 200) |
| `docs/10-mcp.md`, `.env.example` (`GAMMA_*`), README | ✅ (docs/10 293 строки; `.env.example:26-34`; README:79-81, :104-105, :117, :153-168; расхождение F2) |
| Тесты: интеграция с реальным порталом in-process, негативные кейсы, протокол, HTTP | ✅ (19 тестов `mcp_test.go`, 5 `main_test.go`; покрытие 90.5% / 23.8%) |
| `go test ./...`, `go vet ./...`, `-race`, `gofmt` | ✅ (все зелёные; 16 пакетов) |
| Smoke: портал memory + `gamma-mcp` HTTP/stdio | ✅ (выполнен, §3) |
| Отчёт `reviews/task-18.md` | ✅ (этот файл) |

**Итог: APPROVE.** MCP-слой готов к финальному коммиту; блокирующих замечаний нет. Рекомендую до коммита закрыть F1 (эффективный таймаут `ai_chat` 30 с вместо 15 с) и синхронно поправить F2 в `docs/10`; остальное (F3–F6) — по желанию/на будущее. Реализация judge-ом не правилась.
