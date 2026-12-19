# Gamma-IaaS Полигон — план реализации демо-портала

> Цель: демо-полигон внутренней платформы инфраструктуры Gamma-IaaS —
> показать домен, стек и архитектурные решения. Формат: один Go-бинарь +
> реальные лёгкие сервисы + моки тяжёлых. Срок: ~2 дня.

## 1. Итоговый результат (что отдаём)

**Git-репозиторий**, в котором:
- подробная **инструкция, как устроена такая система** (README + `docs/`),
- весь код и конфиги для запуска,
- **адрес VPS:порт**, по которому живёт портал с «живыми» демо-данными,
  и работает **ИИ-помощник** (на моках/стабах; при наличии ключа — на Qwen),
  который в ответ на запрос отдаёт отчёт вида: «виртуалка поднялась, адрес такой-то,
  доступны ручки такие-то».
- в документации — отметка, что **разработка велась ИИ-агентами с ролями**
  (lead / junior / judge) в TDD-итерациях (по мотивам решения Сбера «Сбер Студия»).

**Критерий успеха демо:** зритель по адресу заходит в портал, проходит обучающий
тур, видит каталог + RBAC/квоты, управляет etcd/ресурсами, смотрит логи и просит
ИИ-помощника развернуть сервис — и получает отчёт о поднятой ВМ и готовых ресурсах.

## 2. Решения (зафиксировано)

| Слой | Решение |
|---|---|
| Kafka, Temporal, Kubernetes | **МОК** (таблицы в PostgreSQL) |
| etcd, PostgreSQL, Redis, Ansible | **РЕАЛЬНО**, single-node |
| gRPC | **РЕАЛЬНО** рядом с REST + proto-контракты в карточках |
| Prometheus | реальный `/metrics` у сервиса |
| Grafana | только **ссылки-плейсхолдеры** на карточке |
| Qwen | интерфейс `LLMClient`: `StubLLM` (офлайн) + `QwenLLM` (HTTP) |
| SSO/AD | демо-аккаунты |
| Фронтенд | Go `html/template` + vanilla JS, без сборки (SPA не нужен) |
| Процесс разработки | **ИИ-агенты с ролями + TDD** (см. §18) |
| Деплой VPS | пользователь разворачивает **сам по инструкции** (решается окончательно позже) |

## 3. Архитектура

```
                    Browser — Портал (html/template + vanilla JS)
                                   │  REST + cookie-сессия  │ gRPC (50051)
                  ┌────────────────▼───────────────────────▼────────┐
                  │                 go-monolith                     │
                  │  middleware: auth / RBAC / квоты / аудит        │
                  │  каталог сервисов · группы · роли · proto-карточки│
                  │  ресурсы: БД/Kafka/Redis/memcached               │
                  │  логи подов (fake k8s) · обучающий тур           │
                  │  AI-ассистент → интент → workflow                │
                  │  workflow провижининга (state machine)           │
                  └──┬─────────┬─────────┬─────────┬────────┘
        ┌────────────▼──┐ ┌────▼─────┐ ┌──▼──────┐ ┌──▼───────┐
        │  PostgreSQL   │ │   etcd   │ │  Redis  │ │ Ansible  │   Qwen API (или Stub)
        └───────────────┘ └──────────┘ └─────────┘ └──────────┘
   МОКИ (в Postgres): NetBox / VX-ВМ / GitLab / Kafka-топики / k8s-поды / Temporal
```

## 4. Модель данных (PostgreSQL)

