# Review A — task-1: Memory store + demo seed

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/store/memory.go`, `internal/store/seed.go`, `internal/store/memory_test.go` (задача task-1)
- **Связанная review-задача:** task-3
- **Дата:** 2026-12-19

## Вердикт: **REQUEST_CHANGES**

Задача в целом сделана качественно: контракт `Store` реализован полностью, тесты/`vet`/`-race` зелёные, seed соответствует PLAN §14, потокобезопасность и идемпотентность `AllocateIP`/операций подтверждены. Но есть одно **блокирующее** нарушение явного требования задачи («возвращать копии слайсов/мап, чтобы внешние мутации не ломали состояние»): вложенные слайсы внутри `map[string]any` (`Operation.Result`, `Resource.Params`) не копируются, и через возвращённую операцию можно испортить внутреннее состояние хранилища. Демонстрируется на seeded-данных (`endpoints`/`links` в `Result`). Нужен небольшой фикс + тест; после него задача принимается.

---

## 1. Команды и результаты

Все команды запускались после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` | **ok** — `internal/store` 0.058s, `internal/auth` 0.041s, `internal/server` 0.074s; остальные пакеты без тестов |
| `go vet ./...` | **чисто**, без замечаний |
| `go test -race -count=1 ./internal/store/...` | **ok** — 1.125s, гонок нет |
| `gofmt -l internal/store/` | пусто (форматирование в порядке) |
| `go test -cover ./internal/store/...` | **92.9%** statements; 13 тестов (`TestMemory*`, `TestSeedDemo`, `TestSeedDataConsistent`, …) |

Проверка состава задачи: изменены/добавлены только `internal/store/memory.go`, `internal/store/seed.go`, `internal/store/memory_test.go`. `internal/store/store.go`, `internal/domain/domain.go`, `internal/auth/*` не изменялись (контракт и типы совпадают с исходными). `NewMemory()` возвращает `Store`, `SeedDemo(s Store) error` работает через интерфейс.

## 2. Что проверено и подтверждено (без замечаний)

**Соответствие контракту `Store`**
- `var _ Store = (*Memory)(nil)` (memory.go:54) + успешная сборка тестов/сервера — все методы интерфейса реализованы.
- Семантика `ErrNotFound`: `GetUserByLogin/GetUser/GetGroup/GetService/GetResource/GetOperation/GetPod/GetQuota/GetService`, `UpdateService/UpdateOperation/DeleteService/DeleteResource`, `SetQuota` для неизвестной группы, `AllocateIP` для неизвестного пула, `CountResourcesByGroup/ListQuotas` для неизвестной группы — проверено тестами, ошибки оборачиваются корректно (`errors.Is` работает).
- `ErrConflict`: дубликат ID сервиса/ресурса/VM/деплоя/аудита, дубликат `idempotency_key` операции, дубликат ID операции, конфликт IP в seed — всё `ErrConflict` (memory.go:278-296, 414-437, 549-579, 585-626, 859-873, 896-910, 916-930, 993+).

**Потокобезопасность**
- Единый `sync.RWMutex`, все методы берут RLock/Lock, возвращают копии; `Seed` собирает новое состояние вне лока и атомарно подменяет поля под write-lock (memory.go:961-987), `sync.RWMutex` не копируется.
- `TestMemoryConcurrency` (memory_test.go:710-781): 20 горутин `AllocateIP` — 20 уникальных IP; гонка за одним `idempotency_key` — ровно 1 успех и 19 `ErrConflict`. Под `-race` чисто.

