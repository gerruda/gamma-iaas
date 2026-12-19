# Review A2 — task-6: store fixes (deep-copy, UpdateOperation, CreateVM IP, VM methods)

- **Ревьюер:** judge (повторное ревью после Review A / `reviews/task-1.md`)
- **Объект:** `internal/store/memory.go`, `internal/store/memory_test.go`, `internal/store/seed.go` (task-6); изменения контракта lead-а в `store.go`/`domain.go` — контекст
- **Связанная review-задача:** task-10
- **Дата:** 2026-12-19

## Вердикт: **APPROVE**

P1 (глубокое копирование) и оба P2 (семантика `UpdateOperation`, резервирование IP в `CreateVM`) закрыты; `UpdateVM`/`DeleteVM` и `Operation.Params` реализованы и покрыты тестами. Блокирующих замечаний нет. Ниже — подтверждение по каждому пункту task-6, результаты прогонов и неблокирующие наблюдения (в основном — на что обратить внимание автору workflow task-8).

---

## 1. Команды и результаты

Все команды после `source .tools/env.sh` (Go 1.27.0):

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` | **ok все пакеты** (store 0.288s, server 0.597s, etcdx 0.922s, settings 0.647s, auth 0.181s, `reviews/judge_checks` 0.625s; onboarding/proto-examples — no test files) |
| `go vet ./...` | **чисто** |
| `go test -race -count=1 ./internal/store/...` | **ok** — 2.558s, гонок нет |
| `go test -count=1 -cover ./internal/store/...` | **93.5%** statements (было 92.9%); `UpdateVM`, `DeleteVM`, `CreateVM`, `UpdateOperation`, `deepCopyAny`, `cloneAnyMap`, `poolByIPLocked` — 100%; `reserveIPLocked` 89.7%, `seedAllocationsFromVMs` 88.9% (непокрыты ветки «устаревший индекс»/ошибка Seed) |
| `go test -race -count=1 -v ./reviews/judge_checks/` + `-count=3` | **ok** — 11 тестов (5 Review C + 6 новых Review A2), стабильно |
| `gofmt -l internal/store reviews/judge_checks` | пусто |

**Состав:** правки в `internal/store/memory.go`, `internal/store/memory_test.go`, `internal/store/seed.go`. `store.go` (добавлены `UpdateVM`/`DeleteVM`) и `domain.go` (`Operation.Params`) изменены lead-ом в рамках контракта — junior их не переписывал; реализация соответствует новому контракту (`var _ Store = (*Memory)(nil)` + сборка).

---

## 2. Закрытие P1 — глубокое копирование (✅)

**Что сделано:**
- `deepCopyAny` (memory.go:92-121) рекурсивно копирует `map[string]any`, `[]any`, `[]string`, `map[string]string`, `[]map[string]any`, `[]int`, `[]float64`, `[]bool`; `cloneAnyMap` (memory.go:124-133) — глубокая копия `map[string]any` (nil → nil, пустая non-nil → пустая non-nil).
- `cloneResource` (memory.go:135-138) клонирует `Params`; `cloneOperation` (memory.go:140-145) клонирует `Steps`, `Params`, `Result`.
- Копирование применяется и на входе, и на выходе: `CreateOperation` (`stored := cloneOperation(op)`, memory.go:621), `UpdateOperation` (memory.go:689), `CreateResource`/`UpdateService`/`Get*`/`List*`, `newMemoryFromSeed` (`cloneService`/`cloneResource`/`cloneOperation`, memory.go:1222, 1241, 1287), `seedAllocationsFromVMs`.
- `deepCopyAny` для `map[string]any` рекурсивно обходит вложенность любой глубины (`anys` → `map[string]any` → `[]any` и т.д.).

**Проверено (тесты junior + независимые проверки judge):**
- `TestCloneAnyMapDeep` (memory_test.go:1374-1404): мутации копии на всех уровнях не меняют исходник; покрыты все поддерживаемые типы.
- `TestSeedDeepCopy` (memory_test.go:1714-1815): на `SeedDemo` — мутация `op.Result["endpoints"]`, `op.Result["links"]`, `address`, `message` через `GetOperation`, `GetOperationByIdempotencyKey`, `ListOperationsByService/Group/Status` не меняет хранилище.
- `TestMemoryQuotasAndResources` (memory_test.go:236-283): вложенные `Params` (`tags []string`, `limits map[string]any{conns []any}`, `labels map[string]string`) — вход и выход изолированы.
- `TestMemoryOperations` (memory_test.go:353-460): `Params`/`Result`/`Steps` на входе `CreateOperation` и на выходе `GetOperation`; частичное обновление сохраняет `Params` как копию.
- `reviews/judge_checks/review_a2_test.go` — `TestStoreDeepCopyClosure`: `endpoints`/`links`/`address`/`message`, `GetOperationByIdempotencyKey`, все три `ListOperations*`, входные `Params`/`Result` в `CreateOperation`, входные/выходные `Resource.Params` — всё изолировано. **PASS.**

**Остаточное наблюдение (не блокирует, см. §5 R1):** `deepCopyAny` — это allowlist типов; экзотические мутабельные типы (`map[string]int`, `[]int64`, `[]map[string]string`, `map[string][]string` и т.п.) в `default` возвращаются по ссылке. В рамках task-6 требовались `map[string]any, []any, []string, map[string]string (и другие разумные типы)` — покрыто даже больше; реальные данные (`Params`/`Result` из JSON, `[]string`, вложенные `map[string]any`/`[]any`) покрыты. Просто зафиксировано на будущее.

---

## 3. Закрытие P2 — `UpdateOperation` и IP-пул в `CreateVM` (✅)

### P2-1. `UpdateOperation` — предсказуемая частичная семантика (✅)

**Где:** memory.go:629-691 (док: 629-638; логика: 646-688).
- `nil` `Steps`/`Result`/`Params` → сохраняются прежние (`prev.Steps`/`prev.Result`/`prev.Params`, memory.go:648-656); не-nil (в т.ч. пустые) — заменяют (пустой не-nil `Result`/`Steps` очищает поле).
- `Error` заменяется всегда: пустая строка очищает ошибку (удобно для retry) — memory.go:633, 689.
- Пустые `IdempotencyKey`, `GroupID`, `ServiceID`, `Type`, `Status`, `CreatedAt` сохраняются; пустой `UpdatedAt` → now (memory.go:657-677).
- Конфликт ключа проверяется **до** любых мутаций `m.opKeys`/`m.operations` (memory.go:678-688) — состояние не меняется.
- Смена ключа на свободный освобождает старый; на занятый — `ErrConflict`; неизвестная операция — `ErrNotFound`.

**Тесты:** `TestUpdateOperationPartialSemantics` (memory_test.go:1408-1527) — статус-only сохраняет `Steps`/`Result`/`Params`, очищает `Error`; установка/замена `Error`; не-nil пустой `Result` очищает; замена `Steps`; замена `Params` с проверкой глубокой копии; сохранение при nil. Плюс обновлённый `TestMemoryOperations` (memory_test.go:510-535). Judge `TestUpdateOperationSemantics`: те же сценарии + откат при конфликте ключа (состояние не меняется), `ErrNotFound`. **PASS.**

### P2-2. `CreateVM` и IP-пул (✅)

**Где:** `reserveIPLocked` (memory.go:922-976), `poolByIPLocked` (memory.go:978-993), `CreateVM` (memory.go:995-1021); `seedAllocationsFromVMs` переведён на ту же логику (memory.go:1332-1350).

Семантика соответствует task-6 п.3:
- `vm.IP` пуст/невалиден → без аллокации;
- аллокация с таким IP уже есть → ok только при совпадении `(serviceID, operationID)`, иначе `ErrConflict` (memory.go:939-947);
- аллокации нет, IP входит в пул → создаётся аллокация, привязанная к `(serviceID, operationID)` (memory.go:962-974); если для этой пары уже есть **другая** аллокация (AllocateIP ранее выдал иной IP) → `ErrConflict` (memory.go:952-958);
- IP вне пулов → разрешён без аллокации (memory.go:948-951);
- createVM при конфликте не сохраняет VM (аллокация создаётся только после всех проверок; при ошибке `m.vms` не меняется; при успешном reserve VM добавляется) — memory.go:1016-1019;
- `AllocateIP → CreateVM` идемпотентен: аллокация переиспользуется, дубля нет; `AllocateIP` после `CreateVM` не выдаёт занятый IP.

**Тесты:** `TestCreateVMReservesIP` (memory_test.go:1530-1678) — 8 сценариев (CreateVM без AllocateIP, идемпотентность с AllocateIP, следующий свободный, повтор с той же парой, чужой IP → ErrConflict без сохранения VM, свободный IP, внешний/пустой IP, AllocateIP→CreateVM, конфликт «другой IP для той же операции», исчерпание /30). `TestSeedDeepCopy`/`TestSeedDemo` — аллокации seed по-прежнему `.1–.4`, следующий `AllocateIP` = `.5`. Judge: `TestCreateVMReservesIPTight` (все ветки) + `TestCreateVMConcurrentIPReservation` (12 горутин, один IP, разные сервисы → ровно 1 успех, 11 `ErrConflict`, 1 аллокация, 1 VM; под `-race`). **PASS.**

---

## 4. `UpdateVM`/`DeleteVM`, `Operation.Params`, `Seed` (✅)

- `UpdateVM` (memory.go:1023-1042): замена по ID; пустой `CreatedAt` сохраняется из прежней версии; `ErrNotFound` для отсутствующей/удалённой VM. Тесты memory_test.go:740-757, 768-770.
- `DeleteVM` (memory.go:1044-1054): удаление по ID; повторное → `ErrNotFound`; IP не освобождает (документировано: освобождение — `ReleaseIPsByService`). Тесты memory_test.go:758-767; judge `TestVMUpdateDeleteSemantics` (DeleteVM → аллокация остаётся; `ReleaseIPsByService` → `.1` снова свободен и выдаётся `AllocateIP`). **PASS.**
- `Operation.Params` (`domain.go`): создаётся/читается/клонируется во всех операциях (`CloneOperation`, `newMemoryFromSeed`), в `UpdateOperation` — nil сохраняет прежний (memory.go:654-656); тесты memory_test.go:353-460, 1408-1527; judge `TestUpdateOperationSemantics`/`TestStoreDeepCopyClosure`. **PASS.**
- `Seed`: дубль IP у seeded-VM (в пуле) → `ErrConflict` с обёрткой (`seed: vm <id>: ...`), состояние не меняется (memory.go:1245-1255, 1325-1328, 1335-1349); проверено judge `TestSeedDuplicateVMIPAtomicAndAllocations` (старая группа сохранилась, новые пулы не добавились) и junior `TestMemorySeedReplacesState`. `AllocateIP` после `SeedDemo` = `10.10.0.5` — подтверждено. **PASS.**

---

## 5. Неблокирующие наблюдения / риски для следующих задач

- **R1. Allowlist в `deepCopyAny` (memory.go:92-121).** Копируются JSON-подобные и частые Go-типы; прочие мутабельные типы (`map[string]int`, `[]int64`, `[]map[string]string`, `map[string][]string`, структуры с map/slice и т.п.) возвращаются по ссылке (проверено одноразовым зондом: мутация возвращённой `Params["mInt"]` меняет хранилище). Комментарий в memory.go:89-91 это признаёт («неизвестные типы тоже … пока это значения-иммутабельные»). Для текущих путей (`Params`/`Result` из JSON, `[]string`, `map[string]any`, `[]any`) всё безопасно; в task-8 Params — `{"request": string(JSON)}`, Result — строки/`[]string` → покрыто. Если когда-нибудь в `Params`/`Result` положат `map[string]int`/`[]int64` — стоит расширить switch/сделать reflect-копию. Не блокирует.
- **R2. `CreateVM` допускает вторую VM с тем же IP для той же пары `(serviceID, operationID)`** (memory_test.go:1592-1598 — сделано намеренно как retry-идемпотентность; аллокация одна). Т.е. два разных VM-ID могут делить IP, если это одна операция. Для workflow это ок, пока он переиспользует VM по `operationID` (task-8: «если VM с этим operationID уже есть — переиспользовать»); важно не вызывать `CreateVM` повторно для той же операции с новым VM-ID (иначе появятся две VM-записи на один IP).
- **R3. Пустая пара `(serviceID, operationID)`:** `CreateVM` с `OperationID == ""` и повторным тем же IP для того же сервиса считается «той же парой» (second VM allowed, allocation keys не индексируются при пустом operationID — memory.go:972-974). Edge-кейс; workflow всегда задаёт `operationID`. Аналогично `AllocateIP` с пустыми id (идемпотентность по ключу `\x00`). Не блокирует.
- **R4. `UpdateVM` — полная замена и не валидирует IP/пул** (документировано memory.go:1026-1029: «предполагается смена статуса/метаданных, а не адреса»). Следствия для автора workflow (task-8): (а) обновлять VM только полным объектом (`ListVMsByService` → изменить поле → `UpdateVM`), иначе `UpdateVM(VM{ID, Status})` затрёт `IP`/`ServiceID`/`Provider`; (б) не менять IP через `UpdateVM` — иначе пул разъедется (проверено зондом: `UpdateVM` на занятый IP проходит без ошибки). Если workflow потребует смены IP/частичного апдейта — это отдельное изменение контракта.
- **R5. `DeleteVM` намеренно не освобождает IP**; компенсация должна вызывать и `DeleteVM`, и `ReleaseIPsByService` (как и записано в task-8). Проверено, что после `ReleaseIPsByService` адрес снова выдаётся.
- **R6. `UpdateOperation` не даёт «очистить» `Steps`/`Params` через nil** (nil = не менять; очистка — только пустым не-nil слайсом/мапой для `Steps`/`Result`; для `Params` очистка возможна только пустой non-nil map). Это задокументировано (memory.go:629-636); для retry это удобно. Просто помнить при написании workflow.
- **R7. Косметика тестов:** `_ = vm1` (memory_test.go:1677), `itoaTest` через `rune` (1706-1711) — на корректность не влияет.

## 6. Чек-лист task-6 — статус

| Пункт task-6 | Статус |
|---|---|
| 1) P1: рекурсивный deep-copy (`map[string]any`, `[]any`, `[]string`, `map[string]string`, …), применён в cloneOperation/cloneResource и на входе/выходе | ✅ |
| 1) Тест: мутация `Result["endpoints"]`/`links`, вложенных `Resource.Params`, входных map в Create/UpdateOperation | ✅ (memory_test.go:1374, 1408, 1714; judge review_a2_test.go) |
| 2) P2: `UpdateOperation` — nil Steps/Result/Params сохраняют; не-nil заменяют; Error всегда; Status/identity сохраняются; UpdatedAt → now | ✅ |
| 2) Тест частичного обновления: статус-only сохраняет шаги/Result | ✅ (memory_test.go:1408-1527) |
| 3) P2: `CreateVM` — конфликт чужого IP, резервирование из пула, внешний IP без аллокации, идемпотентность с AllocateIP | ✅ |
| 4) `UpdateVM`/`DeleteVM` + тесты (ErrNotFound, CreatedAt, повторное удаление); `Params` клонируется | ✅ |
| 5) `go test ./...`, `go vet ./...`, `go test -race ./internal/store/...` | ✅ |

**Итог: APPROVE.** Задача task-6 принимается; замечания R1–R7 не блокируют. Рекомендации R2–R5 стоит учесть автору workflow (task-8) при использовании `CreateVM`/`UpdateVM`/`DeleteVM`/`UpdateOperation`.