| Таблица | Назначение |
|---|---|
| `groups` | группа пользователей, владелец сервисов |
| `users` | demo-аккаунты (login, password_hash) |
| `group_memberships` | user → group, role (owner/member) |
| `services` | карточка: name, slug, описание, repo_url, docs_url, grafana_url, etcd_prefix, status, proto_files, settings_schema |
| `quotas` | лимиты группы: cpu, ram, postgres_db, kafka_topic, redis, memcached |
| `resources` | заказанные ресурсы: type, name, params_json, service_id, status |
| `operations` | workflow: idempotency_key (unique), type, status, steps_json, error, result_json |
| `pods` | мок k8s-под: name, namespace, status, image, restarts |
| `pod_logs` | логи подов: ts, level, message, source |
| `netbox_pools` / `netbox_allocations` | IP-пул и аллокации (мок NetBox) |
| `vms` | мок VX-ВМ: name, ip, cpu, ram, provider, status |
| `deploys` | мок GitLab-деплой: repo_url, branch, commit_sha, status, log |
| `audit_log` | кто/что/когда сделал |

etcd-конфиги сервисов — в **реальном etcd** (`/gamma/services/{slug}/config/`).
proto-контракты — файлы `.proto` в репозитории, список на карточку в `services.proto_files`.
схема типизированных настроек etcd — в `services.settings_schema` (§20).

## 5. RBAC и квоты

- **Свои сервисы** (group_id == группа пользователя): полное управление —
  etcd, ресурсы, логи, заказ, удаление.
- **Чужие сервисы**: только **основная карточка (read-only)** — название,
  описание, статус, ссылки на доки/Grafana, proto-контракт. Никакого управления
  ресурсами/etcd/логами/заказом.
- `service.group_id` → цепочка `user → membership → group → service`; middleware
  на каждом маршруте проверяет «свой/чужой» и разрешает только чтение для чужого.
- Квоты на группу: при заказе ресурса `used < limit` (атомарно через Redis-счётчик
  или `SELECT ... FOR UPDATE`).
- Демо-аккаунты: `admin`, `lead-billing`/`dev-billing`, `lead-trading`/`dev-trading`.

## 6. API: REST + gRPC

**REST**
```
POST /api/login · POST /api/logout · GET /api/me
GET  /api/groups                              # admin: все группы
GET  /api/services?group=...                  # карточки (свои/чужие по RBAC)
GET  /api/services/{id}                       # карточка (своя — полная, чужая — базовая)
POST /api/services                            # создать сервис (свой, в рамках квоты)
GET  /api/services/{id}/etcd                  # ключи + схема типов (только свои)
PUT  /api/services/{id}/etcd/{key}            # записать ключ (только свои)
GET  /api/services/{id}/etcd/watch            # SSE: живой watch (только свои)
GET  /api/services/{id}/resources             # свои
POST /api/services/{id}/resources             # заказать ресурс → квота → операция
DELETE /api/resources/{id}                    # свои
GET  /api/services/{id}/pods                  # свои
GET  /api/pods/{id}/logs?level=&since=        # свои
GET  /api/operations                          # по группе
GET  /api/operations/{id}                     # статус + шаги
POST /api/operations/{id}/retry               # демо retry/backoff
POST /api/ai/chat                             # {group_id, message} → {intent, plan, operation_id, report}
GET  /api/onboarding                          # шаги тура + прогресс
GET  /metrics                                 # Prometheus
```

**gRPC (порт 50051, reflection включён, grpcurl работает)**
```proto
// catalog.proto
rpc ListServices(ListServicesReq) returns (ListServicesResp);
rpc GetService(GetServiceReq) returns (Service);
// operations.proto
rpc GetOperation(GetOperationReq) returns (Operation);
rpc CreateOperation(CreateOperationReq) returns (Operation);
// ai.proto
rpc Chat(ChatReq) returns (ChatResp);
```

В карточке сервиса — блок **«proto-контракт»**: список `.proto`-файлов сервиса,
ссылки, и кнопка «вызвать через gRPC» для живого демо (grpcurl-стиль).

## 7. Workflow провижининга (ядро демо)

Состояния: `pending → provisioning → active → deleting → deleted`,
`provisioning → error` (retry возвращает в `provisioning`).

