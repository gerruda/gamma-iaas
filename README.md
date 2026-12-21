# Gamma-IaaS Demo — портал внутренней платформы инфраструктуры

Демо-полигон, повторяющий домен **Gamma-IaaS**: команда заказывает инфраструктуру
(ВМ, PostgreSQL, Kafka-топики, Redis, memcached) через портал, а **ИИ-помощник**
сам проводит долгую операцию провижининга, поднимает ВМ и возвращает отчёт
(адрес, ручки, ссылки).

> Это демо/полигон. Тяжёлые системы (Kafka, Temporal, Kubernetes, NetBox, GitLab,
> VX-провайдер) замоканы. Go-ядро, gRPC, Ansible-playbook (если установлен) и
> Prometheus — реальные; для etcd/PostgreSQL/Redis готовы контракты и
> memory-адаптеры, реальные подключения — следующий этап (см. «Ограничения
> (честно)» и [`docs/`](docs/)).

**Живой демо-стенд:** разворачивается на VPS по инструкции из
[`docs/08-запуск-и-демо.md`](docs/08-запуск-и-демо.md); адрес и порт стенда
выдаются отдельно (фактический адрес печатается в стартовом баннере при запуске).

## Быстрый старт (memory-режим, без внешних сервисов)

Нужен только **Go 1.27+** (Docker/Postgres/etcd/Redis не требуются).

```bash
go run ./cmd/portal
# при старте печатается баннер с фактическими адресами:
#   HTTP : http://127.0.0.1:8080  http://<LAN-IP>:8080
#   gRPC : 127.0.0.1:50051
```

Порты меняются флагами `--http` / `--grpc` (или env `HTTP_ADDR` / `GRPC_ADDR`).
Если порт занят, портал автоматически берёт следующий свободный и сообщает
фактический адрес; отключить авто-подбор — `--strict-ports` (подробнее — `docs/08`).

Демо-аккаунты (пароль `demo`): `admin`, `lead-billing`, `dev-billing`,
`lead-trading`, `dev-trading`.

1. Откройте <http://localhost:8080> → нажмите **«Быстрый вход»** (например, `dev-billing`).
2. На главной нажмите **«Обучающий тур»** — пошаговый интерактивный тур с подсветкой
   элементов и действиями «потыкать» (etcd, логи, ресурсы, ИИ-помощник).
3. Или пройдите демо вручную по сценарию из [`docs/08-запуск-и-демо.md`](docs/08-запуск-и-демо.md).
4. Дымовая проверка основных сценариев одной командой (при запущенном портале):
   `./scripts/smoke.sh` (или `BASE=http://<host>:<port> ./scripts/smoke.sh`).

Если Go-кэш/модули вне воркспейса недоступны (sandbox), выполните `source .tools/env.sh`
(в репозитории есть готовое окружение `.tools/`).

### Prod-режим (каркас: docker-compose + .env + Ansible)

- Инфраструктура: `docker compose -f deploy/docker-compose.yml up -d`
  (Postgres, etcd, Redis — для будущих prod-адаптеров).
- Портал-бинарь: `go build -o bin/portal ./cmd/portal`, запуск на хосте
  (systemd-юнит — `deploy/portal.service`).
- Переменные окружения — см. [`.env.example`](.env.example).
- Пошаговая инструкция — [`docs/08-запуск-и-демо.md`](docs/08-запуск-и-демо.md).
- **Сейчас рабочий режим — `memory`**; подключение real-адаптеров
  (PostgreSQL-store, etcd-клиент, Redis-сессии) — следующий этап.

## Скриншоты

| Вход | Каталог (карточка кликабельна целиком) |
|---|---|
| ![Вход](docs/screenshots/login.png) | ![Каталог](docs/screenshots/catalog.png) |

| Тур по порталу (etcd) | ИИ-помощник на главной: заказ сервиса и отчёт |
|---|---|
| ![Тур](docs/screenshots/service-tour.png) | ![ИИ-чат](docs/screenshots/ai-chat.png) |

## Что умеет портал

- **Каталог и RBAC «свой/чужой»**: свои сервисы — полное управление; чужие — только
  просмотр основной карточки (описание, статус, ссылки, proto-контракт). Карточка
  открывается нажатием в любом её месте; на своей карточке — быстрые кнопки
  `etcd`, `Ресурсы`, `Логи`, `ИИ-помощник`.
- **Карточка сервиса**: ссылки на документацию и Grafana, ресурсы, поды, proto-контракт.
- **etcd с типизированными настройками**: `string/int/float/bool/json/duration/size`,
  валидация правилами `oneof`/`range`/`min`/`max`, живой watch (SSE).
