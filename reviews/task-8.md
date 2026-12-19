# Review D — task-8: workflow engine

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/workflow/` (`engine.go`, `steps.go`, `engine_test.go`, `failure_test.go`) — task-8
- **Связанная review-задача:** task-14
- **Дата:** 2026-12-19

## Вердикт: **APPROVE**

Контракт `Runner`/`Request`/`ResourceSpec`/`Options`/`New`/`Create`/`Run`/`Submit`/`Retry`/`Reconcile` реализован; state machine, шаги, идемпотентность, квоты, компенсация, retry и reconcile работают по task-8. Все 8 обязательных сценариев покрыты тестами и проходят (включая `-race`); дополнительный зонд judge подтвердил ключевые инварианты (изоляция seed/чужих артефактов, отсутствие дублей при retry и конкурентном Submit, reconcile+retry, пропуск существующих ресурсов, квоты). Блокирующих замечаний нет; есть неблокирующие наблюдения (§5), главное из которых — `check_quota` не перепроверяется при Retry (следствие «done-шаги не переделываются» по спеке) и отсутствие allowlist типов ресурсов на уровне workflow.

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./internal/workflow/...` | **ok** (0.172s) |
| `go test -race -count=1 ./internal/workflow/...` | **ok** — 1.395s, гонок нет |
| `go test -count=1 ./...` | **ok все пакеты** (включая server с интеграционными тестами retry seeded op-trading-risk / order resource) |
| `go vet ./...` | **чисто** |
| Покрытие workflow | **82.4%**; непокрыты в основном error-ветки store/defensive (`Create` 75.8%, `Submit` 88.9%, `Run` 80.0%, `Retry` 88.6%, `Reconcile` 90.0%, `normalizeRequest` 94.4%, `stepCreateService` 65.2%, `stepCreateVM` 65.6%, `stepFinalize` 75.9%, `stepProvisionResources` 87.1%, `compensateLocked` 83.8%, `intParam` 50.0%); ключевые пути покрыты |
| `gofmt -l internal/workflow` | пусто |
| Дополнительный зонд judge (временная программа на memory-store + SeedDemo + реальном Engine) | см. §3 |

---

## 2. Что проверено и подтверждено

### 2.1. Публичный контракт (engine.go)
- `ResourceSpec{Type, Name, Params}`, `Request{IdempotencyKey, GroupID, UserID, Type, Service, ServiceID, Resources}`, `ReconcileResult{OperationID, Action, Message}`, `Runner` (`Submit/Retry/Reconcile`), `AnsibleRunner{Run}`, `Options{Store, Ansible, Now, StuckAfter, RunTimeout}` — совпадают с task-8 (engine.go:48-96); `var _ Runner = (*Engine)(nil)`; `New` (116-134) подставляет `Now=time.Now`, `StuckAfter=5m`, `RunTimeout=30s`.
- `*Engine.Create(ctx, req)` (163-220): `Params = map[string]any{"request": string(JSON(Request))}` (:201), `Result` пустая map, шаги по `stepNamesFor` (137-155): create_service — `create_service, check_quota, netbox_allocate_ip, create_vm, ansible_bootstrap, gitlab_deploy, provision_resources, finalize`; add_resource — `check_quota, provision_resources, finalize`; неизвестный тип/`store==nil`/отменённый ctx/невалидный запрос → ошибка до создания операции.
- `normalizeRequest` (497-576): копия `Service` (вход не мутируется), `GroupID` из req/svc (обязателен), slug по имени (fallback `service`), `Name` по slug, `Status=pending`, генерация `svc-<12hex>` (проверка коллизии, 579-593), для add_resource — `GetService`, обязательный `ServiceID`, ≥1 ресурс; имена ресурсов по умолчанию `<slug>-db/-topic/-cache/-memcached/-cpu/-ram` (629-649); группа проверяется через `GetGroup`; пустой `IdempotencyKey` → `wf-<16hex>`.
- `Submit` (228-242): `Create` + горутина `Run` с независимым `context.Background()` и `RunTimeout`; для `active/deleted/deleting` запуск не происходит; `pending/provisioning` возобновляются. Возвращает снимок операции из `Create` (pending).
- `Run` (256-318): под `e.mu`; `active/deleted/deleting` → no-op nil; `error` → ошибка (только Retry); иначе `provisioning`, `Error=""`, сохранение; цикл по шагам: `done` пропускается, перед шагом проверка ctx → `failLocked`, шаг `running` + `StartedAt` + save, `execStep`, при ошибке `failLocked`, иначе `done` + `Message`/`FinishedAt` + save; в конце `active`. Нет/битый `Params["request"]` → ошибка **до** изменения статуса (состояние не меняется) — `decodeRequest` (steps.go:23-50), включая страховку пустых `Type/GroupID/ServiceID` из операции и проверку `Service != nil` для create_service.
- `Retry` (366-410): ctx/store проверки; под `e.mu`; `GetOperation`; не `error` → вернуть как есть, `nil`; отсутствие/битый `Params` → ошибка, состояние не меняется; `status=provisioning`, `Error=""`, все не-`done` шаги → `pending` (очистка message/timestamps), save; `runLocked`; возвращается актуальный снимок; если перезапуск снова упал на шаге (status error) → `(latest, nil)`; операционные ошибки → `(latest, err)`. `ErrNotFound` для несуществующей операции (обитает `store.ErrNotFound`).
- `Reconcile` (427-477): только `provisioning`; «зависла» = `now - UpdatedAt >= StuckAfter` (fallback `CreatedAt`); `running`-шаг → `error` с сообщением и `FinishedAt`; `done`/`pending` не трогаются; `status=error`, `Error` — описание; аудит `operation.marked_error`; результат `{OperationID, Action: "marked_error", Message}`; компенсация не выполняется; повторный вызов идемпотентен (уже error не в выборке); пустой результат — не-nil слайс.
- Аудит: `operation.completed` (finalize, steps.go:479-480), `operation.compensated` (steps.go:555-556), `operation.marked_error` (engine.go:473); ошибки аудита не роняют провижининг (`audit`, 480-492).