Шаги (`operations.steps_json`):
1. `check_quota` — квоты группы.
2. `netbox_allocate_ip` — аллокация IP из пула (CAS, идемпотентно).
3. `create_vm` — мок-адаптер `CreateVM/GetStatus` (порт = мультипровайдер).
4. `ansible_bootstrap` — **реальный** `ansible-playbook` против localhost.
5. `gitlab_deploy` — мок деплоя из репозитория.
6. `provision_resources` — postgres_db / memcached / kafka_topic / redis.
7. `finalize` — статус `active`, аудит, **отчёт ассистента** в `result_json`:
   `{address, endpoints[], links[], message}`.

Ключевые свойства (из подготовки):
- **Идемпотентность** — `idempotency_key` unique; повтор с тем же ключом
  возвращает существующую операцию.
- **Долгая операция** — сразу `operation_id`, статус дальше по API/поллингу.
- **Retry/backoff** — ретрай шага с растущей паузой.
- **Компенсация** — при сбое откат частично созданного.
- **Реконсиляция** — фоновый ticker сверяет desired/observed, чинит «дрейф»
  (кнопка «вызвать дрейф» + лог починки).

## 8. AI-ассистент

```go
type Intent struct {
    Action      string        // create_service | add_resource | info
    ServiceName string
    RepoURL     string
    Resources   []ResourceReq // {Type: postgres_db|memcached|kafka_topic|redis, Name}
}
type LLMClient interface {
    ParseIntent(ctx, groupContext, message string) (Intent, error)
}
```

- `StubLLM` — правила/регэкспы, без сети (офлайн-демо по умолчанию).
- `QwenLLM` — POST OpenAI-совместимый `/chat/completions`, JSON-режим; endpoint/key из env.

Поток: `Chat` → `ParseIntent` → `AgentService` строит план (шаги 1–7) → `Operation`
→ UI показывает план и статус → по завершении **отчёт**: «виртуалка поднялась,
адрес …, ручки …».

## 9. Обучающий тур (onboarding-демонстрация)

Интерактивный пошаговый мастер, знакомит с порталом и сразу даёт «потыкать»:
1. Войди под демо-группой (кнопка «быстрый вход»).
2. Открой карточку своего сервиса (подсветка).
3. Посмотри и поменяй ключ в etcd (реальный watch).
4. Закажи ресурс (postgres_db) — увидь операцию и статусы.
5. Открой логи пода (fake k8s).
6. Спроси ИИ-помощника «нужен новый сервис с постгресом» — получи отчёт.

Реализация: JSON-описание шагов (`onboarding`), фронт подсвечивает целевой
элемент и ведёт по шагам, прогресс в cookie/localStorage, можно пропустить.
Кнопка «Обучающий тур» на главной. Тур = готовый сценарий демо.

## 10. Реальное использование лёгкого стека

- **etcd**: конфиги сервисов (типизированные настройки, см. §20), GET/PUT из UI,
  фоновый `Watch` → audit_log/SSE, Lease для heartbeat сервиса.
- **Redis**: cookie-сессии, счётчики квот (`quota:{group}:{type}` INCR), кэш каталога.
- **PostgreSQL**: источник истины (§4), миграции, `FOR UPDATE SKIP LOCKED`.
- **Ansible**: playbook `ansible/bootstrap.yml` — каталог сервиса, `config.yml`
  (Jinja2: IP/CPU/RAM), «старт» сервиса; запуск `ansible-playbook -i localhost, -c local`.

## 11. Наблюдаемость

Prometheus-метрики: `operations_total{type,status}`, `operation_duration_seconds`,
`http_requests_total`, `grpc_requests_total`, `resource_provision_errors_total`.
Grafana — ссылки-плейсхолдеры.

## 12. Структура проекта

