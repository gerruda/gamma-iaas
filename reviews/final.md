# Review Final — интеграция, документация, готовность к отдаче

- **Ревьюер:** judge (независимая финальная приёмка)
- **Объект:** весь репозиторий Gamma-IaaS demo (код, тесты, `README.md`, `docs/01–09`, `scripts/`, `deploy/`, `ansible/`, `.github/workflows/ci.yml`, `Makefile`, `.env.example`, git-состояние), + проверка задачи task-16 (тесты `config`/`metrics`/`onboarding`/`ansible`, отдельной review-задачи нет)
- **Связанная review-задача:** task-17 (blocked_by task-13/14/15 — все закрыты APPROVE)
- **Дата:** 2026-12-19

## Вердикт: **READY WITH NOTES**

Код, тесты, сборка и ключевые сценарии демо — в порядке: `go test -count=1 ./...` (все 14 тестируемых пакетов), `go vet ./...`, `go build ./cmd/portal`, `gofmt` чистый, `-race` для конкурентных пакетов зелёный (проверено в предыдущих ревью и в этой приёмке), `scripts/smoke.sh` проходит (`SMOKE OK`), ручной smoke всех ключевых сценариев (включая retry seeded `op-trading-risk`, reconcile, AI REST/gRPC, gRPC reflection, SSE-watch, RBAC) — успешен. Блокеров для демо нет.

Однако **до публикации/отдачи** нужно закрыть несколько **документационных** заметок (D1–D7 ниже): главное — task-17 п.4 требует, чтобы demo-ограничения безопасности (sha256-пароли, нет CSRF/rate-limit/TLS/Secure-cookie, prod-адаптеры не подключены) были честно зафиксированы в `docs/07` и `docs/08`, а сейчас они есть в README/`docs/04/06/09`, но **отсутствуют в `docs/07` и `docs/08`**, при этом `docs/09` ссылается на `docs/07`. Плюс README/`docs/01`/`docs/02` в нескольких местах заявляют «реальные адаптеры etcd/PostgreSQL/Redis», что противоречит разделу «Ограничения (честно)» и `docs/07`. Это не блокеры функциональности, но для демо, которое продаётся как «честный полигон с экспертизой», лучше поправить перед отдачей.

---

## 1. Целостность: команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` | **ok**: agent, ansible, auth, config, etcdx, llm, metrics, onboarding, server, settings, store, workflow, `reviews/judge_checks`; `api/proto`, `cmd/portal`, `domain`, `proto-examples`, `web` — no test files. Итого 14 тестируемых пакетов, FAIL нет |
| `go vet ./...` | **чисто** (exit 0) |
| `go build ./cmd/portal` | **OK** (бинарь ~23 MB; запуск из memory-режима проверен) |
| `gofmt -l cmd internal web reviews` | **пусто** |
| Покрытие task-16 пакетов | `config` **100%**, `metrics` **100%**, `onboarding` **100%**, `ansible` **100%** |
| `scripts/smoke.sh` (`BASE=http://127.0.0.1:18081`) | **SMOKE OK** (healthz, login, catalog own/foreign, etcd PUT/GET, invalid 400, foreign 403, AI create service, operations, metrics) |
| Ручной smoke (см. §3) | все сценарии пройдены |
| Секреты в репозитории | не найдены (`.env` в `.gitignore`, `QWEN_API_KEY=` пустой в `.env.example`, в коде ключей нет; `.tmp/` и `bin/` игнорируются) |

`-race`: в этой финальной приёмке отдельно не перезапускал (компиляция race-бинаря `internal/server` ~1 мин под нагрузкой); в Review C/D/E и B2 `-race` был зелёным для `store`, `settings`, `etcdx`, `llm`, `agent`, `workflow`, `server` (полный набор server-тестов под `-race` — PASS). CI (`.github/workflows/ci.yml`) гоняет `vet`, `test`, `-race` для core-пакетов, `build`.

## 2. Проверка task-16 (Quality pass: тесты config/metrics/onboarding/ansible)

