# Running the stress checks

Use a fresh shell at the repository root on an idle local machine. The scripts create actors, signed payments and real orders. They overwrite the matching JSON files under `benchmarks/stress`. Save existing measurements first. Keep the host awake and clocks synchronized. Allow at least 1,024 open files. Use Docker Compose, psql, Python 3.11+ with assertions enabled, uv, Go and a local Ollama with qwen3:0.6b for the model checks. The workloads themselves need no model. Tests use the public evaluation fixture from the supplied brief. Keep ports 55433, 56380, 58180, 58181 and 11555 free.

```sh
set -e
mkdir -p bin/stress benchmarks/stress
uv venv --python 3.13 bin/stress/venv
. bin/stress/venv/bin/activate
uv pip install -r scripts/stress/requirements.txt
export COMPOSE_PROJECT_NAME=tomato-stress COMPOSE_FILE="$PWD/bin/stress/compose.yaml"
export BASE_URL=http://localhost:58180 PGHOST=127.0.0.1 PGPORT=55433 PGUSER=postgres PGDATABASE=tomato
export PGPASSWORD="$(openssl rand -hex 24)"
export POSTGRES_PASSWORD="$PGPASSWORD" JWT_SECRET="$(openssl rand -hex 32)"
export PAYMENT_WEBHOOK_SECRET="$(python -c 'import re; print(re.search("whsec_[a-zA-Z0-9_]+",open("docs/problem-statement.md").read())[0])')"
export EVAL_ACTORS_ENABLED=true LLM_BASE_URL=http://host.docker.internal:11434/api LLM_MODEL=qwen3:0.6b
export LLM_API_KEY='' OSRM_URL='' MAX_DISPATCH_RADIUS_KM=3 PYTHONDONTWRITEBYTECODE=1
export TEST_DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:55433/tomato?sslmode=disable"
export TEST_REDIS_URL=redis://localhost:56380/14
sed -e 's/name: tomato-live/name: tomato-stress/' -e 's/build: \.$/build: ..\/../' \
    -e 's/55432:/55433:/' -e 's/56379:/56380:/' -e 's/58080:/58180:/' \
    -e '/^  db:$/a\
    command: ["postgres","-c","shared_preload_libraries=pg_stat_statements","-c","track_io_timing=on"]
' compose.yaml > "$COMPOSE_FILE"
test -z "$(docker compose ps -aq)"
start_stress_stack() {
    printf '    name: tomato-stress-%s\n' "$(openssl rand -hex 6)" >> "$COMPOSE_FILE"
    docker compose up --build -d --wait
    psql -X -v ON_ERROR_STOP=1 -c 'CREATE EXTENSION pg_stat_statements'
    curl -fsS --retry 12 --retry-connrefused "$BASE_URL/readyz"
}
start_stress_stack
```

Use unique cohorts. These live probes reuse the audit helpers with a separate output directory. Run each block only once per fresh database.

```sh
PYTHONPATH=audit python -c 'import probes as p,pathlib,model_check; p.out=pathlib.Path("benchmarks/stress"); p.clocks(); p.security(); p.batch(); p.limit(); p.tracking(); model_check.main()'
python scripts/stress/batching.py
ADMIN_TOKEN="$(docker compose exec -T api api admin)" python scripts/stress/contracts.py 23.8
uvx openapi-spec-validator internal/app/openapi.json
TEST_LIVE_LLM=true LLM_BASE_URL=http://localhost:11434/api go test -race -count=1 -v ./...
```

For fleet measurements start the rank probe during the 61 s silent window, after the first fleet JSON write. The probe checks all 3,000 riders are still eligible by freshness before and after. The temporary marker prevents reading a previous run. Do not run other loads concurrently.

```sh
touch bin/stress/marker
python scripts/stress/workload.py fleet 19 &
fleet_pid=$!
while ! test benchmarks/stress/fleet.json -nt bin/stress/marker; do
    kill -0 "$fleet_pid" || exit 1
    sleep 1
done
python scripts/stress/rank.py 19
wait "$fleet_pid"
python scripts/stress/workload.py saturation 20
psql -XAt -v ON_ERROR_STOP=1 -f scripts/stress/queues.sql
docker compose down
sed '$d' "$COMPOSE_FILE" > bin/stress/base.yaml
mv bin/stress/base.yaml "$COMPOSE_FILE"
start_stress_stack
python scripts/stress/workload.py burst300 21
psql -XAt -v ON_ERROR_STOP=1 -f scripts/stress/queues.sql
docker compose down
```

Each queues query returns a single-element array on its respective database. The report saves the object inside as queues220.json or queues300.json. Compose down leaves the named data volumes for inspection. Only use results from a successful process exit. An interrupted driver may leave undelivered orders, jobs and outstanding reservations. Use a fresh volume on retry.

## Comparing the targeted revision

Export `STRESS_OUTPUT=benchmarks/target` and create that directory to keep the original baseline. Change the fleet marker check to use `"$STRESS_OUTPUT/fleet.json"`. Use a fresh directory if preserving both runs. After each burst and before bringing down the stack, run `psql -XAt -v ON_ERROR_STOP=1 -f scripts/stress/decision.sql` alongside queues.sql. Cohorts 19, 20 and 21 represent fleet, saturation and burst300. Count warnings separately by insertion type. The decision query assumes the completed workloads have one assignment per order and no revocations.

Run `python -m unittest discover -s scripts/stress` for the clock regressions. During saturation, a divergence of at least five seconds between wall and monotonic elapsed time invalidates the sample and records clock_jump_s in the incomplete output. A device where both clocks advance during suspend can still trip the ordinary stale-ETA or timeout checks. Keep the lid open and disable idle sleep for the run. Do not disable the assertions or merge incomplete timings into a successful result.

Compare the two successful directories from the repository root with `python3 scripts/stress/compare.py benchmarks/stress benchmarks/target`. The script checks the cohort parameters, expiries, deliveries, counter samples and assignment invariants, then reports measured retries and latency. The SQL park counter measures searches with no candidate. It excludes candidate recheck failures.