### 2.2. Шаги (steps.go) — все идемпотентны для resume/retry
- `create_service` (79-113): если сервис с ID уже есть — идемпотентное сообщение; иначе `CreateService` со `Status=pending`, `EtcdPrefix` по slug при пустом; гонка `ErrConflict` → перечитать и вернуть ok.
- `check_quota` (121-170): считает только **новые** ресурсы (существующие по `(ServiceID, Type, Name)` не создаются и квоту не тратят); `CountResourcesByGroup(op.GroupID, rt) + requested <= limit`; `GetQuota == ErrNotFound` → без лимита; превышение → понятная ошибка с типом/used/requested/limit; детерминированный порядок типов.
- `netbox_allocate_ip` (173-189): первый пул из `ListNetBoxPools` (сортирован по ID); `AllocateIP(pool.ID, op.ServiceID, op.ID)` — идемпотентно по `(service, operation)`; `Result[alloc_id]=alloc.ID`, `Result[ip]=alloc.IP`.
- `create_vm` (193-247): `findVMByOperation(op.ServiceID, op.ID)` → переиспользование (vm_id/ip/address в Result); иначе `CreateVM` с IP из Result, `Provider: "vx-mock"`, `Status: "running"`, `Name: slug+"-vm"`, cpu/ram из `vmSpecFromRequest` (Resources cpu: `cores|value|cpu`, ram: `gb|value|ram|size`; по умолчанию 2/4, 594-612, 616-641); `ErrConflict` → перечитать VM операции; адрес на этом шаге — IP (finalize заменит на URL).
- `ansible_bootstrap` (252-302): нужен IP; `Ansible == nil` → встроенная имитация успеха (memory-режим); иначе `AnsibleRunner.Run(ctx, DefaultPlaybook "ansible/bootstrap.yml", vars{service, ip, service_ip, cpu, ram, operation_id})`; пустой stdout → сообщение по умолчанию; ошибка → обёрнута (sentinel сохраняется).
- `gitlab_deploy` (305-343): `deploy_id` в Result → пропуск; иначе `CreateDeploy` (repo_url сервиса или заглушка, branch `main`, детерминированный `fakeCommitSHA` 40 hex, status `success`, log); `Result[deploy_id]`.
- `provision_resources` (349-397): существующие ресурсы сервиса по `(Type, Name)` пропускаются (и не попадают в `resource_ids`, если созданы не этой операцией); новые → `CreateResource{ServiceID, GroupID: op.GroupID, Type, Name, Params, Status: "active", CreatedAt: now}`; `resource_ids` в Result пополняется и сохраняется после каждого созданного ресурса (чтобы компенсация знала о частично созданном); при повторном resume `ids` продолжается с сохранённых.
- `finalize` (401-482): сервис (из store, fallback `req.Service`); IP — из Result или из VM сервиса (running, иначе первая); для create_service — `Status=active` + `UpdateService`; Result: `ip`, `address=http://<ip>:8080`, `endpoints=[http://<ip>:8080, grpc://<ip>:50051]`, `links=[docs, grafana]` (если заданы), `message` («Виртуалка поднялась, адрес …, ручки: …» / «Ресурсы добавлены к сервису …, адрес …»); для add_resource без VM — сообщение без address/endpoints; аудит `operation.completed`.

