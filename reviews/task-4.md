# Review C — task-4: etcdx (typed config store) + settings (validation)

- **Ревьюер:** judge (независимое ревью)
- **Объект:** `internal/etcdx/` (`etcdx.go`, `memory.go`, `memory_test.go`), `internal/settings/` (`settings.go`, `settings_test.go`) — задача task-4
- **Связанная review-задача:** task-5
- **Дата:** 2026-12-19

## Вердикт: **APPROVE**

Обе части сделаны аккуратно и соответствуют контрактам: `ConfigStore`/`Memory` ведут себя ровно так, как описано в `internal/etcdx/etcdx.go` (включая семантику Watch/Close/отменённого ctx), `settings` покрывает все 7 типов с заявленными правилами. Блокирующих замечаний нет. Найдены только неблокирующие наблюдения (см. §5) и одно внешнее замечание по `go test ./...`, которое к моменту завершения ревью уже устранено lead-ом (см. §1).

---

## 1. Команды и результаты

Все команды запускались после `source .tools/env.sh` (Go 1.27.0).

| Команда | Результат |
|---|---|
| `go test -count=1 ./...` (финальный прогон) | **ok все пакеты**: `internal/etcdx` 0.575s, `internal/settings` 0.411s, `internal/store` 0.387s, `internal/server` 0.484s, `internal/auth` 0.058s, `reviews/judge_checks` 0.446s; остальные — no test files |
| `go vet ./...` | **чисто** (exit 0) |
| `go test -race -count=1 ./internal/etcdx/... ./internal/settings/...` | **ok** — etcdx 1.562s, settings 1.137s; гонок нет |
| `go test -race -count=1 ./reviews/judge_checks/` | **ok** — 1.330s; повтор `-race -count=3` — ok (стабильно) |
| `go test -cover ./internal/etcdx/...` | **100.0%** statements |
| `go test -cover ./internal/settings/...` | **92.5%** statements; непокрыты только защитные ветки (`keyName` при пустом `Key` — settings.go:33-38; недостижимые `return` после `Validate` в `Normalize` — settings.go:118, 124, 130, 136) |
| `gofmt -l internal/etcdx internal/settings reviews/judge_checks` | пусто |

**Ход ревью (прозрачно):** в начале ревью `go test ./...` падал в `internal/server` (`views.go:14` импортировал `gamma-iaas/protoexamples`, а пакет лежит в каталоге `proto-examples`) — это была незавершённая задача B (task-2, lead), к task-4 отношения не имеет. Пока шло ревью, lead поправил импорт на `gamma-iaas/proto-examples`; финальный `go test ./...` и `go vet ./...` зелёные. Пакеты task-4 были зелёными на всём протяжении ревью (проверялись и точечно: `go test ./internal/etcdx/... ./internal/settings/...`).

**Состав задачи:** изменены только `internal/etcdx/*` и `internal/settings/*`; `store.go`, `domain.go`, `auth/*` не трогались. Контракт `ConfigStore` и типы `Event`/`EventType`/`ErrNotFound`/`ErrClosed` — в `internal/etcdx/etcdx.go`; реализация `Memory` — в `memory.go`. Дополнительно judge добавил `reviews/judge_checks/review_c_test.go` (см. §4) — вне scope реализации, только проверки.

---

## 2. etcdx — что проверено и подтверждено

**Контракт `ConfigStore`** (`etcdx.go:39-56`)
- `Get/Set/Delete/List/Watch/Close` — сигнатуры совпадают с task-4; `var _ ConfigStore = (*Memory)(nil)` (memory.go:30), `NewMemory() ConfigStore` (memory.go:33-38).
- `ErrNotFound` (etcdx.go:16, memory.go:52, 84) и `ErrClosed` (etcdx.go:18, memory.go:47-49, 64-66, 80-82, 99-101, 122-124) — обёрнуты/возвращаются напрямую, `errors.Is` работает.
- `Event{Key, Value, Type}`; `put` при Set (включая перезапись и пустое значение), `delete` с пустым `Value` (memory.go:68, 87; тесты memory_test.go:193-242).
- `List`: копия map (мутация результата не влияет на store), пустой prefix — все ключи, нет совпадений — пустая non-nil map, обычный `strings.HasPrefix` (memory.go:93-109; тесты memory_test.go:98-160, включая ловушку `/config` vs `/configx`).
- `Delete` несуществующего ключа → `ErrNotFound` и **без** события delete (memory.go:83-85; тест 84-95).

