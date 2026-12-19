# 07. Как мокаются Kafka, Temporal, Kubernetes и другие

Демо показывает **домен и контракты**, не поднимая тяжёлую инфраструктуру. Ниже —
что реально, что замокано и как мок ведёт себя как «настоящий».

## Сводная таблица

| Контур | В полигоне | Реализация | Где |
|---|---|---|---|
| Go / HTTP / gRPC | **реально** | `net/http`, `grpc-go`, proto | `cmd/portal`, `internal/server`, `api/proto` |
| etcd (настройки) | **реально** (memory-адаптер; prod-клиент — след. шаг) | `ConfigStore`: CRUD, prefix, Watch | `internal/etcdx` |
| PostgreSQL | **источник истины** (memory-адаптер; prod-адаптер — след. шаг) | `Store` | `internal/store` |
| Redis | сессии — memory; квоты считаются по store | `SessionStore` | `internal/server/session.go` |
| Ansible | **реально**, если `ansible-playbook` в PATH; иначе симуляция | `internal/ansible` + `ansible/bootstrap.yml` | `internal/ansible` |
| Prometheus | **реально** `/metrics` | client_golang + scrape-коллектор операций | `internal/metrics` |
| Kafka | **мок**: строки ресурсов `kafka_topic` + топики в карточке | `store` | `internal/store` |
| Temporal | **мок**: своя state machine операций | `internal/workflow` | `internal/workflow` |
| Kubernetes | **мок**: `pods` + `pod_logs` в Postgres | `store` | `internal/store` |
| NetBox | **мок**: `netbox_pools`/`netbox_allocations`, IP `10.10.0.0/24` | `store.AllocateIP` | `internal/store` |
| VX-провайдер ВМ | **мок**: `vms` + `CreateVM`/`DeleteVM` | `store` | `internal/store` |
| GitLab | **мок**: `deploys` (repo/branch/commit/status/log) | `store.CreateDeploy` | `internal/store` |
| Grafana | **ссылки-плейсхолдеры** в карточке | `services.grafana_url` | seed |

## Kafka

- Ресурс типа `kafka_topic` — строка в `resources` (`name`, `params`), отображается в
  карточке и учитывается в квоте `kafka_topic`.
- Семантика «топик создан» = успешный шаг `provision_resources` операции.
- В реальной системе: Kafka Admin API / оператор-топик, outbox → событие
  `ServiceProvisioned`, DLQ. Здесь outbox/DLQ не реализованы (кейс для расширения).

## Temporal

- Заменён движком `internal/workflow`: та же идея durable-workflow —
  `Operation` хранится в хранилище, шаги идемпотентны, есть `retry` и
  `compensation`, `Reconcile` находит зависшие операции.
- Отличия от Temporal: нет внешнего сервера, детерминированного replay,
  сигналов/кверсов; для демо достаточно state machine.

## Kubernetes

- `pods` + `pod_logs` — таблицы; карточка показывает поды, кнопка «Логи» вызывает
  `GET /api/pods/{id}/logs` (фильтры `level`, `since`). Это имитация `kubectl logs`
  для демо; в реальной системе — API k8s/ELK.
- Сервис `trading-risk` в seed — в статусе `error` с подом в `CrashLoopBackOff`:
  кейс для демонстрации retry/реконсиляции.

## NetBox

- `AllocateIP(poolID, serviceID, operationID)` идемпотентно выдаёт наименьший
  свободный IP из пула; IP/аллокация сохраняются в `operation.Result`.
- В реальной системе — API NetBox / IPAM с резервированием подсетей.

## VX-провайдер ВМ

- `CreateVM` создаёт запись `vms` и резервирует IP в пуле; `DeleteVM` —
  компенсация (освобождение IP — через `ReleaseIPsByService`).
- Порт `VMProvider` в реальной системе реализовал бы адаптеры VMware/OpenStack.

## GitLab

- `CreateDeploy` пишет `deploys` (repo_url, branch=main, commit_sha, status=success,
  log). В реальной системе — GitLab CI/API, webhook, артефакты.

## Честно о границах

- **Не** реализованы: реальные Kafka/Temporal/k8s-кластеры, реальные Postgres-
  и etcd-адаптеры (memory-режим — основной для демо), SSO/AD, биллинг,
  gRPC-стриминг, multi-provider адаптеры ВМ.
- Всё, что замокано, изолировано интерфейсами (`store.Store`, `etcdx.ConfigStore`,
  `workflow.AnsibleRunner`, `llm.Client`), поэтому замена на реальную интеграцию —
  это новый адаптер, а не переписывание домена.

## Безопасность демо (важно)

Полигон — **не продакшн**. Осознанные ограничения:

- Пароли демо-аккаунтов хранятся как sha256-хеш (все пароли — `demo`), без
  bcrypt/argon2 и без SSO/AD.
- Нет CSRF-защиты, rate-limit и блокировки перебора; cookie-сессия без флага
  `Secure` (демо идёт по HTTP).
- Нет TLS: HTTP, gRPC (порт `50051`, reflection включён), `/metrics` и `/healthz`
  доступны без аутентификации. gRPC-методы аутентифицируются сессией в metadata
  (`x-session-id` / `authorization: Bearer <session>`), но транспорт не шифруется.
- `/metrics` содержит только агрегаты (HTTP-метрики и операции по типам/статусам);
  сессий/паролей там нет.
- Секреты (`QWEN_API_KEY`) передаются только через env и не коммитятся.
- Для публичного VPS-демо: держите порты в доверенной сети/за nginx с TLS,
  закройте gRPC-порт и `/metrics` от внешнего мира (см. `docs/08`).
