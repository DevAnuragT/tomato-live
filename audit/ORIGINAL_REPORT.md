# Tomato Live adversarial audit · archived before remediation

This historical report describes the original source and measurements. For the updated implementation and results see [the current report](../AUDIT_REPORT.md).

**Hold sign-off.** The audit identified **3 high, 9 medium and 5 low** findings. The local API completed both required workloads, but the normal workloads missed a dispatch delay, a database integrity gap and an unsupported explanation of lateness. This is an audit of `ef4fdb8e273ed9e847d5262f13565c96b637eb11` on 21 December 2026 UTC. No application, deployment, schema or existing test changes were made. Proposed fixes below are for review only.

The [original brief](../docs/problem-statement.md) governs evaluation. The [architecture](../docs/design/01-architecture-and-technical-specification.md), [plan](../docs/design/02-implementation-and-agent-execution-plan.md), [evaluation strategy](../docs/design/03-evaluation-testing-and-winning-strategy.md) and implementation instructions add design expectations. Deviations from those expectations are distinguished from mandatory failures. Three independent reviewers covered evaluator/backend, concurrency/scale and algorithm/security perspectives. Usage limits interrupted their reviews after preliminary observations. The conclusions below rely on the source and the local checks, without assuming six completed reviews.

[Reproduction instructions](../audit/README.md) · [Evidence directory](../audit/evidence/) · [Independent load recorder](../audit/load.py) · [HTTP probes](../audit/probes.py) · [Transaction tests](../audit/interleave_test.go.txt)

## Findings in review order

**High** indicates a core correctness or explicit integrity guarantee at risk. **Medium** covers reproducible secondary errors or material risks under stated conditions. **Low** covers smaller reliability, evidence and documentation gaps. Source references are relative to the audited revision. Static risks are separated from demonstrated behavior.

### H1 · High · New supply can wait almost 30 seconds for dispatch

**Observed via HTTP and SQL.** `internal/app/actors.go:71–76` inserts an already-online rider without waking parked jobs. `internal/app/heartbeat.sql:23–29` only wakes after a 60-second gap or ≥100 m in a single update. `internal/app/jobs.go:43–50,144–149` bounds retries at 30 s and wakes only 16 jobs within a fixed rectangle. That rectangle also diverges from the configurable radius.

**Reproduce.** Run `probes.py clocks`. Take an order to READY with no riders. At attempt five add a rider exactly at pickup, then ping every five seconds without moving. With 29.86 s of backoff left the database recorded the offer **29.864 s** after rider creation. [Parked job](../audit/evidence/parked.json). Small successive movements across the radius have a similar missed-wakeup risk.

**Proposed fix.** Wake eligible jobs when supply first appears, including seeding. Track cumulative movement or relevant area changes, use the actual search radius and drain eligible overflow in bounded pages. Retain a short fallback retry and recheck nearest eligibility under the existing concurrency protocol.

### H2 · High · Capacity depends on every writer maintaining separate counters

**Observed in rolled-back SQL only.** `migrations/001.sql:4–11,22–34` checks the rider counters and separately enforces one pending offer and one active assignment per order. Nothing binds the counts to actual reservations and active rows. Separate foreign keys also fail to bind the assignment's order and rider to the same offer tuple. The handlers in `internal/app/dispatch.go:97–110,172–191` maintain the counters on the paths tested.

**Reproduce.** Run `TestAuditIndependentSlots` in the overlay. With two paid READY orders, insert two distinct accepted offers and matching active assignments for one capacity-one rider inside a transaction. SQL admitted **two active rows, stored active count zero**. Roll back. The distinct-offer same-order control hit `one_active` with SQLSTATE 23505. [Overlay log](../audit/evidence/interleave.log). No overbooking through the HTTP API was observed. The failure is against the explicit database-level guarantee.

**Proposed fix.** Make reservation and assignment share a unique per-rider slot, or enforce the transitions with database procedures and constrained write privileges. Tie assignment identity to a composite offer key. Reconcile existing counters before migration and avoid charging both the procedure and application.

### H3 · High · Delay explanations assert a timeline unsupported by the order

**Observed with a real model.** `internal/app/orders.go:102–112` permits a mock deadline before creation. `internal/app/tracking.go:46–57` tests whether it has passed. `internal/app/support.go:16–46,190–225` maps an overdue READY order with an assigned rider to DELIVERY_DELAY without checking the pickup or deadline history.

**Reproduce.** Run `model_check.py`. Set `promised_at` to 2020, pay, mark READY and assign without pickup. Ask why it is late. The model selected `get_delay_reason`. The server said “The promised time passed while delivery was in progress.” The deadline preceded even creation. Admin returned the same code. The reported READY status was correct. [Provider and answer trace](../audit/evidence/model.json).