**Watch / Close / отменённый ctx — главное, что просил проверить lead**
- `Watch(ctx, prefix)` (memory.go:116-148): подписка регистрируется под `m.mu`; события фильтруются по `strings.HasPrefix(ev.Key, sub.prefix)`; буфер `watchBufferSize = 64` (memory.go:12); горутина-наблюдатель ждёт `<-ctx.Done()` **или** `<-sub.done` и под `m.mu` удаляет подписку и закрывает канал.
- **Закрытие канала при отмене ctx:** да (memory.go:134-146; тест memory_test.go:296-321). Буферизованные события дочитываются до закрытия — это нормально и тестами учтено (`expectClosedDraining`).
- **Закрытие канала при Close:** да (memory.go:152-168; тесты memory_test.go:323-360, 521-537). `sub.done` закрывается в `Close`, горутина выходит даже при `context.Background()`.
- **Несколько подписчиков:** каждый со своим каналом/буфером; широкий и узкий префиксы, чужой префикс событий не получает (memory_test.go:244-294).
- **Неблокирующая рассылка:** `broadcastLocked` — `select { case sub.ch <- ev: default: }` (memory.go:173-183), вызов под write-lock вместе с изменением данных, поэтому порядок событий совпадает с порядком записей; медленный подписчик не блокирует `Set/Delete` (тест memory_test.go:362-404: 500 записей при нечитающем подписчике, буфер ровно 64, записи не потеряны).
- **Безопасность закрытия канала:** и `Close`, и горутина-наблюдатель удаляют подписку из `m.subs` и закрывают канал под `m.mu`; `broadcastLocked` тоже под `m.mu` — отправки в закрытый канал невозможны. `sub.closed` читается/пишется только под `m.mu`. Подтверждено `-race` и стресс-проверками judge (§4).
- **Отменённый ctx:** `Get/Set/Delete/List/Watch` в начале проверяют `ctx.Err()` (memory.go:42, 59, 75, 94, 117) и возвращают `context.Canceled`/`context.DeadlineExceeded`, не меняя данные (тест memory_test.go:162-191; judge дополнительно проверил `DeadlineExceeded` — §4).
- **После Close:** `Get/Set/Delete/List/Watch` → `ErrClosed` (memory.go:47, 64, 80, 99, 122; тест memory_test.go:344-359); повторный `Close` → `nil` (memory.go:155-157; тест 339-342).
- **Потокобезопасность:** `sync.RWMutex`; `Get/List` — RLock, `Set/Delete/Watch/Close` — Lock. Тесты memory_test.go:436-494 (8 писателей × 40 ключей + 4 читателя List + активный watcher) и 496-519 (отмена watch во время записей, 20 раундов) — под `-race` чисто.

**Покрытие тестами etcdx:** 100% statements. Тесты покрывают CRUD, prefix-List, Watch put/delete, отмену ctx, Close, нескольких подписчиков, медленного подписчика, порядок событий, конкурентный доступ, гонку cancel/Close с записями.

---

## 3. settings — что проверено и подтверждено

**Контракт** (task-4): `Validate`, `Normalize`, `Defaults`, `ValidateAll` — все на месте, сигнатуры совпадают (settings.go:56, 110, 145, 160). Ошибки: `ErrInvalid`, `ErrUnknownType` (settings.go:21-26), оборачиваются через `%w`, текст содержит ключ настройки (тест settings_test.go:189-202).