**`AllocateIP`** (memory.go:735-780)
- Детерминированно выдаёт наименьший свободный адрес: `10.10.0.0/24` → `.1`, `.2`, …; `/30` → только `.1`/`.2` (сеть и broadcast исключены); IPv4 `/31`, `/32` — корректные особые случаи.
- Идемпотентность по `(serviceID, operationID)`: повтор возвращает ту же аллокацию (и тот же ID); разные `operationID`/`serviceID` получают разные IP.
- Нет свободных → обёрнутая `ErrNoFreeIP`; неизвестный пул → `ErrNotFound`.
- `ReleaseIPsByService` освобождает IP и сбрасывает индекс идемпотентности; повторный вызов идемпотентен.
- `ListNetBoxAllocations` сортирует IP численно (`compareIP`), а не лексикографически.

**Операции** (memory.go:479-626)
- Уникальность `idempotency_key` (`ErrConflict`), пустой ключ не участвует в проверке (несколько операций без ключа допустимы).
- `GetOperationByIdempotencyKey`: пустой/неизвестный ключ → `ErrNotFound`.
- `UpdateOperation`: смена ключа на занятый → `ErrConflict` (состояние не меняется), на свободный → старый ключ освобождается, новый резолвится; `ErrNotFound` для неизвестной операции.
- `CountResourcesByGroup` считает только нужный тип и группу; проверено (3 postgres, 1 kafka, 0 во второй группе).

**Seed** (seed.go:17-467, PLAN §14)
- Группы `team-billing`/`team-trading` (g-billing/g-trading); пользователи `admin`, `lead-billing`, `dev-billing`, `lead-trading`, `dev-trading`; пароль `demo` через `auth.HashPassword`, `auth.CheckPassword` проходит; роли owner/member, admin — `IsAdmin` без членств.
- Сервисы: `s-billing-api`, `s-billing-worker`, `s-trading-matching`, `s-trading-risk` (slug/ID/группы/статусы верные); у всех заполнены `RepoURL`, `DocsURL`, `GrafanaURL`, `EtcdPrefix`, `ProtoFiles` вида `proto-examples/...`, `Description`, `Name`.
- `SettingsSchema` у каждого сервиса содержит **все 7 типов** (`string`, `int`, `float`, `bool`, `json`, `duration`, `size`), ключи/дефолты/описания/валидации заполнены.
- Ресурсы: billing-api — postgres_db, kafka_topic, redis; billing-worker — redis, memcached; trading-matching — postgres_db, kafka_topic, redis; группы ресурсов совпадают с группой сервиса; квоты не превышены (billing: postgres 1/5, kafka 1/10, redis 2/3, memcached 1/3; trading: postgres 1/5, kafka 1/10, redis 1/3).
- Квоты обеих групп: cpu 32, ram 64, postgres_db 5, kafka_topic 10, redis 3, memcached 3.
- Поды на каждый из 4 сервисов (6 подов) + 24 реалистичных лога; уровни `info`, `warn`, `error`; поля заполнены.
- NetBox-пул `10.10.0.0/24`; под seeded-VM (`10.10.0.1`–`.4`) создаются аллокации (memory.go:1144-1147, 1153-1202) → следующий `AllocateIP` даёт **`10.10.0.5`** (проверено тестом и вручную).
- `trading-risk`: сервис в `error` (seed.go:138), операция `op-trading-risk` в `error` на шаге `ansible_bootstrap` (seed.go:354-369), остальные шаги `pending`; VM в `error`; под в `CrashLoopBackOff`. Намеренный кейс для retry — ок.
- Операции: 5 шт. (`create_service` ×4 + `add_resource`), у всех уникальные ключи, шаги в порядке PLAN §7 (`check_quota → … → finalize`), у активных заполнен `Result` (`address`, `endpoints`, `links`, `message`).
- VMs (4), деплои (4, у активных сервисов), аудит (11 записей, у обеих групп есть записи; `ListAudit("")` для admin возвращает все).
- `SeedDemo` идемпотентна (повторная замена состояния), невалидный `Seed` (дубликаты) не портит текущее состояние (memory_test.go:1115-1146). Валидация ссылочной целостности демо-данных есть в `TestSeedDataConsistent`.

