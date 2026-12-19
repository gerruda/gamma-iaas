# Review E — task-9: LLM (Stub/Qwen) + AI agent

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/llm/` (`llm.go`, `stub.go`, `qwen.go`, тесты), `internal/agent/` (`agent.go`, `agent_test.go`) — task-9
- **Связанная review-задача:** task-15
- **Дата:** 2026-12-19

## Вердикт: **APPROVE**

StubLLM, QwenLLM и agent.Handle соответствуют контракту task-9: правила ресурсов/действий/имени, детерминизм и отсутствие сети у стаба, корректный OpenAI-совместимый запрос и разбор ответа (включая markdown fences) у Qwen, RBAC и ErrForbidden, сборка create_service/add_resource, ожидание терминального статуса и отчёт. Блокирующих замечаний нет. Неблокирующие наблюдения: извлечение имени сервиса в StubLLM только для латиницы, проброс неизвестных типов ресурсов в workflow, гонка уникальности slug, покрытие отдельных defensive-веток (§5).

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./internal/llm/... ./internal/agent/...` | **ok** (llm 0.295s, agent 0.509s) |
| `go test -race -count=1 ./internal/llm/... ./internal/agent/...` | **ok** — llm 1.413s, agent 1.837s, гонок нет |
| `go test -count=1 ./...` | **ok все пакеты** (agent, ansible, auth, config, etcdx, llm, metrics, onboarding, server, settings, store, workflow, judge_checks) |
| `go vet ./...` | **чисто** (exit 0) |
| Покрытие | **llm 93.1%**, **agent 87.8%**; непокрыты в основном defensive-ветки/алиасы (`resultStrings []any` 30%, `resultString` 60%, `normalizeResourceType` 66.7%, `buildGroupContext` 77.3%, `uniqueSlug` 87.5%, `waitAndReport` 86.7%; Qwen `ParseIntent` 85.4%) |
| `gofmt -l internal/llm internal/agent` | пусто |
| Дополнительный зонд judge (временная программа, в репозиторий не добавлялась) | см. §3: 10 фраз StubLLM, детерминизм, 12 сценариев agent.Handle с fake Runner на memory-store |

---

## 2. Что проверено и подтверждено

### 2.1. Контракт `internal/llm` (llm.go)
- `ResourceRequest{Type, Name}`, `Intent{Action, ServiceName, RepoURL, Resources, Reply}`, `Client{ParseIntent(ctx, groupContext, message) (Intent, error); Name()}`, `Config{Provider, BaseURL, APIKey, Model, HTTPClient}` — совпадают с task-9.
- `New(cfg)` (llm.go:52-61): `""`/`"stub"` → `NewStub()`; `"qwen"` → `NewQwen(cfg)`; неизвестный провайдер → ошибка. `Name()` — `"stub"` / `"qwen"`.

### 2.2. StubLLM (stub.go)
- Ресурсы (stub.go:27-35, 107-130): `postgres/postgres?` → точнее `postgres|постгрес|постгре` → `postgres_db`; `kafka|кафк` → `kafka_topic`; `redis|редис` → `redis`; `memcached|мемкеш` → `memcached`. Порядок — по первому упоминанию (`sort.SliceStable` по позиции), дублей нет (один тип — один хит). Зонд: «нужен новый сервис с постгресом и кафкой» → `[postgres_db, kafka_topic]`; повторный вызов — идентично (детерминизм).
- Действия (stub.go:38-47, 79-92): `createMarkers` («новый сервис», «создай сервис», «создать сервис», «нужен сервис», «new service», «create service») → `create_service`; `addMarkers` («добавь», «добавить») + `\badd\b` (отдельное слово, не «address») → `add_resource`; create имеет приоритет при обоих маркерах; иначе `info` с подсказкой `stubInfoReply`.
- Имена:
  - create: `serviceNameRe` (`сервис|service <name>`) и `namedRe` («назови/назвать/name it <name>»), стоп-слова (`with`, `and`, `new`, …), иначе `""` (stub.go:50-61, 133-142). Зонд: «создай сервис payments с postgres и redis» → `payments` + `[postgres_db, redis]`; «create service with postgres» → имя `""` (стоп-слово `with`), «create service payments with kafka» → `payments` + `kafka_topic`.
  - add: `matchServiceInContext` (stub.go:147-170) ищет slug или отображаемое имя сервиса из `groupContext` без учёта регистра, возвращает slug; при совпадениях — раньше и длиннее. `parseContextServices` (179-197) парсит строки «Name (slug)», отбрасывает строки без скобок/с пробелами/`:`/`/` в slug (квоты/заголовки не принимаются за сервис). Зонд: «добавь billing-api memcached» → `billing-api` + `memcached`; «add billing-worker redis» → `billing-worker` + `redis`; «добавь Billing API redis» → `billing-api` + `redis` (по отображаемому имени).