**Proposed fix.** Compare the promise with creation, ready, assignment and pickup event times. Reject impossible promises where appropriate. When attribution is uncertain, say only that the order is overdue and give its current stage. Test promises that expire before and after each transition.

### MED-1 · Medium · A delayed timestamped ping can replace a newer untimed fix

**Observed.** `internal/app/locations.go:18–38,77–89` permits both modes. `internal/app/heartbeat.sql:14–22` keeps the previous client watermark on untimed writes while advancing location and server freshness.

**Reproduce.** In `probes.py security` submit latitude 30.001 at T−20 s, a current untimed fix at 30.002, then delayed 30.003 at T−10 s. The last write returned 200 and persisted 30.003 at heartbeat 4. [Access and validation](../audit/evidence/access.json). Pure untimed acquisition order is documented. This case mixes modes.

**Proposed fix.** Define an ordering policy across modes, preferably a monotonic session sequence or explicit mode transition. Fence older timestamped writes after an untimed observation with a documented clock-skew policy. Rejected fixes must leave freshness unchanged.

### MED-2 · Medium · ETA and displayed coordinates can come from different reads

**Observed under a forced interleaving.** `internal/app/tracking.go:46–68,139,193` reads a snapshot then `internal/app/route.go:49–58` independently fetches the latest route, speed and position. Support uses the same helper.

**Reproduce.** Run `TestAuditSplitSnapshot`. Read a frame at latitude 0, heartbeat 1 and ETA 208 s. Commit a ping at 0.020 before adding ETA. The old frame acquired the new heartbeat's **624 s** ETA while keeping its original position and version. [Overlay log](../audit/evidence/interleave.log). This schedules the actual functions directly. The three normal live ping samples did not expose the race.

**Proposed fix.** Read route, speed and position with the authorized assignment in one snapshot. Compute ETA from those values outside locks. Alternatively discard a result if the assignment, route or heartbeat version no longer matches.

### MED-3 · Medium · Missing surge data confers the maximum surge component

**Observed and source-reviewed.** `internal/app/surge.go:23–25,87–100` evaluates `least(2,ratio)` before applying the default. In PostgreSQL a missing ratio here yields 2. The initial score omits urgency. On stale-zone refresh the ratio resets while the radius still blends in the obsolete ratio.

**Reproduce.** Compare `SELECT coalesce(.1*least(2,NULL::float8),0),.1*least(2,0)`. Result 0.2 versus 0. Run `probes.py surge` in an unused cell. Four initial jobs showed 0.5 km and priority 0.2000 before the forecast. After refresh they showed 2 km and 0.2016. [Plans and expression](../audit/evidence/plans.txt) · [Live surge](../audit/evidence/surge.json). For the stale case evaluate the update with old ratio 10 and new ratio 0 after 30 s. It stores zero with a 2 km radius.

**Proposed fix.** Default the ratio before clamping. Compute one effective ratio and derive both radius and priority from it. Apply urgency at enqueue and check missing, quiet, stale and high-pressure cells in ordering tests.

### MED-4 · Medium · Planned batches are invisible to the rider and can diverge from service

**Observed.** `internal/app/batch.go:71–110` computes and records a plan. `internal/app/dispatch.go:105–117,150–165`, `internal/app/orders.go:24–36,149–181` and `internal/app/route.go:24–46` expose order-level actions and remove stops independently. Only ops sees recent batch paths (`internal/app/metrics.sql:10–12,24–25`). An infeasible plan silently appends stops without a late-risk marker.

**Reproduce.** Run `probes.py batch`. Two orders had a four-stop plan with 50% estimated savings and 435/405 s ETAs. Acceptance returned only the required IDs. Pick up and deliver the last planned drop first. Both transitions succeeded. [Batch trace](../audit/evidence/batch.json). Flexible physical reporting is documented. The gap is operational guidance and evidence of actual savings, not an illegal state transition.

**Proposed fix.** Preserve evaluator response shapes. Give the assigned rider an authorized, versioned view of the remaining sequence, update predictions on deviations, record fallback risk and distinguish planned from realized outcomes.

### MED-5 · Medium · Assignment history can make ordinary order operations progressively more expensive

**Query plan observed, scale impact inferred.** `internal/app/orders.go:34–36,65,136,204,216` reads ACTIVE or DELIVERED rows, including around transitions under the order lock. The partial indexes in `migrations/001.sql:29–34` cover ACTIVE only or index other keys.