- Файлы: `internal/config/config_test.go` (6 тестов: дефолты, env-override, `AUTO_SEED` варианты, `getenv`-хелперы, `splitNonEmpty`), `internal/metrics/metrics_test.go` (5: `New` с store/nil, `Wrap` счётчики/статусы, `statusRecorder.Flush` в т.ч. без `Flusher`, scrape-коллектор операций/ошибки/неизвестный тип), `internal/onboarding/onboarding_test.go` (3: содержимое шагов/таргеты/роуты/экшены/уникальность ID, свежий слайс, JSON-теги), `internal/ansible/ansible_test.go` (6: `New`, передача аргументов `-i localhost, -c local <playbook> -e k=v` в сортированном порядке через фейковый `ansible-playbook` в PATH, fallback playbook/без vars, ненулевой exit, отмена ctx, `Available`). Тесты проверяют реальное поведение (фейковый бинарь, httptest/Recorder), а не тавтологии; 100% покрытие подтверждено.
- В коммите `b2d0280` из production-кода изменён только `internal/onboarding/onboarding.go` (4 строки — generic-текст шага, это отдельная правка lead-а, не «подгонка» под тесты); `config.go`/`metrics.go`/`ansible.go` не менялись. Принято.

## 3. Smoke ключевых сценариев (последняя сборка, memory-режим, SeedDemo)

| Сценарий | Результат |
|---|---|
| Логин `dev-billing`/`dev-trading`/`admin`, `/api/me`, `/api/groups`, logout | ✅ (в т.ч. `TestAuthLifecycle`; после logout `/api/me` 401) |
| Каталог: свои/чужие (`dev-billing`: billing-api/worker own+manage, trading — foreign/manage=false); чужая карточка — только база + proto, без repo/etcd/resources/pods | ✅ (тесты + smoke; `scripts/smoke.sh` показывает `own/manage`) |
| etcd: GET (схема+defaults), PUT `log.level=debug` → 200, GET `source=etcd`, `log.level=verbose` → 400 (oneof), `http.port=99999` → 400 (range), DELETE → reset, SSE-watch `put`/`delete`; чужим 403, аноним 401 | ✅ (smoke + тесты; SSE проверен и после правки R3) |
| Логи подов: `GET /api/pods/{id}/logs` свои 200, `?level=warn` фильтр, чужие 403, `since` invalid → 400 | ✅ |
| AI REST: «привет» → info; чужой group → 403; «нужен новый сервис с постгресом» → `create_service`, операция `active`, отчёт с адресом/ручками; «добавь billing-api memcached» → `add_resource`, операция `active`, ресурс добавлен | ✅ (scripts/smoke.sh + ручной smoke: op-5/op-15 active) |
| Retry seeded `op-trading-risk` (dev-trading): до retry — `error`, шаги `check_quota/netbox_allocate_ip/create_vm` done, `ansible_bootstrap` error, остальные pending; после retry — `active`, все 7 шагов done, `address=http://10.10.0.4:8080`, `endpoints` http+grpc, сервис `active`, без дублей VM/аллокаций; повторный retry — 200 (та же операция); чужая группа → 403 | ✅ (интеграционный тест + smoke) |
| Reconcile: admin → 200 `{"results":[]}`; не-admin → 403; зависшая provisioning → `marked_error` + аудит (тест) | ✅ |
| gRPC: reflection `list` (AiService, CatalogService, OperationsService, reflection v1/v1alpha); `ListServices`/`GetService` (own full / foreign basic), `OperationsService.GetOperation` (own op active, steps 7), `AiService.Chat` (own → info; foreign `g-billing` от `dev-trading` → `PermissionDenied "cannot use AI assistant for a foreign group"`; без сессии → `Unauthenticated`) | ✅ (grpcurl smoke + тесты) |
| `/metrics`: `gamma_http_requests_total`, `gamma_http_request_duration_seconds`, `gamma_operations`; без утечек сессий/паролей | ✅ |
| Onboarding: `/api/onboarding` 401 аноним; для `dev-trading` шаги ведут на `/services/s-trading-matching`; тексты generic (open-service «Нажмите на карточку своего сервиса…», etcd без привязки к `log.level`) | ✅ (smoke после правки lead-а) |
| UI-экраны: каталог и AI-чат — скриншоты в `docs/screenshots/*.png` реальные (просмотрены: каталог с «моя группа»/«только просмотр», AI-чат с отчётом «Виртуалка поднялась, адрес 10.10.0.7, ручки…» и кнопкой «Открыть новый сервис →») | ✅ |

## 4. README / docs / скрипты / deploy / CI