### 2.3. Компенсация (steps.go:486-561)
- Удаляет `resource_ids` (только созданные этой операцией — seed/чужие не трогает), `DeleteVM(vm_id)`, `ReleaseIPsByService(serviceID)` при наличии `alloc_id`/`ip` или `vm_id` (для add_resource артефактов IP/VM нет → не трогает), `create_service` → сервис в `Status=error` (сам сервис остаётся), очищает из Result `alloc_id/ip/address/endpoints/links/message` (`deploy_id` остаётся — деплой не откатывается), сбрасывает в `pending` бывшие `done`-шаги, чьи артефакты откатаны: для add_resource — `provision_resources`; для create_service — `netbox_allocate_ip, create_vm, ansible_bootstrap, provision_resources` (иначе Retry не смог бы пересоздать откатанное; `create_service`, `check_quota`, `gitlab_deploy` остаются `done` и не переделываются), аудит `operation.compensated` с причиной; ошибки отката копятся как предупреждение и дописываются в `op.Error` (`; компенсация: …`), `ErrNotFound` при удалении игнорируется.
- `failLocked` (engine.go:322-344): шаг → `error` + `Message=cause`, `op.Status=error`, `op.Error="шаг <name>: <cause>"`; сначала save ошибки, затем компенсация, затем финальный save; возвращает обёрнутую причину (`errors.Is` для sentinel работает).

### 2.4. Тесты — обязательные 8 сценариев task-8
| # | Сценарий | Тест | Статус |
|---|---|---|---|
| 1 | happy path create_service (active, VM, IP, deploy, resources, сервис active, Result address/endpoints/message, все шаги done) | `TestCreateServiceHappyPath` (engine_test.go:351), `TestDefaultNamesAndVMSpec` (749) | ✅ |
| 2 | идемпотентность Submit (дважды один ключ → одна операция; повторный Run не дублирует) | `TestSubmitIdempotency` (543), `TestResumeIdempotentArtifacts` (1181) | ✅ |
| 3 | add_resource happy path | `TestAddResourceHappyPath` (657) | ✅ |
| 4 | превышение квоты → ошибка на check_quota, ничего не создано | `TestQuotaExceededCreateService` (failure_test.go:39), `TestQuotaExceededAddResource` (113) | ✅ |
| 5 | ошибка ansible → op error + компенсация (VM удалён, IP освобождён, ресурсы удалены, сервис error, аудит) | `TestAnsibleFailureCompensation` (169), `TestResourceProvisionFailureCompensation` (534), `TestSubmitAsyncError` (829) | ✅ |
| 6 | retry после ошибки → active без дублей | `TestRetryAfterAnsibleFailure` (278) — включая сценарий «seeded без Params» на отдельной `op-no-params` (387-428) и Retry(active/pending/missing); `TestLateFailureRetryKeepsDoneSteps` (438) | ✅ |
| 7 | Reconcile: зависшая provisioning → marked_error (+аудит, идемпотентность, свежие/active не тронуты, Retry после Reconcile) | `TestReconcile` (648), `TestReconcileEmptyStoreAndCtx` (807) | ✅ |
| 8 | конкурентный Submit с одним ключом → одна операция | `TestConcurrentSubmit` (1113) | ✅ |

Дополнительно: `TestNoQuotaMeansUnlimited` (865), `TestNilAnsibleSimulation` (907), `TestCreateValidation` (932), `TestRunErrors` (1018), `TestRunCanceledContext` (1279), `TestSlugifyAndDerivedSlug` (1323), `TestNewDefaultsAndRunnerContract` (863), интеграционные `TestIntegrationRetrySeededOperation`/`TestIntegrationOrderResource` (server, на реальном Engine+SeedDemo).