**Reproduce.** Run `EXPLAIN (ANALYZE,BUFFERS) SELECT rider_id::text FROM assignments WHERE order_id=(SELECT id FROM orders WHERE pickup_lat=18.9 LIMIT 1) AND state IN ('ACTIVE','DELIVERED') LIMIT 1`. The [small-table plan](../audit/evidence/plans.txt) scanned assignments and discarded 73 rows in a fast 0.098 ms query. An order without an assignment requires exhausting the search. This is a missing access path, not evidence of an observed timeout.

**Proposed fix.** Index the lookup by order with the same predicate and include rider ID, or split current and historical lookups. Compare new, active and delivered plans at representative retained volume.

### MED-6 · Medium · Per-stream polling competes with dispatch for database connections

**Static capacity risk.** `internal/app/tracking.go:72–91,143–170` permits 512 subscribers and rechecks auth and a multi-subquery snapshot every 250 ms per stream. A global event ID gap also triggers a history query even when intervening events belong to other orders. `cmd/api/main.go:46` caps the shared pool at 32.

**Reproduce.** Connect two subscribers to one idle nonterminal order. Count snapshot executions over ten seconds. The timer schedules approximately 80 reads between them, up to 2,048 per second at the process cap before additional ETA/history reads. This is arithmetic on the code path, not a measured 512-stream test.

**Proposed fix.** Coalesce work by active order, notify on committed changes with periodic reconciliation, and reserve pool capacity for order writes. Keep per-viewer authorization, deadlines and snapshot recovery. Measure pool waits, stream delays and goroutines during a soak.

### MED-7 · Medium · Worker search, queue selection and forecasts scale with unrelated rows

**Static risk with small query plan.** `internal/app/jobs.go:61–67,126–143` joins and sorts due work and computes trigonometric distances within a latitude strip at each expansion. Redis GEO receives updates (`internal/app/locations.go:94–150`) but does not narrow this search. `internal/app/surge.go:54–60` truncates several input sets without deterministic coverage. `internal/app/recovery.go:34–47` takes up to 128 stale records per pass, pending first.

**Reproduce.** Explain the candidate SELECT from `jobs.go` with no available worker claim. The [observed plan](../audit/evidence/plans.txt) has a sort before row locking and no due rows. Compare with a backlog of due jobs and riders at the pickup latitude but distant longitudes. Inspect the forecast after more than 4,096 waiting orders or 16,384 live riders. The large fixtures were not run. Limits on result counts do not cap scanning or guarantee coverage.

**Proposed fix.** Benchmark indexed urgency tiers, a two-dimensional authoritative spatial prefilter followed by exact distance, and deterministic cursors or incremental zone updates. Preserve exhaustive nearest selection and stale-cache safety. Budget recovery fairly across both work classes.

### MED-8 · Medium · Evaluation settings need an isolated trust boundary

**Deployment risk, not a failed HMAC check.** `internal/app/actors.go:25–76` permits up to 5,000 actors per role per enabled unauthenticated request. `internal/app/platform.go:37–46,127–131` and `internal/app/limits.go:61–78` rate the public hooks by immediate peer, not actor count, and authenticate before charging protected requests. `deploy/Caddyfile:6–11` forwards requests from a common proxy. `internal/app/payments.go:18–46` trusts the configured key, which the evaluation brief intentionally makes public.

**Reproduce.** In the disposable evaluation environment use the documented seed and valid signed fixture from `probes.py security`. No private credential is needed for those two operations. Inspect the per-request bucket and proxy peer. The large actor counts and shared-proxy exhaustion were not load-tested. This cannot establish payment authenticity outside the evaluator sandbox.

**Proposed fix.** Preserve the exact evaluation interface in a separate disposable environment. Disable seeding and use a private provider key with separate data in any real deployment. Apply trusted-edge quotas for failed authentication and actor creation cost. Do not trust arbitrary forwarded addresses.

### MED-9 · Medium · Free text can leave the service with personal details

**Static privacy risk.** `internal/app/support.go:55,79–83,94–102` applies a pattern for email, numbers, long identifiers and bearer values before sending the remaining question to the configured provider. Ordinary names and address words survive.

**Reproduce.** Evaluate the redaction expression on the synthetic text “Meet Alex at Orchard Lane”. All words remain. The audit used a local model. No customer data or external disclosure was tested.

**Proposed fix.** Minimize provider input to the necessary intent, use a trusted processing boundary and test representative multilingual personal data. Document retention and disclosure before enabling a hosted endpoint.

### L1 · Low · Equivalent default destinations can conflict on retry

**Observed.** `internal/app/orders.go:87–136` hashes the request before SQL resolves the default address. `README.md:40,53` describes semantic retries and customer-location defaults.