- `README.md`: быстрый старт (`go run ./cmd/portal`), демо-аккаунты, таблица REST (основные ручки), gRPC+reflection, grpcurl-пример, тесты/разработка, «Ограничения (честно)» (memory-режим, prod-адаптеры не подключены, sha256/нет CSRF/rate-limit/TLS/Secure-cookie, gRPC/метрики без TLS, Qwen на httptest), структура репозитория, ссылки на docs — все ссылки на файлы существуют, скриншоты на месте. `scripts/smoke.sh` задокументирован и работает.
- `docs/01–09`: соответствуют коду по архитектуре, домену, RBAC, workflow, AI, мокам, запуску и процессу (детали ниже — D1–D4). `docs/05` точно описывает контракт, шаги, состояния, идемпотентность, retry/компенсацию, reconcile; `docs/06` — Stub/Qwen, intent→workflow→отчёт; `docs/07` — таблица «реально/мок» в целом честная; `docs/08` — сценарий демо, Qwen, Ansible, деплой на VPS, «Полный стек — следующий шаг»; `docs/09` — роли/цикл/TDD/хроника (включая вердикты ревью и историю XSS-фикса) и «Ограничения процесса».
- `deploy/docker-compose.yml` (postgres:16-alpine, etcd v3.5.17, redis:7-alpine, healthcheck/volumes) — корректен для будущего prod-этапа; `deploy/portal.service` — systemd unit с `EnvironmentFile`; `ansible/bootstrap.yml` — валидный playbook (каталог/config.yml/bootstrap.ok/debug), совпадает с переменными, которые передаёт `internal/ansible`/workflow (`service`, `service_ip`, `cpu`, `ram`, `operation_id`; `ip` тоже передаётся).
- `.env.example` покрывает все env-переменные из `config.Load()` (`APP_MODE`, `HTTP_ADDR`, `GRPC_ADDR`, `DATABASE_URL`, `ETCD_ENDPOINTS`, `REDIS_ADDR`, `LLM_PROVIDER`, `QWEN_*`, `ANSIBLE_PLAYBOOK`, `AUTO_SEED`); `AUTO_SEED` и `LLM_PROVIDER` реально используются.
- `.github/workflows/ci.yml`: checkout, setup-go по `go.mod`, `go vet`, `go test -count=1 ./...`, `-race` для core (store/workflow/etcdx/agent/llm), `go build` — разумно.
- `.gitignore`: `/bin/`, `/.tools/`, `/data/`, `.tmp/`, `*.db`, `.env` — `bin/` и `.tmp/` (там лежат smoke-артефакты, в т.ч. cookie) не попадают в git ✓.
- **Git-состояние:** 3 коммита (`7be9728`, `15ea037`, `b2d0280`), 108+ файлов; отслеживаются `reviews/task-1.md`, `task-2.md`, `task-2-fix.md`, `task-4.md`, `task-6.md`, `task-7.md`, `task-9.md`, `reviews/judge_checks/*`. **Не закоммичено:** модифицированный `docs/09-процесс-разработки.md` (обновлённая хроника ревью) и новые `reviews/task-8.md`, `reviews/final.md` — см. D7.

## 5. Demo-ограничения (что осталось демо-уровнем)

Зафиксировано для отчёта (task-17 п.4):
- **Аутентификация/пароли:** демо-аккаунты, пароль `demo`, хеш **sha256** (`auth.HashPassword`, без соли/bcrypt; в коде и docs/01, docs/04 отмечено как демо); сессии — in-memory `MemorySessions` (без TTL на сервере; cookie MaxAge 24h, HttpOnly, SameSite=Lax, **без Secure**); нет SSO/AD.
- **Веб-безопасность:** нет CSRF-защиты (кроме SameSite=Lax), нет rate-limit/локаута, нет TLS/HTTPS, `/metrics`, `/healthz`, gRPC reflection и gRPC-порт без аутентификации/TLS (бизнес-методы gRPC требуют сессию в metadata; reflection — нет, для grpcurl); пагинации/лимитов на списки нет.
- **Хранилище/инфраструктура:** рабочий режим — **memory**; prod-адаптеры (PostgreSQL-store, реальный etcd-клиент, Redis-сессии/счётчики квот) **не подключены** (`APP_MODE=prod` возвращает ошибку; `docker-compose`/`.env.example` — заготовка); квоты проверяются под мьютексом движка (одна операция за раз, single-process); состояние теряется при рестарте; нет graceful shutdown.
- **Моки:** Kafka/Temporal/Kubernetes/NetBox/VX-ВМ/GitLab — моки в memory-store; Grafana — ссылки; Prometheus `/metrics` — реальный; Ansible — реальный `ansible-playbook`, если есть в PATH, иначе симуляция.
- **LLM:** `StubLLM` по умолчанию; `QwenLLM` проверен на `httptest`-фейке (реальный ключ/эндпоинт не проверялись); при `LLM_PROVIDER=qwen` без/с нерабочим ключом `main` логирует и откатывается на Stub.