- **Ресурсы**: заказ/удаление PostgreSQL-БД, Kafka-топиков, Redis, memcached в рамках
  квот группы.
- **Логи подов** (мок Kubernetes): фильтр по уровню/времени.
- **Долгие операции провижининга**: state machine, идемпотентность, retry/backoff,
  компенсация, реконсиляция.
- **ИИ-помощник**: `StubLLM` (офлайн-правила) + `QwenLLM` (OpenAI-совместимый API);
  интент → план → операция → отчёт с адресом и ручками. Доступен **на главной
  странице** (блок под шапкой / кнопка «ИИ-помощник», группа выбирается) и в
  карточке сервиса; пресеты подставляют slug текущего сервиса.
- **gRPC** (`CatalogService`, `OperationsService`, `AiService`) + reflection (grpcurl)
  и **REST** на одном бинаре.
- **MCP-сервер** (`cmd/gamma-mcp`): 10 tools + ресурсы-карточки, stdio и Streamable
  HTTP (`/mcp`), тот же RBAC/квоты через REST API — для Claude Desktop/Cursor и др.
  ([`docs/10-mcp.md`](docs/10-mcp.md)).
- **Обучающий тур** (onboarding) — интерактивный сценарий знакомства с порталом.
- **Наблюдаемость**: Prometheus `/metrics` (HTTP-метрики с меткой `route` —
  нормализованный маршрут, операции по типам/статусам), дашборд Grafana
  «Gamma-IaaS — demo» (запросы по маршрутам/кодам, p95, AI-чаты, операции,
  активность за час), **access-log** в `/var/log/gamma-iaas/portal.log` (IP,
  метод, точный путь, статус, пользователь, UA — видно 404/сканеров и заходы;
  ротация `deploy/logrotate/gamma-iaas`), ссылки на Grafana/доки в карточках,
  аудит действий. Подробности —
  [`deploy/monitoring/README.md`](deploy/monitoring/README.md) и `docs/08`.

## Архитектура (кратко)

```
                 Browser (html/template + vanilla JS, без сборки)
                    │ REST + cookie-сессия      │ gRPC :50051
                    ▼                          ▼
                    ┌──────────── go-monolith ────────────┐
                    │ RBAC/квоты/аудит · каталог · etcd   │
                    │ логи подов · onboarding · метрики   │
                    │ AI-агент → workflow → операции      │
                    └──┬──────────┬──────────┬───────────┘
                       ▼          ▼          ▼
                 PostgreSQL     etcd       Redis      Ansible
              (+ моки: NetBox, VX-ВМ, GitLab, Kafka, k8s, Temporal)
```

Модули: `internal/store` (контракт+memory), `internal/etcdx`, `internal/settings`,
`internal/workflow`, `internal/llm`, `internal/agent`, `internal/server`,
`internal/onboarding`, `internal/metrics`, `internal/ansible`, `internal/mcp`
(+ отдельный бинарь `cmd/gamma-mcp`).

Подробнее:
- [`docs/01-архитектура.md`](docs/01-архитектура.md)
- [`docs/02-домен-iaas.md`](docs/02-домен-iaas.md)
- [`docs/03-модель-данных.md`](docs/03-модель-данных.md)
- [`docs/04-rbac-и-квоты.md`](docs/04-rbac-и-квоты.md)
- [`docs/05-workflow-провижининга.md`](docs/05-workflow-провижининга.md)
- [`docs/06-ai-агент.md`](docs/06-ai-агент.md)
- [`docs/07-как-мокаются-kafka-temporal-k8s.md`](docs/07-как-мокаются-kafka-temporal-k8s.md)
- [`docs/08-запуск-и-демо.md`](docs/08-запуск-и-демо.md)
- [`docs/09-процесс-разработки.md`](docs/09-процесс-разработки.md)
- [`docs/10-mcp.md`](docs/10-mcp.md)

## REST API (кратко)

| Метод | Путь | Назначение |
|---|---|---|
| POST | `/api/login`, `/api/logout` | вход/выход (cookie-сессия) |
| GET | `/api/me`, `/api/groups` | текущий пользователь, группы |
| GET | `/api/services` | каталог (свой/чужой по RBAC) |
| GET | `/api/services/{id}` | карточка сервиса |
| POST | `/api/services` | создать сервис (своя группа) |
| GET/PUT/DELETE | `/api/services/{id}/etcd[/{key}]` | типизированные настройки etcd |
| GET | `/api/services/{id}/etcd/watch` | SSE-watch изменений etcd |
| POST | `/api/services/{id}/resources` | заказать ресурс (квота → операция) |
| DELETE | `/api/resources/{id}` | удалить ресурс |
| GET | `/api/pods/{id}/logs` | логи пода |
| GET | `/api/operations`, `/api/operations/{id}` | операции провижининга |
| POST | `/api/operations/{id}/retry` | повтор операции после ошибки |
| POST | `/api/reconcile` | реконсиляция зависших операций (только admin) |
| POST | `/api/ai/chat` | запрос ИИ-помощнику |
| GET | `/api/onboarding` | шаги обучающего тура |
| GET | `/metrics`, `/healthz` | Prometheus-метрики, health |