**Reproduce.** Run `probes.py security`. Omit the delivery location, then repeat with the same key and explicit coordinates equal to the customer seed. The responses were 201 then 409. No duplicate was created. [Validation results](../audit/evidence/access.json).

**Proposed fix.** Hash the effective canonical destination or document field presence as part of request identity and test that policy.

### L2 · Low · Startup failure returns a successful process exit

**Observed.** `cmd/api/main.go:98–115` starts workers before binding, logs a listen failure, cancels and exits normally.

**Reproduce.** With only the disposable stack running, execute `docker compose exec -T api api` and check the exit status. It logged `bind: address already in use` and returned 0.

**Proposed fix.** Bind first, announce readiness after success and propagate startup errors as nonzero exit codes after cleanup.

### L3 · Low · Existing tests do not isolate several guarantees

**Test review.** `internal/app/invariants_test.go:39–40,46–69` reuses the same unique offer when testing duplicate assignment, then separately simulates connection loss and advances the lease manually. `internal/app/bonus_test.go:56–71` exercises one router with empty location bodies. `internal/app/dispatch_test.go:93–115,160–190` runs real handlers against seeded jobs, but the deadline test sleeps without proving the blocked goroutine reached the lock in time.

**Reproduce.** Compare those fixtures with the overlay's distinct offers, the two-container quota test, and the SIGKILL case below. The duplicate insert could fail on offer uniqueness alone. A delayed goroutine could start after expiry and still satisfy the expected rejection.

**Proposed fix.** Assert SQLSTATE and constraint name with distinct valid offers, synchronize on actual lock waits, and retain end-to-end tests with valid writes, two API processes and natural lease expiration.

### L4 · Low · Benchmark labels and history checks leave room for false positives

**Static evidence gap.** `scripts/benchmark.py:12,72,92–94,100–105` labels the API with the caller's Git HEAD without verifying the serving image. It groups only existing journal rows. `cmd/simulator/main.go:187–209,258–290` moves riders on synthetic paths and reports pickup and delivery using timers, with extra time to drain.

**Reproduce.** Compare the harness label with the running image identity. Evaluate its history aggregation on an order with zero events using an empty event CTE. That order forms no group and contributes zero invalid histories. Compare the 120 s cutoff with final delivery in [independent checks](../audit/evidence/verified.json). No missing history was found in these four runs.

**Proposed fix.** Record an image digest and embedded revision, drive validation from every cohort order with null-safe comparisons, and publish deadline counts separately from drain totals. Use a route-following workload for realized batch savings or ETA accuracy.

### L5 · Low · Interactive documentation depends on an external script

**Static dependency.** `internal/app/operations.go:28–30` loads pinned Swagger assets from a CDN without integrity metadata.

**Reproduce.** Fetch `/docs` and inspect script and stylesheet URLs. Blocking that CDN prevents interactive rendering. The local specification and raw JSON fallback remain available. Browser rendering was not verified.

**Proposed fix.** Serve pinned local assets or add integrity checks and a restrictive policy while keeping the local JSON fallback.

## Measured workload results

Real Docker Compose services on Linux arm64, PostgreSQL 17.12 and Redis 7.4.12, host Mac17,3 with 10 CPUs, 24 GiB and Go 1.26.3. The disposable API image ID was `sha256:6252c850ca81b24d6833e46d4ccc3f4c5284aef4bdb48fc1e7c8e50015858d68`. Local HTTP, four workers, 3 km maximum, unmodified `cmd/simulator`, seed 42, 10 restaurants, 100 riders with capacity two. The first pair shared a running API. Each cold run restarted only the API, waited for PostgreSQL and Redis readiness and then seeded actors. The database, Redis and machine remained warm. Distinct test areas kept earlier riders outside dispatch range.

| Quantity | [200 warm](../audit/evidence/200.json) | [300 warm](../audit/evidence/300.json) | [200 cold](../audit/evidence/cold-200.json) | [300 cold](../audit/evidence/cold-300.json) |
|---|---:|---:|---:|---:|
| Restart to ready, ms | — | — | 398.57 | 484.89 |
| Release window, s | 40 | 120 | 40 | 120 |
| First to last create response, s | 39.802 | 119.604 | 39.801 | 119.600 |
| READY / accepted / delivered by cutoff | 200 / 195 / 170 | 300 / 298 / 285 | 200 / 195 / 170 | 300 / 298 / 285 |
| Final paid and delivered | 200 | 300 | 200 | 300 |
| Elapsed including drain, s | 45.061 | 125.061 | 45.063 | 125.098 |
| Completions per second including drain | 4.438 | 2.399 | 4.438 | 2.398 |
| HTTP requests / failures | 6,901 / 0 | 17,201 / 0 | 6,901 / 0 | 17,201 / 0 |
| Pings / moving riders | 1,000 / 100 | 2,600 / 100 | 1,000 / 100 | 2,600 / 100 |
| Samples / peak jobs incl. expiry / peak waiting | 150 / 5 / 1 | 413 / 3 / 1 | 151 / 6 / 2 | 411 / 4 / 2 |
| Sampled peak occupied slots of 200 | 30 | 15 | 30 | 15 |
| Reconstructed peak per rider | 2 | 2 | 2 | 2 |
| Logged optimized insertions | 8 | 8 | 6 | 7 |
| Duplicate assignments / bad windows / sampled counter mismatches | 0 / 0 / 0 | 0 / 0 / 0 | 0 / 0 / 0 | 0 / 0 / 0 |