Где это отражено сейчас: README:144-152 («Ограничения (честно)»), docs/01:38 (sha256), docs/04:79-80 (sha256/SSO), docs/06:92-100 (без rate-limit/CSRF), docs/07:65-74 («Честно о границах» — нет реальных адаптеров/SSO/биллинга), docs/08:116 (gRPC/метрики в приватную сеть) и :118-122 (prod-адаптеры — следующий шаг), docs/09:83-85. **Пробел:** в docs/07 и docs/08 нет явного перечня «sha256-пароли, нет CSRF/rate-limit/TLS/Secure-cookie» — см. D1.

## 6. Замечания и рекомендации (не блокируют функциональность; приоритет — до публикации)

- **D1 (docs, требование task-17 п.4 — рекомендуется закрыть до отдачи).** demo-безопасность не зафиксирована в `docs/07` и `docs/08`:
  - `docs/07:65-74` («Честно о границах») — добавить пункт «Безопасность демо: sha256-пароли, нет CSRF/rate-limit, TLS/Secure-cookie; `/metrics`, `/healthz`, gRPC reflection и gRPC-порт без аутентификации/TLS; gRPC-методы — сессия в metadata».
  - `docs/08` (раздел «Деплой на VPS», ~:95-116) — предупреждение: пароли `demo`/sha256, нет TLS/Secure-cookie/CSRF/rate-limit; для VPS-демо держать в доверенной сети, закрыть 50051/метрики firewall'ом или nginx с TLS/базовой аутентификацией; не выставлять как прод.
  - После этого ссылка в `docs/09:84-85` («отмечено в `docs/07`») станет корректной (сейчас она указывает на раздел, где этих деталей нет).
