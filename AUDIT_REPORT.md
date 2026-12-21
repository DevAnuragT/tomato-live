# Tomato Live · Remediation and verification

**All 17 audit findings have targeted changes and regression coverage.** The local checks below cover the failure modes in the [original audit](audit/ORIGINAL_REPORT.md). Public deployment, judge acceptance and production-scale performance have no sign-off here. The source is a modified working tree based on `ef4fdb8e273ed9e847d5262f13565c96b637eb11`. The original measurements remain in [audit/evidence](audit/evidence/). New measurements are in [audit/verification](audit/verification/).

[Reproduce the runs](audit/README.md) · [Go test results](audit/verification/suite.txt) · [Benchmark tests](audit/verification/benchmark-tests.txt) · [Brief](docs/problem-statement.md)

## What changed and how it was checked

The IDs retain the original severity ordering. Bare Go and SQL filenames in the change tables are relative to `internal/app/`. The original report gives the prior line references, cause, reproduction and proposal. The references below point to the updated implementation. The [new Go regressions](internal/app/remediation_test.go) run alongside the existing integration suite and the [original forced-interleaving tests](audit/interleave_test.go.txt).

### High severity

| ID | Change | Regression and observed result |
|---|---|---|
| H1 | `migrations/003.sql:2–14`, `internal/app/actors.go:71–79`, `heartbeat.sql:23–30` and `jobs.go:150–157`. Seeding, movement, reconnection and release wake up to 128 parked jobs inside the actual radius. Fallback retry is 2–2.4 s. | `TestWakeNewSupplyAndSmallCrossing` covered a 5 km radius and a sub-100 m crossing. In the [real parked case](audit/verification/parked.json) the offer took **36 ms**, previously 29.864 s. The 5.08 s client observation includes polling. |
| H2 | `migrations/003.sql:17–58`, `jobs.go:161–175` and `dispatch.go:90–110,171–190`. SQL triggers derive slot counts from lifecycle changes. Direct counter edits fail. Assignment and offer identity are bound by a composite foreign key. Workers still lock and recheck eligibility. | `TestAuditIndependentSlots` now fails the second active slot at the database boundary with SQLSTATE 23514. `TestAuditDistinctOfferUniqueness` hit the specific `one_active` constraint with 23505. Both tests passed. `TestCapacityDerivedAndOfferBound` covered counter tampering and inconsistent links. |
| H3 | `internal/app/tracking.go:52–63` and `support.go:16–46,209–224`. Use creation, readiness, assignment and pickup history to establish chronology. Report uncertainty if the deadline cannot support a cause. | `TestDelayTimeline` tested impossible, pre-READY, pre-pickup and post-pickup deadlines. The [real provider trace](audit/verification/model.json) returned READY and UNKNOWN for the impossible deadline. Ops agreed. |

### Medium severity

