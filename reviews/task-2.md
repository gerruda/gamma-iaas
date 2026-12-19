# Review B — task-2: HTTP server, REST, templates, etcd/logs/operations, gRPC core

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/server/*` (`server.go`, `session.go`, `views.go`, `handlers_auth.go`, `handlers_services.go`, `handlers_pages.go`, `handlers_etcd.go`, `handlers_logs.go`, `handlers_operations.go`, `handlers_onboarding.go`, `grpc.go`), `web/` (шаблоны, `app.js`, `style.css`), `cmd/portal/main.go`, `proto-examples/`, `api/proto/`, а также `internal/onboarding`, `internal/metrics` (входят в scope task-2 по сообщению lead)
- **Связанная review-задача:** task-11
- **Дата:** 2026-12-19

## Вердикт: **REQUEST_CHANGES**

Функциональность и RBAC сделаны хорошо: свой/чужой доступ корректно разграничен на REST, страницах и gRPC; etcd (типизированные GET/PUT/DELETE + SSE watch), логи подов, операции, proto-контракты, gRPC reflection+auth, `/metrics` и onboarding работают — проверено и тестами, и ручным smoke-прогоном портала. Блокирующее ровно одно: **HTML-страницы рендерятся через `text/template` (без экранирования), что даёт stored XSS** через пользовательские поля сервиса (`name`, `description`, `docs_url`/`grafana_url`/`repo_url`), создаваемые `POST /api/services`. Воспроизведено: полезная нагрузка dev-billing-пользователя исполняется в браузере любого другого пользователя (включая admin) на каталоге и карточке сервиса. Чинится одной строкой (`html/template`) + регрессионный тест; после этого — APPROVE.

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` | **ok все пакеты** (server 0.650s, store 0.149s, etcdx 0.579s, settings 0.362s, auth 0.047s, `reviews/judge_checks` 0.382s; onboarding/metrics/ansible/proto-examples — no test files) |
| `go vet ./...` | **чисто** |
| `go test -count=1 -cover ./internal/server/` | ~? — см. покрытие ниже: `handleWatchEtcd` 0%, `handleLogout`/`handleMe`/`handleGroups`/`handleLoginPage` 0%, `RetryOperation` 0%, остальные 54–99% |
| `gofmt -l internal/server web cmd proto-examples` | пусто |
| Smoke: `go build ./cmd/portal` + запуск `HTTP_ADDR=127.0.0.1:18081 GRPC_ADDR=127.0.0.1:50052` | работает: `/healthz` 200, логин, каталог/карточка, etcd CRUD+SSE, логи, операции, 401/403/404, gRPC reflection+auth (grpcurl) |
| `grpcurl -plaintext 127.0.0.1:50052 list/describe` | reflection работает: `gamma.v1.CatalogService`, `gamma.v1.OperationsService`, `grpc.reflection.v1(.alpha).ServerReflection`; `describe` без сессии отдаёт дескрипторы (задумано: grpcurl работает) |

Использовал `proto-examples` (6 файлов: billing 3, trading 3), `api/proto` (сгенерированные catalog/operations/ai), `internal/onboarding`, `internal/metrics` — присутствуют, собираются.

---

## 2. БЛОКИРУЮЩЕЕ (P1): stored XSS — шаблоны на `text/template`

**Где:**
- `internal/server/server.go:10` — импорт `"text/template"`; `server.go:56` — `template.Must(template.ParseFS(web.FS, "templates/*.html"))`; `server.go:175-181` — `renderPage` исполняет `text/template`.
- Пользовательские данные попадают в HTML без экранирования:
  - `web/templates/base.html:7` — `<title>{{.Title}}` (`Title` = `svc.Name` для страницы сервиса, `handlers_pages.go:84`);
  - `web/templates/base.html:37` — `<a ... href="/services/{{.ID}}">{{.Name}}</a>`, `:40` — `{{.Description}}` (карточка в каталоге);
  - `web/templates/service.html:8` — `{{.Service.Name}}`, `:12-14` — `href="{{.Service.DocsURL}}"`, `GrafanaURL`, `RepoURL`, `:18` — `{{.Service.Description}}`.
- Источник данных: `POST /api/services` (`handlers_services.go:60-69`, `71-148`) принимает `name`, `description`, `docs_url`, `grafana_url`, `repo_url` от любого участника группы (или admin) без санитизации; `CreateService` сохраняет их как есть.

**Воспроизведено на живом портале** (smoke, `AUTO_SEED=true`, memory-режим):

```bash
# 1) dev-billing (своя группа) создаёт сервис с HTML/JS в полях
curl -s -c cj -X POST http://127.0.0.1:18081/api/login -H 'Content-Type: application/json' \
  -d '{"login":"dev-billing","password":"demo"}'
curl -s -b cj -X POST http://127.0.0.1:18081/api/services -H 'Content-Type: application/json' -d '{
  "group_id":"g-billing","name":"<img src=x onerror=alert(1)>","slug":"xss-test",
  "description":"</p><script>alert(document.cookie)</script>",
  "docs_url":"javascript:alert(1)"}'        # → 201, id=svc-...
# 2) dev-trading (чужая группа) открывает каталог и карточку
#    GET /                 → в HTML присутствует сырой  <img src=x onerror=alert(1)>
#                              и </p><script>alert(document.cookie)</script>
#    GET /services/{id}    → те же сырые payload'ы + href="javascript:alert(1)"
```

Итог: любой аутентифицированный пользователь (демо-пароль `demo` известен) может внедрить произвольный JS в страницы, которые открывают другие пользователи, включая `admin` (stored XSS; при демо на публичном VPS — реальный вектор, например кража cookie/сессии, действия от имени admin).

**Почему это контракт, а не вкусовщина:** task-11 прямо требует «шаблоны без XSS (html/template)»; PLAN §2/§19 — серверный рендеринг через `html/template`. Сейчас используется `text/template`; никаких ручных экранирований в шаблонах нет (`template.HTML`/`template.JS` в коде не используются — grep пуст), т.е. это не осознанный обход автоэкранирования, а просто неверный пакет.

**Исправление (минимальное):**
1. `internal/server/server.go:10`: `"text/template"` → `"html/template"`. Шаблоны написаны в обычном синтаксисе `html/template` и совместимы (HTML-контексты, атрибуты, `<title>`); после замены:
   - `<img ...>`/`<script>` в `Name`/`Description` будут экранированы (`&lt;img ...&gt;`), в том числе внутри `<title>`;
   - `href="javascript:alert(1)"` в `DocsURL`/`GrafanaURL`/`RepoURL` будет заменён на `#ZgotmplZ` (URL-санитайзер `html/template`).
2. Добавить регрессионный тест в `internal/server/server_test.go` (сейчас `TestPagesRender`, server_test.go:467-510, проверяет только наличие подстрок и XSS не ловит): создать сервис с payload'ами в `name`/`description`/`docs_url` (через `POST /api/services` под `dev-billing` или через `testStore`), затем под другим пользователем (`dev-trading`/`admin`) запросить `GET /` и `GET /services/{id}` и убедиться, что в теле **нет** сырых `<img src=x onerror=`, `<script>alert`, `javascript:alert(`, а есть экранированные формы (`&lt;img`, `#ZgotmplZ`/`#ZgotmplZ`). Плюс проверить, что легитимные `https://docs/...`-ссылки остались ссылками.
3. Дополнительно (defense in depth, не обязательно для APPROVE): валидировать схему `repo_url`/`docs_url`/`grafana_url` при создании (только `http`/`https`) — `handlers_services.go:60-126`.
4. Заодно подчистить `web/static/app.js:203-207`: в `innerHTML` для логов в class подставляется `lv = l.level.toLowerCase()` без `escapeHtml` (остальные поля экранированы — `escapeHtml`, app.js:214-218). Сейчас `level` приходит только из seed (info/warn/error), но если логи станут пользовательскими — это DOM-XSS; достаточно `escapeHtml(lv)` или whitelist `info|warn|error|debug`.

---

## 3. Проверено и подтверждено (без замечаний)

### 3.1. Аутентификация, сессии, 401/403/404
- `POST /api/login` (handlers_auth.go:17-47): JSON body ≤1MB, пустые login/password → 400; неверный логин/пароль → 401 (`auth.CheckPassword` — constant-time, `auth/password.go`); успех → cookie `gamma_session` (HttpOnly, SameSite=Lax, Path=/, MaxAge 24h) + JSON `user`; `PasswordHash` имеет `json:"-"` → в ответе отсутствует (проверено: в `/api/login` и `/api/me` нет `password`; тест server_test.go:280-282).
- `POST /api/logout` (handlers_auth.go:49-62): удаляет серверную сессию + сбрасывает cookie; smoke: после logout `GET /api/me` → 401. (Юнит-теста нет — см. §5 R2.)
- Сессии: `MemorySessions` (session.go:26-62), id = 24 случайных байта hex (crypto/rand), потокобезопасно. `authenticate` (server.go:120-139) проверяет cookie → сессию → пользователя; битая/пустая cookie → не аутентифицирован.
- `withAuthAPI` (server.go:141-150): нет сессии → **401** `{"error":"unauthorized"}`; `withAuthPage` (152-161): нет сессии → **303** на `/login`. Проверено: анонимные `/api/services`, `/api/services/svc-billing`, `/api/onboarding`, etcd → 401; `GET /` → 303 `/login` (тест server_test.go:300-313).
- 404: неизвестный сервис/под/операция → 404 (smoke: `/api/services/nope` 404, `/api/pods/nope/logs` 404, `/api/operations/nope` 404); страница `/services/nope` → 404.
- `/login` при уже валидной сессии → редирект на `/` (handlers_auth.go:86-91). `GET /api/me`, `/api/groups` — 200, отдают только `id/login/name/is_admin` и группы (smoke; юнит-тестов нет — §5 R2).
- `GET /healthz` — 200; `/metrics` — 200 (см. 3.6).

### 3.2. RBAC «свой/чужой» — REST и страницы
Политика: `auth.Policy.AccessFor` (auth/policy.go:23-33): admin — полный доступ ко всем; участник группы-владельца — полный; иначе базовая карточка (read-only).
- `GET /api/services` (handlers_services.go:18-39): все сервисы как `ServiceCard` с флагами `is_own`/`access{can_view_basic,can_view_full,can_manage}`; фильтр `?group=` — обычное сужение (чужие карточки всё равно базовые). Тест: server_test.go:315-342 — у `dev-billing` `svc-billing` can_manage=true, `svc-trading` can_manage=false, can_view_basic=true.
- `GET /api/services/{id}` (handlers_services.go:41-58 → views.go:158-204): для чужих `buildServiceDetail` возвращает **только** `ServiceCard` + `ProtoContracts` (ранний `return` при `!CanViewFull`, views.go:167-169); `repo_url`, `etcd_prefix`, `settings_schema`, `resources`, `pods` не заполняются. Smoke `dev-trading` на `s-billing-api`: `repo_url/etcd_prefix/settings_schema/resources/pods` — отсутствуют; `proto_contracts`/`proto_files` — присутствуют (proto-контракт — часть базовой карточки по PLAN §5/§6; допустимо). Тест: server_test.go:371-389.
- Своя карточка: полная — repo, etcd prefix, settings schema, resources (с params), pods. Тест server_test.go:348-369.
- Admin: `CanManage=true` на всех; smoke: карточка `s-trading-matching` под admin содержит etcd-root и AI-форму; тест server_test.go:392-409.
- `POST /api/services` (handlers_services.go:71-148): 400 при пустых `group_id/name/slug` и невалидном slug (`slugRe`, :16, :83-86); 404 для неизвестной группы (:87-94); **403 для чужой группы** (не admin и не member, :95-98); 409 при дубле slug (:100-110); 201 + `status=pending` + `etcd_prefix=/gamma/services/<slug>/config/`; аудит `service.create` (:132-140). Тесты: server_test.go:411-465 (своя группа, чужая, дубль slug, плохой slug, admin в любую группу). Smoke: 201/403/409 воспроизводятся.
- Страницы: `GET /` (handlers_pages.go:24-58) — группировка по группам, для чужих карточек только «Карточка»; `GET /services/{id}` (66-88) — для чужих шаблон показывает баннер «чужая группа» и не рендерит блоки `Ресурсы`/`Поды и логи`/`etcd`/`ИИ-помощник` (`service.html:20-24`, `{{if .Service.Access.CanViewFull}}` :27-87); proto-контракт виден всем (:89-108). Тесты server_test.go:467-510 (в т.ч. отсутствие `ai-form` на чужой странице). Smoke: `GET /` под `dev-trading` — карточка `s-billing-api` имеет только кнопку «Карточка»/бейдж «только просмотр».

### 3.3. etcd: типизированные GET/PUT/DELETE + SSE watch
- Все etcd-ручки идут через `loadServiceForManage` (handlers_etcd.go:42-57): 404 неизвестный сервис, **403 чужим** (`requireManage`, server.go:186-193), admin/свои — можно. Smoke `dev-trading` на `s-billing-api`: `GET etcd` 403, `PUT etcd` 403; аноним — 401. Тесты: server_test.go:568-577.
- `GET /api/services/{id}/etcd` (:68-119): префикс `etcdBasePrefix` (из `EtcdPrefix`, с гарантированным `/`), значения из etcd, для отсутствующих — `Default` + `source=default`; `is_default`; возвращает `type/description/validation` из схемы; ключи в etcd вне схемы — как `string`, `source=etcd`.
- `PUT /api/services/{id}/etcd/{key}` (:125-167): ключ обязан быть в `SettingsSchema` (иначе 400); значение проходит `settings.Normalize` (валидация+нормализация) → 400 при ошибке; запись в `ConfigStore`, аудит `etcd.set`; ответ `{key, value(normalized), type, prefix}`. Интеграция с C2 (task-7) подтверждена smoke: `http.port=not-an-int` → 400; `log.level=verbose` → 400 (oneof); `http.port=99999` → 400 (range); `http.port=8081` → 200; `http.port` после PUT читается как `source=etcd`.
- `DELETE /api/services/{id}/etcd/{key}` (:169-195): ключ из схемы; `etcdx.ErrNotFound` допустим (идемпотентный сброс); аудит `etcd.delete`; ответ `{"status":"reset"}`; после сброса `GET` показывает `default`. Тесты: server_test.go:579-594.
- `GET /api/services/{id}/etcd/watch` (:198-242): SSE; требует manage (403 чужим — smoke; 401 аноним); `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`; начальный `: connected`; события `event: put|delete` + `data: {"key":"<относительный>","value":...,"type":...}`; `r.Context().Done()` → выход (и etcdx-подписка закрывается); ключ наружу — относительный (`TrimPrefix`); JSON-маршалинг экранирует переводы строк. **Smoke:** подписка + два PUT (`debug`, `warn`) + DELETE → в потоке пришли `put debug`, `put warn`, `delete`; чужая подписка → 403 JSON. `metrics.statusRecorder` реализует `Flush()` (metrics.go:60-76), поэтому SSE через `Handler()` не ломается (проверено smoke).
- **Тест на SSE отсутствует** (`handleWatchEtcd` 0% покрытия) — см. §5 R2 (не блокирует, т.к. фича подтверждена smoke; но регрессию стоит закрыть).

### 3.4. Логи подов
- `GET /api/pods/{id}/logs` (handlers_logs.go:13-47): неизвестный под → 404; сервис пода; `AccessFor(...).CanViewFull` — только свои/admin, чужим **403** (`"logs are available only for your group's services"`); фильтры `level` (точное совпадение в store) и `since` (RFC3339, включительно); ответ `{pod, logs}`. Тесты: server_test.go:597-634 (свои, level=warn, чужие 403). Smoke: `dev-trading` на `pod-billing-api-1` → 403.
- Мелочь: невалидный `since` молча игнорируется (handlers_logs.go:36-40) — см. §5 R5.

### 3.5. Операции
- `GET /api/operations` (handlers_operations.go:15-59): без фильтра — admin все группы, остальные — только свои группы по memberships; `?group=` чужой → **403**; сортировка по CreatedAt DESC, затем ID; пустой результат — `[]` (не null). `GET /api/operations/{id}` (:61-77): 404 нет; чужая группа (не admin) → **403**; своя/admin → 200. Тесты: server_test.go:636-668; smoke: `dev-billing` видит только свои операции, `op-trading-risk` → 403; admin видит все.
- Отдаётся полный `domain.Operation` (включая `steps`, `params`, `result`, `error`) — own/admin; секретов там нет.

### 3.6. Proto-контракты в карточке
- `loadProtoContracts` (views.go:86-103): встроенная ФС `proto-examples` (`embed.FS`), путь `proto-examples/...` мапится в `billing/...`/`trading/...`; для отсутствующих — заглушка-комментарий. `ProtoContracts` входят в `ServiceDetail` и для своих, и для чужих (часть базовой карточки). Тесты: server_test.go:730-755 (свой и чужой; содержимое `service BillingApi`). Smoke: foreign detail содержит 2 proto-контракта.
- Шаблон `service.html:89-108` рендерит `<details>/<pre>` с содержимым контрактов (после перехода на `html/template` HTML-символы в proto будут экранироваться — визуально корректно).

### 3.7. gRPC: reflection + auth по metadata + RBAC
- `NewGRPCServer` (grpc.go:25-31): `CatalogService`, `OperationsService`, `reflection.Register`. **Reflection работает без сессии** (задумано: «grpcurl работает без локальных .proto»); бизнес-методы без сессии → `Unauthenticated` (smoke: grpcurl без metadata → `Code: Unauthenticated, Message: missing session...`).
- `grpcAuth` (grpc.go:34-64): сессия из metadata `x-session-id` или `authorization: Bearer <session>`; нет/невалидна/пользователь не найден → `Unauthenticated`; membership-ошибка → `Internal`. Smoke: оба варианта работают (`x-session-id` и `Bearer`).
- `CatalogService.ListServices` (109-130): все сервисы, опциональный `group_id`; `pbService(..., full=false)` — базовые поля + `is_own/can_manage`, без resources/pods (smoke: у `dev-billing` `s-billing-api` canManage=true, чужие — без флагов).
- `CatalogService.GetService` (132-149): 404 → `NotFound`; `pbService(..., full=true)` — для своих/admin добавляет `etcd_prefix`, `repo_url`, `resources`, `pods`; для чужих — только база (smoke: свой — resources 3, pods 2, etcdPrefix; чужой — 0/0, пустые etcdPrefix/repoUrl). `full && acc.CanViewFull` (grpc.go:82) — корректная защита.
- `OperationsService.GetOperation` (181-197): 404 `NotFound`; чужая группа → `PermissionDenied` (smoke); своя → полная операция со steps/resultJson (smoke `dev-trading` → `op-trading-risk`, 7 steps). `ListOperations` (199-244): та же логика групп, что в REST (admin — все; иначе свои; фильтр чужой группы → `PermissionDenied`). `RetryOperation` (246-269): membership-проверка есть; при `retryOperation == nil` → `Unimplemented` (сейчас не подключён — запланировано; smoke на чужой опереции дал `PermissionDenied`, на своей было бы `Unimplemented`).
- Тесты: `grpc_test.go:39-123` (bufconn): unauthenticated, list RBAC flags, own resources/pods/etcd, foreign basic-only, NotFound, operations RBAC. Приемлемо; `RetryOperation` и `authorization: Bearer` юнит-тестами не покрыты (smoke проверено).

### 3.8. Шаблоны и клиентский JS (кроме P1)
- `app.js` аккуратно экранирует данные API при вставке в `innerHTML`: `escapeHtml` (app.js:214-218) применяется в `renderEtcd`/`controlFor`/логах/тосте тура; `toast` и ошибки логина — `textContent`; `tourRender` — `escapeHtml(step.title/text)`; логи — `escapeHtml(l.message/ts)`. Единственное исключение — `lv` (class) в логах (:204-205), см. P1 п.4.
- `data-*`/`value` атрибуты в etcd-контролах экранируются (`escapeHtml(s.key/s.value/...)`).
- `EventSource` watch: обновляет поле `input.value` (не HTML) и вызывает `loadEtcd()` при delete — безопасно.
- Статика отдаётся из `embed.FS` (`web.FS`), `http.FileServer` — без доступа к ФС хоста.

### 3.9. Метрики и onboarding
- `/metrics` (metrics.go): свой реестр, `gamma_http_requests_total{method,code}`, `gamma_http_request_duration_seconds`, `gamma_operations{type,status}` (сбор из store на scrape — не падает на пустом/любом store); `Wrap` считает запросы и сохраняет `Flusher` для SSE. Тест server_test.go:670-688: метрики присутствуют, нет `gamma_session`/`password`. Smoke: 200.
- `/api/onboarding` (handlers_onboarding.go): 401 аноним; 200 со списком шагов ≥5, поля заполнены (`onboarding.go`), тест server_test.go:690-728. Шаги покрывают etcd/logs/ai; клиентский тур — localStorage + подсветка.

### 3.10. Утечки password hash и прочее
- `domain.User.PasswordHash` — `json:"-"`; ни `/api/login`, ни `/api/me`, ни `/api/groups`, ни `/metrics`, ни HTML-страницы hash не отдают (проверено тестами server_test.go:280-282, 685-687 и smoke). В логах сервера — только адреса/ошибки, без паролей/сессий.
- `/healthz`, `/metrics`, reflection — без аутентификации (осознанно, convention; данных пользователей не отдают).
- `prod`-режим возвращает понятную ошибку (`main.go:52-74`) — запланировано, не замечание.

---

## 4. Известное и запланированное (не замечания)

По заданию и сообщению lead не считаю замечаниями: отсутствие эндпоинтов заказа ресурсов (`POST /api/services/{id}/resources` и т.п.), AI-чата (`POST /api/ai/chat`), REST retry, `AiService` gRPC; `RetryOperation` gRPC → `Unimplemented` пока не подключён; prod-режим (PG/etcd/Redis/Ansible); кнопки «Заказать ресурс»/AI-форма на странице нефункциональны до подключения соответствующих API — ожидаемо для этой итерации.

---

## 5. Неблокирующие замечания / рекомендации

- **R1 (сделан как P1):** `text/template` → `html/template`, регрессионный тест на экранирование; `escapeHtml(lv)` в app.js.
- **R2. Нет тестов на часть подключённых путей** (покрытие `internal/server`): `handleWatchEtcd` — 0%, `handleLogout`, `handleMe`, `handleGroups`, `handleLoginPage` — 0%, `RetryOperation` — 0%; `grpcAuth` — 76% (вариант `authorization: Bearer` не покрыт). Функциональность подтверждена ручным smoke (SSE put/put/delete, logout → 401, `/api/me`, `/api/groups`, grpcurl с обоими видами metadata). Рекомендую добавить httptest на SSE (watch + 403 чужим + 401 аноним) и простые тесты logout/me/groups — чтобы не сломать при следующих итерациях.
- **R3. Ключи etcd вне схемы:** `GET .../etcd` показывает их как `string`-настройки (`handlers_etcd.go:102-114`, комментарий «read/write-совместимость»), но `PUT`/`DELETE` такие ключи отклоняют как `unknown setting key` (`:131-135`, `:175-178`); в UI им рисуются кнопки «Сохранить/Сброс», которые вернут 400. В seed/обычном сценарии таких ключей нет (пишутся только ключи схемы), но если внешний etcd-клиент/будущий код положит ключ вне схемы — получится несогласованность. Варианты: разрешить PUT/DELETE строковых ключей вне схемы или помечать их read-only в `GET`/UI.
- **R4. `POST /api/services` не задаёт `SettingsSchema`:** у созданного вручную сервиса `GET .../etcd` возвращает `settings: []`, а `PUT` любого ключа → 400 `unknown setting key` (smoke подтверждён: `settings_schema: None`; `PUT log.level` → 400). Для seed-сервисов и сервисов, создаваемых агентом (task-9, дефолтная схема), это не проблема; если ручное создание через API — демо-путь, стоит либо задавать дефолтную схему в `handleCreateService`, либо документировать, что схема приходит из workflow/agent.
- **R5. `since` в логах:** невалидный формат молча игнорируется (`handlers_logs.go:36-40`) → 200 без фильтра. Лучше 400 с понятной ошибкой (или задокументировать).
- **R6. Каталог под admin:** заголовок группы показывает «только просмотр» (`catalog.html:18` использует `.IsMember`, а у admin членств нет), при этом карточки сервисов — «моя группа» и с кнопками управления (`CanManage=true`). Smoke подтверждён: group badge «только просмотр» ×2, service badges «моя группа» ×4. Косметика UI: использовать `CanManage`/`IsAdmin` для бейджа группы.
- **R7. Обучающий тур захардкожен на `s-billing-api` и свои-only блоки:** шаг `open-service` таргетит `a.card-title[href="/services/s-billing-api"]` (`onboarding.go:35`), шаги etcd/logs/ai — `#etcd-root`/`#logs`/`#ai` (`:40-69`), которых нет на чужой карточке. Для пользователей trading-группы тур по шагам 4–7 не подсветит цели (целится в чужой сервис); сам тур не ломается (панель идёт дальше), но демо-сценарий для не-billing аккаунтов выглядит неполным. Можно выбирать свой сервис пользователя или не вести trading-пользователей на billing-api.
- **R8. Мелкие гонки/валидации при создании сервиса:** уникальность `slug` проверяется чтением (`handlers_services.go:100-110`) до `CreateService`; store не гарантирует уникальность slug (`CreateService` проверяет только ID) — два одновременных POST с одним slug могут оба пройти. Для демо некритично; позже — уникальный индекс/проверка в store. Также `GetGroup` выполняется до проверки членства (:87-98): любой аутентифицированный может отличить существующую чужую группу (403) от несуществующей (404) — слабая утечка перечисления групп.
- **R9. Усиление для VPS-деплоя (не блокирует):** `http.ListenAndServe` без таймаутов (`main.go:47`) — стоит `ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout` (SSE требует аккуратно с WriteTimeout — только для обычных ручек/через `http.Server` с `ResponseController`); cookie без `Secure` (демо по HTTP; за nginx/TLS — включать); gRPC без TLS (демо). `X-Content-Type-Options: nosniff` для ответов — полезно.
- **R10. SSE-политика drop'а и буферизация:** etcdx дропает новые события при переполнении буфера 64 (см. Review C); для UI watch это приемлемо (есть `loadEtcd`/resync при delete и перезагрузке), просто зафиксировано.
- **R11. `handleCreateService` `now := time.Now()` (локальная зона) vs `nowUTC()` в etcd-аудите** — `CreatedAt` и `TS` в аудите в разных зонах; на демо не влияет (JSON RFC3339 с зоной). Косметика.
- **R12. `log.Printf` ошибок `AppendAudit` игнорируются (`_ =`)** — для демо ок.

## 6. Чек-лист task-2 / task-11 — статус

| Требование | Статус |
|---|---|
| `cmd/portal/main.go`: конфиг, memory-режим, seed, HTTP + gRPC запуск | ✅ (prod — запланировано) |
| Логин/логаут/`/api/me`; 401 на API, 303 на страницы | ✅ |
| `GET /api/groups`; `GET /api/services`; `GET /api/services/{id}` (своя полная / чужая базовая); `POST /api/services` | ✅ |
| RBAC свой/чужой на API и страницах; чужие etcd/логи/операции → 403 | ✅ (смoke + тесты) |
| etcd типизированные GET/PUT/DELETE + watch SSE | ✅ (smoke: CRUD, валидация oneof/range, SSE put/put/delete, 403/401; тест на SSE отсутствует — R2) |
| Логи подов (level/since, RBAC) | ✅ |
| Чтение операций (список/деталь, RBAC) | ✅ |
| proto-контракты в карточке (свои и чужие) | ✅ |
| gRPC: Catalog/Operations + reflection + auth по metadata + RBAC | ✅ (grpcurl smoke + bufconn-тесты; `AiService`/retry — запланировано) |
| Шаблоны без XSS (`html/template`) | ❌ **P1** — используется `text/template`, stored XSS воспроизведён |
| Нет утечек password hash | ✅ (тесты + smoke) |
| `go test ./...`, `go vet ./...` | ✅ (но нет тестов на XSS/SSE — R2) |

## 7. Что нужно для APPROVE

1. **P1 (обязательно):** перевести шаблоны на `html/template` (`internal/server/server.go:10`); добавить регрессионный тест в `internal/server/server_test.go`: payload `<img src=x onerror=...>`, `</p><script>...`, `javascript:...` в `name`/`description`/`docs_url` созданного сервиса не попадает сырым в `GET /` и `GET /services/{id}` под другим пользователем (экранировано / `#ZgotmplZ`); легитимные https-ссылки остаются ссылками. Плюс `escapeHtml(lv)` в `web/static/app.js` (по желанию — в том же коммите).
2. Перезапустить `go test -count=1 ./... && go vet ./...` и smoke каталога/карточки; после этого — повторное ревью и APPROVE.
3. R2–R12 — рекомендации, не блокируют; R2 (тесты SSE/logout/me/groups) и R3/R4 (etcd вне схемы, схема нового сервиса) стоит закрыть в следующих итерациях.
