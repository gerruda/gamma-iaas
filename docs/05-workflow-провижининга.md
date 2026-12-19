# 05. Workflow провижининга (ядро демо)

Движок `internal/workflow` превращает запрос «нужен сервис/ресурс» в **долгую
асинхронную операцию** с шагами, статусами, идемпотентностью, ретраями,
компенсацией и реконсиляцией.

## Контракт

```go
type ResourceSpec struct {
    Type   domain.ResourceType `json:"type"`
    Name   string              `json:"name"`
    Params map[string]any      `json:"params,omitempty"`
}

type Request struct {
    IdempotencyKey string
    GroupID        string
    UserID         string
    Type           string         // "create_service" | "add_resource"
    Service        *domain.Service // для create_service
    ServiceID      string         // для add_resource
    Resources      []ResourceSpec
}

type Runner interface {
    Submit(ctx context.Context, req Request) (domain.Operation, error) // создать + запустить
    Retry(ctx context.Context, opID string) (domain.Operation, error)  // перезапуск после ошибки
    Reconcile(ctx context.Context) ([]ReconcileResult, error)          // починка зависших
}

type AnsibleRunner interface {
    Run(ctx context.Context, playbook string, vars map[string]string) (string, error)
}

type Options struct {
    Store      store.Store
    Ansible    AnsibleRunner // nil → встроенная симуляция
    Now        func() time.Time
    StuckAfter time.Duration // порог «зависшей» операции
    RunTimeout time.Duration // таймаут выполнения операции
}

func New(opts Options) *Engine // *Engine реализует Runner
```

Дополнительно для тестов: `Create(ctx, req)` (идемпотентно создать/вернуть без
запуска) и `Run(ctx, opID)` (синхронный прогон). `Submit = Create + запуск Run в
горутине` с независимым контекстом и `RunTimeout`.

Параметры запроса сохраняются в `Operation.Params = {"request": "<JSON Request>"}`
— JSON-строка клонируется/переживёт PostgreSQL и позволяет возобновлять шаги.

## Состояния

```
pending ──► provisioning ──► active ──► deleting ──► deleted
                │
                └──► error ──(Retry)──► provisioning ...
```

Ошибка шага: шаг `StepError`, `Operation.Status=error`, `Operation.Error`,
запускается компенсация. Успех всех шагов: `active`.

## Шаги

**`create_service`** (8 шагов):

| # | Шаг | Что делает | Идемпотентность |
|---|---|---|---|
| 1 | `create_service` | создаёт сервис (`pending`), если ещё нет | по `ServiceID`/slug |
| 2 | `check_quota` | `used + запрошено <= limit` по каждому ресурсу | — |
| 3 | `netbox_allocate_ip` | IP из первого пула (`AllocateIP`) → `Result.ip` | по `(service, op)` |
| 4 | `create_vm` | VM у VX-мока (provider `vx-mock`), `Result.vm_id` | переиспользует VM по `operation_id` |
| 5 | `ansible_bootstrap` | `AnsibleRunner.Run` (или симуляция) | шаг не перезапускается, если `done` |
| 6 | `gitlab_deploy` | запись `deploys` (repo/branch/commit/status/log) | по `Result.deploy_id` |
| 7 | `provision_resources` | создаёт ресурсы (`postgres_db`, `kafka_topic`, `redis`, `memcached`) | по `(service, type, name)` |
| 8 | `finalize` | сервис → `active`; `Result`: `address`, `endpoints`, `links`, `message`; аудит | — |

**`add_resource`** (3 шага): `check_quota → provision_resources → finalize`.

## Идемпотентность

- `Submit` с тем же `IdempotencyKey` возвращает существующую операцию (гонка →
  `ErrConflict` → читаем по ключу). Пустой ключ генерируется.
- Все шаги идемпотентны: повторный `Run`/`Retry` не создаёт дубли VM, IP,
  ресурсов, деплоев. Это позволяет безопасно перезапускать операцию.
- `AllocateIP` и `CreateVM` согласованы: IP резервируется один раз и не выдаётся
  другой операции.

## Retry и компенсация

- `Retry(ctx, opID)`: только для `error`; сбрасывает ошибку и незавершённые шаги в
  `pending`, `done`-шаги не переделывает. Кейс: `trading-risk` упал на
  `ansible_bootstrap` → повтор → успех.
- **Компенсация** при ошибке шага: удалить созданные этой операцией ресурсы
  (`Result.resource_ids`), `DeleteVM` (`Result.vm_id`), `ReleaseIPsByService`,
  сервис → `error`; аудит `operation.compensated`. Ранее существовавшие ресурсы
  не трогаются.
  При этом бывшие `done`-шаги, чьи артефакты откатаны, сбрасываются в `pending`,
  чтобы `Retry` их пересоздал: `netbox_allocate_ip`, `create_vm`,
  `ansible_bootstrap`, `provision_resources` (для `add_resource` —
  `provision_resources`). Шаги `create_service`, `check_quota`, `gitlab_deploy`
  остаются `done`; деплой не откатывается.
- **Ограничения (осознанные):** `check_quota` при `Retry` не перепроверяется
  (done-шаги не переделываются); allowlist типов ресурсов на уровне workflow
  отсутствует (4 managed-типа ограничиваются на входе REST-заказа и в промпте
  Qwen; через `agent` неизвестный тип может дойти до workflow — известное
  ограничение демо); `ReleaseIPsByService` при компенсации освобождает все
  аллокации сервиса (для нового сервиса `create_service` это ок).

## Реконсиляция

`Reconcile(ctx)` находит операции в `provisioning` старше `StuckAfter` и
переводит их в `error` с аудитом (`Action = "marked_error"`) — чтобы «зависшая»
операция не висела вечно и её можно было перезапустить (`Retry`). Расширение:
фоновый ticker, drift-детект (VM/под исчез), авто-ретрай.

## Наблюдение

- `GET /api/operations` / `GET /api/operations/{id}` (REST), `OperationsService`
  (gRPC) — статус, шаги, ошибка, `result`.
- `POST /api/operations/{id}/retry` / `RetryOperation` (gRPC).
- UI: карточка/операции; `gamma_operations{type,status}` в `/metrics`.
- Аудит: `audit_log` (кто создал/повторил).

## Тестирование

`internal/workflow/*_test.go` (TDD): happy path `create_service`/`add_resource`,
идемпотентность `Submit`, превышение квоты, ошибка ansible + компенсация,
retry без дублей, `Reconcile`, конкурентный `Submit`. Прогон:
`go test -race ./internal/workflow/...`.
