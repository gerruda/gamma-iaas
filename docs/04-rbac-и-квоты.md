# 04. RBAC и квоты

## Модель доступа

Пользователь принадлежит одной или нескольким группам (`group_memberships`).
Каждый сервис принадлежит группе (`services.group_id`). Ресурсы и операции
наследуют группу сервиса.

Политика — [`internal/auth/policy.go`](../internal/auth/policy.go):

```go
type Access struct {
    CanViewBasic bool // базовая карточка (доступна всем авторизованным)
    CanViewFull  bool // ресурсы, etcd, поды, логи
    CanManage    bool // управление: etcd, ресурсы, логи, заказ, удаление
}
```

Правило `AccessFor(user, memberships, service)`:

| Кто | Своя группа (сервис её группы) | Чужая группа | Не авторизован |
|---|---|---|---|
| `admin` | view basic + full + manage | view basic + full + manage | 401 |
| участник группы-владельца | view basic + full + manage | **только view basic** | 401 |
| без членства (демо) | — | **только view basic** | 401 |

**Чужая карточка** — это название, описание, статус, ссылки (доки/Grafana),
proto-контракт и имя группы. Без `etcd_prefix`, `repo_url`, ресурсов, подов,
логов, операций.

## Где проверяется

- REST: `withAuthAPI` (401 при отсутствии сессии), `requireManage` (403 на
  управляющие операции), `buildServiceCard`/`buildServiceDetail` урезают данные
  по `Access`.
- Страницы: `withAuthPage` (редирект на `/login`), шаблон для чужих не рендерит
  управляющие секции и показывает баннер «только просмотр».
- gRPC: `grpcAuth` (metadata `x-session-id`/`authorization`), те же флаги
  `can_manage`/`is_own` в `Service`, чужие ресурсы/поды/etcd не отдаются.
- etcd: `GET/PUT/DELETE/watch` — только `CanManage`.
- Логи подов: только `CanViewFull` (свои сервисы; admin — все).
- Операции: список/чтение — свои группы; admin — все.

## Матрица эндпоинтов

| Эндпоинт | Свой | Чужой | admin | Аноним |
|---|---|---|---|---|
| `GET /api/services`, `/api/services/{id}` | 200 (полная) | 200 (базовая) | 200 | 401 |
| `POST /api/services` | 201 (своя группа) | 403 (чужая группа) | 201 | 401 |
| `GET/PUT/DELETE .../etcd` | 200 | 403 | 200 | 401 |
| `GET .../etcd/watch` | SSE | 403 | SSE | 401 |
| `POST .../resources` | 202 (в рамках квоты) | 403 | 202 | 401 |
| `GET /api/pods/{id}/logs` | 200 | 403 | 200 | 401 |
| `GET /api/operations[/{id}]` | свои | 403 | все | 401 |
| `POST /api/ai/chat` | своя группа | 403 | любая | 401 |

## Квоты

- Хранятся в `quotas` (`group_id`, `resource_type`, `limit`).
- Типы: `cpu`, `ram`, `postgres_db`, `kafka_topic`, `redis`, `memcached`.
- Использование считается по фактическим ресурсам группы
  (`CountResourcesByGroup`) для managed-ресурсов; `cpu`/`ram` — информационные
  лимиты (ресурсы-строки для них не создаются, VM CPU/RAM живут в `vms`).
- Проверка в `workflow` шаге `check_quota`: `used + запрошено <= limit`;
  превышение → операция `error` с понятным сообщением, ничего не создаётся.
- API квот на MVP не редактирует лимиты (они заданы seed); расширение — через
  `store.SetQuota`.

## Демо-аккаунты

| Логин | Группа | Роль |
|---|---|---|
| `admin` | — (администратор) | видит/управляет всем |
| `lead-billing` | `team-billing` | owner |
| `dev-billing` | `team-billing` | member |
| `lead-trading` | `team-trading` | owner |
| `dev-trading` | `team-trading` | member |

Пароль у всех — `demo` (демо; хеш sha256). В реальном продукте — SSO/AD и
bcrypt/argon2.

## Примеры (curl)

```bash
# dev-billing — свой сервис: полная карточка
curl -s -b cookie.txt http://localhost:8080/api/services/s-billing-api | jq '.access'

# чужой сервис: только базовая карточка
curl -s -b cookie.txt http://localhost:8080/api/services/s-trading-matching | jq '{access, resources, etcd_prefix}'
# {"access":{"can_view_basic":true,"can_view_full":false,"can_manage":false},"resources":null,...}

# etcd чужого сервиса — 403
curl -s -o /dev/null -w '%{http_code}\n' -b cookie.txt \
  http://localhost:8080/api/services/s-trading-matching/etcd
```
