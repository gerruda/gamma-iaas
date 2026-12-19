#!/usr/bin/env bash
# Дымовой прогон демо-портала Gamma-IaaS (проверка основных сценариев через REST).
#
# Использование:
#   BASE=http://127.0.0.1:8080 ./scripts/smoke.sh
# Требуется: curl, python3. Портал должен быть запущен (go run ./cmd/portal).
set -euo pipefail

BASE="${BASE:-http://127.0.0.1:8080}"
COOKIE="$(mktemp)"
trap 'rm -f "$COOKIE"' EXIT

step() { printf '\n== %s ==\n' "$1"; }

step "healthz"
curl -fsS "$BASE/healthz"; echo

step "login dev-billing"
curl -fsS -c "$COOKIE" -H 'Content-Type: application/json' \
  -d '{"login":"dev-billing","password":"demo"}' "$BASE/api/login" >/dev/null
echo ok

step "catalog (own/foreign)"
curl -fsS -b "$COOKIE" "$BASE/api/services" | python3 -c '
import json, sys
for s in json.load(sys.stdin)["services"]:
    print(s["id"], "own=" + str(s["is_own"]), "manage=" + str(s["access"]["can_manage"]))
'

step "etcd: PUT log.level=debug, GET"
curl -fsS -b "$COOKIE" -X PUT -H 'Content-Type: application/json' \
  -d '{"value":"debug"}' "$BASE/api/services/s-billing-api/etcd/log.level"; echo
curl -fsS -b "$COOKIE" "$BASE/api/services/s-billing-api/etcd" | python3 -c '
import json, sys
for x in json.load(sys.stdin)["settings"]:
    if x["key"] == "log.level":
        print("log.level =", x["value"], "(source:", x["source"] + ")")
'

step "etcd: invalid value must be rejected (400)"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$COOKIE" -X PUT \
  -H 'Content-Type: application/json' -d '{"value":"verbose"}' \
  "$BASE/api/services/s-billing-api/etcd/log.level")
echo "HTTP $code"

step "foreign etcd must be 403"
code=$(curl -s -o /dev/null -w '%{http_code}' -b "$COOKIE" \
  "$BASE/api/services/s-trading-matching/etcd")
echo "HTTP $code"

step "AI: create service with postgres"
curl -fsS -m 40 -b "$COOKIE" -H 'Content-Type: application/json' \
  -d '{"group_id":"g-billing","message":"нужен новый сервис с постгресом"}' \
  "$BASE/api/ai/chat" | python3 -c '
import json, sys
d = json.load(sys.stdin)
print("action:", d.get("action"))
print(d.get("reply", "").splitlines()[0])
op = d.get("operation") or {}
print("operation:", op.get("id"), op.get("status"), "service:", op.get("service_id"))
'

step "operations (dev-billing)"
curl -fsS -b "$COOKIE" "$BASE/api/operations" | python3 -c '
import json, sys
for o in json.load(sys.stdin)["operations"][:5]:
    print(o["id"], o["type"], o["status"])
'

step "metrics"
curl -fsS "$BASE/metrics" | grep -E '^gamma_(operations|http_requests_total)' | head -5 || true

echo
echo "SMOKE OK"