**Тесты**
- Покрыты CRUD всех сущностей, идемпотентность, ошибки, копии верхнего уровня, конкурентность, полный seed, пустые списки (не nil), дефолты полей.
- `memory_test.go:381-396` претендует на проверку изоляции вложенных `Steps`/`Result`, но проверяет только замену значения верхнего уровня (`Result["address"]`) — см. замечание P1.

---

## 3. Блокирующее замечание (P1)

### P1. Вложенные слайсы/мапы внутри `map[string]any` не копируются — внешняя мутация портит состояние хранилища

**Где:** `internal/store/memory.go:93-97` (`cloneOperation`), `internal/store/memory.go:88-91` (`cloneResource`).
**Тест-пробел:** `internal/store/memory_test.go:381-396` (и `253-263` для `Params`).

`cloneOperation` делает `maps.Clone(op.Result)` и `slices.Clone(op.Steps)` — это поверхностная копия: значения `map[string]any` (слайсы/мапы/вложенные структуры) остаются разделяемыми с внутренним состоянием. В seeded-данных `Operation.Result` содержит именно слайсы: `endpoints` и `links` (seed.go:282-291, 315-319, 343-347, 383-387). То же для `Resource.Params` при вложенных значениях (seed.go:175-189 — там скаляры, но контракт `map[string]any` общий).

Это прямо нарушает требование task-1: «Возвращать копии слайсов/мап, чтобы внешние мутации не ломали состояние». Воспроизведено на `SeedDemo` (одноразовый прогон, в репозиторий не добавлялся):

```go
s := store.NewMemory()
_ = store.SeedDemo(s)

op, _ := s.GetOperation("op-billing-api")
op.Result["endpoints"].([]string)[0] = "HACKED"
again, _ := s.GetOperation("op-billing-api")
// again.Result["endpoints"].([]string)[0] == "HACKED" — состояние хранилища испорчено

op.Result["links"].([]string)[0] = "HACKED-LINK"
// links тоже разделяются

rg, _ := s.GetResource("r-billing-api-pg")
rg.Params["tags"].([]string)[0] = "HACKED" // при вложенном слайсе в Params
```

Тест `memory_test.go:381-396` этого не ловит, потому что мутирует только ключи верхнего уровня (`Result["address"] = "evil-2"`), а не элементы вложенных слайсов, хотя комментарий заявляет проверку «вложенные Steps/Result не разделяются».

**Как исправить (минимально):**
- Сделать рекурсивное копирование значений `map[string]any` (`any` → `[]any`, `[]string`, `map[string]any`, `map[string]string` и т.п.; для прочих типов — как есть) в `cloneOperation` и `cloneResource` (общий helper `cloneAnyMap`).
- Добавить тест: после `GetOperation`/`GetResource` мутировать элемент `Result["endpoints"].([]string)` и `Result["links"].([]string)` (и вложенный слайс в `Params`) — повторное чтение должно вернуть исходные значения. Плюс проверить, что мутация исходной мапы, переданной в `CreateOperation`/`UpdateOperation`, не влияет на store (сейчас `cloneOperation` на входе тоже поверхностный).

**Почему блокирую:** это не вкусовщина — явный пункт требований задачи и acceptance-чеклиста ревью («копирование данных»), и он воспроизводится на реальных seed-данных; чинится компактно.

---

## 4. Замечания, которые настоятельно рекомендую закрыть в этой же итерации (P2)

### P2-1. `UpdateOperation`: непоследовательная «частичная» семантика → потеря `Steps`/`Result`

**Где:** `internal/store/memory.go:581-626`; тест `internal/store/memory_test.go:442-453`.

Метод сохраняет пустые идентификационные поля (`IdempotencyKey`, `GroupID`, `ServiceID`, `Type`, `Status`, `CreatedAt`), но **затирает** `Steps`, `Result`, `Error`, если вызывающий передал их нулевыми. Воспроизведено:

