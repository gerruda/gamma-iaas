# Review B2 — task-13: server XSS fix + addressed remarks (+ интеграция workflow/AI)

- **Ревьюер:** judge (повторное ревью после `reviews/task-2.md`)
- **Объект:** исправления по Review B в `internal/server/*`, `web/*`, `cmd/portal/main.go`, `internal/onboarding/*` (task-2), плюс добавленная в ходе интеграции часть (по сообщению lead входит в scope task-13 «при желании»): `handlers_resources.go`, `handlers_ai.go`, retry/reconcile, `grpc.go` AiService, `main.go` (workflow/agent wiring), UI заказ ресурсов/операции/чат, `integration_test.go`
- **Связанная review-задача:** task-13
- **Дата:** 2026-12-19

## Вердикт: **APPROVE**

Все замечания Review B, включая блокирующее P1 (XSS), закрыты и подтверждены и тестами, и живым smoke-прогоном. Новая интеграционная часть (заказ/удаление ресурсов, retry/reconcile, AI-чат REST/gRPC, wiring в main, UI) проверена в рамках расширенного scope — RBAC и экранирование в порядке, блокирующих замечаний нет. Остались только неблокирующие: `gofmt` для трёх файлов, текст onboarding-шагов всё ещё billing-специфичный, gRPC `AiService.Chat` не делает предварительную проверку членства (полагается на AIChat-хук), SSE-watch всё ещё без юнит-теста (подтверждён smoke).

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` | **ok все пакеты**: server 0.458s, workflow 0.198s, store 0.169s, settings 0.260s, etcdx 0.559s, auth 0.054s, `reviews/judge_checks` 0.344s; остальные — no test files |
| `go vet ./...` | **чисто** (exit 0) |
| race: `go test -c -race ./internal/server` + запуск тест-бинаря (`-test.timeout 100s`) | **PASS** все тесты server (включая интеграционные) под `-race`; прогон 6.3s (компиляция race-бинаря с grpc/prometheus ~57s на этой машине). Первый общий `go test -race` был остановлен из-за долгой компиляции под нагрузкой — перезапущен отдельно, результат зелёный |
| `gofmt -l internal/server internal/onboarding web cmd` | **не чисто**: `internal/server/server.go`, `internal/server/handlers_services.go`, `internal/server/server_test.go` (см. §5 N1) |
| Smoke на живом портале (`go build ./cmd/portal`; `HTTP_ADDR=127.0.0.1:18081 GRPC_ADDR=127.0.0.1:50052`) | все проверки ниже пройдены |

**Замечание по ходу ревью:** в момент начала проверки дерево было в промежуточном состоянии параллельного редактирования lead-ом (`server.go: "context" imported and not used`) — через несколько секунд сборка восстановилась; финальные прогоны выше выполнены на цельном дереве. Дополнительно в дереве уже есть интеграционные тесты `internal/server/integration_test.go` и новые файлы — reviewed ниже как расширенный scope.

---

## 2. Закрытие замечаний Review B

### P1. XSS: `text/template` → `html/template` (✅ закрыто)

- `internal/server/server.go:6` — импорт `"html/template"`; `template.Must(template.ParseFS(web.FS, "templates/*.html"))` (server.go:61) теперь на `html/template`.
- Регрессионный тест `TestServiceHTMLXSSEscaped` (server_test.go:910-947): создаёт сервис с `name="<img src=x onerror=alert(1)>"`, `description="</p><script>alert(document.cookie)</script>"`, `docs_url="javascript:alert(1)"`, `grafana_url="https://grafana.example/d/1"`; под другим пользователем (`dev-trading`) проверяет `GET /` и `GET /services/{id}`: сырые `<img src=x onerror=`, `<script>alert(document.cookie)</script>`, `href="javascript:alert(1)"` отсутствуют; легитимная `https`-ссылка остаётся. **PASS.**
- Дополнительный smoke judge (payload жёстче: `name="</title><script>alert(1)</script><img src=x onerror=alert(2)>"`):
  - каталог и карточка под `dev-trading`: сырых `<script>`, `<img onerror>`, `href="javascript:..."` **нет**; присутствуют экранированные `&lt;script&gt;alert(1)&lt;/script&gt;`, `&lt;img src=x onerror=alert(2)&gt;`;
  - `<title>`: `&lt;/title&gt;&lt;script&gt;alert(1)&lt;/script&gt;...` — breakout из `<title>` невозможен;
  - `docs_url=javascript:alert(3)` в карточке → `ZgotmplZ` (URL-санитайзер `html/template`).
- `web/static/app.js:205` — `escapeHtml(lv)` в class логов (и `escapeHtml(lv.toUpperCase())`) — закрыто.

### R3. `GET .../etcd` — только ключи схемы (✅)

`handlers_etcd.go:68-106`: цикл по `svc.SettingsSchema`; блок показа «лишних» ключей из хранилища удалён. In-process проверка judge: в etcdx положен `legacy.key` под префиксом сервиса → `GET /api/services/s-billing-api/etcd` вернул ровно 7 ключей схемы, `legacy.key` отсутствует. Теперь GET/PUT/DELETE согласованы (раньше GET показывал ключи, которые PUT/DELETE отклоняли).

### R4. `POST /api/services` задаёт `SettingsSchema` (✅)

`handlers_services.go:125` (`SettingsSchema: defaultSettingsSchema()`), `:151-160` — 4 ключа: `log.level` (string, `oneof:debug,info,warn,error`), `http.port` (int, `range:1024..65535`), `http.timeout` (duration, `duration`), `cache.max_size` (size, `size`). Smoke: новый сервис `manual-svc` → `settings_schema` = 4 ключа; `GET .../etcd` → 4 значения `source=default`; `PUT log.level=debug` → 200; `PUT log.level=verbose` → 400 (oneof C2 работает). Замечание закрыто.

### R5. Невалидный `since` → 400 (✅)

`handlers_logs.go:36-43`: `time.Parse(time.RFC3339, v)`; ошибка → 400 `{"error":"invalid since: expected RFC3339"}`. Smoke: `?since=not-a-date` → 400; `?since=2020-01-01T00:00:00Z` → 200.

### R6. Бейдж группы в каталоге по `CanManage` (✅)

`web/templates/catalog.html:18`: `{{if .CanManage}}моя группа{{else}}только просмотр{{end}}`. Smoke под `admin`: обе группы `team-billing`/`team-trading` — «моя группа»; карточки сервисов — управляемые.

### R7. Onboarding подставляет управляемый сервис (✅, с остаточным UX-замечанием)

`handlers_onboarding.go:14-27`: берёт `onboarding.Steps()`, находит первый сервис, которым пользователь может управлять (`AccessFor(...).CanManage`), и заменяет `s-billing-api` в `Route` и `Target`. Тест `TestOnboardingDynamicService` (server_test.go:871-908): `dev-billing` → `/services/svc-billing`, `dev-trading` → `/services/svc-trading`. Smoke `dev-trading`: `open-service` target `a.card-title[href="/services/s-trading-matching"]`, `etcd`/`ai` route `/services/s-trading-matching`. **Остаточно (не блокирует):** тексты шагов в `internal/onboarding/onboarding.go` всё ещё billing-специфичны — «Нажмите на billing-api», «Поменяйте log.level на debug» (строки 34, 42), тогда как у `trading-matching` в схеме нет `log.level` (ключи `engine.mode`, `engine.threads`, …). Т.е. для trading-пользователя маршрут/цель корректны, но подсказка предлагает несуществующий ключ. См. §5 N2.

### R9. Таймауты HTTP-сервера (✅)

`cmd/portal/main.go:69-75`: `http.Server{Addr, Handler, ReadHeaderTimeout: 10s, IdleTimeout: 120s}`; `WriteTimeout` сознательно не задан (комментарий: SSE-watch — долгоживущий поток); используется `httpSrv.ListenAndServe()` (main.go:78). Замечание закрыто.

### Новые тесты (✅)

- `TestAuthLifecycle` (server_test.go:838-869): `/login` страница анонимно; `/api/me` (без password), `/api/groups`; logout → `/api/me` 401.
- `TestOnboardingDynamicService` (871-908): оба пользователя.
- `TestServiceHTMLXSSEscaped` (910-947): XSS-регрессия.
- Плюс новые тесты интеграции (см. §3): `TestOrderResourceRBAC`, `TestDeleteResourceRBAC`, `TestRetryAndReconcileRBAC`, `TestAIChatEndpoint`, `TestIntegrationRetrySeededOperation`, `TestIntegrationOrderResource`, `TestIntegrationForeignForbidden` — все проходят (в т.ч. под `-race`).

---

## 3. Расширенный scope: интеграция workflow/AI/ресурсов (проверено)

### 3.1. Ресурсы: заказ и удаление (`internal/server/handlers_resources.go`)
- `POST /api/services/{id}/resources` (:30-62): `loadServiceForManage` → 404/403 (чужие не могут); `engine == nil` → 503; тело ≤1MB; тип только `postgres_db|kafka_topic|redis|memcached` (`managedResourceTypes`, :14-19; `cpu`/`ram` отклоняются 400 — соответствует UI/PLAN §6); `Idempotency-Key` из заголовка прокидывается в `workflow.Request` (:48-56); `GroupID`/`UserID` берутся из сервиса/сессии; `Submit` → 202 Accepted с операцией. Ошибка Submit → 400. Тесты: `TestOrderResourceRBAC` (own принят и передан в runner с `Type=add_resource`, `GroupID`, `UserID`, `ResourceSpec`; foreign → 403; `cpu` → 400; `Idempotency-Key` прокинут) + `TestIntegrationOrderResource` (полный путь на memory-store + реальном workflow: memcached появляется у сервиса, операция active).
- `DELETE /api/resources/{id}` (:65-98): 404 неизвестный; сервис ресурса; `requireManage` → чужим 403; удаление + аудит `resource.delete`; ответ `{id, status:"deleted"}`. Тест `TestDeleteResourceRBAC`.

### 3.2. Retry и reconcile (`handlers_operations.go:80-124`)
- `POST /api/operations/{id}/retry`: 404 нет; 403 чужая группа (не admin); 503 если engine не сконфигурирован; `engine.Retry` ошибка → 400; успех → 200 с обновлённой операцией. Тест `TestRetryAndReconcileRBAC` + `TestIntegrationRetrySeededOperation` (seeded `op-trading-risk` → retry → `active`, все шаги done, `result.address` содержит `10.10.0.4`, сервис `s-trading-risk` → active, одна VM и одна аллокация `.4` — без дублей).
- `POST /api/reconcile`: только admin (иначе 403); 503 без engine; 200 `{"results": [...]}`. Smoke: dev-billing → 403, admin → 200 `{"results":[]}`.
- В `main.go:39, 148-162` — фоновый `reconcileLoop` (тикер 30s, `StuckAfter: 5m`, `RunTimeout: 2m`, контекст с таймаутом 10s) — ок.

### 3.3. AI-помощник: REST и gRPC (`handlers_ai.go`, `grpc.go:271-...`, `main.go`)
- `POST /api/ai/chat` (`handlers_ai.go:18-43`): 400 при пустых `group_id`/`message`; **403 при чужой группе** (`!IsAdmin && !IsMember`), до вызова хука; 503 если `aiChat == nil`; 200 с `AIChatResult{reply, action, operation}`; ошибки агента → 400. Smoke: own `g-billing` «привет» → `action=info` с подсказкой; `dev-billing` → `g-trading` → 403 `cannot use AI assistant for a foreign group`; «нужен новый сервис с постгресом» → 200, `action=create_service`, операция `op-5 active`, сервис создан, отчёт содержит адрес `10.10.0.5` и ручки.
- gRPC `AiService.Chat` (`grpc.go:271-...`): регистрация в `NewGRPCServer` (:29), auth через `grpcAuth` (нет сессии → `Unauthenticated` — smoke), `aiChat == nil` → `Unimplemented`, ошибки → `InvalidArgument`, ответ содержит `reply/action/operation_id/operation_status/result_json`. Smoke: `grpcurl list` показывает `gamma.v1.AiService`; `dev-trading` own `g-trading` → info; `dev-trading` foreign `g-billing` → `InvalidArgument: agent: forbidden: пользователь dev-trading не состоит в группе g-billing`.
- `main.go:38-54, 127-146`: engine (`workflow.New`, ansible если доступен, иначе симуляция; `StuckAfter 5m`, `RunTimeout 2m`), agent (`llm.New` stub/qwen + fallback stub, `WaitTimeout 10s`), `AIChat`-хук → `agent.Handle`. prod-режим по-прежнему возвращает понятную ошибку (запланировано).

### 3.4. UI: заказ ресурсов, операции, AI-чат (`web/static/app.js:344-...`, `web/templates/service.html:68-100`)
- Экранирование: `escapeHtml` на всех подставляемых в `innerHTML` значениях операций/шагов/ошибок (`app.js:424-448`), `data-op-retry` экранирован; AI-чат использует `textContent` и DOM API (`createElement`, `link.href = "/services/" + encodeURIComponent(...)`), порядок/статусы — `escapeHtml`; форма заказа — статичный HTML. DOM-XSS не вижу.
- Операции: список фильтруется по `service_id` текущего сервиса, сортировка по `created_at`, кнопка «Повторить» только для `status==="error"`, после retry — перезагрузка списка; `waitOperation` поллит до terminal. Панели `#operations`/`#ai`/`#resources` рендерятся только для `CanViewFull` (свои/admin) — чужим не показываются (шаблон `service.html:27-100`), RBAC на API продублирован.
- Smoke через curl (не браузер): эндпоинты, которые дергает UI, проверены (order/retry/reconcile/ai/SSE) — работают; SSE-watch после правки R3 по-прежнему шлёт `put`-событие (smoke: `: connected`, `event: put data: {"key":"log.level",...}`).
- **Замечание по UI-тестам:** сам JS (app.js) юнит-тестами не покрыт (как и раньше) — проверено чтением кода + smoke API; для демо приемлемо.