| ID | Change | Regression and observed result |
|---|---|---|
| MED-1 | `internal/app/heartbeat.sql:18–22`. Untimed writes advance the timestamp fence to at least the server time without lowering a newer client watermark. | `TestMixedTimeFence` and [HTTP replay](audit/verification/access.json) returned 409 for the delayed fix. Latitude remained 30.002 at version 3. |
| MED-2 | `internal/app/tracking.go:41–79` and `route.go:58–66`. Position, speed and remaining stops are read together. ETA calculation uses that frame's inputs. | `TestAuditSplitSnapshot` kept heartbeat 1 at 208 s even after heartbeat 2 moved to 624 s. The former result for the old frame was 624 s. |
| MED-3 | `internal/app/surge.go:18–29,95–111` and `migrations/003.sql:60–62`. Default missing pressure to zero before clamping, apply urgency at enqueue and derive the radius from the persisted effective ratio. | `TestZoneDefaultsAndReset` checked a stale ratio, missing signal and urgent deadline. [Live surge](audit/verification/surge.json) started at 0.0000 instead of 0.2000, expanded from 0.5 to 2 km and retained nearest choice. |
| MED-4 | `internal/app/orders.go:61–86` and `batch.go:71–94`. Only the assigned rider gets the current versioned route on the existing order GET. A sequential fallback flags predicted deadline or delay-budget overruns. Pickup and delivery remove stops and advance the version. | `TestRiderRoutePrivacyAndFallback` checked visibility, late risk and changed route. The [live batch](audit/verification/batch.json) produced a four-stop plan and 435/405 s ETAs. The rider could report the last planned drop first. Physical reports remain authoritative. The 50% figure measures planned distance only. |
| MED-5 | `migrations/003.sql:64–65`. Partial order index covers both ACTIVE and DELIVERED and includes rider ID. | `TestOrderHistoryAccessPath` checked index eligibility. The [populated upgrade exercise](audit/storage.sql) also tests planner choice without disabling sequential scans. |
| MED-6 | `internal/app/watch.go:24–103` and `tracking.go:151–181`. One version probe per process per 250 ms tick batches watched IDs. Unchanged streams avoid full snapshot reads. A per-order prior event ID avoids history queries for gaps caused by unrelated orders. | `TestSharedVersionPollAndRelease` verified shared registration, both notifications and shutdown after unsubscribe. `TestSlowSubscriber`, `TestStreamExpiry` and [live owner SSE](audit/verification/sse.json) passed. Full snapshots still run per viewer on change. |
| MED-7 | `migrations/003.sql:68–86`, `jobs.go:55–70,123–149`, `surge.go:56–112` and `recovery.go:34–44`. Index age and priority separately. Prune by two-dimensional GiST boxes, then rank by exact spherical distance. Group signals before H3 processing, rotate priority pages and give each offline work class a 64-row budget. | `TestSpatialWrapAndForecastCoverage` found a rider across the date line and counted 8,200 arrivals past the old 8,192 cutoff. `TestBatchAndSurge` exercised the aged tier. Full-window aggregation still costs work proportional to current data. |
| MED-8 | `cmd/api/main.go:28–35,59–61`, `platform.go:40–54,157–169`, `limits.go:62–97`, `actors.go:49–54` and `deploy/Caddyfile:6–8`. Pin evaluation mode per database, refuse the public key outside evaluation, charge actor counts and failed auth, and take the client address only from the configured private Caddy edge. | `TestEvaluationBoundaryAndCost` rejected database reuse, untrusted forwarding and excess actor cost. [Two containers](audit/verification/replicas.json) shared the valid-write quota. No public proxy or real payment deployment was tested. |
| MED-9 | `internal/app/support.go:55–79`. The provider message keeps only a fixed set of general English intent terms. Arbitrary names, addresses and numbers are excluded. | `TestIntentPrivacy` covered synthetic personal text and preserved the required location question. The local model still selected both required tools. Outside this vocabulary a question may degrade to a status request. |

### Low severity

| ID | Change | Regression and observed result |
|---|---|---|
| L1 | `internal/app/orders.go:121–158`. Hash resolved coordinates and recognize older omitted-address hashes only when the stored dropoff matches. | `TestOrderRaces` and [HTTP retries](audit/verification/access.json) returned 201 then 200 for the equivalent destination. Changed destinations and totals still conflict. |
| L2 | `cmd/api/main.go:102–113`. Acquire the listener before announcing success or starting dispatch. Bind errors exit unsuccessfully. | `TestBindFailure` ran main in a separate process against a held port and required a nonzero exit with the actual bind error. |
| L3 | `internal/app/invariants_test.go:39–50`, `dispatch_test.go:177–208`, `bonus_test.go:56–78`, [crash](audit/recovery.py) and [replica](audit/replicas.py) tests. Check the precise uniqueness constraint, observe a real blocked session before expiry and use valid location bodies. | `TestDispatchWallClock` passed in 30.21 s. An early test attempt could miss the new waiter from inside the blocking transaction. The final test observes it through an independent connection. SIGKILL and two-container checks passed. |
| L4 | `Dockerfile:8–12`, [benchmark checks](scripts/benchmark_checks.py) and `scripts/benchmark.py:39–105`. Verify serving port, container image and build inputs separately from Git metadata. Count successful responses by cutoff and find missing histories from every order. | Three [Python tests](audit/verification/benchmark-tests.txt) checked the serving image and wrong port, a completely missing journal and a late delivery. The load recorder independently checks every cohort against PostgreSQL. |
| L5 | `internal/app/operations.go:21–66`. Serve bundled Swagger UI 5.29.0 with same-origin scripts, a restrictive policy and the JSON fallback. Notices are stored with the assets. | `TestDocsOffline` retrieved each resource without a CDN. The served OpenAPI document matched the local file and passed the offline validator. |