**Валидация 7 типов** (settings.go:56-100) — сверено с правилами task-4:
- `string` — непустая строка, пробелы не обрезаются; решение «непустая» явно задокументировано (settings.go:43) и покрыто тестами (settings_test.go:22-27: `"  spaced  "` валиден, `""` — нет).
- `int` — `strconv.Atoi`: `"+5"`, `"007"`, `"-0"` валидны и нормализуются в `"5"`, `"7"`, `"0"`; `"1_000"`, `"1.5"`, пробелы, переполнение — отклоняются (settings_test.go:29-42).
- `float` — `strconv.ParseFloat(…, 64)`; `NaN`/`±Inf`/`Infinity` отклоняются (settings.go:68-76; тест 44-61).
- `bool` — строго `"true"`/`"false"`, всё остальное (включая `TRUE`, `1`, пробелы) — ошибка; задокументировано (settings.go:46) и покрыто (тест 63-73).
- `json` — `json.Valid`; отклоняются висячие запятые, одинарные кавычки, мусор после значения; `Normalize` — `json.Compact` (settings.go:82-86, 133-138; тест 75-89).
- `duration` — `time.ParseDuration`; `"30s"`, `"1m30s"`, `"90s"→"1m30s"`, `"0"→"0s"`, отрицательные; `"30"`, `"5d"`, пробелы — ошибка (settings.go:87-91; тест 91-107).
- `size` — ровно `^\d+(Ki|Mi|Gi|Ti|K|M|G|T|B)?$` (settings.go:30), единицы не интерпретируются; покрыты все суффиксы, `"128mb"`, `"128MB"`, `"128MiB"`, `"1.5Gi"`, `"-1Gi"`, пробелы — отклоняются (тест 109-134).
- Неизвестный/пустой тип → `ErrUnknownType` (settings.go:97-99; тест settings_test.go:177-187).

**Normalize** (settings.go:110-142) — после успешного `Validate`: int → `Itoa` (`+5→5`, `007→7`, `-0→0`), float → `FormatFloat('g', -1, 64)` (`1e3→1000`, `25.50→25.5`), duration → `Duration.String()` (`90s→1m30s`, `0→0s`, `1h→1h0m0s`), json → компактная запись, string/bool/size — без изменений. При ошибке — `""` + ошибка. В табличном тесте для каждого валидного кейса проверяется и нормализация, и повторная валидность нормализованного значения, и идемпотентность (settings_test.go:137-174, 152-155).

**Defaults** (settings.go:145-151) — новая map на каждый вызов, не разделяется между вызовами, `Defaults(nil)`/`Defaults(empty)` — пустая non-nil map (тест settings_test.go:204-233).

**ValidateAll** (settings.go:160-181) — значения известных ключей проверяются в порядке схемы; отсутствующие ключи допустимы (действуют Defaults); неизвестные ключи отклоняются `ErrInvalid`; ошибка детерминирована (первый невалидный по схеме, неизвестные — лексикографически) (тест settings_test.go:235-343: nil/empty, defaults valid, partial, all valid, invalid каждого типа с упоминанием ключа, unknown key, schema with unknown type).

**Согласовано с lead:** `SettingSchema.Validation` (`oneof:…`, `range:…`, `min:…`) пока **не** интерпретируется — это отдельная задача; в коде явно задокументировано (settings.go:52-53), тестами не заявлено. Не считаю замечанием.

**Покрытие тестами settings:** 92.5%; непокрыты только защитные ветки (см. §1), значимые пути покрыты.

---

## 4. Дополнительные проверки judge (`reviews/judge_checks/review_c_test.go`)

Добавлены 5 тестов (вне scope реализации, только в `reviews/`), все зелёные под `-race`, в т.ч. `-count=3`:

| Тест | Что проверяет | Результат |
|---|---|---|
| `TestEtcdxCloseCancelRace` (review_c_test.go:55) | 40 раундов: одновременные 4×`Close`, `cancel()` watch-ctx и 30×`Set` — нет паники/send-on-closed, канал закрывается, `Set` возвращает только `nil`/`ErrClosed` | PASS |
| `TestEtcdxConcurrentCloseIsSafe` (review_c_test.go:92) | 8 параллельных `Close` идемпотентны; все 10 watch-каналов закрыты; после Close `Set`/`Watch` → `ErrClosed` | PASS |
| `TestEtcdxExpiredDeadlineContext` (review_c_test.go:134) | ctx с истёкшим deadline: `Get/Set/Delete/List/Watch` → `context.DeadlineExceeded`, данные не меняются | PASS |
| `TestEtcdxWatchGoroutinesExit` (review_c_test.go:165) | после cancel 40 watch-горутин завершаются (без Close); после Close завершается watch с `context.Background()` — утечки горутин нет | PASS |
| `TestSeedSchemasValidateWithSettings` (review_c_test.go:214) | все `SettingsSchema` из `SeedDemo`: `Defaults` + `ValidateAll` проходят; каждый default валиден и идемпотентно нормализуется; неизвестный ключ → `ErrInvalid`; NUL-мусор отклоняется для всех типов кроме string; в seed присутствуют все 7 типов | PASS |