### 3.5. Прочее
- `integration_test.go` — package `server_test` (внешний), собирает `server.New` + реальный `workflow.New` на memory-store; проверяет retry seeded-операции, заказ ресурса, foreign 403. Полезно; отмечу, что тесты используют `SeedDemo` и реальный движок, т.е. ловят интеграционные регрессии.
- Ранее отмеченные ограничения (watch-юнит-тест, slug-гонка, Secure cookie/TLS) — lead задокументировал как ограничения демо; не блокируют.

---

## 4. Неблокирующие наблюдения

- **N1. `gofmt`.** `gofmt -l` перечисляет `internal/server/server.go` (порядок импортов: `html/template` после `io/fs`), `internal/server/handlers_services.go`, `internal/server/server_test.go`. На сборку/поведение не влияет; стоит прогнать `gofmt -w internal/server` перед финальным коммитом.
- **N2. Текст onboarding-шагов billing-специфичен** (R7 residual, `internal/onboarding/onboarding.go:34, 42`): «Нажмите на billing-api», «Поменяйте log.level на debug». Для trading-пользователя маршрут/цель теперь ведут на `s-trading-matching` (где нет `log.level`, есть `engine.mode` oneof), т.е. подсказка не совпадает с UI. Можно сделать тексты нейтральными («откройте свой сервис», «измените любую настройку, например oneof-ключ») или подставлять имя/ключ выбранного сервиса. Косметика демо.
- **N3. gRPC `AiService.Chat` не делает предварительную проверку членства** (в отличие от REST `handleAIChat`, handlers_ai.go:29-32): полагается на `AIChat`-хук (`agent.Handle`), который сейчас корректно возвращает `agent: forbidden` (smoke: foreign → `InvalidArgument`). Если когда-нибудь в `Options.AIChat` подключат хук без проверки, gRPC-путь откроет чужую группу. Для defense-in-depth стоит добавить в `grpcAI.Chat` такую же проверку `!IsAdmin && !IsMember(ms, req.GroupId)` до вызова хука и возвращать `PermissionDenied` (и для REST ошибку forbidden от хука тоже можно маппить в 403). Сейчас не блокирует: фактическая проверка есть в агенте.
- **N4. Маппинг ошибок AI/retry/order.** `handleAIChat` любые ошибки агента (включая внутренние/LLM) отдаёт как 400; `handleOrderResource` любые ошибки `Submit` — 400; `handleRetryOperation` — 400. Для демо ок; при желании различать 403/409/500.
- **N5. `handleWatchEtcd` по-прежнему 0% юнит-покрытия** (R2 частично: тесты на SSE не добавлены, lead задокументировал как ограничение демо). Функциональность подтверждена smoke дважды (до и после правки R3). Рекомендую всё же добавить httptest на SSE (watch + 403 + 401), чтобы не сломать при следующих изменениях.
- **N6. `handlers_resources.go`:** заказ с пустым `name` допускается (UI: «имя (необязательно)») — workflow должен присвоить имя по умолчанию; это уже предмет Review D (workflow), здесь проверено только, что запрос доходит. `DELETE /api/resources/{id}` удаляет запись ресурса напрямую (без операции/компенсации) — для демо приемлемо, аудит пишется.
- **N7. `main.go`:** `buildEngine` использует `ansible.Available()`; при отсутствии ansible — симуляция (как и обещано для memory-режима). `grpcSrv.Serve` ошибка → `log.Fatalf`; graceful shutdown не реализован (демо).
- **N8. `TestOnboardingDynamicService` проверяет только route/цель etcd-шага**, не текст (см. N2); `TestServiceHTMLXSSEscaped` проверяет отсутствие сырых payload'ов и наличие https-ссылки, но не наличие экранированных форм — smoke judge подтвердил и экранирование, и `#ZgotmplZ`, и экранирование `<title>`.