- Детерминизм, отсутствие сети (нет `net/http` в stub.go), уважение ctx (`ctx.Err()` в начале, stub.go:74-76; тест `TestStubContextCanceled`).

### 2.3. QwenLLM (qwen.go)
- `NewQwen` (qwen.go:39-57): пустой (после TrimSpace) `APIKey` → ошибка; пустые `BaseURL`/`Model`/`HTTPClient` → дефолты (`dashscope …/compatible-mode/v1`, `qwen-flash`, `http.Client{Timeout: 30s}`); `BaseURL` с хвостовым `/` нормализуется (`TrimRight`). `Name() == "qwen"`.
- Запрос (qwen.go:101-125): `POST {baseURL}/chat/completions`; `Authorization: Bearer <key>`; `Content-Type: application/json`; тело: `model`, `messages` (system с JSON-схемой `Intent` + user с groupContext и сообщением), `response_format: {"type":"json_object"}`, `temperature: 0`; `http.NewRequestWithContext` (ctx уважается). Тест `TestQwenParseIntent` проверяет метод/путь, авторизацию, модель, `response_format`, наличие system+user.
- Ответ (qwen.go:130-159): чтение с лимитом 4 MiB; не-2xx → ошибка с кодом и усечённым телом (до 400 рун); невалидный JSON-конверт → ошибка; `error.message` при 2xx → ошибка API; пустые `choices` → ошибка; `content` с markdown-fences снимается `stripJSONFences` (qwen.go:163-180: ```` ```json\n…\n``` ````, fence без языка, fence в одну строку, хвостовой fence); невалидный JSON в content → ошибка с фрагментом; пустой `action` → `"info"`; ошибка сети/таймаута → обёрнутая ошибка. Покрыто `TestQwenMarkdownFences`, `TestQwenErrors` (HTTP 500, 401 с телом, битый конверт, пустые choices, невалидный JSON, connection error), `TestQwenCustomHTTPClient`.

### 2.4. Agent (agent.go)
- `Options{Store, Engine, LLM, Fallback, Now, WaitTimeout}`, `New` (agent.go:63-79): дефолты `Now=time.Now`, `WaitTimeout=10s`; `Result{Reply, Intent, Operation}`, `ErrForbidden` — совпадают с task-9.
- `Handle` (agent.go:99-139):
  - nil-зависимости → понятные ошибки; отменённый ctx → ошибка контекста;
  - **доступ**: `!user.IsAdmin && !auth.IsMember(ms, groupID)` → `ErrForbidden` (обёрнут с логином/группой; `errors.Is` работает). Зонд: `dev-billing` → `g-trading` → `ErrForbidden`; `admin` → любая группа — ок;
  - группа: `GetGroup(groupID)`; `groupContext` (162-192): «Группа: …», сервисы «- Name (slug)», квоты «- type: used/limit» (used через `CountResourcesByGroup`; при ошибке used=0); пустые списки — «(сервисов нет)»/«(квоты не заданы)»; строки квот не ломают парсер сервисов;
  - `parseIntent` (142-158): основной LLM; при ошибке — `Fallback` (если задан), иначе ошибка; при отменённом ctx fallback не вызывается. Зонд: primary падает → fallback (stub) отвечает; без fallback → ошибка `agent: разбор запроса: …`.
- `create_service` (195-235):
  - имя: `intent.ServiceName` или `"new-service"`; slug: `slugify` → `uniqueSlug` по **всем** сервисам (уникальность в рамках хранилища); зонд: «создай сервис payments …» → Name `payments`, slug `payments`; повторный «billing-api» → slug `billing-api-2`;
  - сервис: `Description` («Сервис … созданный ИИ-помощником»), `RepoURL`/`DocsURL`/`GrafanaURL` — заглушки от slug, `EtcdPrefix=/gamma/services/<slug>/config/`, `Status=pending`, `SettingsSchema=defaultSettingsSchema()` (4 ключа с правилами: `log.level` oneof, `http.port` range, `http.timeout` duration, `cache.max_size` size), `CreatedAt=a.now()`;
  - ресурсы: `buildResources(slug, intent.Resources)` — алиасы типов (postgres/postgresql/pg/db → postgres_db и т.п., agent.go:423-442), имена по умолчанию `<slug>-db/-topic/-cache/-memcached` (445-461), дедуп по `(type,name)`, пустые типы отбрасываются; зонд: postgres+redis → `payments-db`, `payments-cache`;
  - `Engine.Submit(ctx, Request{GroupID, UserID, Type: "create_service", Service: &svc, Resources})` (223-229); ошибка Submit → обёрнутая ошибка; базовый Reply «Создаю сервис «…» (slug …)».