**Замечание по поводу изменения seed/теста (сообщение lead):** `op-trading-risk` теперь с `Params["request"]` и `Result{ip, vm_id}`; сценарий «без Params» вынесен в отдельную `op-no-params`, создаваемую в тесте (failure_test.go:387-428) — поведение «ошибка про отсутствие Params без изменения состояния» сохранено и проверено (статус/Error/VM/аллокации/ansible не меняются). Принято, не считаю подменой.

---

## 3. Дополнительный зонд judge (сводка)

| Сценарий | Результат |
|---|---|
| (a) create_service падает на ansible (fail-once fake): что с seed/чужими артефактами | после ошибки: аллокаций 4 (seed `.1–.4` целы, аллокация операции освобождена), VM 4 (seed целы), сервис операции `error`, аудит compensated; **Retry** → `active`, все шаги done, 1 VM, 1 аллокация, 2 ресурса, `address=http://10.10.0.5:8080`, ansible calls=2; сервис `active` |
| (b) повторный `Submit` тем же ключом после active | та же операция (`active`), новых аллокаций/VM нет |
| (c) 10 конкурентных `Submit` с одним ключом | uniqueIDs=1, итог `active`, VM=1, resources=1, deploys=1 — без дублей |
| (d) Reconcile: provisioning с running-шагом и старым `UpdatedAt` | results=1 `marked_error`, op → error, running-шаг → error, аудит `operation.marked_error` ×1; повторный Reconcile results=0; (мой искусственный op без реально созданного сервиса при Retry закономерно упал на finalize — в тесте `TestReconcile` сервис создаётся, Retry после Reconcile → active, без дублей) |
| (e) add_resource с уже существующим ресурсом (`billing-api-cache`) + новым | status=active; в `resource_ids` только новый `res-6`; seed-ресурсы не попали в ids и не тронуты (ресурсов у сервиса 4: 3 seed + 1 новый); address — IP существующей VM; message корректен |
| (f) валидация Create | неизвестный тип / create_service без Service / add_resource без ресурсов / несуществующий сервис / несуществующая группа — все ошибки |
| (g) add_resource для сервиса без VM | active; address/endpoints отсутствуют; message «Ресурсы добавлены к сервису no-vm.»; ошибок нет |

---

## 4. Соответствие task-8 — чек-лист

| Требование | Статус |
|---|---|
| Контракт Runner/Request/ResourceSpec/Options/New/Create/Run/Submit; `Operation.Params["request"] = JSON(Request)` | ✅ |
| Шаги и порядок create_service (8) и add_resource (3) | ✅ |
| create_service: сервис pending, идемпотентно; check_quota (used+new<=limit, нет квоты — без лимита); netbox_allocate_ip (первый пул, идемпотентно); create_vm (переиспользование по operationID, provider vx-mock, status running, cpu/ram или 2/4); ansible (vars; nil → имитация); gitlab_deploy (deploy_id → пропуск; repo/branch/commit/status/log); provision_resources (пропуск существующих; resource_ids только новые); finalize (active, Result address/endpoints/links/message, аудит) | ✅ |
| Состояния pending → provisioning → active/error; ошибка шага → StepError + error + Error + компенсация | ✅ |
| Компенсация: ресурсы операции, VM, ReleaseIPsByService, сервис→error, аудит operation.compensated; чужие/seed не тронуты | ✅ |
| Retry: только error (иначе как есть); сброс error и не-done шагов; done не переделываются; после ошибки ansible → active без дублей; без Params → ошибка без изменений | ✅ (уточнение: откатанные done-шаги сбрасываются в pending компенсацией — см. §5 N1) |
| Reconcile: provisioning старше StuckAfter → error + marked_error + аудит; идемпотентно | ✅ |
| Идемпотентность Submit (тот же ключ → та же операция; ErrConflict при гонке → чтение по ключу); пустой ключ генерируется | ✅ |
| Конкурентность (мьютекс; конкурентный Submit) | ✅ (race зелёный) |
| Тесты 1–8 | ✅ (см. §2.4) |
| Прогоны `go test ./internal/workflow/...`, `go test ./...`, `go vet ./...`, `-race` | ✅ |

---

## 5. Неблокирующие наблюдения

