# Tomato Live handover

**22 December 2026 · private GitHub main · locally verified, public submission pending**

Tomato Live is a Go delivery backend. The local API, evaluator hooks, PostgreSQL dispatch workers, Redis, SSE tracking, signed mock payments, grounded support, batching, surge scheduling and rate limits are implemented. The latest revision changes empty-search retries and batch classification. No schema change is needed for this revision on an existing 003 database. The Oracle A1 deployment package has been exercised on local ARM64 Docker with Caddy and a local model. No Oracle instance, public DNS, public certificate or Gemini request has been verified.

## Read first

1. [Original brief](docs/problem-statement.md) governs the contract. [README](README.md) describes bodies, roles and assumptions. [OpenAPI](internal/app/openapi.json) is served at /openapi.json with UI at /docs.
2. [Latest review](TARGETED_REVIEW.md) and [machine comparison](benchmarks/target/comparison.json) contain current evidence. [STRESS_REPORT](STRESS_REPORT.md) and [AUDIT_REPORT](AUDIT_REPORT.md) are earlier baselines. [PROGRESS](PROGRESS.md) contains historical notes below its current summary.
3. [Startup](cmd/api/main.go), [migrations](migrations/), [dispatch queue](internal/app/jobs.go), [offer lifecycle](internal/app/dispatch.go), [heartbeat](internal/app/heartbeat.sql), [recovery](internal/app/recovery.go) and [batch planner](internal/app/batch.go) form the main correctness boundary. Read [targeted regressions](internal/app/targeted_test.go) before changing them.
4. [Orders](internal/app/orders.go), [payments](internal/app/payments.go), [tracking](internal/app/tracking.go), [shared SSE polling](internal/app/watch.go) and [support](internal/app/support.go) handle the other mandatory flows.
5. [Oracle A1 runbook](deploy/a1/README.md), [A1 Compose](deploy/a1/compose.yaml), [shared Caddyfile](deploy/Caddyfile) and [external verifier](deploy/a1/verify.py) are the release path. The older deploy/compose.yaml expects externally managed data services.

## Remaining submission work, in priority order

1. **Confirm eligibility and access.** The original brief requires a public repository created after unlock. The owner's instruction is to keep [this repository](https://github.com/DevAnuragT/tomato-live) private. Confirm the official unlock, submission and evaluation dates, repository creation eligibility and explicit permission for any publication. Changing visibility cannot change the creation date.
2. **Obtain the approved VM address, registered DuckDNS hostname and secure configuration location.** Use an Ubuntu ARM64 Oracle Always Free A1 VM only within verified free allowances. Do not provision paid resources. Set up isolated evaluation data, time sync, DNS, network rules, backups and a non-billed Gemini key. Never request credentials in chat.
3. **Deploy and verify externally** using the commands below. Exercise all ten required operations including the actor and inbox hooks, docs, signed webhook, SSE updates and reconnect, real offer expiry, and both Gemini tools. Confirm the actual model in provider usage. Keep redacted results, including failures, and recheck after a VM reboot. Local model success cannot close this step.
4. **Rerun both simulator profiles on the authorized isolated deployment** with fresh test areas. Check cutoff versus drain, duplicate assignments, active plus reserved capacity, payment history, ETA and worker recovery. Track cold location tails and provider quota throughout the evaluation. Do not load-test a shared public service.
5. **Finalize submission** only after verifying public availability, the allowed repository URL, evaluator settings, documentation and walkthrough. Keep the service running through the confirmed evaluation period. Defer zone traffic estimation, advanced road routing and adaptive overload control unless measurements justify them.

## Decisions and invariants

- A single process serves HTTP, runs four dispatch workers, forecasts surge and recovers offline riders. READY and durable job creation commit together. Workers claim with a fenced five-second lease, lock the order and validate the job token before mutation. Maintain order → job where applicable → rider → offer/assignment lock ordering. Release one rider before trying another. Keep provider calls outside transactions.
- PostgreSQL is authoritative. Search expands spatial bounds up to the configured radius (default 3 km), ranks eligible riders by spherical distance then ID, excludes riders tried this round and rechecks heartbeat, freshness and capacity under lock. Never skip a locked nearest rider to choose a farther one. Redis GEO is maintained as a cache. Surge adjusts job priority and search coverage only.
- Exactly one live offer or assignment per order. A pending offer reserves capacity. Database triggers and constraints protect active + reserved ≤ capacity. Acceptance checks database wall time after locks and converts one reservation into one assignment. Expiry remains exactly 30 seconds. A different eligible rider is tried next. A later round can retry the original rider after exhaustion.
- Empty searches wait 2–2.4, 4–4.8, then 7–8 seconds with jitter. Supply changes wake up to 128 nearby parked jobs immediately. Preserve original READY age and the 15-minute urgent FIFO tier. Never apply retry backoff to a pending offer's expiry.
- Silence for 60 seconds makes a rider unavailable. Unpicked work can be reassigned. Picked-up custody stays with the original rider, with stale location and null ETA until recovery.
- Batch planning runs under the rider lock for at most two orders. Shared custody, at least 15% savings, at most 20% individual detour, current solo time, remaining lifetime allowance and promise slack constrain feasible plans. Equal-distance ties minimize the worst added wait. Ordinary append preserves existing commitments and can flag late risk. Never count or charge it as an optimized batch.
- Creation uses a customer-scoped idempotency key. Validate the exact raw signed webhook, event ID, amount and timestamp before changing payment state. Restaurant acceptance requires confirmed payment. The public fixture and actor hook belong only on an isolated evaluation instance. SSE rechecks ownership and returns current snapshots. Support binds tool execution to the authorized order and renders database facts, with grounded fallback.