**The two-minute distinction matters.** Both 300-order runs created all orders and reached READY by 120 s. By then the client had 298 accept responses and 285 deliveries. The last deliveries took about another five seconds. This meets a two-minute input window. It does not demonstrate 300 completed deliveries in that window. [Cutoff and journal verification](../audit/evidence/verified.json).

| Latency in ms | 200 warm | 300 warm | 200 cold | 300 cold |
|---|---:|---:|---:|---:|
| First 100 locations p95 | 19.28 | 18.28 | 41.10 | 41.62 |
| Subsequent locations p95 | 36.82 | 33.73 | 39.20 | 35.26 |
| All locations p50 / p95 / p99 | 21.05 / 36.57 / 40.38 | 19.58 / 33.13 / 59.62 | 25.59 / 39.86 / 44.83 | 22.08 / 36.56 / 42.59 |
| READY HTTP p95 | 4.13 | 3.85 | 4.33 | 4.63 |
| Accept HTTP p95 | 11.47 | 12.18 | 13.39 | 11.25 |
| DB READY to offer p50 / p95 / p99 | 51.17 / 98.41 / 104.23 | 52.87 / 101.16 / 105.40 | 51.75 / 98.42 / 102.56 | 51.28 / 100.25 / 103.57 |
| Client READY response to accept response p95 | 1,002.57 | 1,003.61 | 1,004.03 | 1,001.24 |

The 300-order profile releases 2.5 orders/s versus 5/s for 200, explaining why more total orders can produce lower occupancy. The roughly one-second acceptance p95 includes one-second inbox polling. First-wave cold p95 was below 50 ms in both samples, but higher than the previous [200](../benchmarks/cold-start/200.json) and [300](../benchmarks/cold-start/300.json) cold results of 37.4 and 29.2 ms. Warm 300 p99 exceeded 50 ms. These are individual runs, not a guarantee, a sustained capacity test or proof of a regression.

**Independent checks.** The recorder recalculated nearest-rank HTTP percentiles from client traces, excluded non-HTTP `offer_seen` telemetry, and used PostgreSQL continuous percentiles for READY-to-offer. A read-only query sampled counters and occupancy about every 250 ms plus query overhead. Jobs and waiting counts were stack-wide. The other load cohorts had drained. Elapsed time starts after the initial wave. Logs include setup-inclusive wall time separately. [verify.py](../audit/verify.py) checked every order against the journal, including missing histories. Each order had one accepted offer and one distinct assignment with matching IDs, a 30 s window, assignment before expiry and an end time. This permits reconstructing occupancy from offer creation through assignment end for these cohorts. Heartbeat increments matched ping counts and all 100 riders per run ended away from their starting coordinates. No full location history exists to re-rank every offer retrospectively. Sampled peaks can miss brief spikes.

**Audit harness corrections.** An initial 200-order pilot was excluded after the parser treated observation records as HTTP. Both measured profiles were then run afresh. The SSE reader was adjusted to consume trailing whitespace before EOF. The model observer initially required a function even on the adversarial prompt. The final check requires actual named calls on both required questions and reports fallback separately. The two-container quota probe initially counted an extra setup ping and was rerun with fresh actors. Only audit scripts changed.

## Adversarial execution record

