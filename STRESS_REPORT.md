# Tomato Live · dispatch and tracking under load

> **Historical baseline.** The [targeted follow-up](TARGETED_REVIEW.md) covers the revised retry and batching policies, identifies the host sleep behind the interrupted run and compares the same profiles. This baseline describes the earlier build.

22 December 2026 · [Reproduction](scripts/stress/README.md) · [Raw measurements](benchmarks/stress/) · [Original brief](docs/problem-statement.md)

**Keep PostgreSQL ranking and the strict offer policy.** At 3,000 active riders the spatial query averaged 0.934 ms during dispatch. Rider polling, exhausted slots and synchronized client arrivals produced much larger delays. The batching concern is real for ordinary sequential service. The optimized path has explicit safeguards, but the system cannot guarantee that every capacity assignment meets them. No production code, migrations, configuration defaults or concurrency rules changed in this review.

## Fleet and location ingestion

One local Docker Compose API with PostgreSQL 17.12 and Redis 7.4.12, Docker Desktop with 10 CPUs and 16.75 GB memory, loopback HTTP. The driver compared the running image input manifest with the checkout before and after each completed workload. The JSON records image, manifest and HEAD `214323e`. Test files were uncommitted. Single synthetic runs with a shared host, warm services, one dense pickup center, ten restaurants and two slots per rider. Seed 42 controls positions. Scheduling, generated IDs and jitter vary.

[3,000-rider run](benchmarks/stress/fleet.json) · [occupancy](benchmarks/stress/fleet-samples.json) · [plans](benchmarks/stress/rank.json)

| Location phase | HTTP 200 | Successful/s incl. drain | p50 ms | p95 ms | p99 ms | Max ms |
|---|---:|---:|---:|---:|---:|---:|
| Initial barrier | 3,000 | — | 415.947 | 616.427 | 628.768 | 632.154 |
| Pings only, 30 s | 18,000 | 599.67 | 1.231 | 1.788 | 3.256 | 24.992 |
| Mixed, 60 s | 36,000 | 599.48 | 1.147 | 2.054 | 4.352 | 121.453 |
| Reconnect barrier | 3,000 | — | 362.476 | 487.711 | 493.349 | 496.826 |

The open-loop schedule offered 600 pings/s, one per rider every five seconds, with launch lag p95 of 0.188 and 0.157 ms. Mixed traffic added 600 inbox polls/s, 300 READY releases at 10/s, immediate acceptance on observation and 12 seconds of custody. All 3,000 distinct authenticated riders stayed fresh in 179 samples. Each committed exactly 19 pings before the 61 s silence. Freshness then fell to zero and recovered to 3,000 in 657 ms including scheduling. All 60,000 writes reconciled by version. The client limited ordinary HTTP to 300 simultaneous connections. Barrier timings include connector waits from request start, exclude earlier task scheduling and exceed 50 ms at p95. This tests 3,000 active riders, without claiming 3,000 simultaneous sockets or cold API performance.

All 300 orders delivered. READY to first offer p95 was 94.26 ms, READY to assignment 4.974 s and accepted offer creation to assignment 4.934 s. Accept HTTP p95 was 7.29 ms. The five-second inbox cadence explains most of this gap. Peak occupancy was 161/6,000. An experiment with staggered polling and reconnect jitter is a better first step than replacing the spatial index. Measure added request volume and offer observation delay together.

### Where database time went

| Mixed SQL measured by pg_stat_statements | Calls | Total execution ms | Mean ms |
|---|---:|---:|---:|
| Heartbeat | 36,000 | 2,978.54 | 0.0827 |
| Inbox | 36,000 | 670.48 | 0.0186 |
| Candidate ranking | 300 | 280.18 | 0.9339 |
| Candidate lock and recheck | 300 | 4.31 | 0.0144 |
| Queue claim | 2,675 | 87.72 | 0.0328 |

Counters are statement deltas across the database, excluding planning and client transit. Concurrent execution times can overlap. Some background work crosses phase boundaries. Heartbeats generated about 20.2 MB of WAL in the mixed interval. The four workers made 1,192 claims in 30 s without READY traffic. Monitor write amplification, pool waits and polling before changing the ranking store.