- **D2 (docs accuracy — честность формулировок).** README:9-10 («лёгкий стек (Go, etcd, PostgreSQL, Redis, Ansible) имеет реальные адаптеры/интеграции») и README:34 («Полный стек (реальный etcd/Postgres/Redis/Ansible)»), docs/01:57-62 («лёгкий стек … — реальные адаптеры», «`prod`-режим подключает реальный стек»), docs/02:69 («etcd — реальные типизированные настройки…») — противоречат README:147-149, docs/07:11-12 и docs/08:118-122: реально сейчас **только Ansible** (если установлен); etcd/store/сессии — memory-адаптеры, prod-режим не реализован (`APP_MODE=prod` → ошибка). Рекомендую переформулировать: «интерфейсы и memory-адаптеры готовы; real-адаптеры etcd/PostgreSQL/Redis — следующий этап (docker-compose и .env подготовлены)». Это важно для доверия интервьюера: «реальные адаптеры» в заголовке при memory-режиме — единственное место, где документация завышает готовность.
- **D3 (docs/seed mismatch).** `docs/08:54` (и комментарий `internal/store/seed.go:267-268`) утверждают, что у `op-trading-risk` шаги `create_service/check_quota/netbox_allocate_ip/create_vm` уже `done`. Фактически seeded-операция содержит **7 шагов** (`check_quota, netbox_allocate_ip, create_vm` — done; `ansible_bootstrap` — error; `gitlab_deploy, provision_resources, finalize` — pending), шага `create_service` в ней нет (проверено smoke до retry: `[('check_quota','done'),('netbox_allocate_ip','done'),('create_vm','done'),('ansible_bootstrap','error'),…]`). Retry при этом корректен (7 шагов → все done, active, 10.10.0.4, без дублей; интеграционный тест зелёный) — расходится только текст. Либо добавить `create_service` в шаги seed-операции (чтобы совпадала с каноническим списком workflow из 8 шагов), либо поправить docs/08:54 и комментарий seed.go:267-268 на «check_quota/netbox_allocate_ip/create_vm уже done». Косметика/документация, но именно этот момент проверяет демо-сценарий retry.
- **D4 (docs/05 — уточнить семантику retry/компенсации)).** `docs/05:91-97` говорит «`done`-шаги не переделывает» и перечисляет компенсацию, но не упоминает, что компенсация **сбрасывает в `pending`** бывшие `done`-шаги, чьи артефакты откатаны (`netbox_allocate_ip, create_vm, ansible_bootstrap, provision_resources`; для `add_resource` — `provision_resources`), тогда как `create_service`, `check_quota`, `gitlab_deploy` остаются `done` (и деплой не откатывается). Без этого абзаца связка «удалили VM/IP/ресурсы + done-шаги не переделываются» читается как противоречие. Рекомендую добавить 2–3 предложения (и заодно отметить, что `check_quota` при Retry не перепроверяется — Review D N1; и что workflow не ограничивает типы ресурсов allowlist'ом — Review D N2/Review E N2, фильтр есть в server/agent).
- **D5 (README REST-таблица).** `README.md:103-121`: нет `POST /api/reconcile` (admin) — ручка есть в `server.go` и описана в docs/08:56-57; стоит добавить строку. Остальные ручки в таблице соответствуют `routes()` (проверено сверкой).
- **D6 (Makefile).** `.PHONY` (Makefile:1) перечисляет `proto-upd`, а цель называется `proto-gen` (Makefile:21). Работает и так; поправить `.PHONY`.
- **D7 (git-гигиена релиза).** `git status`: `M docs/09-процесс-разработки.md`, `?? reviews/task-8.md`, `?? reviews/final.md`. Перед отдачей: закоммитить `docs/09` (обновлённая хроника) и новые отчёты ревью (`reviews/task-8.md`, `reviews/final.md`); `bin/` и `.tmp/` не коммитить (уже в `.gitignore`). Также в docs/09 имеет смысл указать task-17 → `READY WITH NOTES` после закрытия D1–D6.
- **D8 (остаточные технические заметки из ревью — не блокируют, для информации/бэклога):** SSE-watch (`handleWatchEtcd`) без юнит-теста (0% покрытия; подтверждён smoke дважды) — R2; гонка check-then-create для slug в API/агенте (документировано как ограничение демо); `check_quota` не перепроверяется при Retry (Review D N1); workflow/agent пропускают неизвестные типы ресурсов (server режет до 4 управляемых; Qwen-промпт ограничивает); `ReleaseIPsByService` при компенсации освобождает все аллокации сервиса (для create_service нового сервиса ок); один глобальный мьютекс движка; `docs/07` пишет про etcd/PostgreSQL «**реально** (memory-адаптер; prod — след. шаг)» — слово «реально» в таблице можно заменить на «memory-адаптер» (вкусовое).
- **D9 (`scripts/smoke.sh`).** Покрывает healthz/login/catalog/etcd PUT+GET/invalid 400/foreign 403/AI create/operations/metrics (SMOKE OK). Не покрывает логи, AI add_resource, retry seeded, reconcile, gRPC — они проверены вручную в этом ревью; при желании можно расширить скрипт (не обязательно).
- **D10 (процесс/док).** `docs/09:84-85` после D1 будет корректен; хроника ревью в docs/09 совпадает с фактическими отчётами в `reviews/` (task-3/5/10/11/12/13/14/15, вердикты REQUEST_CHANGES→APPROVE по XSS и APPROVE по остальным) — выборочно сверено.

## 7. Итог

| Аспект | Оценка |
|---|---|
| Код и тесты (`go test ./...`, `go vet ./...`, build, gofmt, `-race`) | ✅ READY |
| Ключевые сценарии демо (smoke, включая retry/reconcile/AI/gRPC/SSE/RBAC) | ✅ READY |
| task-16 (тесты config/metrics/onboarding/ansible, 100%) | ✅ принято |
| README/docs/scripts/deploy/CI | ⚠️ READY WITH NOTES (D1–D6: точность/честность формулировок, пробел по безопасности в docs/07/08, seed-шаги, reconcile в README, Makefile) |
| Git-состояние к отдаче | ⚠️ D7: закоммитить docs/09 и reviews/task-8.md, reviews/final.md |
| Безопасность | Демо-уровень (осознанно; зафиксировано в README/04/06/09; добавить в 07/08 — D1) |

**Вердикт: READY WITH NOTES.** Блокеров нет; для «чистой» отдачи рекомендуется закрыть D1 (безопасность в docs/07+08 — прямое требование task-17 п.4), D2 (убрать завышение «реальные etcd/Postgres/Redis»), D3 (шаг `create_service` в docs/08/seed), D4 (семантика retry/компенсации в docs/05), D5/D6 (мелочи README/Makefile) и D7 (коммит). После этого — READY.