| Check | Actual outcome |
|---|---|
| [Repository suite](../audit/evidence/suite.txt) | `go test -race -count=1 -v ./...` with real services and live LLM enabled. 25 passed, zero skips or race reports. The database deadlock statistic for the disposable tomato database was zero at the end. This does not prove all interleavings safe. |
| [Independent overlay](../audit/evidence/interleave.log) | Two deliberately asserted invariants **failed**, one uniqueness control passed. Uses repository fixture setup with new interleavings and SQL. No production file replaced. |
| [Auth, validation, payments and idempotency](../audit/evidence/access.json) | 40 concurrent creates yielded one 201 and 39 identical-ID 200 responses. Changed total returned 409. Of 40 signed duplicates one returned 200 and 39 returned 409. A second event for the paid order returned 409. Tampered raw whitespace and timestamps ±360 s returned 401, mismatched amount 409, payment stayed pending. Missing or invalid JWT returned 401. Foreign order read returned 403, track and support 404. Wrong restaurant, rider resources and admin metrics were denied. Fractional, nonpositive, boolean and null totals, missing longitude and latitude 91 returned 400. Sampled API errors contained code, message and request ID. |
| State machine | Unpaid acceptance and skipping directly to READY returned 409. Customer cancellation after acceptance returned 403. Restaurant cancellation produced REFUND_PENDING. All 1,000 measured orders followed the full order event sequence including the second PLACED event for payment. |
| [Two live API containers](../audit/evidence/replicas.json) | An equal-distance tie selected the lower ID. Two nearby capacity-one riders filled, a rider about 2.45 km away received work, one about 3.34 km away did not. With 11 orders, 32 repeated accepts across both processes left one assignment, two reservations and eight parked jobs. Cancellation freed every slot. |
| [Real expiry](../audit/evidence/expiry.json) | Nearer rider still held the only offer after 28.8 s. Both windows were exactly 30 s. The next offer was created 30.086 s after the first. The late attempt returned 409 OFFER_EXPIRED. Second rider accepted. |
| [Offline and reconnect](../audit/evidence/offline.json) | At 59 s both assignments remained. Pre-pickup revocation occurred after 60.594 s of silence. Backup accepted. The returning rider got 403 on revoked pickup. In-custody food remained assigned with stale tracking and null ETA. Reconnection allowed delivery of the retained order. |
| [Worker crash](../audit/evidence/crash.json) and [Redis loss](../audit/evidence/redis.json) | [recovery.py](../audit/recovery.py) observed the lease and a blocked reservation before SIGKILL of the disposable API. No offer persisted before restart. Natural lease recovery yielded one offer 5.034 s after READY, one assignment and no stranded reservation. With Redis stopped, a separate order completed, then GEO repopulated after restart. |
| [Owner SSE](../audit/evidence/sse.json) | Real text/event-stream initial unassigned snapshot, assignment, pickup and three five-second pings. Request-to-frame times 249.56, 247.10 and 249.19 ms. ETA fell 287 → 227 → 164 s. Heartbeat advanced 2 → 3 → 4 under the same journal version. Reconnection returned the current snapshot, then an intermediate PICKED_UP frame and DELIVERED followed by EOF. This demonstrates resync, not replay of every missed GPS point. |
| [Ollama](../audit/evidence/model.json) | [Pass-through observer](../audit/model_check.py) recorded four tool definitions and genuine `qwen3:0.6b` structured selections of `get_tracking_eta` and `get_delay_reason`. Foreign access made zero provider calls. A prompt requesting a false DELIVERED result produced no selection, triggered labeled fallback and preserved READY. The server renders fixed templates over authorized database facts. H3 concerns the meaning of one template. |
| [Batch](../audit/evidence/batch.json), [surge](../audit/evidence/surge.json) and [quota](../audit/evidence/limit.json) | Repeated accepts across two orders produced exactly two assignments. Both received distinct planned ETAs. A forecast widened the initial radius and still selected the nearest rider. 120 valid writes succeeded before a 429 with Retry-After 5. A write succeeded after 650 ms. The shared bucket also rejected write 121 across [two processes](../audit/replicas.py). |

## Requirement-by-requirement compliance

“Observed” applies only to the cases run. “Partial” means a working path has a documented gap. “Unverified” means execution evidence is absent. No judge score is inferred. The four files under `docs/` matched the supplied originals byte for byte.

### Exact public contract and evaluator hooks