Интеграционная проверка `SeedDemo ↔ settings` важна: она подтверждает, что демо-схемы из task-1 и валидатор из task-4 согласованы (все дефолты 4 сервисов проходят `ValidateAll`).

---

## 5. Неблокирующие наблюдения (на APPROVE не влияют)

- **N1. `ValidateAll` не проверяет типы ключей схемы, отсутствующих в `values`.** Если в схеме опечатка в `Type` (например, `"blob"`), а значение ключа не передано, `ValidateAll` вернёт `nil`; ошибка `ErrUnknownType` всплывёт только при попытке задать ключ (`settings.go:160-169`; тест settings_test.go:337-342 как раз передаёт значение). Аналогично `Defaults`/`Normalize` не валидируют саму схему. Для seed-схем всё валидно (проверено §4). Если хотите ловить битые схемы заранее — можно просить у `ValidateAll` проверять `Type` всех ключей схемы независимо от `values`; не обязательно.
- **N2. `keyName` при пустом `Key`** возвращает «настройка» без имени (settings.go:33-38) — ветка не покрыта тестом; в реальных схемах `Key` всегда заполнен. Косметика.
- **N3. Политика drop в Watch:** при переполнении буфера отбрасываются **новые** события (старые в буфере остаются), memory.go:170-182; задокументировано в memory.go:9-12, 111-115. Потребителю, которому важна актуальность после отставания, следует перечитать состояние через `List` (в etcd watch-модели это штатный resync). Также после отмены ctx уже буферизованные события могут быть доставлены до закрытия канала — потребитель должен дочитывать канал до `!ok` (так и делают тесты). Контракт это не нарушает.
- **N4. `string`-настройки не допускают пустую строку** (settings.go:43, 59-62) — осознанное задокументированное решение в рамках свободы, которую давал task-4. Стоит помнить на будущее: если в UI/etcd понадобится легальное пустое строковое значение, `Validate` его отклонит; для текущих seed-схем таких дефолтов нет.
- **N5. `float` принимает всё, что принимает `strconv.ParseFloat`** (экспонента, `+`/`-`, hex-float-литералы Go), нормализуя к десятичной записи. Это ровно правило task-4 «float — ParseFloat»; отмечаю лишь как факт для UI-подсказок.
- **N6. Реального etcd-клиента пока нет** — memory-реализация; по task-4 это сознательно (отдельная задача). После появления реального клиента стоит прогнать те же контрактные проверки на нём (особенно Watch/Close/ctx и ErrNotFound на Delete).

## 6. Чек-лист task-4 — статус

| Требование | Статус |
|---|---|
| `ConfigStore` + `Event` + `ErrNotFound`/`ErrClosed`, `NewMemory()` | ✅ |
| `Memory`: потокобезопасность, List по prefix, Watch put/delete | ✅ (100% покрытие, `-race` чисто) |
| Watch: закрытие канала при cancel ctx и Close; несколько подписчиков; неблокирующая рассылка | ✅ (тесты + независимые stress-тесты judge) |
| Отменённый ctx → ошибка контекста у всех методов | ✅ (Canceled и DeadlineExceeded) |
| `Validate`/`Normalize`/`Defaults`/`ValidateAll`, 7 типов, bool строго, size-regex, string решён/задокументирован, неизвестный тип — ошибка | ✅ |
| Тесты: валидные/невалидные значения каждого типа, Defaults, ValidateAll | ✅ (92.5%; непокрыты защитные ветки) |
| `go test ./...`, `go vet ./...` | ✅ (финальный прогон зелёный; транзиентная поломка `internal/server` от task-2 устранена lead-ом в ходе ревью) |

**Итог: APPROVE.** Задача принимается; замечаний, требующих возврата junior-у, нет. Наблюдения N1–N6 — на усмотрение lead-а/следующих задач.