- **N1. `check_quota` не перепроверяется при Retry.** Компенсация сбрасывает только шаги, чьи артефакты откатаны (`netbox_allocate_ip, create_vm, ansible_bootstrap, provision_resources`; для add_resource — `provision_resources`), а `check_quota` остаётся `done` и при Retry пропускается. Это соответствует букве task-8 («уже done шаги не переделывать»), и в тестах зафиксировано (`TestRetryAfterAnsibleFailure`: createService=1). Но если между ошибкой и Retry другая операция израсходует квоту, Retry создаст ресурсы сверх лимита. Для демо (одна операция за раз, e.mu) и при быстром Retry риск минимален; если нужно строго — можно включать `check_quota` в `compensatedSteps` (перепроверка квоты перед повторным созданием) или проверять квоту в `provision_resources` при создании. Не блокирует; стоит зафиксировать как известное свойство.
- **N2. Workflow не ограничивает типы ресурсов allowlist'ом.** `normalizeRequest` требует лишь непустой `spec.Type`; `cpu`/`ram` (используются для размера VM) и любой неизвестный тип из Qwen-галлюцинации пройдут `check_quota` (для типа без квоты — без лимита) и создадутся `CreateResource` в `provision_resources`. По task-8 контракт именно такой (типы не перечислены как ограничение; в agent/server фильтры есть: `managedResourceTypes` в server, 4 типа в промпте/стабе). Рекомендация: добавить allowlist (postgres_db/kafka_topic/redis/memcached, cpu/ram как опции размера) в `normalizeRequest` или в agent `buildResources`, чтобы галлюцинация LLM не создавала «странные» ресурсы. См. также Review E N2.
- **N3. `normalizeRequest` не проверяет согласованность группы.** Для add_resource `GroupID` берётся из `req`, если задан (иначе из сервиса); для create_service при `req.GroupID != svc.GroupID` сервис создаётся с `svc.GroupID`, а операция/квоты/аудит — с `req.GroupID`. Server/agent всегда передают согласованные значения; на уровне движка это не валидируется. Для надёжности можно требовать `svc.GroupID == req.GroupID` (и/или `svc.GroupID == svc.GroupID` сервиса для add_resource).
- **N4. `ReleaseIPsByService` при компенсации освобождает все аллокации сервиса.** Для create_service сервис создаётся этой операцией, так что это ровно её аллокация (и это то, что требует task-8). Если когда-нибудь create_service запустят на существующем сервисе с чужими аллокациями, компенсация освободит и их. Для текущих путей (agent/server создают новый сервис; retry seeded op-trading-risk: VM/аллокация принадлежат этой же операции) безопасно. Наблюдение.
- **N5. Прочее по компенсации/retry:** деплой не откатывается (`deploy_id` сохраняется, `gitlab_deploy` остаётся done) — согласуется с перечнем task-8; сообщение об ошибке шага дублирует имя: «шаг ansible_bootstrap: ansible_bootstrap: playbook …» (косметика); `Retry` при повторном падении шага возвращает `(snapshot error, nil)` — API отдаёт 200 с error-операцией (задокументировано в `Retry`); `RunTimeout`-отмена приводит к `failLocked` + компенсации (тест `TestRunCanceledContext`), и Retry затем пересоздаёт откатанное — согласовано.
- **N6. Глобальный `e.mu` сериализует все Run/Retry/Reconcile.** Соответствует task-8 («мьютекс»), для демо ок; долгий реальный ansible блокирует выполнение других операций (Submit при этом возвращается сразу). При необходимости — очередь/параллелизм в будущем.
- **N7. Покрытие 82.4%.** Непокрыты в основном error-ветки store (сбои `GetService/ListResources/…`), nil-store/ctx-проверки в `Create/Submit/Run/save/audit`, часть `intParam` (json.Number/int64), `generateServiceID` (коллизия/ошибка rand), `auditUser` fallback; ключевые пути и все обязательные сценарии покрыты.
- **N8. `findVMByOperation` при retry после компенсации:** VM удалена → создаётся новая с новым ID (в тесте `TestRetryAfterAnsibleFailure` createVM=2, итог одна VM) — это ожидаемо; в `TestResumeIdempotentArtifacts`/`TestReconcile` resume без компенсации переиспользует существующую VM (createVM=1).

**Итог: APPROVE.** Задача task-8 принимается; замечаний, требующих возврата junior-у, нет. N1–N3 — рекомендации/известные свойства, которые стоит зафиксировать в docs (особенно N1 и N2).