- `add_resource` (238-266):
  - ищет сервис группы `findServiceByName` (slug или Name, `EqualFold`, точное совпадение; 371-382); не найден → `Result{Reply: "Не нашёл сервис …", Intent}` **без операции** (и без Submit) — зонд подтвердил (`Не нашёл сервис в группе team-billing: уточните имя. Доступные сервисы: …`);
  - пустой список ресурсов → уточняющий Reply без операции (разумное дополнение; зонд: «добавь billing-api» → «Уточните, какой ресурс добавить…»);
  - иначе `Engine.Submit(Type: "add_resource", ServiceID, Resources)`; имена ресурсов по умолчанию — от slug сервиса; ошибка Submit → ошибка.
- `info`/неизвестное действие (132-138): `intent.Reply` или `infoHint`, без операции.
- Ожидание и отчёт (271-350):
  - `waitAndReport`: если операция уже терминальна — без ожидания; иначе `waitOperation` (poll `GetOperation` каждые 25ms, `WaitTimeout`, `ctx.Done()` → вернуть последний снимок, не терминально); ошибки чтения store игнорируются до таймаута;
  - `terminal && active` → Reply = base + « — операция <id> завершена.\n» + `reportFromResult` (message, «Адрес: …», «Ручки: endpoints…», «Ссылки: links…»); при пустом Result — «Операция завершена.»;
  - `terminal && error` → Reply с `op.Error` (или «неизвестная ошибка»);
  - прочие терминальные (deleted) → статус; не дождались → «операция выполняется, id … (статус: …)»;
  - `Result.Operation` — последний снимок (указатель на копию). Зонд: active с Result → отчёт содержит message/address/endpoints/links; pending → «операция выполняется, id op-p (статус: pending)»; error → «… завершилась ошибкой: boom»; уже active → отчёт без ожидания.
- Интеграция с порталом подтверждена в Review B2 (smoke): REST `POST /api/ai/chat` (own/foreign 403, create_service → active, отчёт с адресом/ручками) и gRPC `AiService.Chat` (Unauthenticated/InvalidArgument/own info); `main.go` собирает `agent.New` с `StubLLM`/`QwenLLM` + fallback Stub.

---

## 3. Дополнительный зонд judge (сводка)

| Сценарий | Результат |
|---|---|
| Stub: «нужен новый сервис с постгресом» | `create_service`, svc `""`, `[postgres_db]` |
| Stub: «добавь billing-api memcached» (контекст с сервисами) | `add_resource`, svc `billing-api`, `[memcached]` |
| Stub: «создай сервис payments с postgres и redis» | `create_service`, svc `payments`, `[postgres_db, redis]` |
| Stub: «привет» | `info` + подсказка |
| Stub: «create service with postgres» | `create_service`, svc `""` (стоп-слово) |
| Stub: «create service payments with kafka» | `create_service`, svc `payments`, `[kafka_topic]` |
| Stub: «добавь Billing API redis» | `add_resource`, svc `billing-api` (по имени) |
| Stub: «создай сервис Оплата с postgres» | `create_service`, svc `""` (см. §5 N1) |
| Детерминизм ресурсов | одинаково |
| Agent: add_resource несуществующего сервиса | Reply «Не нашёл…», `Operation=nil`, Submit не вызван |
| Agent: add_resource без ресурсов | уточняющий Reply, без операции |
| Agent: forbid / admin | `ErrForbidden` / ok |
| Agent: create payments | Request: type=create_service, group=g-billing, user=u-dev-billing, slug=payments, etcd=/gamma/services/payments/config/, 4 ключа схемы; ресурсы `payments-db`, `payments-cache`; Reply с отчётом |
| Agent: дубль slug billing-api | slug `billing-api-2` |
| Agent: pending/error/уже active/Submit error | «операция выполняется…» / «завершилась ошибкой: boom» / отчёт / ошибка |
| Agent: LLM error + fallback / без fallback | fallback отвечает / ошибка |

---

## 4. Соответствие task-9 — чек-лист