```go
s.UpdateOperation(domain.Operation{ID: "op-billing-api", Status: domain.OpProvisioning})
after, _ := s.GetOperation("op-billing-api")
// len(after.Steps) == 0, after.Result == nil
```

Тот же сценарий в тесте назван «Частичное обновление: пустые метаданные сохраняются» (memory_test.go:442), но проверяет только `Status`/`Error`/`IdempotencyKey`/`CreatedAt` — потеря 7 шагов и `Result` тестом не зафиксирована и не замечена.

Для workflow (PLAN §7: retry, смена статуса, ошибки шагов) это опасная ловушка: вызов вида `UpdateOperation(Operation{ID: id, Status: …})` молча сотрёт историю шагов и отчёт. При этом код задокументирован как «заменяет операцию целиком» — то есть контракт не определён однозначно.

**Предложение:** выбрать одно и зафиксировать тестом:
1. (рекомендую) считать `nil`-`Steps`/`Result` означающими «не менять»: сохранять `prev.Steps`/`prev.Result`, а `Error` по-прежнему заменять (чтобы можно было очистить при retry); в тесте «частичное обновление» проверить, что шаги/результат сохранились.
2. Либо явно оставить «полную замену», но не сохранять часть полей молча: убрать выборочное сохранение identity-полей (или задокументировать список сохраняемых в `store.go`/комментарии) и переименовать тест, явно проверяя, что `Steps`/`Result` затираются. Главное — чтобы поведение было предсказуемым для авторов workflow.

### P2-2. Инвариант IP-пула не enforced в `CreateVM`: возможен повторный IP

**Где:** `internal/store/memory.go:859-873` (`CreateVM`) vs `memory.go:1144-1147, 1153-1202` (`Seed` → `seedAllocationsFromVMs`).

`Seed` намеренно бронирует IP seeded-VM в аллокациях, чтобы `AllocateIP` не выдал занятый адрес (проверено: `.1`–`.4` заняты, следующий — `.5`). Но `CreateVM` такой синхронизации не делает. Воспроизведено:

```go
s.Seed(domain.SeedData{NetBoxPools: []domain.NetBoxPool{{ID: "p", CIDR: "10.10.0.0/24"}}})
s.CreateVM(domain.VM{ServiceID: "svc", OperationID: "opx", Name: "vm", IP: "10.10.0.1"})
a, _ := s.AllocateIP("p", "svc", "opx")
// a.IP == "10.10.0.1" — адрес выдан повторно, хотя уже занят VM
```

Штатный путь workflow (`netbox_allocate_ip` → `create_vm`, PLAN §7) безопасен: аллокация создаётся раньше. Но любой путь, создающий VM напрямую (реконсиляция/ретрай/ручной мок), ломает инвариант «AllocateIP выдаёт свободный IP», причём для seed-пути инвариант соблюдается — поведение несогласовано.

**Предложение:** в `CreateVM` при `vm.IP` из пула и отсутствии аллокации на этот IP (и/или на пару `(serviceID, operationID)`) регистрировать аллокацию/привязывать существующую; либо как минимум явно зафиксировать в контракте, что IP резервируется только через `AllocateIP`, и покрыть это тестом. Если оставляете как есть — напишите в комментарии, что порядок `AllocateIP → CreateVM` обязателен.

---

## 5. Мелкие замечания (не блокируют)