gRPC (`:50051`, reflection): `gamma.v1.CatalogService`, `OperationsService`,
`AiService`; аутентификация — metadata `x-session-id` или `authorization: Bearer <session>`.

```bash
# session id из cookie после логина
curl -s -c .cookie -H 'Content-Type: application/json' \
  -d '{"login":"dev-billing","password":"demo"}' http://localhost:8080/api/login >/dev/null
SID=$(awk '/gamma_session/{print $7}' .cookie)

grpcurl -plaintext localhost:50051 list
grpcurl -plaintext -H "x-session-id: $SID" localhost:50051 gamma.v1.CatalogService/ListServices
```

## MCP-сервер (для AI-клиентов)

`gamma-mcp` — тонкий MCP-слой над REST API портала (тот же RBAC/квоты/валидация):

```bash
go build -o bin/gamma-mcp ./cmd/gamma-mcp
# stdio (Claude Desktop / Cursor)
GAMMA_BASE_URL=http://127.0.0.1:8080 GAMMA_USER=dev-billing GAMMA_PASSWORD=demo ./bin/gamma-mcp
# Streamable HTTP → http://<host>:8090/mcp
GAMMA_BASE_URL=http://127.0.0.1:8080 GAMMA_USER=dev-billing GAMMA_PASSWORD=demo ./bin/gamma-mcp --http :8090
```

10 tools (`list_services`, `get_service`, `get_etcd_settings`, `set_etcd_setting`,
`order_resource`, `list_operations`, `get_operation`, `retry_operation`,
`get_pod_logs`, `ai_chat`) и ресурсы `gamma://services`, `gamma://services/{id}`.
Подробности и пример конфига — [`docs/10-mcp.md`](docs/10-mcp.md).

## Тесты и разработка

- `go test ./...`, `go vet ./...`; TDD: каждый модуль покрыт тестами (см. `*_test.go`).
- **ИИ-помощник**: детерминированные сценарные тесты «агент не выдумывает»
  (медленная ВМ, ошибки Ansible/квот, пустые/битые поля отчёта, подложный ответ
  LLM) — `internal/agent/scenario_test.go`; live-тесты против реальной Qwen —
  `internal/agent/live_qwen_test.go` (env-gated по `QWEN_API_KEY`, без ключа
  SKIP; запуск `./scripts/live-ai-tests.sh` / `make test-live`, см. `docs/06`).
- Разработка велась **ИИ-агентами с ролями** (Lead/архитектор, Junior-реализатор,
  Judge-ревьюер) в TDD-итерациях — см. [`docs/09-процесс-разработки.md`](docs/09-процесс-разработки.md)
  и отчёты ревью в [`reviews/`](reviews/).
- Раздел «честно о демо»: что реально, а что замокано — в `docs/07`.

## Ограничения (честно)

- **Рабочий режим портала — `memory`** (демо/тесты, без внешних сервисов).
  Адаптеры prod-режима (PostgreSQL-store, реальный etcd-клиент, Redis-сессии)
  не подключены — это следующий этап; `deploy/docker-compose.yml` и `.env.example`
  для него уже подготовлены. Kafka/Temporal/Kubernetes замоканы (см. `docs/07`).
- Безопасность демо-уровня: sha256-пароли демо-аккаунтов, нет CSRF/rate-limit,
  TLS и Secure-cookie; gRPC/метрики без TLS. Для VPS-демо держите порты в
  доверенной сети (подробнее — `docs/07`, `docs/08`).
- Qwen-клиент проверен на `httptest`-фейке; реальный ключ/эндпоинт — по желанию
  через переменные окружения.

## Структура репозитория

```
cmd/portal/         точка входа (HTTP + gRPC)
internal/           код (store, etcdx, settings, workflow, llm, agent, server, ...)
api/proto/          proto-контракты портала (gRPC) + generated
proto-examples/     публичные .proto мок-сервисов (в карточках)
web/                шаблоны и статика (embed)
ansible/            bootstrap.yml (реальный playbook)
deploy/             docker-compose, systemd unit
docs/               архитектура и инструкции (+ docs/screenshots)
scripts/            smoke.sh — дымовая проверка сценариев
reviews/            отчёты judge-агента о ревью и judge_checks
PLAN.md             исходный план полигона
```
