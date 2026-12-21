# Reproducing the post-audit verification

Run on the updated source tree. Save audit/verification elsewhere first. The original results in audit/evidence are retained. The scripts overwrite their corresponding results and require previously unused test coordinates. Use Python 3.11+ with assertions enabled, Go 1.26, Docker Desktop with Compose, psql, and local Ollama already serving qwen3:0.6b on port 11434. The observed setup used macOS and host.docker.internal. No remote services are needed at runtime. Run from the repository root in a fresh shell with no .env overrides. The webhook value is the public evaluation fixture. The database runs on loopback.

```sh
mkdir -p bin/audit audit/verification
export COMPOSE_PROJECT_NAME=tomato-audit COMPOSE_FILE="$PWD/bin/audit/compose.yaml"
export BASE_URL=http://localhost:58180
export PGHOST=127.0.0.1 PGPORT=55433 PGUSER=postgres PGDATABASE=tomato
export PGPASSWORD="$(openssl rand -hex 24)"
export POSTGRES_PASSWORD="$PGPASSWORD" JWT_SECRET="$(openssl rand -hex 32)"
export PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test EVAL_ACTORS_ENABLED=true
export LLM_BASE_URL=http://host.docker.internal:11434/api LLM_MODEL=qwen3:0.6b
export OSRM_URL='' LLM_API_KEY='' MAX_DISPATCH_RADIUS_KM=3 PYTHONDONTWRITEBYTECODE=1
export TEST_DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:55433/tomato?sslmode=disable"
export TEST_REDIS_URL=redis://localhost:56380/14
sed -e 's/name: tomato-live/name: tomato-audit/' -e 's/build: \.$/build: ..\/../' \
    -e 's/55432:/55433:/' -e 's/56379:/56380:/' -e 's/58080:/58180:/' compose.yaml > "$COMPOSE_FILE"
printf '    name: tomato-retest-%s\n' "$(openssl rand -hex 6)" >> "$COMPOSE_FILE"
docker compose ps -a
docker volume ls --filter name=tomato-retest
```

Proceed only if these are unused disposable resources. Avoid running the workloads alongside other tests. Check each result before continuing.

```sh
docker compose up --build -d --wait
curl -fsS --retry 15 --retry-connrefused "$BASE_URL/readyz"
python3 - <<'PY'
import json, pathlib
p = pathlib.Path.cwd()
(p/'bin/audit/overlay.json').write_text(json.dumps({'Replace':{
    str(p/'internal/app/audit_interleave_test.go'):str(p/'audit/interleave_test.go.txt')}}))
PY
TEST_LIVE_LLM=true LLM_BASE_URL=http://localhost:11434/api go test -race -overlay="$PWD/bin/audit/overlay.json" -count=1 -v ./...
python3 -m unittest discover -s scripts -p test_benchmark.py -v
python3 audit/probes.py clocks security batch limit surge tracking
python3 audit/model_check.py
python3 audit/recovery.py
python3 audit/replicas.py
python3 audit/load.py --cold
python3 audit/load.py
python3 audit/verify.py
psql -X -f audit/storage.sql
python3 audit/check_runtime.py
docker compose down
```

The model check starts and stops a separate API container and passes real Ollama responses through a loopback observer. The recovery test kills and restarts only the audit API while a reservation is blocked, then stops and restarts the audit Redis service. The timed surge probe depends on the phase of the ten-second forecast. Repeat on a fresh database if a tick coincides with enqueue. Load results are single samples per scenario. Trace files in bin/audit are required for verify.py.

The test overlay provides a virtual test file without writing to the application package. The three assertions must now pass, including expected constraint violations inside rolled-back transactions. The upgrade test populates a temporary schema in a transaction and rolls it back. The runtime checks exercise the public-secret guard, documentation, live SSE and a small end-to-end run of the benchmark wrapper.

Teardown leaves the PostgreSQL volume intact. Use a fresh volume for subsequent runs. Do not commit environment values, bearer tokens or raw request logs.