- **N1. Несогласованные ошибки для неизвестной группы:** `ListQuotas` (memory.go:333-338) и `CountResourcesByGroup` (452-457) возвращают `ErrNotFound`, а `ListServicesByGroup` (263-274), `ListResourcesByGroup` (398-409), `ListOperationsByGroup` (508-519) — пустой слайс с `nil`. Поведение задокументировано и покрыто тестами, но потребителям (сервер/workflow) придётся помнить о разнице. Можно унифицировать или описать в `store.go`.
- **N2. Нарушение хронологии в демо-данных:** `op-billing-api-redis` (seed.go:370-390, `CreatedAt` = −24h) сообщает «Ресурс redis billing-api-cache создан», а сам ресурс `r-billing-api-redis` (seed.go:178-179) создан в −70h. Косметика для демо-сценария; при желании поправить один из таймстампов.
- **N3. Слабая проверка сортировки в тесте:** `memory_test.go:591-595` сравнивает IP как строки и только при равной длине; реализация сортирует численно (`compareIP`), тест не поймает расхождение на `.9` vs `.10`. Не критично.
- **N4. Квота RAM = 64 без единицы:** в `domain.Quota` единица не хранится; `PLAN §14` говорит «RAM 64G». Убедиться, что UI/workflow трактуют `Limit=64` как 64 GiB (в seed ресурсы cpu/ram не создаются, конфликта данных нет).
- **N5. `CreateVM`/`CreateDeploy`/`AppendAudit` не проверяют ссылочную целостность** (например, `ServiceID`), `newMemoryFromSeed` не проверяет, что `Service.GroupID`/`Resource.GroupID`/`Operation.GroupID` существуют, а `Quota.GroupID` — известная группа. Для in-memory демо это допустимо; `TestSeedDataConsistent` проверяет только фактические демо-данные. Отмечено как граница ответственности.

## 6. Критерии приёмки task-1 — статус

| Критерий | Статус |
|---|---|
| `NewMemory()` — потокобезопасный `Store`, все методы | ✅ (кроме полноты копий — P1) |
| `AllocateIP`: атомарность, детерминизм `.1,.2,…`, идемпотентность `(serviceID, operationID)`, ошибки | ✅ |
| `CreateOperation`: уникальность ключа (`ErrConflict`), `GetOperationByIdempotencyKey`, `UpdateOperation` | ✅ по идемпотентности; ⚠️ семантика `UpdateOperation` — P2-1 |
| `CountResourcesByGroup`, `GetQuota/SetQuota`, `ErrNotFound` | ✅ |
| Копии слайсов/мап (внешние мутации не ломают состояние) | ❌ **P1** — вложенные значения `map[string]any` не копируются |
| `SeedDemo`: группы/пользователи/сервисы/квоты/ресурсы/поды/логи/NetBox/VM/deploys/audit, `settings_schema` 7 типов, `s-…` ID, `proto-examples/…`, `trading-risk` error | ✅ |
| Аллокации под seeded-VM `.1`–`.4`, следующий `AllocateIP` = `.5` | ✅ |
| Тесты: CRUD, идемпотентность, ошибки, `CountResourcesByGroup` | ✅ (но нет теста на вложенные копии — P1) |
| `go test ./...`, `go vet ./...` зелёные | ✅ |

## 7. Что нужно для APPROVE

1. **P1 (обязательно):** глубокое копирование `map[string]any` в `cloneOperation`/`cloneResource` + тест на мутацию `Result["endpoints"]`/`links` и вложенных `Params` (в т.ч. защита от мутации входных мап в `CreateOperation`/`UpdateOperation`).
2. **P2-1 (обязательно к решению в этой итерации):** сделать `UpdateOperation` предсказуемым: либо сохранять `Steps`/`Result` при `nil`, либо явно задокументировать полную замену и привести тест в соответствие; добавить тест на сохранность шагов при обновлении только статуса (или на явное затирание — если выбран вариант 2).
3. **P2-2 (желательно в этой же итерации):** синхронизировать `CreateVM` с IP-пулом (забронировать `vm.IP` из пула) или явно зафиксировать обязательный порядок `AllocateIP → CreateVM` и покрыть тестом.
4. Перезапустить `go test -count=1 ./... && go vet ./... && go test -race ./internal/store/...`; после этого — повторное ревью и APPROVE.

*Реализация не правилась; дополнительных тестов в `reviews/` не добавлял — воспроизведения выше достаточно для junior.*