| Required method and path | Checked contract and result |
|---|---|
| `POST /api/eval/actors` | Observed with `EVAL_ACTORS_ENABLED=true`. Sent riders, restaurants, customers, near with lat/lng, and rider_capacity. Asserted exact three arrays, actor id/token, capacity only for riders. Zero-rider fixtures worked. Disabled branch is source-reviewed at `internal/app/actors.go:25–29`. |
| `POST /api/orders` | Observed Bearer customer with Idempotency-Key, restaurant_id and total. 201, 200 retry and 409 conflict. Response includes id, status and total. L1 qualifies semantic equivalence. |
| `POST /api/orders/{id}/status` | Observed JSON status transitions by restaurant and rider with paid gate, invalid transitions and cancellation checks. READY enqueues in the same transaction, `internal/app/orders.go:225–240`. |
| `POST /api/riders/{id}/location` | Observed lat/lng updates, optional speed and timestamp, rider ownership, invalid data and 429. See mixed-mode finding. |
| `GET /api/riders/{id}/offers` | Observed exact `{"offers":[{"offer_id":…,"order_id":…}]}` structure, empty array and ownership checks. |
| `POST /api/riders/{id}/offers/{offerId}/accept` | Observed empty-body acceptance, duplicate success for the same assignment, foreign-offer denial and late 409. |
| `GET /api/orders/{id}` | Observed id, status, total and payment state. Unauthorized requests rejected. |
| `GET /api/orders/{id}/track` | Observed authenticated SSE, live data, fresh snapshot after reconnect and terminal close. Snapshot consistency is partial. |
| `POST /api/payments/webhook` | Observed exact id, type `payment.succeeded`, data.order_id and data.amount. `X-Signature: t=<unix seconds>,v1=<hex>` computed with HMAC-SHA256 over timestamp, dot and raw bytes using the brief's public fixture from PAYMENT_WEBHOOK_SECRET. Duplicates, raw tampering, clock and amount failures exercised. |
| `POST /api/support/ask` | Observed customer order_id and question, authorized DB lookup, actual model calls for both required intents. Admin reason endpoint exercised. See H3. |
| `GET /docs` | Observed HTML and Swagger bootstrap. `/openapi.json` matched `internal/app/openapi.json`. Offline OpenAPI validator passed. No claim of exhaustive schema conformance for every response or browser rendering. See L5. |
| Public GitHub repository created after unlock | **Unverified / outstanding.** No configured Git remote. Kept local as instructed. Publication and creation time have no local verification. |

### Core, engineering and bonus checklist

| Brief item | Assessment | Evidence and limits |
|---|---|---|
| Architecture and city scale | Partial | One deployable with handlers, four asynchronous workers, SQL queue, heartbeat module and SSE. Real restart recovery passed. No sustained 50,000-order day, high-density fleet or production-volume retention test. |
| M1 · JWT, roles, input, error envelope | Observed locally | Customer, rider, restaurant and admin tested. `internal/app/auth.go:24–44` checks HS256, issuer, expiry, subject and role. Sampled failures used the same error object. Deployment isolation and privacy concerns remain. |
| M2 · legal lifecycle, cancellation and idempotency | Observed with caveat | Paid progression, denial cases, REFUND_PENDING, races and journal coverage. L1 concerns representation-equivalent retries. No actual refund provider is required by the mock contract. |
| M3 · five-second pings, storage and 60 s cutoff | Partial | PostgreSQL latest position plus Redis GEO, real movement and recovery. Mixed timed/untimed freshness defect. Eligibility cutoff and periodic cleanup are distinct. |
| M4 · nearest, seconds, timeout, capacity and no duplicates | Partial | Near/far, tie, radius, reservations, expiry, two processes and 300-order inputs tested. H1 failed the rapid response expectation for newly available supply. H2 limits the database guarantee. |
| M5 · live customer location, status and ETA | Partial | Streaming and decreasing ETA demonstrated. Forced read race failed. Road accuracy and high fan-out remain unverified. |
| M6 · signed mock payments and paid gate | Observed locally | Valid, invalid and duplicate cases, amount matching and prepayment rejection. Public evaluation key requires isolation. |
| M7 · grounded AI plus ops delay classification | Partial | Genuine selections, authorization before provider call and preserved status. Unsupported delay explanation in H3. Hosted provider unverified. |
| G1 · race integration tests | Observed | Existing real PostgreSQL/Redis suite and independent overlay, parallel HTTP, replica and process recovery tests. See L3. |
| G2 · 200 orders, 100 moving riders | Observed | Both 200-order runs delivered 200 with 100 moving riders and 1,000 location writes each. |
| Evaluation · 300 orders, 100 riders over two minutes | Observed for arrivals | Both windows contained 300 creations and 300 READY responses. Zero duplicate assignments through drain. 285 deliveries at cutoff. Evaluator's private driver was unavailable. |
| Engineering · tests, deployment, documentation | Partial | Docker build, migrations, local readiness, tests and OpenAPI checked. `deploy/compose.yaml:1–37` and `deploy/Caddyfile:1–12` specify managed service URLs, Caddy HTTPS, SSE flushing and restart policy. Public TLS, real proxy behavior and uninterrupted hosted workers are unverified. |
| Bonus · two-order batching | Partial | Actual optimizer, recorded route and per-customer ETAs. No measured trip savings or rider-facing plan. |
| Bonus · surge-aware assignment | Partial | Actual H3 forecast, radius and priority change. Missing or stale signal handling is incorrect. |
| Bonus · rate limiting | Observed | Shared Redis quota, refill, 429 and two containers verified. Redis outage permitted delivery. Adaptive overload and globally exact outage quotas are unverified. |
| Optional dashboard | Source-reviewed | `internal/app/dashboard.html` uses admin data and `internal/app/metrics.sql`. No visual or sustained browser session tested. |