```
gamma/
  go.mod
  cmd/portal/main.go
  internal/
    config/       # env/файл конфига
    server/       # router, middleware (auth/RBAC/квоты/аудит), REST+grpc handlers
    domain/       # типы: Service, Group, Resource, Operation, VM, Pod...
    store/        # PostgreSQL: репозитории + embedded SQL-миграции
    etcdx/        # etcd-клиент, конфиги, watch, lease
    redisx/       # сессии, квоты, кэш
    llm/          # client.go, stub.go, qwen.go
    agent/        # intent → план → operation
    workflow/     # машина состояний, шаги, идемпотентность, реконсиляция
    ansible/      # runner (os/exec ansible-playbook)
    onboarding/   # шаги тура
    metrics/      # Prometheus
  api/proto/      # catalog.proto, operations.proto, ai.proto (+ generated)
  proto-examples/ # публичные .proto-контракты мок-сервисов (показ в карточках)
  web/
    templates/    # base, login, catalog, service_card, group, ai, ops, onboarding
    static/       # style.css, app.js
  ansible/bootstrap.yml
  deploy/
    docker-compose.yml   # postgres + etcd + redis (+ опц. prometheus)
    portal.service       # systemd unit
    seed.sql / seed.go
  docs/
    01-архитектура.md
    02-домен-iaas.md
    03-модель-данных.md
    04-rbac-и-квоты.md
    05-workflow-провижининга.md
    06-ai-агент.md
    07-как-мокаются-kafka-temporal-k8s.md
    08-запуск-и-демо.md
    09-процесс-разработки.md
  README.md
```

Тесты — рядом с кодом (`*_test.go`), по TDD (§18).

## 13. Деплой на VPS

- Инфраструктура (Postgres, etcd, Redis) — **docker-compose**.
- **portal-бинарь на хосте через systemd** (`deploy/portal.service`) — Ansible локально.
- Опц. nginx перед порталом (80/443).
- Seed при первом старте: группы, пользователи, сервисы, поды, логи, NetBox-пул, квоты, схемы etcd.
- Деплой — **пользователь сам по инструкции** (`docs/08` + README).

## 14. Seed-данные

- Группы: `team-billing`, `team-trading`.
- Пользователи: `admin`, `lead-billing`/`dev-billing`, `lead-trading`/`dev-trading`.
- Сервисы: `billing-api` (postgres_db, kafka_topic, redis), `billing-worker`,
  `trading-matching`, `trading-risk`.
- Поды на каждый сервис + реалистичные логи.
- NetBox-пул `10.10.0.0/24`; квоты: CPU 32, RAM 64G, БД 5, топиков 10, redis 3, memcached 3.
- Схема типизированных настроек etcd для каждого сервиса (§20).

## 15. План работ по этапам

| Этап | Содержание | Acceptance |
|---|---|---|
| **0. Каркас** | go.mod, конфиг, docker-compose, миграции, seed, `/health`, RBAC-мидлварь (свой/чужой), скелет страниц | логинюсь под группой: свои — управляю, чужие — только карточка |
| **1. Портал** | каталог, группы+квоты, ресурсы, логи подов, etcd GET/PUT+watch (+типы), gRPC+proto в карточках, ссылки Grafana/доки | полный сценарий карточки работает; gRPC вызывается grpcurl |
| **2. AI-агент** | `LLMClient` (Stub+Qwen), интент→план, workflow провижининга, статусы, idempotency, retry, компенсация, отчёт | «нужен новый сервис с постгресом» → active + отчёт с адресом/ручками |
| **3. Полировка** | обучающий тур, Prometheus `/metrics`, реконсиляция/drift-демо, `docs/` + README, seed-сценарий, скриншоты | демо от логина до «агент развернул» без подпорок; репо с инструкцией готово к отдаче |

**На каждом этапе — TDD**: сначала тест (red) → минимальная реализация (green) →
рефакторинг; приёмка judge-агентом (`go test`, `go vet`, покрытие ключевых путей).
Ключевые пути под тестами: RBAC, квоты, workflow (идемпотентность/retry/компенсация),
etcd-операции, AI-интент (StubLLM).

## 16. Отсечение объёма (чего НЕ делаем)