| Требование | Статус |
|---|---|
| `llm` типы ResourceRequest/Intent/Client/Config/New; `"stub"`→Stub, `"qwen"`→Qwen (пустой ключ — ошибка) | ✅ |
| StubLLM: ресурсы (4 типа, порядок, без дублей), create/add маркеры (вкл. англ. add), имя из «сервис/назови», add — поиск в groupContext «Name (slug)», иначе info; детерминизм, без сети | ✅ |
| QwenLLM: POST /chat/completions, Bearer, JSON-схема в system, groupContext+message, response_format json_object, парсинг JSON + markdown fences, ошибки не-200/пустой ключ/битый JSON/сеть/ctx | ✅ |
| Agent Options/New/Result/ErrForbidden; доступ admin/member; groupContext сервисы+квоты | ✅ |
| create_service: имя/slug уникализация, EtcdPrefix, SettingsSchema по умолчанию, имена ресурсов по умолчанию, Submit | ✅ |
| add_resource: поиск сервиса группы, «Не нашёл …» без операции, Submit | ✅ |
| info/неизвестно → Reply с подсказкой, без операции | ✅ |
| Ожидание терминального статуса (poll 25ms, WaitTimeout ~10s, ctx), отчёт active (message + address + endpoints), error, timeout «операция выполняется, id …», Result.Operation — последний снимок | ✅ |
| Тесты StubLLM, Agent (create/add/foreign/info/timeout/error/fallback/slugs), Qwen httptest (fences, ошибки) | ✅ |
| `go test ./internal/llm/... ./internal/agent/...`, `go test ./...`, `go vet ./...` (+ `-race`) | ✅ |

---

## 5. Неблокирующие наблюдения

- **N1. StubLLM извлекает имя сервиса только латиницей** (`serviceNameRe`/`namedRe`, stub.go:50-51: `[a-z][a-z0-9_-]*`). Зонд: «создай сервис Оплата с postgres» → `ServiceName=""` → агент подставляет `new-service` (и `/services/new-service/...`). Для демо-фраз task-9 («payments», «billing-api», «нужен новый сервис…») всё проходит; для русскоязычного имени ожидаемо получить `new-service`. Если хочется поддержать кириллицу — расширить regex (и, возможно, транслитерацию для `slugify`, иначе slug всё равно будет `new-service`). Косметика/UX, не блокирует.
- **N2. Проброс типов ресурсов.** `normalizeResourceType` (agent.go:423-442) нормализует алиасы, но неизвестный тип возвращает как есть, а `cpu`/`ram` пропускает в workflow. StubLLM возвращает только 4 управляемых типа, в промпте Qwen — тоже только 4; но при галлюцинации Qwen (`"type":"foo"` или `"cpu"`) ресурс уйдёт в `Engine.Submit` → `provision_resources`. Стоит либо фильтровать в `buildResources` только `postgres_db|kafka_topic|redis|memcached` (как `managedResourceTypes` в server), либо гарантировать отклонение на стороне workflow. Проверю поведение workflow в Review D; на уровне task-9 контракт не нарушен (в задаче — 4 типа от LLM).
- **N3. Ответ на отмену ctx во время ожидания.** `Handle` возвращает `Result` с «операция выполняется…» и `err == nil` (по спеке «Не дождались → …»); отмена ctx до `Submit` возвращает ошибку. Это согласовано с task-9 и покрыто тестом; просто зафиксировано.
- **N4. Дублирование в отчёте.** `reportFromResult` выводит `message` (в котором уже есть адрес) и затем «Адрес: …»/«Ручки: …»/«Ссылки: …» — отчёт чуть избыточен, но соответствует «message + address + endpoints».
- **N5. `add_resource` без ресурсов** даёт уточняющий Reply (не указано в task-9 явно, но разумно); «назови orders и добавь redis» → `add_resource` с `ServiceName=""` (namedRe применяется только к create) → «Не нашёл сервис: уточните имя». Приемлемо.
- **N6. Гонка уникальности slug.** `uniqueSlug` проверяет `ListServices` и затем `Submit`; два одновременных запроса агента с одинаковым именем могут выбрать один slug (уникальность на уровне store для slug не enforced, только ID). Для демо/low concurrency приемлемо; при желании — проверка/уникальный индекс в workflow/store.
- **N7. Покрытие.** llm 93.1%, agent 87.8%; непокрыты `resultStrings` для `[]any` (report), часть алиасов `normalizeResourceType`, error-ветки `buildGroupContext`, `truncate` при длинном теле; не критично.
- **N8. Qwen:** ответ с `"action":"info"` и пустым `reply` → агент подставит `infoHint` (ок); неизвестный action → info-ветка агента (ок); `stripJSONFences` покрыт тестами, включая fence в одну строку.

**Итог: APPROVE.** Задача task-9 принимается; замечаний, требующих возврата junior-у, нет. N1/N2 — рекомендации на будущее (кириллица в StubLLM, фильтрация типов ресурсов).
