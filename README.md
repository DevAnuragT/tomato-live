# Tomato Live

A queue-driven delivery backend in Go. A single API process also runs four dispatch workers, offline recovery, a location index reconciler and a surge forecaster. PostgreSQL owns orders, latest positions, capacity, reservations, jobs, payment receipts, routes and the tracking journal. Redis supplies a GEO index and distributed quotas.

[Architecture](ARCHITECTURE.md) · [Start here for handover](HANDOVER.md) · [Brief](docs/problem-statement.md) · [OpenAPI](internal/app/openapi.json) · [Audit and regression evidence](AUDIT_REPORT.md) · [Progress](PROGRESS.md) · [Evaluation plan](docs/design/03-evaluation-testing-and-winning-strategy.md)

## Live deployment, test logins & feature status

- **Live base URL:** `https://tomato-live-anurag.duckdns.org/` (links to `/docs`, `/openapi.json`, `/ops`, `/readyz`).
- **Interactive docs & health:** `/docs` (Swagger UI), `/openapi.json` (OpenAPI 3.0.3), `/readyz` (DB + Redis), `/healthz` (liveness).
- **Test logins (no pre-seeded passwords needed):** Call `POST /api/eval/actors` (no auth required on this evaluation deployment) with `{"riders":2,"restaurants":1,"customers":2,"near":{"lat":19.076,"lng":72.8777},"rider_capacity":2}` to receive fresh UUIDs and 24-hour Bearer JWT `token`s for every role.
- **Webhook test secret (from brief):** `whsec_aiopen_r2_test` (evaluation deployment only).
- **Admin login (`/ops` dashboard, optional):** No public admin signup exists. On a local or self-hosted stack, mint a 24-hour admin JWT via `docker compose exec -T api api admin` (or `sudo docker exec tomato-a1-api-1 api admin` on the VM). Keep admin tokens out of public repos and chats.

| Requirement | Status | Notes |
| --- | --- | --- |
| M1 Auth, roles, validation, OpenAPI (`/docs`) | Live & verified | HS256 JWT, RBAC, `{error:{code,message,request_id}}`, Swagger UI at `/docs` |
| M2 Order state machine & idempotency | Live & verified | Full lifecycle, cancel/refund rules, customer-scoped `Idempotency-Key` |
| M3 Rider locations & 60 s offline detection | Live & verified | Atomic upsert (`heartbeat.sql`), GiST index, Redis GEO cache, `STALE_LOCATION` |
| M4 Concurrent dispatch & 30 s offer expiry | Live & verified | 4 workers, fenced leases, DB slot triggers, 300/300 delivered with 0 double assigns |
| M5 Live SSE tracking & ETA | Live & verified | Snapshot + updates, 15 s heartbeats, stale ETA withheld, reconnect resync |
| M6 Signed payment webhook | Live & verified | HMAC-SHA256 raw body, ±300 s window, replay/tamper/amount checks |
| M7 AI support & ops delay classification | Live & verified | Gemini `gemini-3.1-flash-lite` tool calls (`get_order_status`, `get_dispatch_info`, `get_tracking_eta`, `get_delay_reason`), grounded server templates, `OFFER_TIMEOUT` & `NO_AVAILABLE_RIDER` verified live |
| G1 Integration & race tests | Verified locally | `go test -race ./...` + audit overlay + live Ollama `qwen3:0.6b` + `TestSnapshotReason` |
| G2 Simulator (200/100 & 300/100/120 s) | Live & verified | Both profiles delivered 500/500 with 0 errors over HTTPS; 503/503 DB invariants clean |
| Bonus: 2-order batching | Live & verified | Distance/detour/budget/promise gates, `late_risk` on sequential fallback |
| Bonus: Surge-aware assignment | Implemented | H3 res-8 ratio every 10 s adjusts priority and starting search radius (`/api/admin/metrics`) |
| Bonus: Rate limiting | Live & verified | Redis Lua token buckets with local fallback (`429 RATE_LIMITED` + `Retry-After`) |

## Run locally

Use Docker Compose v2. The following initializes an isolated **evaluation** configuration on first use. Keep the generated file private. The included webhook value is the public test secret from the brief.

```sh
if [ ! -e .env ]; then
  (umask 077; sed "s/^JWT_SECRET=.*/JWT_SECRET=$(openssl rand -hex 32)/" .env.example > .env)
fi
docker compose up -d --build
curl -fsS http://localhost:58080/readyz
```

