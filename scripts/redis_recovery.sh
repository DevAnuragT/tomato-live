#!/bin/sh
# Run only against this project's local, isolated Compose stack.
set -eu
base=http://localhost:58080
export PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test
trap 'docker compose up -d --wait redis' EXIT
docker compose stop redis
curl -fsS "$base/readyz" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["ready"] and not d["redis"]'
python3 scripts/smoke.py --base-url "$base" --lat 18.81
rider=$(docker compose exec -T db psql -U postgres -d tomato -Atc "select id from actors where role='rider' and lat=18.81 order by created_at desc limit 1")
test -n "$rider"
docker compose up -d --wait redis
trap - EXIT
for i in $(seq 1 25); do
    if [ -n "$(docker compose exec -T redis redis-cli --raw zscore tomato:geo "$rider")" ]; then
        curl -fsS "$base/readyz" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["ready"] and d["redis"]'
        echo "Reconciled rider created during Redis outage"
        exit 0
    fi
    sleep 1
done
exit 1