- Нет реального k8s/Kafka/Temporal — моки.
- Нет SSO/AD, биллинга, реального GitLab/NetBox/VMware — демо-аккаунты и моки.
- Нет отдельного фронтенд-билда (React/Vite) — серверный рендеринг.
- Нет gRPC-стриминга в MVP (unary достаточно).

## 17. Что нужно от тебя (позже)

1. Qwen endpoint + API key + имя модели — для `QwenLLM` (до этого `StubLLM`).
2. Решение по SSH к VPS vs самостоятельный деплой (по умолчанию — сам по инструкции).
3. Домен/порт для публичного адреса (не блокирует разработку).

## 18. Методология разработки (ИИ-агенты + TDD)

По мотивам решения Сбера («Сбер Студия»): PM ставит задачу, ИИ-сотрудники
реализуют. У нас то же в миниатюре, с ролями:

| Роль | Кто | Что делает |
|---|---|---|
| **Lead (архитектор)** | Team Lead | разбивает работу на мелкие задачи, фиксирует контракты/интерфейсы, финальная интеграция и review |
| **Junior (реализатор)** | junior-агент | пишет код строго по TDD: red (тест) → green (минимальная реализация) → refactor |
| **Judge (судья)** | judge-агент | принимает/отклоняет задачу: `go test`, `go vet`, покрытие, соответствие контракту; отказ → возврат junior-агенту с замечанием |

Итеративность и безопасность:
- Каждая задача — **маленький вертикальный срез** (одна сущность / один эндпоинт /
  один шаг workflow).
- Цикл: `implement → test → judge → merge`. Ничего не мёржится без зелёных тестов.
- Покрытие тестами — ключевые пути: RBAC, квоты, workflow (идемпотентность,
  retry, компенсация), etcd-операции, AI-интент (StubLLM).
- Это фиксируется в `docs/09-процесс-разработки.md` и README: «разработка велась
  ИИ-агентами с ролями lead/junior/judge в TDD-итерациях».

## 19. UI/UX принципы

Цель — **минимум кликов** и компактная подача:
- **Каталог-сводка на главной**: свои сервисы — карточки с кнопками действий сразу
  (etcd / ресурсы / логи / ИИ); чужие — только read-only карточка.
- **1 клик** до частых действий; никаких вложенных меню и модалок-простыней.
- **Минимум настроек**: у ресурсов только нужные поля (тип, имя, размер);
  расширенная настройка — только в etcd (см. §20).
- **Информация компактно**: таблицы + бейджи статусов (active/error/pending),
  иконки с подписями, сводка ресурсов/квот в шапке группы.
- **ИИ-помощник** — чат-панель на странице группы, всегда под рукой, с быстрыми
  подсказками-пресетами («новый сервис с постгресом», «добавить memcached»).
- Мгновенная обратная связь на действия (тост/статус), без перезагрузки страницы.

## 20. etcd: типизированные настройки сервиса

Единственное «глубокое» место в UI — страница etcd на карточке сервиса. Здесь
настройки сервиса представлены как **схема ключей с типами данных**:

| Тип | Хранение в etcd | UI-контрол |
|---|---|---|
| `string` | строка | text |
| `int` / `float` | строка числа | number + валидация |
| `bool` | "true"/"false" | переключатель |
| `json` | строка JSON | textarea + валидация JSON |
| `duration` | строка ("30s", "5m") | text + подсказка формата |
| `size` | строка ("128Mi") | text + подсказка формата |

- Схема настроек задаётся в профиле сервиса (seed, `services.settings_schema`):
  `key, type, default, описание, правила валидации`. В UI каждый ключ рендерится
  контролом своего типа.
- Значения хранятся в реальном etcd (`/gamma/services/{slug}/config/{key}`) как
  строки; тип и валидация — из схемы.
- Действия: read/edit/delete ключа, «сбросить к дефолту», история изменений через
  watch (SSE). Только для своих сервисов.