Allow the API a few seconds after startup. [Interactive docs](http://localhost:58080/docs) use embedded Swagger UI 5.29.0 with [local JSON](http://localhost:58080/openapi.json) available offline. The API binds on localhost port 58080, PostgreSQL on 55432 and Redis on 56379. Named volume `pg` persists across `docker compose down`. Startup applies [numbered SQL migrations](migrations/) once under a transaction-scoped advisory lock. The standalone migration command is `docker compose run --rm api migrate`. Never edit an applied migration.

Use [Operations](http://localhost:58080/ops) to see current online capacity, pending offers, waiting orders, relative GPS positions, recent activity, batch plans and surge. Obtain a 24-hour admin JWT locally with `docker compose exec -T api api admin`. This creates an admin actor and prints a sensitive credential to stdout. Paste it only into the local dashboard. No public admin registration exists. The dashboard polls every two seconds. Customers use the SSE stream.

For an end-to-end check with Python 3, export the webhook value from your local evaluation configuration. An optional admin token enables extra checks.

```sh
export PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test
ADMIN_TOKEN="$(docker compose exec -T api api admin)" \
  python3 scripts/smoke.py --base-url http://localhost:58080
```

The smoke check writes a real test order, signs the provider payload, verifies the same order through delivery, tests unauthorized requests and samples tracking. Use a fresh area with `--lat 18.7` or wait 60 seconds before repeating to avoid earlier riders. Add `--require-model` to require provider calls after configuring the model below.

## API and policy

All paths below are relative to the origin. Use JSON and `Authorization: Bearer <token>` except for the actor hook, payment webhook, documentation and health endpoints. JWTs are HS256, issuer `tomato-live`, with role, actor UUID, issue and expiry times. UUID path parameters in braces stand for the literal IDs returned by the API. Customer and restaurant roles are scoped to their orders, and rider routes require a matching subject. Errors use `{"error":{"code":"…","message":"…","request_id":"…"}}`. Expect 400 for invalid input, 401 for missing/invalid credentials, 403 or concealed 404 for access denial, 409 for conflicts, 429 with Retry-After for quotas and 503 for temporary dependencies.

| Method and endpoint | Body or behavior |
| --- | --- |
| POST `/api/eval/actors` | `{"riders":100,"restaurants":10,"customers":300,"near":{"lat":19.076,"lng":72.8777},"rider_capacity":2}`. Flag gated. Returns arrays named riders, restaurants and customers containing id and token, plus capacity on riders. |
| POST `/api/orders` | Customer sends `Idempotency-Key` and `{"restaurant_id":"<uuid>","total":49900,"delivery_location":{"lat":19.081,"lng":72.88}}`. Optional `promised_at` is an RFC3339 mock deadline. 201 on creation, 200 with current order on semantic retry, 409 on changed payload. |
| GET `/api/orders/{id}` | Owner, owning restaurant, assigned or completing rider, or admin. Includes id, status, total, payment_status, restaurant_id and rider_id when applicable. Only the current rider sees route, route_version and any late_risk warning. |
| POST `/api/payments/webhook` | Exact signed body and header below. Does not advance order status. |
| POST `/api/orders/{id}/status` | `{"status":"ACCEPTED"}` or another legal target. Same-state retries by an authorized actor are harmless. |
| POST `/api/riders/{id}/location` | `{"lat":19.076,"lng":72.8777}` every five seconds. Optional speed in m/s, timestamp in RFC3339 or integer Unix seconds/milliseconds. |
| GET `/api/riders/{id}/offers` | `{"offers":[{"offer_id":"…","order_id":"…"}]}` only for valid pending offers. |
| POST `/api/riders/{id}/offers/{offerId}/accept` | No body needed. Replays return the same accepted pair unless cancelled or revoked. |
| GET `/api/orders/{id}/track` | Owner or admin. SSE starts with a snapshot and ends after DELIVERED or CANCELLED. |
| POST `/api/support/ask` | Customer sends `{"order_id":"<uuid>","question":"Why is my order late?"}` and receives answer, status, delay_reason, tools, source, eta_seconds and as_of. |
| GET `/api/admin/orders/{id}/delay` | Admin-only grounded classification. |
| GET `/api/admin/metrics` | Admin-only fleet, jobs, offline custody, recent batches, event feed, zones and routing counters. |
| GET `/healthz`, `/readyz` | Process liveness and DB readiness. Redis degradation is reported independently. |

**Implementation assumptions.** Actor counts are 0–5,000 each and capacity is 1–100. All actors start at exactly `near`. Riders begin online. Latitude is limited to ±85.05°, longitude to ±180°. The restaurant supplies pickup coordinates and the seeded customer location is the default dropoff. No catalogue exists. Totals are positive integer minor units up to 1,000,000,000. Idempotency keys are 1–256 trimmed bytes and retained per customer. Order prices and deadlines are mock inputs. Production commerce would need trusted pricing and promise issuance.

```text
PLACED ──paid + restaurant──► ACCEPTED ──restaurant──► READY
                                                        │
                               assigned rider picks up  ▼
DELIVERED ◄──────────── assigned rider ───────────── PICKED_UP
```

The customer can cancel while PLACED. Restaurant or admin can cancel until pickup. CANCELLED and DELIVERED are terminal. A paid cancellation or a payment arriving after cancellation creates REFUND_PENDING. No money actually moves. A restaurant cannot accept an unpaid order, even with admin involvement.

### Exact webhook

Sign the bytes sent, including any whitespace. In this example set `ORDER_ID` and `TOTAL` from the returned order and export the configured webhook secret.

```python
import hashlib, hmac, json, os, time, urllib.request, uuid

raw = json.dumps({"id":str(uuid.uuid4()),"type":"payment.succeeded",
                  "data":{"order_id":os.environ["ORDER_ID"],"amount":int(os.environ["TOTAL"])}},
                 separators=(",",":")).encode()
t = str(int(time.time()))
mac = hmac.new(os.environ["PAYMENT_WEBHOOK_SECRET"].encode(),
               t.encode()+b"."+raw, hashlib.sha256).hexdigest()
request = urllib.request.Request("http://localhost:58080/api/payments/webhook", raw,
    {"Content-Type":"application/json","X-Signature":f"t={t},v1={mac}"})
print(urllib.request.urlopen(request, timeout=5).read())
```

The handler caps input at 64 KiB, checks the timestamp within ±300 seconds, verifies the raw-body HMAC in constant time, locks the order and checks the exact amount. Unique event ID and order ID prevent duplicate effects. Replay and a second successful event for an already-paid order both return 409.

### Tracking and ETA

```sh
curl -N -H "Authorization: Bearer $CUSTOMER_TOKEN" \
  "http://localhost:58080/api/orders/$ORDER_ID/track"
```

Use streaming fetch in a browser to send the Bearer header. Each `snapshot` or `update` contains order_id, status, rider_id, location, last_seen, stale, eta_seconds, version, heartbeat_version, route_version and as_of. Missing assignment gives null location and ETA. Stale tracking shows the last location with unknown ETA. A durable SQL journal records status, payment and assignment changes in their originating transaction. The gateway checks all watched order versions in one query every 250 ms, reads position and route together for changed frames and sends intermediate `transition` events for gaps up to 64 entries. Location changes coalesce. Reconnect always resynchronizes from current state, including when Last-Event-ID is sent. GPS history is not retained. Journal IDs may repeat on GPS updates. Compare heartbeat and route versions too. A 15-second heartbeat, four-second write deadline, eight streams per actor, 512 per process and one-hour session cap bound resources. Reconnect with a valid JWT.

ETAs follow the remaining stops through the specific customer's delivery. The fallback uses great-circle distance × 1.3, a 25 km/h initial speed, bounded EMA (20% new observation) and 30 seconds per stop. Repeated stops still incur service time. A configured private OSRM driving endpoint can estimate routes of up to four stops. The client uses a 150 ms cap, eight concurrent requests, a 30-second approximate directional cache and five-second cooldown on errors. Routing runs outside locks. No claim of live traffic or measured road accuracy.

### Grounded support

Set `LLM_BASE_URL` to an OpenAI-compatible endpoint including `/v1`, plus `LLM_MODEL` and the provider's `LLM_API_KEY`. The provider must support Chat Completions function tools. A URL ending in `/api` selects native Ollama chat with thinking disabled. For local Docker Desktop verification an example is `http://host.docker.internal:11434/api` with `qwen3:0.6b`. These are optional local settings. Recreate the API container after configuration changes.

The application authorizes the order before contacting the provider and sends only terms from a fixed English intent vocabulary. Other words and order records stay local. Unrecognized questions can degrade to an order-status query. Use a trusted provider with appropriate retention practices. The model selects one of get_order_status, get_dispatch_info, get_tracking_eta or get_delay_reason. Empty arguments only. The tool rechecks ownership and reads current data. Server templates render the facts and ignore model prose. Timeouts, malformed calls, unavailable providers or exhausted model slots use the same read tools with deterministic selection and `source=fallback`. A successful model call reports `source=model`. Configure and smoke-test a real provider before evaluation. Ops codes are PAYMENT_PENDING, RESTAURANT_DELAY, NO_AVAILABLE_RIDER, OFFER_TIMEOUT, RIDER_OFFLINE, DELIVERY_DELAY and UNKNOWN. Time-based delay claims use the promise, creation and READY times and pickup journal. Without reliable attribution the classifier may return UNKNOWN.

## Concurrency and walkthrough

1. **READY is durable.** [Order transitions](internal/app/orders.go) lock the order and commit the status, timestamp, journal and unique job together. No dispatch in HTTP. [Workers](internal/app/jobs.go) claim due jobs with SKIP LOCKED and a five-second expiring UUID lease in a separate statement. A short business transaction locks the order, checks and locks the lease, then the rider and dependent rows. Release wakeups skip other locked jobs. Transient serialization failures and deadlocks have bounded retries.
2. **One offer, one slot.** The worker queries PostgreSQL's current location snapshot. It filters online riders with free active-plus-reserved capacity, excludes riders tried in the current round, and orders spherical Haversine distance to pickup then UUID. A recursive search expands 0.5 → 1 → 2 → 3 km by default. No top-K cutoff or lock skipping on riders. The worker locks the selected rider and checks heartbeat version, freshness and capacity again. A changed candidate triggers a retry. A pending offer and its expiry schedule commit with one reserved slot. [Database triggers](migrations/003.sql) derive both counts from slot transitions and a composite foreign key binds each assignment to the correct offer.
3. **Late acceptance loses.** [Acceptance](internal/app/dispatch.go) takes the order, rider and offer locks and checks database wall time after waiting. A transaction started before expiry cannot use its old start time. A valid offer converts one reservation to active and creates the single active assignment. The worker releases an expired reservation exactly once and seeks the next untried eligible rider. Only after exhausting a round can it retry previous riders. Repeated empty searches retry with jitter after 2–2.4 s, then 4–4.8 s, then 7–8 s until a reservation or recheck reset. The expiry schedule stays independent. Seeding, movement, reconnection and releases can immediately wake up to 128 parked jobs within the configured radius. A process crash before commit rolls back business writes. Expired leases are reclaimable.
4. **Pings and offline recovery.** [Heartbeat SQL](internal/app/heartbeat.sql) updates one latest position and server timestamp, avoiding GPS history writes. A timestamped ping must be newer than the last timestamp, less than 60 seconds old and at most five seconds ahead. Without a client timestamp, PostgreSQL serializes updates in rider lock acquisition order and advances the timestamp watermark to at least server receipt time. Redis GEO and last-seen sets are refreshed after commit and reconciled in pages. The indexed PostgreSQL candidate search avoids missing riders during cache loss. The cost is one authoritative write per ping and a distance sort over eligible candidates within a two-dimensional GiST search box with date-line handling. Every eligibility check excludes silence ≥60 seconds. [Recovery](internal/app/recovery.go) checks again under lock before releasing pending offers or revoking pre-pickup assignments. Reconnect cannot restore a revoked assignment. Once picked up, custody and capacity persist, tracking goes stale and admin metrics flag the order count.
5. **Two-order batching.** Under one serialized rider lock, [the planner](internal/app/batch.go) interleaves remaining stops, including all six legal sequences before either pickup. It measures from the same current rider position as two independent trips. A batch must save ≥15% aggregate distance and limit each detour to 20%. Added seconds must fit 25% of standalone remaining time, unused lifetime allowance (25% of first estimate capped at 480s), and any remaining deadline slack. Prior delay stays charged. Larger or infeasible routes append stops in order. Only feasible plans with overlapping custody enter the batch log. Equal-distance ties minimize the largest added wait. No router request occurs under lock. Riders can read the current plan through GET /api/orders/{id}. A sequential fallback flags a predicted current solo allowance, lifetime budget, distance detour or deadline overrun. These are acceptance-time predictions. Physical progress can deviate from the plan. The server removes completed stops, advances the version and recomputes subsequent ETAs on the remaining route. Savings describe plans only.
6. **Surge and fairness.** [H3 resolution 8](internal/app/surge.go) snapshots every ten seconds approximate five-minute demand as waiting orders plus recent arrivals and supply as free slots plus recent completions, with denominator ≥1. A smoothed ratio raises starting radius to 1 or 2 km and prioritizes jobs. Age has 50% weight including the freshness proxy, deadline urgency up to 30%, pressure up to 20%. After 15 minutes, oldest READY first takes precedence. No surge price, shorter deadline or farther-rider override. All active-window signals are grouped by coordinate before H3 aggregation. Each scoring pass rotates through up to 4,096 jobs, least recently refreshed first. Missing pressure starts at zero. Dispatch continues independently.
7. **Abuse limits.** Redis Lua token buckets per actor and route, or peer IP for the public write hooks and failed authentication. Bucket capacity equals per-minute refill. Support 12, location 120, create 150, actor hook 60, webhook 2,000, other authenticated routes 600. The local bounded fallback is per process. Seeding also consumes a budget of 15,000 actors per minute per peer. Failed authentication is limited to 120 errors per minute per peer. The cloud configuration enables PRIVATE_CADDY_EDGE only on the unexposed API behind Caddy, which overwrites X-Tomato-Client. Direct deployments ignore that header. Restrict access to the evaluation environment and apply edge quotas. The hook can create many users and the public test secret allows anyone to sign mock payments.

## Tests and reproduction

Use Go 1.26.3, Docker Compose, Python 3 and psql. Integration tests create and drop unique schemas and use Redis database 14. Set the test URLs explicitly. Without TEST_DATABASE_URL, database tests skip. Use the local example file only if it contains shell-safe settings.

```sh
docker compose up -d --wait db redis
set -a
. ./.env
set +a
go vet ./...
go build ./...
go test -race -count=1 -v ./...
# Optional local provider verification from the host
TEST_LIVE_LLM=true LLM_BASE_URL=http://localhost:11434/api LLM_MODEL=qwen3:0.6b \
  go test -count=1 -v ./internal/app -run TestLiveSupport
```

The wall-clock test takes about 30 seconds. It checks acceptance at 29s, blocks a competing request on a lock through expiry, then verifies rejection and reoffer. Other tests include 100-way create, payment, dispatch and acceptance, forged events, delayed payment against cancellation, rollback, route serialization, stale pings, offline custody, lease reclamation, cache loss, slow subscribers, JWT expiry, cross-customer access, tool injection, OSRM timeout, burst limits, surge and batching.

For HTTP-only simulation use an isolated evaluation stack. The following commands create moving riders through the actual hook, send location updates every five seconds, poll each second, sign payments, accept, pick up and deliver. Separate runs geographically or wait for all prior riders to time out.

```sh
export PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test
go run ./cmd/simulator --base-url http://localhost:58080 --seed 42 --lat 19.1
go run ./cmd/simulator --base-url http://localhost:58080 --seed 42 --lat 19.2 \
  --orders 300 --riders 100 --duration 120s
```

Use `--ignore-first` to force a timeout, `--hold 18s` to withhold deliveries, and `--trace /tmp/requests.jsonl` for individual timestamps. The [benchmark harness](scripts/benchmark.py) runs both profiles and then a saturation workload, sampling the local database read-only roughly every 400 ms plus query overhead. Run `python3 scripts/benchmark.py` with the local DATABASE_URL and webhook secret exported. Output defaults to ignored `bin/results`. Use an isolated localhost Compose stack. The harness checks the serving port and image input manifest against local files, records the image ID, checkout revision and dirty flag separately, and distinguishes cutoff responses from final deliveries. Only the local psql connection settings are supported by this harness.

For 3,000 moving riders at 600 pings/s, simultaneous READY bursts, offer expiry, reconnects and concurrent tracking, see the [latest comparison](TARGETED_REVIEW.md), [original stress report](STRESS_REPORT.md) and [reproduction steps](scripts/stress/README.md).

To measure fresh API starts, run the commands below on an **idle local evaluation stack**. The optional flag restarts only the Compose API before each profile and interrupts active streams. It leaves PostgreSQL and Redis running. Without the flag the harness keeps the current API process throughout.

```sh
docker compose up -d --build
OUTPUT_DIR=bin/cold-results python3 scripts/benchmark.py --cold-api
```

Results include `location_initial` for the first simultaneous wave, `location_later` for subsequent pings and `location` for their union. These overlap and must not be added. Each request is timed on the client through response body consumption. The harness also reports restart-command-to-readiness time, matches committed PostgreSQL heartbeat increments to HTTP ping counts and checks every rider received an update. The simulator retains the original synchronized schedule with no clients priming the location endpoint.

## Cloud handoff

For an Oracle A1 Ubuntu VM with local persistent data services, see the [ARM64 evaluation deployment](deploy/a1/README.md). It includes installation, a private environment template, Caddy and the external HTTPS verifier.

The local stack and [cloud configuration](deploy/compose.yaml) are separate. The latter expects externally provisioned persistent PostgreSQL and Redis, an always-on container host and a DNS name. The active evaluation deployment runs on Oracle Cloud (`https://tomato-live-anurag.duckdns.org/`).

- Use a private network, backups and a dedicated database/schema owner with migration privileges. Supply a PostgreSQL URL with verified TLS and the trusted CA available inside the container, plus a TLS Redis URL (`rediss://`) for a single Redis endpoint. Use a dedicated instance or logical database. Keep both services off the public internet.
- Set DOMAIN, DATABASE_URL, REDIS_URL, JWT_SECRET (at least 32 random bytes), PAYMENT_WEBHOOK_SECRET, LLM_BASE_URL, LLM_MODEL and LLM_API_KEY through the host's secret configuration. Optional OSRM_URL points to a trusted service with local map coverage. MAX_DISPATCH_RADIUS_KM defaults to 3 and supports (0,100]. The standalone API listens on PORT, default 8080.
- For the contest's isolated environment set EVAL_ACTORS_ENABLED=true and PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test. Normal operation requires the hook disabled, separate secrets and a separate database. The service refuses the public fixture key in normal mode and pins each database to one environment. Actor provisioning beyond the evaluation fixture and admin CLI requires a trusted identity integration. Do not use the local example file for cloud secrets.
- On an approved host, point DNS at the host, permit inbound TCP 80 and 443, and run `docker compose -f deploy/compose.yaml up -d --build` from the project root with the variables exported. Caddy terminates HTTPS, persists certificates and flushes SSE immediately. The API has a readiness probe and restart policy. Keep at least one instance running continuously. Allow up to 32 PostgreSQL connections per API replica (12 maintained by default), plus maintenance headroom, and 12 Redis connections per replica. PostgreSQL fences concurrent workers across replicas. Redis rate limits are shared. In-process SSE limits and router caches are per replica.
- Verify the public origin from outside its network with `python3 scripts/smoke.py --base-url "$BASE_URL" --require-model`, the OpenAPI UI and a real 30s reoffer. Ensure the platform allows long SSE responses, does not buffer them, and never suspends workers between requests. Check the official unlock, submission and availability dates before publishing a new public repository. No private credentials belong in Git.

### Upgrade from the audit revision

Back up the database and stop old API writers before applying migration 003. Slot accounting moves into database triggers. Mixed old and new writers are incompatible. The migration reconciles counters, aborts on incompatible links or over-capacity state and assigns existing non-admin fixtures to evaluation mode. Resolve any invalid rows before retrying. Use a fresh normal database for production.

## Local results

See the [post-audit results](AUDIT_REPORT.md) for the current build. The tables below document earlier revisions.

### Location ingestion after optimization

**The first 100 simultaneous pings met the 50 ms p95 target on both profiles.** The harness restarted only the API before each run, waited for readiness, then created actors and sent real GPS writes. It did not stagger requests or discard the first wave. PostgreSQL and Redis stayed online. The same host, Compose stack, seed 42 and rider count as the previous profiles were used. Results below are milliseconds, measured at commit `634d4bf`.

| Profile | Restart to ready | First 100 p95 | Later p95 | All pings p95 before → after | First offer p95 before → after |
| --- | ---: | ---: | ---: | ---: | ---: |
| [200 over 40 s](benchmarks/cold-start/200.json) | 436 | 37.4 | 36.1 | [82.3](benchmarks/final/200.json) → 36.3 | 98.0 → 100.7 |
| [300 over 120 s](benchmarks/cold-start/300.json) | 475 | 29.2 | 32.0 | [29.4](benchmarks/final/300.json) → 32.0 | 101.4 → 101.9 |

Overall location p95 fell 56% in the 200-order profile and rose 9% in the 300-order profile. The previous 300-order run followed the 200-order run without a restart. The earlier simulator did not separate first-wave percentiles in the full profiles. Treat the overall differences as single-run comparisons. Restart time includes the Compose command, shutdown, startup and readiness polling. The request percentiles exclude this time.

The two profiles delivered 200/200 and 300/300 orders at 4.44 and 2.40 completions/s including drain, matching prior throughput to two decimals. All 24,102 HTTP requests succeeded. Each rider persisted 10 or 26 pings respectively, matching all 3,600 location requests. The database recorded one assignment per order and valid 30-second windows. Across 100 and 273 samples, the harness detected no capacity breaches, counter mismatches or overlapping claims.

### Cold-start investigation

PostgreSQL and Redis both opened connections on the first synchronized requests. In a [temporary instrumented build](benchmarks/cold-start/investigation.json), waiting for a PostgreSQL connection took 54.7 ms at p95 and four Redis quota checks fell back to local limiting. The original build took 115.0 ms at client p95 in that probe. Stage percentiles are independent and cannot be summed. The instrumentation added timing and log calls. Only the exploratory probes, including the writer-count trials, used this instrumentation. All reported simulator profiles used ordinary Docker builds.

[Startup](cmd/api/main.go) now asks pgx to maintain at least 12 connections within the existing 32-connection ceiling. Redis quota commands and GEO pipelines share a bounded pool. The API attempts 12 distinct Redis handshakes within one 300 ms budget before listening. If Redis is unavailable, startup continues and the existing fallback and reconciliation paths remain active.

[Location ingestion](internal/app/locations.go) limits concurrent heartbeat statements to eight per router. Probes with four, eight and twelve writers measured 42.0, 31.6 and 40.4 ms first-wave p95 respectively. Waiters observe request cancellation. A slot covers only the authoritative SQL operation. Every accepted ping still takes the rider lock, applies the timestamp fence, updates freshness, increments the heartbeat version and evaluates parked-job wakeups atomically. The GEO update still follows the commit. Rate-limit rules, capacity checks and the 60-second offline threshold are unchanged.

The [30-order diagnostic](benchmarks/cold-start/diagnostic.json) reproduced the original schedule. Its first-wave p95 fell from [81.6 ms](benchmarks/final/pings.json) to [34.0 ms](benchmarks/cold-start/pings.json), a 58% reduction. The following three waves rose from 31.9, 26.7 and 19.7 ms to 41.4, 34.1 and 33.4 ms. Bounding database concurrency can increase waiting when the pools are already warm. Each wave stayed under the 50 ms target in the rerun.

The [saturation check](benchmarks/cold-start/220.json) also started cold. It measured 42.1 ms first-wave p95, filled all 200 slots, queued 20 orders, and delivered 220/220 with no errors. All 500 pings matched heartbeat increments.

Three additional [API restarts](benchmarks/cold-start/restarts.json) using one order and 100 riders each yielded first-wave p95s of 25.9, 36.4 and 25.1 ms. All three runs used the same seed and fresh actors in separate areas.

### Previous local results

The previous run used [API commit 77419a8](benchmarks/final/) on an ARM64 Mac17,3, 10 CPUs, 24 GiB RAM. Docker Desktop reported 10 CPUs and 16.75 GB memory. PostgreSQL 17.12, Redis 7.4.12 and the Go API ran in Compose. Go 1.26.3 simulator on the host, localhost HTTP, seed 42, ten restaurants, 100 moving riders with two slots each. Runs used distinct coordinates and a timestamp-filtered cohort on one persistent database. Prior actors can remain online in other zones for up to 60 seconds. Local development, monitoring and tests shared the machine. These are individual synthetic runs.

| Profile | Delivered | Release / finish (s) | Requests | Completed/s | First offer p95 (ms) | READY to accepted p95 (ms) | Location p95 (ms) | Peak waiting | Peak slots used |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [Default](benchmarks/final/200.json) | 200/200 | 40 / 45.06 | 6,901 | 4.44 | 98 | 1,002 | 82.3 | 1 | 30/200 |
| [Evaluation](benchmarks/final/300.json) | 300/300 | 120 / 125.07 | 17,201 | 2.40 | 101 | 1,002 | 29.4 | 1 | 15/200 |
| [Saturation](benchmarks/final/220.json) | 220/220 | 10 / 24.10 | 4,441 | 9.13 | 8,488 | 9,334 | 23.8 | 20 | 200/200 |

All three runs had zero HTTP errors and exactly one assignment per order. No invalid windows, unpaid deliveries, unexpected journal sequences, counter mismatches or overlapping claims were detected. Sample counts were 101, 274 and 54. Peaks can miss changes between samples. Database constraints and race tests complement sampling. Evaluation traffic averaged about 138 requests per second including polling. Its first-offer p50/p95/p99 were 55/101/106 ms from server timestamps. Client-observed acceptance includes one-second polling. Release duration excludes initial actor setup and the final simulated delivery drain. The saturation profile held deliveries until second 18.

Evaluation included 11 optimized insertions totaling 13.32 planned km against 21.10 independent km. The simulator moves on synthetic paths, with accelerated pickup and delivery callbacks. Those planned distances are estimates. This workload cannot validate real-world trip savings, traffic or arrival error. Optional OSRM was tested with a controlled HTTP server; a live road-routing service remains unverified. The public Gemini provider and Oracle Cloud HTTPS deployment are verified (see [Live deployment, test logins & feature status](#live-deployment-test-logins--feature-status)).

Before the pool changes the 200-order location p95 missed the 50 ms target. [Baseline](benchmarks/baseline/) p95 was 93.4 ms before consolidating heartbeat writes. In a [separate diagnostic](benchmarks/final/diagnostic.json) after restarting only the API, the [first 100 synchronized pings](benchmarks/final/pings.json) had 81.6 ms p95, followed by 31.9, 26.7 and 19.7 ms. This isolates the burst pattern but does not establish the cause. To reproduce, start a fresh API, run the simulator with `--orders 30 --duration 12s --riders 100 --lat 19.5 --trace /tmp/pings.jsonl` and run `python3 scripts/ping_profile.py /tmp/pings.jsonl 100`.

[Compose smoke evidence](benchmarks/final/smoke.json) includes five SSE updates (243–252 ms after ping responses), admin access and two local model-selected tools. A separate fault exercise, `scripts/redis_recovery.sh`, stops only the local project's Redis service, runs an HTTP lifecycle, brings Redis back and checks the newly created rider's GEO entry. Use it only on an isolated idle development stack. A lost-worker integration test closes the PostgreSQL client mid-reservation, then verifies transaction rollback and lease recovery. The journal is read directly, so there is no separate outbox publisher to recover.

## Review sequence

Start with the authenticated dashboard while the simulator runs. Show the unassigned queue and free slots, then compare one rider's two-stop pairs in the recent batch list. Run the saturation profile to show backpressure. Follow a single order from READY into the jobs table and inspect the guarded update and 30-second deadline. Run the boundary test and lost-connection test. Finish with the SSE reconnect and real model smoke checks. The [progress ledger](PROGRESS.md) records design deviations and remaining external checks.

## AI usage log

| Area | Tooling used | What was done & human verification |
| --- | --- | --- |
| Core architecture, Go backend, migrations & tests | Codex | Implemented HTTP API, JWT auth, state machine, PostgreSQL queue/leases, GiST dispatch, Redis GEO/quotas, SSE gateway, payments, batching, surge, simulator, and race tests; verified with `go test -race`, PostgreSQL 17, Redis 7, and local Ollama `qwen3:0.6b`. |
| Adversarial audit & targeted hardening | Codex | Audited 17 findings, added migration `003.sql` derived slot triggers, bounded exponential backoff for empty searches, batch risk flagging, stress harnesses (`3,000` riders, saturation bursts), and `HANDOVER.md` / `TARGETED_REVIEW.md` / `STRESS_REPORT.md`. |
| Ops dashboard polish (`/ops`) | Codex + Antigravity | Simplified layout to fit 4 panels at `1280×768`, tightened mobile spacing (`320px–1280px`), guarded null/zero batch rows, preserved offline-custody alerts across poll failures, improved map layering; inspected rendered screenshots in Chromium. |
| Cloud deployment, Gemini fix & blind judge audit | Antigravity | Provisioned Oracle Cloud VM (`tomato-live-eval`, Free Trial `E5.Flex` x86_64 after Mumbai `A1.Flex`/`E2.1.Micro` returned out-of-capacity), DuckDNS HTTPS via Caddy, firewall rules, and external `verify.py`. Fixed Gemini parallel `tool_calls` fallback (`parallel_tool_calls: false`, `temperature: 0`), added root landing page (`home.html`), ran a blind black-box judge subagent (104/130 pre-fix) plus live 503-order DB invariant audit, and fixed `OFFER_TIMEOUT` while a replacement offer is pending (verified with `TestSnapshotReason` and live 30 s HTTPS expiry). |

Secrets, private keys, and `.env` files were never pasted into AI chats or committed to Git. All code changes, metrics, and deployment checks were verified by running real commands, tests, and live HTTP requests.