## 5. Чек-лист task-13 — статус

| Пункт | Статус |
|---|---|
| P1: `html/template` + регрессионный тест XSS (каталог и карточка под другим пользователем; https-ссылка сохраняется) | ✅ (server.go:6; server_test.go:910; smoke) |
| app.js: `escapeHtml(lv)` | ✅ (app.js:205) |
| R3: GET etcd — только ключи схемы | ✅ (handlers_etcd.go:68-106; in-process проверка) |
| R4: `POST /api/services` → `defaultSettingsSchema()` | ✅ (handlers_services.go:125,151-160; smoke) |
| R5: невалидный `since` → 400 | ✅ (handlers_logs.go:36-43; smoke) |
| R6: бейдж группы по `CanManage` | ✅ (catalog.html:18; smoke) |
| R7: onboarding подставляет управляемый сервис | ✅ (handlers_onboarding.go:14-27; тест; остаточный N2) |
| R9: `ReadHeaderTimeout`/`IdleTimeout`, без `WriteTimeout` | ✅ (main.go:69-75) |
| Новые тесты `TestAuthLifecycle`, `TestOnboardingDynamicService`, `TestServiceHTMLXSSEscaped` | ✅ |
| Расширенный scope: order/delete resources, retry/reconcile, AI REST/gRPC, wiring, UI | ✅ проверено (RBAC/экранирование/интеграционные тесты + smoke) |
| `go test -count=1 ./...`, `go vet ./...`, race server | ✅ |
| `gofmt` | ⚠️ N1 — три файла, не блокирует |

**Итог: APPROVE.** Блокирующих замечаний нет. Рекомендации N1–N6 — на усмотрение lead-а; ключевые к закрытию до релиза: `gofmt -w`, текст onboarding (N2), предварительная проверка членства в gRPC AI (N3), SSE-тест (N5).