The [exact SELECT](scripts/stress/rank.py) extracted from [jobs.go](internal/app/jobs.go#L123) used the available_position GiST index. During the quiet window with all 3,000 still fresh, 100 prepared reads per location gave client p95 of 1.476 ms at center, 0.554 ms near the edge and 0.555 ms for an empty area. These warm, repeated probes use a synthetic order with no offer history. They exclude reservation and concurrent movement.

Redis GEO is maintained [after authoritative writes](internal/app/locations.go#L103). Dispatch instead uses one PostgreSQL snapshot, expanding bounding boxes, spherical distance, stable ID tie-breaking, freshness, capacity and prior-offer filtering. It rechecks the winner under lock with a heartbeat fence. This differs from design A1 but satisfies the original storage choice. A stale GEO shortlist could omit a closer eligible rider. Only revisit after sustained, multi-zone tests show ranking materially delays offers. Compare shadow results against authoritative winners, including missing GEO entries, full riders and boundary ties. There was no Redis ranking A/B or demonstrated speedup.

## Simultaneous READY and tracking

[220 results](benchmarks/stress/saturation.json) · [queue detail](benchmarks/stress/queues220.json) · [300 results](benchmarks/stress/burst300.json) · [queue detail](benchmarks/stress/queues300.json)

The [historical 300-order run](benchmarks/final/300.json) spread arrivals over 120 s, with no extra hold and a peak of 15/200. These tests intentionally change the arrival and service patterns. Each burst staged signed, paid, restaurant-accepted orders, opened one authenticated owner stream per order, then released all READY requests together. Each of 100 riders polled every second and moved every five seconds. The driver ignored the first offer for every 11th order and tried it after 31 s. Every fifth order delayed acceptance by 15–21 s, the rest by 0.3–3.3 s after observation. Pickup followed acceptance by five seconds, then delivery after another 65–75 s. These simulated clients move on loops and can complete two tasks independently. They exercise state, contention and custody duration without simulating actual road travel.

| Metric | 220 orders | 300 orders |
|---|---:|---:|
| READY span in database, ms | 62 | 135 |
| Peak occupied / active / waiting (separate maxima) | 200 / 200 / 20 | 200 / 199 / 100 |
| Sampled full intervals, s | 72.39 | 74.97 |
| First 200 orders to receive offers, p95 from READY, ms | 220.36 | 262.91 |
| Remaining orders to receive first offers, p95 from READY, s | 73.79 | 79.66 |
| All READY to first offer p95, s | 30.17 | 78.91 |
| All READY to assignment p95, s | 76.47 | 94.61 |
| Acceptance to delivery p50 / p95, s | 75.01 / 80.01 | 75.01 / 80.01 |
| Accepted / delivered by 120 s from earliest READY | 220 / 196 | 298 / 195 |
| Final delivered / elapsed through drain, s | 220 / 165.081 | 300 / 200.701 |
| Offers / expired / late 409s | 240 / 20 / 20 | 328 / 28 / 28 |
| Reoffers in later round / same rider | 17 / 1 | 14 / 0 |
| Worst expiry to new offer, s | 43.437 | 43.845 |
| Optimized insertions / orders flagged for late risk | 13 / 101 | 26 / 155 |
| Location / accept endpoint p95, ms | 4.626 / 8.396 | 4.004 / 10.61 |
| SSE open / reconnect to first frame p95, ms | 63.579 / 52.212 | 80.009 / 62.661 |
| All streams resynchronized, ms | 59 | 72 |
| Terminal streams / minimum distinct rider versions | 220 / 15 | 300 / 14 |
| Rank calls / no-candidate parks | 1450 / 970 | 7543 / 6790 |
| Candidate lock attempts / successes | 480 / 240 | 753 / 328 |
| Rank / shared version query total SQL, ms | 169.45 / 806.02 | 470.29 / 850.71 |

**Capacity dominated the tail.** The first 200 offers arrived in under a second. Further orders waited for released reservations or deliveries. The [queue query](scripts/stress/queues.sql) groups orders by time of first offer, independent of eventual acceptance. An expired reservation can be consumed by another waiting order. In the 220 run one order returned to the original rider with a fresh offer in a new round 43.122 s after expiry. Neither run repeated a rider within a round. A1 allows retries after eligible candidates are exhausted. History alone cannot reconstruct every rider position at each decision. The isolated two-rider probe verifies next-rider behavior when supply is available.

**Retry work deserves attention.** Multiple workers can rank the same candidate, then fail the locked eligibility check and reschedule. Empty searches also repeat while capacity is unavailable. The lock and park counts quantify both effects. Compare wake fan-out against slots freed and measure idle retries on a longer no-supply run before changing the scheduler. Keep the winner recheck and strict reservation semantics.

**Integrity and tracking.** [History checks](scripts/stress/check.sql) found one paid delivery and one assignment per order, no overlap, broken links, incorrect offer lengths, outstanding offers or bad status journals. Reconstructed per-rider peak was two. Expired spans end at scheduled expiry, potentially understating cleanup lag. Independent [220 samples](benchmarks/stress/saturation-samples.json) and [300 samples](benchmarks/stress/burst300-samples.json) checked live counters against active assignments and pending offers roughly every 500 ms plus query time. No mismatch or over-capacity sample occurred. Full time sums intervals with both endpoints full and can miss short changes. HTTP percentiles use nearest rank, database timings use continuous percentiles.

All subscribers disconnected together at 35 s and reconnected with Last-Event-ID. Each saw its own order, nonregressing event versions, multiple location versions with ETA, pickup, delivery and EOF. This tests resynchronization, without assuming lossless event replay. JSON snapshot_age measures database snapshot time to receipt across two clocks. It excludes the preceding poll interval and cannot measure ping-to-frame latency.

An [earlier interrupted 300 run](benchmarks/stress/interrupted.json) stopped on a stale or missing-ETA assertion after [50.9 s of samples](benchmarks/stress/interrupted-samples.json). Snapshot ages reached 304.7 s and the host clock advanced substantially between checks. The cause is unresolved. It is excluded from completed runs. The rerun used the same image with fresh PostgreSQL and Redis instances and host idle sleep inhibited. Differences in database history and cache state also limit direct SQL comparisons.


## What the batch limits protect

[Design A4](docs/design/01-architecture-and-technical-specification.md#L158) explicitly preserves nearest eligibility. [batch.go](internal/app/batch.go#L11) enumerates precedence-preserving interleavings, up to six for two unpicked orders. It measures straight-line distance, 1.3 times travel distance at 5–60 km/h, and 30 s per stop. Selection minimizes remaining distance subject to at least 15% total savings, at most 20% individual detour and added time bounded by the smallest of 25% of current solo time, unused lifetime allowance (25% of original time capped at 480 s), and nonnegative promised slack when present. Chosen routes charge positive added time. This bounded computation runs inside the rider lock, a difference from the outside-lock planning preference. It makes no router requests.

[Two live pairs](benchmarks/stress/batch-policy.json) used a closer rider with spare capacity and a farther idle alternative. Both offers went to the nearer rider each time. The [independent calculation](scripts/stress/batching.py) uses meridian distances and the saved route. Numbers are predictions, never elapsed deliveries.

| Pair | Route | Extra seconds, first / second | Allowed each | Savings | Result |
|---|---|---:|---:|---:|---|
| Coincident destinations | P1 P2 D1 D2 | 30 / 60 | 93.58 s | 50% | One batch, both increments charged |
| Opposite destinations | P1 D1 P2 D2 | 0 / 684.47 | 93.58 s | −49.34% | Zero batches, zero charge, second flagged |

[Ordinary append](internal/app/batch.go#L78) leaves existing stops first. The second order in the opposite case took a modeled 1,058.79 s against 374.32 s solo, a 198.68% distance detour. The risk flag checks delay and promise, without enforcing an individual distance limit. A flag is neither compensation nor a measured deadline miss. Report these assignments separately from savings. A universal hard delay cap would require a policy decision about spare-slot eligibility or waiting. Skipping the nearest eligible rider or refusing a valid acceptance would conflict with the current contract.

### Road-time proposal for review

[OSRM](internal/app/osrm.go#L26) is optional for ETA, with directional whole-route keys rounded to four decimals, 30 s TTL, a reset at 4,096 entries, eight in flight, 150 ms timeout and five-second cooldown on provider failure. This cache does not supply interchangeable legs for all insertions. The routing test used controlled responses. No live map, traffic feed or road accuracy comparison was available.

First compare decisions offline on representative trips. If justified, after reservation commit prefetch one directional matrix for the chosen rider and up to four remaining stops (at most 20 non-self legs). Bound concurrency, TTL and total deadline, key by map/profile and ordered coordinates, and compute solo and joint travel from the same matrix. Keep distance and delay gates. Compare against the current feasible plan and reject extra risk. Revalidate rider, heartbeat, route version, order states, budgets and offer under the existing lock. A miss, timeout, partial result or changed route immediately uses today's bounded local planner and ordinary append if necessary. Never wait on network I/O under lock, change candidate ranking or extend the offer. Measure coverage, cache reuse, decision changes and actual delay error before adopting.

## Simplified enhancements

* **Zone traffic is absent.** [Surge](internal/app/surge.go#L56) aggregates H3 demand, recent arrivals, spare slots and completions every ten seconds with smoothing. It affects queue priority and initial search radius. [Heartbeat speed](internal/app/heartbeat.sql#L14) uses the rider's own smoothed samples. For a future ETA trial, filter waits, require enough independent moving riders per zone, expire sparse observations and avoid counting individual slowdown twice. Synthetic loops cannot validate traffic.
* **Empty searches use fixed jitter.** [Retry](internal/app/jobs.go#L150) parks for 2–2.4 s. [Supply changes](migrations/003.sql#L4) wake up to 128 nearby jobs. A [new rider after five attempts](benchmarks/stress/parked.json) got an offer in 25 ms by server timestamps. An earlier [audit](AUDIT_REPORT.md) recorded 29.864 s. Test bounded 2/4/8/16/30 s jitter only on repeatedly empty searches, with prompt reset on new supply and a missed-wakeup test beyond 128 jobs. Keep expiry on its own exact deadline. Measure retries per reservation and time from free slot to offer first.
* **Protection is fixed.** [Redis quotas and bounded local fallback](internal/app/limits.go), eight concurrent location writes, 32 database connections, 12 Redis connections, 512 streams per process, eight per actor and eight model slots provide limits. [Rate probe](benchmarks/stress/limit.json) reached 120 successes, then 429 with Retry-After 5 and successful refill. No adaptive admission controller was found. Instrument server queue time and pool waits separately from client queues before considering pressure thresholds with hysteresis. Shed optional route enrichment first and protect acceptance, expiry, payment and freshness. These tests do not establish the maximum safe load.

## Mandatory contract recheck

The [contract check](scripts/stress/contracts.py) compared the original and repository brief byte for byte, extracted ten method/path pairs, checked the required headers, bearer declarations and SSE media type, and matched the deployed OpenAPI document with source. OpenAPI validation passed. The [live smoke flow](scripts/smoke.py) exercised all ten operations, /docs and both admin reads. [Operation manifest](benchmarks/stress/contract.json) · [Smoke results](benchmarks/stress/smoke.json) · [Adversarial responses](benchmarks/stress/access.json) · [38 Go tests passed with race detector, zero skips](benchmarks/stress/go.txt).

| Requirement and live operation | Local evidence |
|---|---|
| Hooks, M1 · `POST /api/eval/actors` | Environment enabled. Exact role arrays, IDs, tokens and rider capacity checked. Missing/invalid JWT, wrong role, foreign order and admin denials exercised with structured errors. |
| M1–2 · `POST /api/orders` | Idempotency-Key, id/status/total. Forty same-key requests yielded one 201 and 39 identical-ID 200s. Changed total 409. Invalid totals 400. |
| M2 · `POST /api/orders/:id/status` | Paid path through delivery. Unpaid acceptance and skipped transition 409, unauthorized cancellation 403, restaurant cancellation led to refund pending. |
| M2 · `GET /api/orders/:id` | Owner read PLACED after payment and DELIVERED at completion. Foreign customer denied. |
| M3 · `POST /api/riders/:id/location` | Invalid coordinates 400, older timestamp 409. [Silence probe](benchmarks/stress/offline.json) retained assignment at 59 s, revoked unpicked at 60.022 s. Picked-up order stayed with stale rider and null ETA. Reconnect allowed delivery. |
| M4 · `GET /api/riders/:id/offers` | Exact offers envelope with offer_id and order_id. Farther rider had empty inbox during first valid window. |
| M4 · `POST /api/riders/:id/offers/:offerId/accept` | [Expiry](benchmarks/stress/expiry.json) moved to the next rider after 30.051 s. Original accept failed with OFFER_EXPIRED. [Repeated accepts](benchmarks/stress/batch.json) produced two assignments across two orders despite 32 successful responses. |
| M5 · `GET /api/orders/:id/track` | Authorized text/event-stream. [Single-stream probe](benchmarks/stress/sse.json) saw 240–253 ms from ping request to frame, ETA 287 → 227 → 164 s, reconnect, pickup, delivery and EOF. |
| M6 · `POST /api/payments/webhook` | Evaluation fixture matched. Signed timestamp, dot and raw payment.succeeded body with X-Signature. Whitespace tamper and stale/future signatures 401, amount mismatch 409, 40 replays of one event yielded one success and 39 conflicts. |
| M7 · `POST /api/support/ask` | [Forwarding observer](benchmarks/stress/model.json) saw genuine local qwen3:0.6b tool calls for tracking, delay and status. No foreign-order call reached the provider. Injection did not change READY. Impossible deadline gave UNKNOWN in both support and ops. |

These results cover the local deployment and tested cases. The repository remains private by instruction, so the public submission condition is unmet. Public HTTPS, proxy buffering, cloud resources and final model credentials were outside this run. The new stress profiles supplement the historical simulator results. They do not certify a production SLA, every possible race or a new run of the official two-minute arrival pattern.