## Build and verify a fresh checkout

Use one Bash session at the repository root. Prerequisites include Git, Go 1.26.3, Docker Compose v2+, psql, curl, OpenSSL, Python 3.11+, uv and a local Ollama serving qwen3:0.6b on port 11434 for the live model checks. These commands use Docker Desktop's host.docker.internal and spare loopback ports 55433, 56380 and 58180. Start with no running tomato-verify, audit or stress stack on those ports. They leave the normal local development project alone. Use a fresh shell for deployment.

```bash
mkdir -p bin/verify
uv venv --python 3.13 bin/verify/venv
. bin/verify/venv/bin/activate
uv pip install -r scripts/stress/requirements.txt
set -eu
mkdir -p bin/verify
export COMPOSE_PROJECT_NAME=tomato-verify COMPOSE_FILE="$PWD/bin/verify/compose.yaml"
export BASE_URL=http://localhost:58180 PGHOST=127.0.0.1 PGPORT=55433 PGUSER=postgres PGDATABASE=tomato
export PGPASSWORD="$(openssl rand -hex 24)"
export POSTGRES_PASSWORD="$PGPASSWORD" JWT_SECRET="$(openssl rand -hex 32)"
export PAYMENT_WEBHOOK_SECRET="$(sed -n 's/^PAYMENT_WEBHOOK_SECRET=//p' .env.example)"
export TEST_DATABASE_URL="postgres://postgres:$PGPASSWORD@127.0.0.1:55433/tomato?sslmode=disable"
export TEST_REDIS_URL=redis://127.0.0.1:56380/14 EVAL_ACTORS_ENABLED=true
export LLM_BASE_URL=http://host.docker.internal:11434/api LLM_MODEL=qwen3:0.6b
export LLM_API_KEY='' OSRM_URL='' MAX_DISPATCH_RADIUS_KM=3 PYTHONDONTWRITEBYTECODE=1
sed -e 's/name: tomato-live/name: tomato-verify/' -e 's/build: \.$/build: ..\/../' \
    -e 's/55432:/55433:/' -e 's/56379:/56380:/' -e 's/58080:/58180:/' compose.yaml > "$COMPOSE_FILE"
printf '    name: tomato-verify-%s\n' "$(openssl rand -hex 6)" >> "$COMPOSE_FILE"
docker compose up --build -d --wait
curl -fsS --retry 12 --retry-connrefused "$BASE_URL/readyz"
test -z "$(gofmt -l cmd internal migrations)"
go vet ./...
go build ./...
python3 - <<'PY'
import json, pathlib
p = pathlib.Path.cwd()
(p/'bin/verify/overlay.json').write_text(json.dumps({'Replace': {
    str(p/'internal/app/audit_interleave_test.go'): str(p/'audit/interleave_test.go.txt')}}))
PY
TEST_LIVE_LLM=true LLM_BASE_URL=http://localhost:11434/api \
  go test -race -count=1 -v -overlay="$PWD/bin/verify/overlay.json" ./...
python3 -m unittest discover -s scripts -p test_benchmark.py
python3 -m unittest discover -s scripts/stress
uvx openapi-spec-validator internal/app/openapi.json
ADMIN_TOKEN="$(docker compose exec -T api api admin)" \
  python3 scripts/smoke.py --base-url "$BASE_URL" --lat 24.6 --require-model --verify-expiry
```

