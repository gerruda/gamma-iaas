# Мониторинг стенда на VPS (Prometheus + Grafana)

На VPS уже развёрнут общий мониторинг ботов: `/root/monitoring` (Docker,
`network_mode: host`), Prometheus на `127.0.0.1:9091`, Grafana на
`127.0.0.1:3000`. Снаружи — только через SSH-туннель.

Портал отдаёт `/metrics` на `127.0.0.1:8080` (тот же процесс, что и HTTP).
Prometheus уже скрейпил `127.0.0.1:8080` по старому таргету `volna` (бот `volna`
не запущен, порт 8080 занял портал), поэтому метрики портала сначала попадали
под лейблом `bot="volna"`. Исправление:

1. **Таргет Prometheus** — положить [`gamma-iaas-target.yml`](gamma-iaas-target.yml)
   как `/root/monitoring/prometheus/targets/gamma-iaas.yml`; старый
   `volna.yml` переназначить/отключить (`mv volna.yml volna.yml.disabled`).
   `file_sd` подхватывает изменения за 30 s, рестарт Prometheus не нужен.
   Метки таргета: `bot="gamma-iaas"`, `project="gamma-iaas"`, `env="demo"`.
2. **Дашборд Grafana** — положить [`gamma-iaas.json`](gamma-iaas.json) как
   `/root/monitoring/grafana/dashboards/gamma-iaas.json`. Provisioning
   подхватывает за 30 s; дашборд «Gamma-IaaS — demo» появится в папке `bots`.

## Доступ (SSH-туннель)

```bash
ssh -N -L 3000:127.0.0.1:3000 -L 9091:127.0.0.1:9091 vps
# Grafana:    http://127.0.0.1:3000   (admin / пароль из /root/monitoring/.env)
# Prometheus: http://127.0.0.1:9091/targets
# Дашборд:    http://127.0.0.1:3000/d/gamma-iaas
```

## Панели дашборда

| Панель | Что показывает | PromQL (метки `job="bots",bot="gamma-iaas"` опущены) |
|---|---|---|
| Portal UP | скрейп портала идёт (1/0) | `max(up{...})` |
| HTTP-запросов за 24ч (без `/metrics`) | сколько всего было запросов (без служебного скрейпа) | `sum(increase(gamma_http_requests_total{route!="/metrics"}[24h]))` |
| AI-чатов за 24ч | использование ИИ-помощника | `sum(increase(gamma_http_requests_total{route="/api/ai/chat"}[24h]))` |
| Операций провижининга (сейчас) | число операций в памяти store | `sum(gamma_operations)` |
| Запросы по маршрутам (rate 5m) | какие страницы/API используют | `sum by (route) (rate(gamma_http_requests_total{route!="/metrics"}[5m]))` |
| Запросы по кодам ответа (rate 5m) | 2xx/4xx/5xx | `sum by (code) (rate(gamma_http_requests_total{route!="/metrics"}[5m]))` |
| Латентность p95 по маршрутам | p95 длительности запросов | `histogram_quantile(0.95, sum by (le,route) (rate(gamma_http_request_duration_seconds_bucket{route!="/metrics"}[5m])))` |
| Операции провижининга (сейчас) | операции по типу и статусу | `sum by (type,status) (gamma_operations)` |
| Активность за час | входы, AI-чаты, каталог, карточки сервисов | `sum(increase(gamma_http_requests_total{route="..."}[1h]))` |

## Метрики портала (`/metrics`)

- `gamma_http_requests_total{method,code,route}` — счётчик HTTP-запросов;
  `route` — нормализованный маршрут: `/`, `/login`, `/static/*`,
  `/services/{id}`, `/api/services/{id}`, `/api/services/{id}/etcd`,
  `/api/services/{id}/etcd/{key}`, `/api/services/{id}/etcd/watch`,
  `/api/services/{id}/resources`, `/api/resources/{id}`, `/api/pods/{id}/logs`,
  `/api/operations`, `/api/operations/{id}`, `/api/operations/{id}/retry`,
  `/api/ai/chat`, `/api/login`, …; неизвестные пути (сканеры) → `other`.
- `gamma_http_request_duration_seconds{method,route}` — гистограмма длительности.
- `gamma_operations{type,status}` — операции провижининга на момент scrape
  (память store; демо-режим, сбрасывается при рестарте портала).
- Служебный `GET /metrics` (скрейп Prometheus каждые 15 s) попадает в
  `route="/metrics"` — на дашборде исключён фильтром `route!="/metrics"`.

## Ограничения

- Метрики — агрегаты без имён пользователей/клиентских IP; кто именно заходил и
  с каким URL — смотри **access-log** портала в
  `/var/log/gamma-iaas/portal.log` (`grep "access " ...`, формат и примеры — в
  `docs/08`; journald на VPS runtime, поэтому логи пишутся в файл с ротацией
  `deploy/logrotate/gamma-iaas`). Метрики остаются агрегатными (по маршрутам).
- Демо-режим `memory`: `gamma_operations` и счётчики HTTP сбрасываются при
  рестарте портала; Prometheus-история (14 дней) сохраняет графики, учитывая
  сбросы через `increase()`/`rate()`.
- Grafana-пароль и доступ — из `/root/monitoring/.env`; в репозиторий не
  коммитить. Туннель: `ssh -N -L 3000:127.0.0.1:3000 vps`.
- На рабочем стенде дашборд/таргет также добавлены в Termux-мониторинг на
  телефоне (`~/monitoring/prometheus/targets.local/gamma-iaas.yml` с публичным
  адресом портала и `~/monitoring/grafana/dashboards/gamma-iaas.json`).