## Execution scope

Measurements were taken on 21 December 2026 UTC, using the rebuilt Go 1.26.3 API on Docker Desktop, PostgreSQL 17.12 and Redis 7.4.12. The audit project used a new PostgreSQL volume, an isolated Redis and loopback HTTP. The original development stack and the original audit volume were not used for testing. No application source was changed during a measured workload.

- **41 Go tests passed, zero skipped** with `-race -count=1`, the original virtual test overlay and live provider enabled. No Go race report was emitted. Error text for SQLSTATE 23514 and 23505 in the log is expected from the negative tests.
- The first lock-observation test failed to see the waiting connection. The final test queries activity from outside the blocking transaction and checks the actual blocker PID before expiry. The suite was rerun in full. The initial HTTP probes used the same application logic before this test-only correction and removal of a trailing space in a SQL string. Recovery and load runs used the final rebuilt image.
- **3 Python benchmark checks passed.** The harness validates the SHA-256 manifest of Go modules, API, internal files and migration inputs. The simulator is compiled separately from the working tree. The image ID is recorded alongside the Git revision and dirty flag. This establishes the tested inputs without treating a Git parent as the running image.
- [Original metrics](audit/evidence/) and [current metrics](audit/verification/) come from separate single runs. The host had other local services. This is a localhost comparison, without a claim of statistical significance.

## Additional checks after the loads

- The [populated migration and plans](audit/verification/upgrade-plans.txt) ran in a rolled-back schema with 20,000 orders, 15,000 assignments and 5,000 queued jobs. The migration reconciled deliberately incorrect legacy slot counts and preserved ready times. It corrected the stale zone radius and recognized the evaluation data. With normal planner settings the delivered and unassigned lookups used `order_rider_history`. The spatial prefilter over 20,001 riders used `available_position`. The two queue-tier queries chose `scored_jobs` and `oldest_jobs`. These are component plans, not measurements of full dispatch throughput at those volumes.
- The [fan-out probe](audit/verification/fanout.json) opened 64 authorized streams on 16 orders. All 64 observed cancellation and EOF. The slowest group of four closed 251.39 ms after starting the cancellation request. PostgreSQL reported zero deadlocks in the disposable database after all checks.
- The [runtime probe](audit/verification/runtime.json) verified that the container rejected the public key with evaluation disabled. It retrieved the embedded CSS, JavaScript, HTML and matching JSON from localhost. The [benchmark wrapper smoke run](audit/verification/harness.json) correctly distinguished zero deliveries by the two-second cutoff from five after drain. These five are excluded from the four simulator measurements. The Go static analyzer, offline OpenAPI validator, cloud Compose configuration check and Git whitespace check passed. No browser rendering or live cloud proxy test was performed.

## Compliance after remediation