### Algorithm fidelity against the agreed design

All source paths in this table are under `internal/app/`. Changes listed here describe the difference from the design. The mandatory problem statement does not prescribe those internal mechanisms.

| Design | Implementation and verification |
|---|---|
| A1 sequential dispatch | `jobs.go:92–169` uses recursive 0.5/1/2/3 km expansion with an adjusted initial radius, spherical PostgreSQL ranking, attempt rounds, reservations, rechecks and cooldown. Redis GEO is maintained separately. Wall-clock, radius and tie tests passed. H1 affects supply wakeups. |
| A2 ranking | `jobs.go:126–143` sorts by distance and ID among fresh, untried riders with free slots. No weighted or road-time ranking in production, consistent with mandatory nearest-first. |
| A3 hybrid routing | `osrm.go:28–102` contains a real optional directional Route request, approximate 30 s cache, 4,096-entry reset, eight-flight cap, 150 ms timeout, cooldown and geometric fallback. No Table matrix batching. `osrm_test.go:10–35` uses a controlled HTTP server. Actual OSRM and map coverage unverified. |
| A4 constrained batching | `batch.go:11–110` interleaves precedence-respecting stops, minimizes distance, requires 15% savings, caps detour at 20% and charges delay against remaining, lifetime and promise budgets. Real batch observed. Planning occurs under a rider lock and append fallback lacks risk reporting. |
| A5 adaptive ETA | `heartbeat.sql:9–19`, `route.go:49–62` and `osrm.go:93–102` use a 0.2 speed EMA, bounds, remaining stops and 30 s service buffers. A high inferred speed does not update the EMA but the point still moves. No polyline progress, sustained-deviation detection or zone-speed adjustment. Observed dynamic ETA with the geometric path. |
| A6 predictive surge | `surge.go:11–100` actually aggregates H3 resolution 8 cells, recent five-minute arrivals and releases, queued demand and capacity every ten seconds. Uses smoothing and radius bands. Periodic capped SQL replaces incremental counters. No explicit hysteresis or surge-specific batching preference. |
| A7 durable priority queue | `jobs.go:61–115,144–149` and `surge.go:94–100` implement SKIP LOCKED, a five-second lease, token fence, exponential retry, urgent age tier and periodic priority refresh. Aged jobs order by ready time then score and ID. Age doubles as freshness. Crash recovery verified. |
| A8 concurrency | `dispatch.go:53–117` and `platform.go:101–115` use order/rider/offer locks, post-lock database time, conditional reservation conversion, transaction retries and a journal. Route computation is serialized under the rider lock instead of optimistic planning. In-process notification is replaced by direct journal reads. No external routing or model request found in this critical transaction. H2 remains. |
| A9 offline recovery | `recovery.go:11–94` polls PostgreSQL each second, rechecks under lock, releases or revokes before pickup and retains custody after pickup. Redis sorted sets are maintained but do not drive recovery. Recovery and reconnect tested with actual silence. |
| A10 limiting | `limits.go:20–78` uses Redis TIME and atomic Lua with TTL plus bounded per-process fallback. Quotas are fixed per endpoint and burst equals refill per minute. No adaptive pool reservation or runtime quota tuning. The live shared quota worked. |

## Evidence boundaries and remaining verification

- Looked for TODO, FIXME, stub, mock, fake, placeholder, panic and unimplemented markers in tracked production code and reviewed routing, payment, model, queue and simulator paths. No hardcoded successful order or dispatch response was found. The dashboard input placeholder at `internal/app/dashboard.html:32` is UI text. Mock pricing and test signing are intentional. The provider-choice test in `internal/app/realtime_test.go:157–188` uses a controlled endpoint. The live pass-through trace is the separate evidence for actual model selection.
- Caches, quota storage, stream count and optional provider concurrency have explicit bounds. No long-running heap, goroutine, socket, backpressure or table-retention study was performed. A lack of observed deadlocks or failures in these runs does not rule out leaks, starvation or rare races.
- No public repository, deployment, third-party model credentials, real payment provider, production traffic, routing service or private evaluator infrastructure was used. Tests targeted synthetic local actors. No external security testing was performed.
- Review H1–H3 first. Every remedy above is a proposal. Application changes and publication remain on hold.