The Go overlay adds three audit tests. The live model flag avoids silent skips. The smoke test writes a real test order and takes over 30 seconds. Use different coordinates on repeat. For fast development startup without the full verification stack, follow [Run locally](README.md#run-locally).

### Simulator and evidence

In the same verification shell, run each command separately with unused coordinates. For remote verification use a separate shell with BASE_URL set to the approved HTTPS origin and export only the evaluation webhook fixture from .env.example. Do not send a local administrator token.

```bash
go build -o bin/verify/simulator ./cmd/simulator
bin/verify/simulator --base-url "$BASE_URL" --seed 42 --lat 18.9 --orders 200 --riders 100 --duration 40s
bin/verify/simulator --base-url "$BASE_URL" --seed 42 --lat 19.2 --orders 300 --riders 100 --duration 120s
python3 scripts/stress/compare.py benchmarks/stress benchmarks/target
if [ "${COMPOSE_PROJECT_NAME:-}" = tomato-verify ]; then docker compose down; fi
```

Run the last command only in the local verification shell. It retains the named data volume. The [full audit procedure](audit/README.md) adds cold restarts, schema upgrade, worker crash, Redis outage, replica, timing and history checks. The [stress procedure](scripts/stress/README.md) uses pg_stat_statements and includes the fleet, 220 and 300 bursts. Use separate fresh stacks in a disposable checkout to avoid overwriting committed evidence. Keep the host awake. Never commit raw traces, private environment files or tokens.

## Deploy on the approved Oracle VM

Use the [A1 guide](deploy/a1/README.md) first. From the reviewed, root-controlled checkout on the VM, with public DNS pointing at the VM and only Caddy serving 80/443, run the following. The initializer generates independent local secrets, takes the mock webhook value from the brief and creates gitignored deploy/a1/.env mode 0600 without overwriting it. Supply DOMAIN and LLM_API_KEY through the approved secure channel. The model default is gemini-3.1-flash-lite via the configurable Gemini OpenAI-compatible endpoint.

```bash
sudo ./deploy/a1/install.sh
sudoedit deploy/a1/.env
sudo ./deploy/a1/deploy.sh
sudo docker compose --env-file deploy/a1/.env -f deploy/a1/compose.yaml ps
```

From a matching external checkout, replace the hostname below with the registered value. No VM secrets are needed for this client. It checks TLS and fails on model fallback or wrong tool selection.

```bash
export REGISTERED_HOSTNAME='replace-with-registered-label.duckdns.org'
python3 deploy/a1/verify.py "$REGISTERED_HOSTNAME" --lat 24.6
```

Back up PostgreSQL and secrets separately before updates. Retain Caddy and Redis data. The A1 service uses restart policies, persistent volumes and health checks on a single VM. A health check alone does not restart an unhealthy process. Never edit an applied migration or run old and new capacity writers together across the 003 upgrade boundary.

## Latest verified results and open findings

These are local synthetic measurements on a shared ARM64 Mac with real PostgreSQL 17 and Redis 7. The source manifest beginning d2108081 identifies the tested API inputs. The evidence records the parent checkout fbbd11f plus uncommitted changes. See [full timing definitions](TARGETED_REVIEW.md).

| 100-rider profile | Delivered at cutoff | Final | Location p95 ms | First wave p95 ms |
|---|---:|---:|---:|---:|
| Cold 200 / 40 s | 170 | 200 | 54.87 | 64.12 |
| Cold 200 repeat | 170 | 200 | 40.00 | 31.00 |
| Warm 200 / 40 s | 170 | 200 | 33.63 | 24.19 |
| Cold 300 / 120 s | 285 | 300 | 36.76 | 39.23 |
| Warm 300 / 120 s | 285 | 300 | 31.35 | 25.32 |

- **Regression evidence** — [46 race-enabled tests](benchmarks/target/go.txt), three benchmark tests and two clock tests passed. All five simulator runs completed without recorded request failures. The four standard runs passed [history and cutoff checks](benchmarks/target/audit/verified.json). The ARM64 [local TLS rehearsal](benchmarks/target/local-https.json) exercised a real local model, SSE and 30.136 s observed reoffer. [Container recreation](benchmarks/target/arm-restart.txt) retained data and restored health.
- **Cold performance varies.** Consistent sub-50 ms p95 remains unproven. With [3,000 active riders](benchmarks/target/fleet.json) and 600 offered pings/s, mixed p95 was 1.91 ms and pings-only p95 was 6.10 ms, but pings-only p99 reached 177.93 ms. Synchronized reconnect p95 was 482.09 ms including client queues. Separate host launch lag from server processing before further tuning.
- **Saturation remains capacity-limited.** The 220 and 300 bursts filled 200/200 slots. Empty-search parks fell 970 → 514 and 6,790 → 4,365. Assignment p95 changed 76.47 → 75.64 s and 94.61 → 95.41 s. All 520 orders delivered and streams reached terminal status. All 48 deliberate late accepts were rejected. No duplicates or capacity violations were observed. Retry work fell without a consistent latency improvement.
- **Delay risk remains possible.** The [opposite-direction probe](benchmarks/target/batch-policy.json) added 684.47 modeled seconds against 93.58 allowed for optimization. It was flagged, appended and excluded from savings. A hard bound on ordinary assignment would require a policy decision. Do not silently bypass nearest selection.
- **Resolved test incidents.** [Clamshell sleep](benchmarks/target/sleep.txt) suspended the host for 306 s during the earlier interrupted run. The failed frame was not retained. Clock divergence now invalidates the run. The surge probe now uses stable positions because its earlier assertion compared a later ping with a prior offer.
- **External limits.** Public HTTPS, Gemini credentials, cloud performance, live road-time accuracy and release eligibility remain unverified. No production-scale reliability claim is supported.