| Requirement | Local result | Evidence or boundary |
|---|---|---|
| M1 · JWT, roles, validation and errors | Passed exercised cases | [Access](audit/verification/access.json) checked unauthenticated and cross-user requests, non-owner SSE and support, wrong rider and restaurant, invalid totals, coordinates and error fields. Admin delay was exercised with a real admin token. |
| M2 · paid state machine and idempotency | Passed exercised cases | Forty concurrent creates produced one 201 and 39 retries with one ID. Changed payloads conflicted. Paid cancellation became REFUND_PENDING. Illegal transitions were denied. |
| M3 · location and offline recovery | Passed exercised cases | A delayed mixed-mode write was rejected. The [offline probe](audit/verification/offline.json) retained both assignments at 59 s, revoked pre-pickup work after 60.479 s and kept picked-up custody stale with null ETA. The returning rider received 403 on the revoked job and completed the retained delivery. |
| M4 · nearest dispatch, expiry, uniqueness and capacity | Passed exercised cases | [Expiry](audit/verification/expiry.json) reoffered after 30.094 s and returned OFFER_EXPIRED on the old offer. [Two API processes](audit/verification/replicas.json) selected the lower ID on a tie, filled closer riders, included a rider at approximately 2.45 km and excluded one beyond 3 km. Thirty-two repeated accepts yielded one assignment. The application does not retain every GPS point for retrospective ranking. |
| M5 · SSE and ETA | Passed exercised cases | [Live stream](audit/verification/sse.json) delivered three five-second pings in 244.58, 247.29 and 239.24 ms from request start to frame. ETA fell from 287 to 227 to 164 seconds. Reconnect gave the latest snapshot and delivery closed the stream. No real road accuracy measurement. |
| M6 · signed payment and replay | Passed exercised cases | Tampered bytes and timestamps ±360 seconds were denied, a wrong amount was rejected and payment stayed pending. One of 40 concurrent deliveries succeeded, 39 returned 409. A new event for the same paid order also conflicted. |
| M7 · real AI and ops | Passed both required intents | The local Ollama `qwen3:0.6b` provider selected `get_tracking_eta` and `get_delay_reason` from four supplied tools. A false delivery instruction triggered `get_order_status` and the reply stayed READY. A foreign customer caused zero model requests. No hosted provider credentials were used. |
| G1 · race integration | Passed exercised cases | [Crash recovery](audit/verification/crash.json) killed a worker blocked on the rider lock. Zero offers persisted before restart. One offer was created after 5.090 s from READY. One assignment and no reservation remained after acceptance. [Redis outage](audit/verification/redis.json) still allowed delivery, then repopulated GEO. |
| G2 and evaluation profile | Measured below | The repository simulator released 200 and 300 orders into the local API. The private judging driver was unavailable. |
| Bonuses | Exercised locally | [Batch plan](audit/verification/batch.json), [zone priority](audit/verification/surge.json) and [bucket refill](audit/verification/limit.json) were observed directly. Request 121 returned 429 across two processes. A single-process test recovered after 650 ms. Planned savings do not measure road distance. |
| Exact API and hooks | Exercised locally | All original method and path combinations from the [contract inventory](audit/ORIGINAL_REPORT.md#exact-public-contract-and-evaluator-hooks) remain. The existing active-rider order GET now includes optional routing fields. Actor, offers and acceptance response shapes remain intact. |
| Engineering and deployment | Local only | No public GitHub repository, unlock-time check, cloud deployment, TLS or private OSRM service was verified. Local Caddy settings were reviewed separately from direct loopback measurements. |

## Simulator profiles

The [recorder](audit/load.py) ran the existing simulator with seed 42, 100 moving riders, two slots each, ten restaurants and five-second synchronized pings. Each cold run restarted only the API and waited for readiness. The warm pair followed on the running API. Each run had a fresh geographic cohort. No other audit workload ran concurrently with a measured simulator profile.

| Metric | [200 cold](audit/verification/cold-200.json) | [300 cold](audit/verification/cold-300.json) | [200 warm](audit/verification/200.json) | [300 warm](audit/verification/300.json) |
|---|---:|---:|---:|---:|
| API restart to ready, ms | 376.12 | 418.79 | — | — |
| Release window, s | 40 | 120 | 40 | 120 |
| First to last create response, s | 39.803 | 119.604 | 39.806 | 119.603 |
| READY / accepted / delivered at cutoff | 200 / 195 / 170 | 300 / 298 / 285 | 200 / 195 / 170 | 300 / 298 / 285 |
| Paid and delivered after drain | 200 | 300 | 200 | 300 |
| Elapsed with drain, s | 45.1 | 125.1 | 45.106 | 125.06 |
| Throughput with drain, orders/s | 4.435 | 2.398 | 4.434 | 2.399 |
| HTTP requests / failed | 6,901 / 0 | 17,201 / 0 | 6,901 / 0 | 17,201 / 0 |
| Moving riders / pings | 100 / 1,000 | 100 / 2,600 | 100 / 1,000 | 100 / 2,600 |
| Samples / peak jobs / peak waiting | 149 / 5 / 1 | 406 / 3 / 1 | 148 / 5 / 1 | 407 / 3 / 1 |
| Sampled peak occupied slots of 200 | 30 | 15 | 30 | 15 |
| Maximum slots per rider | 2 | 2 | 2 | 2 |
| Recorded optimized batches | 7 | 11 | 9 | 14 |
| Duplicate assignments / invalid windows / counter errors | 0 / 0 / 0 | 0 / 0 / 0 | 0 / 0 / 0 | 0 / 0 / 0 |
| First-wave location p95 before → after, ms | 41.10 → 30.74 | 41.62 → 29.38 | 19.28 → 17.38 | 18.28 → 20.69 |
| All location p95 before → after, ms | 39.86 → 39.15 | 36.56 → 34.95 | 36.56 → 36.11 | 33.13 → 36.19 |
| All location p50 / p99, ms | 26.48 / 41.63 | 22.11 / 38.27 | 19.38 / 44.59 | 20.81 / 43.20 |
| READY → offer DB p50 / p95 / p99, ms | 47.58 / 99.89 / 104.71 | 53.92 / 99.09 / 105.09 | 50.97 / 99.38 / 103.53 | 52.42 / 102.43 / 106.22 |
| READY → acceptance client p95, ms | 1009.81 | 1005.28 | 1002.79 | 1001.81 |

**All 1,000 measured orders were paid and delivered.** The [cutoff and journal checks](audit/verification/verified.json) found no missing or invalid order histories. All four profiles had zero HTTP failures across 48,204 requests, one valid accepted offer and one assignment per order, no late or mismatched assignments and no observed capacity breach. All 7,200 pings matched heartbeat increments. Both 300-order profiles reached READY for all orders inside 120 seconds. At the cutoff 298 were accepted and 285 delivered. Final delivery took about five additional seconds.

All first-wave and full-run location p95s were below 50 ms. Cold first-wave p95 dropped in both samples. The warm 300-order location p95 increased from 33.13 to 36.19 ms, and its READY-to-offer p95 increased from 101.16 to 102.43 ms. These single-run differences do not establish a general speedup or slowdown.

Tested image `sha256:eb677e12a9d5562caccdfbac25cae4e9d60ae33984fde34a8c41cc69718d6ed0`. Each linked run contains the matching source manifest fingerprint, trace summary and database checks.


The [independent verifier](audit/verify.py) checks HTTP completion timestamps against the release cutoff and folds each cohort's order events from the order table, including orders with zero events. Successful responses are timed through body consumption. READY-to-offer uses PostgreSQL timestamps. Client READY-to-accept includes one-second inbox polling. The simulator uses accelerated pickup and delivery callbacks and synthetic motion, so the window is a release window with a separate drain.

Slot peaks per rider are reconstructed from the offer creation and assignment end timestamps. This reconstruction is valid here because every measured order had a single offer and one completed assignment. Counter comparisons and peak queue depth use periodic samples roughly 250 ms apart plus query overhead. Samples may miss short excursions.

## Operational limits and upgrade

Use a maintenance window for [migration 003](migrations/003.sql). Stop old writers before applying it. Old application-side counter updates cannot run alongside the new triggers. Back up first. The migration checks historical offer links, reconciles counts, and aborts on incompatible or excess work. A database with seeded non-admin actors is classified as evaluation data. Production requires separate state, independent keys and the actor hook disabled. The documented mock payment key remains public by design. The forwarding header is trusted only on a private API reachable exclusively through the configured edge.

The fallback dispatch interval is shorter, so a prolonged supply outage can produce more database retries. The position index also adds write work. The projection for the LLM intentionally restricts vocabulary. No prolonged leak test, 50,000-order day, high-volume rolling upgrade, real driver route trial or proof over all possible schedules was performed.
