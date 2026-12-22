# Dispatch retry and batching review

22 December 2026 · [Baseline](STRESS_REPORT.md) · [Reproduction](scripts/stress/README.md) · [Revised results](benchmarks/target/) · [ARM64 handoff](deploy/a1/README.md)

## Decisions

* [Dispatch](internal/app/jobs.go) retains the authoritative PostgreSQL spatial search, snapshot ranking, heartbeat fence and locked capacity check. Only an empty search increments the retry streak. The first two randomized intervals are 2–2.4 and 4–4.8 seconds. Further attempts use 7–8 seconds. This capped exponential schedule preserves jitter at the ceiling. I chose eight seconds to limit missed-wakeup exposure. It trades fewer empty scans for a longer possible wait than the previous fixed 2–2.4 seconds.
* [Supply events](migrations/003.sql) still advance up to 128 nearby parked jobs, skipping locked rows. They preserve priority, original READY age and retry history until the next reservation or recheck reset. Claim leases, urgent FIFO and mandatory offer processing are unchanged. A reservation sets the exact 30-second expiry and resets attempts. Release schedules the next search immediately. If nobody qualifies then, only the empty search backs off. The ceiling bounds the timer, not the total queue wait.
* [Regression cases](internal/app/targeted_test.go) check the SQL timer bands, deliberately lock a job across a movement wake, let the real timer fire without further pings, and verify the new reservation's expiry even after an early worker pass. With 130 jobs, one wake reached 128. The 20-minute-old order beat newer, higher-scored work. These cases cannot prove starvation freedom under indefinite lack of supply.
* [Batch selection](internal/app/batch.go) requires shared custody before the first drop. Even a sequential route that saves distance cannot generate a batch row. Among equal shortest feasible plans, minimize the worst added wait. Existing distance, cumulative budget and promise gates remain. Sequential fallback retains old stops, never charges a batch and now flags individual detour or current solo allowance breaches as well as remaining lifetime budget and promise overruns. A later optimized insertion preserves prior warnings and checks promised arrival. No offer is diverted or refused to achieve savings.
* [Decision accounting](scripts/stress/decision.sql) classifies the insertion when each assignment began. A solo order may later share a trip. Warnings are plan-time estimates, not observed late deliveries. A customer delay guarantee for every ordinary assignment remains incompatible with unconditionally using eligible spare capacity.

## Interrupted run

The [host power log](benchmarks/target/sleep.txt) records clamshell sleep at 01:52:59 IST for 306 seconds, followed by a dark wake at 01:58:05. The client exception log was last written at 01:58:15. The [interrupted sample series](benchmarks/stress/interrupted-samples.json) ended at 50.913 monotonic seconds with 197 active, three reserved and 100 waiting. [Snapshot age](benchmarks/stress/interrupted.json) peaked at 304.747 seconds. Host suspend explains the clock discrepancy and stopped movement across multiple 60-second freshness windows. The client failed its joint assertion requiring both a fresh location and an ETA. The original frame was not persisted, so the precise field that failed cannot be recovered.

A controlled regression ages a picked-up and an unpicked assignment by 306 seconds. The unpicked assignment is revoked, custody stays with the original rider, the stale ETA is null and a fresh authenticated ping restores ETA. [The client](scripts/stress/saturation.py) now records wall versus monotonic divergence of at least five seconds and marks the run incomplete. [Clock tests](scripts/stress/test_clock.py) cover sleep, backwards adjustment and long uninterrupted operation. There is no freshness exemption.

## Comparison

The earlier and revised workloads use the same seed, coordinates, arrival schedules, capacity, movement, polls, ignored offers, delayed acceptance, hold times and SSE reconnect barrier. Each burst has 100 riders, two slots each and one tracking stream per order. The fleet workload has 3,000 moving riders, up to 300 HTTP connections and 600 scheduled location requests per second. These are individual localhost measurements on a shared ARM64 Mac with real Docker PostgreSQL and Redis. Some independent checks ran on the same host, including tests in separate schemas during fleet silence and an isolated audit stack during the bursts. This is not a controlled production capacity estimate. See each result's image and source manifest. The revision was measured from a dirty checkout based on fbbd11f.

[Machine comparison](benchmarks/target/comparison.json) · [Fleet](benchmarks/target/fleet.json) · [220 burst](benchmarks/target/saturation.json) · [300 burst](benchmarks/target/burst300.json)

| Before → revised | Fleet | 220 burst | 300 burst |
|---|---:|---:|---:|
| Empty-search parks | 0 → 0 | 970 → 514 (−47.01%) | 6,790 → 4,365 (−35.71%) |
| Ranking calls | 300 → 300 | 1,450 → 985 | 7,543 → 5,120 |
| Failed candidate rechecks | 0 → 0 | 240 → 231 | 425 → 427 |
| READY to assignment p95, s | 4.974 → 4.976 | 76.470 → 75.640 | 94.613 → 95.407 |
| READY to assignment max, s | 5.074 → 5.088 | 93.815 → 105.851 | 129.337 → 122.369 |
| Peak occupied, including reservations | 161 → 160 of 6,000 | 200 → 200 of 200 | 200 → 200 of 200 |
| Peak active | 143 → 140 | 200 → 200 | 199 → 200 |
| Sampled intervals full, s | 0 → 0 | 72.39 → 71.82 | 74.97 → 74.47 |
| End-to-end burst through drain, s | — | 165.081 → 177.081 | 200.701 → 193.641 |
| Final deliveries, both builds | 300 | 220 | 300 |

Retry work fell, with no consistent assignment latency improvement. Preserve the short cap and immediate supply wakeups. No-candidate parks are pg_stat_statements deltas for the failed-search update. Recheck failures are lock query calls minus rows. Sampled full time sums intervals with both ends full. No sample showed a capacity or accounting mismatch. The completed cohorts had no duplicate assignments, overlapping order reservations, late accepted offers, invalid 30-second windows or incorrect status histories. The history reconstruction uses scheduled expiry for expired offers and can understate release lag.

[220 queue](benchmarks/target/queues220.json) and [300 queue](benchmarks/target/queues300.json) show first-wave p95 of 235 and 257 ms to first offer, versus 74.27 and 79.67 seconds for overflow orders. At 120 s the bursts had delivered 197 and 196 respectively. All 48 deliberate late accepts returned 409. No rider was repeated in the same round. One 300-burst replacement returned to its original rider in a later round, 43.291 seconds after expiry. A waiting order can consume a newly freed slot first. All 520 streams saw pickup, multiple rider updates and terminal delivery after reconnect. Reconnect p95 to first frame was 53.34 and 59.41 ms.

[Insertion breakdown](benchmarks/target/decisions-fleet220.json) and [300 breakdown](benchmarks/target/decisions-300.json) show 142, 12 and 20 optimized insertions respectively. The 9, 102 and 162 ordinary sequential insertions all carried warnings. None entered the optimized counts. The [controlled opposite-direction case](benchmarks/target/batch-policy.json) kept the nearest rider and warned of 684.47 s extra predicted delay against 93.58 s allowance, with zero batch charge. The coincident pair saved 50% modeled distance and charged 30 and 60 seconds.

Steady location p95 rose from 1.788 to 6.095 ms, with p99 rising from 3.256 to 177.930 ms. Load-generator launch lag p99 also rose from 0.335 to 32.438 ms. The source of that tail is unresolved. There were no dispatch candidates being ranked in this phase. Mixed p95 moved from 2.054 to 1.909 ms, with 36,000/36,000 successful writes. All 3,000 riders went offline and returned, with all 60,000 increments accounted for. Barrier reconnect p95 was 482.09 ms including client waits. There is no evidence here to substitute Redis GEO for PostgreSQL ranking.

## Regression and deployment

[46 race-enabled Go tests](benchmarks/target/go.txt) passed without skips, including the three audit overlay cases, the live local provider and five new targeted tests. Go build, vet, formatting, three Python benchmark tests, two clock tests, Ruff on the new Python tooling and OpenAPI validation passed. The [audit suite](audit/README.md) used a separate disposable Compose stack. The local harness copy changed only the colliding loopback ports (58182 and 55434) and used the same API image. The populated-schema upgrade rolled back successfully.

* [Supply](benchmarks/target/audit/parked.json) created an offer 16 ms after seeding despite 7.29 s remaining on the timer. The client saw it on its next five-second poll. [Expiry](benchmarks/target/audit/expiry.json) reoffered at 30.040 s and rejected the old offer. [Offline recovery](benchmarks/target/audit/offline.json) revoked at 60.431 s and preserved picked-up custody.
* [Cross-replica](benchmarks/target/audit/replicas.json) acceptance, [crash recovery](benchmarks/target/audit/crash.json), [Redis outage and repopulation](benchmarks/target/audit/redis.json), [replay and role checks](benchmarks/target/audit/access.json), [rate limiting](benchmarks/target/audit/limit.json), [the runtime guard](benchmarks/target/audit/runtime.json), [fan-out](benchmarks/target/audit/fanout.json) and [live tracking](benchmarks/target/audit/sse.json) passed.
* The first surge probe failed because it used later coordinates to judge an earlier offer. [Timing](benchmarks/target/surge-timing.txt) lists actor creation, final latitude, last ping and offer creation in UTC. The first offer at 10:52:49.241558 preceded that rider's move from the pickup to 32.009 at 10:52:49.243067. The [revised probe](audit/probes.py) seeds final coordinates, then also verifies the nearest winner on a new order with both slots free. [Clean rerun](benchmarks/target/audit/surge.json) confirmed radius expansion and the nearer rider.
* [Ten required operations](benchmarks/target/contract.json) passed locally, including the evaluator fixture and docs. The [model observer](benchmarks/target/audit/model.json) recorded genuine Ollama calls to qwen3:0.6b. The [local ARM64 HTTPS rehearsal](benchmarks/target/local-https.json) used the A1 Compose file with loopback port 58443, a trusted Caddy local CA and the local model. It verified both tools, payment tamper and replay, SSE, roles and reoffer after 30.136 s. [Recreation with the same volumes](benchmarks/target/arm-restart.txt) restored the delivered order, authenticated Redis and HTTPS readiness. All four containers were ARM64. Shell scripts passed syntax checks. Environment initialization was tested twice with a temporary 0600 file.
* **Still pending** — actual Ubuntu installation, Oracle VM deployment, public DuckDNS resolution and trusted public TLS, real Gemini calls and external account quotas. No infrastructure was provisioned. The [deployment guide](deploy/a1/README.md) and [HTTPS verifier](deploy/a1/verify.py) are ready for the approved VM, registered hostname and secure configuration location. The local results establish neither public availability nor production reliability.

## Simulator profiles

The unchanged simulator used 100 moving riders and seed 42. Cold runs restarted only the API. The warm runs followed without another restart. The repeat used a fresh cohort at latitude 22.7 after the four standard profiles. The local ARM container restart check overlapped part of the first cold 300 profile. Each simulator row includes drain. Delivery counts at the release cutoff are separate.

| Run | Release window s | Delivered by cutoff | Final | Location p95 ms | First wave p95 ms | READY to DB offer p95 ms | READY to client accept p95 ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| [cold-200](benchmarks/target/audit/cold-200.json) | 40 | 170 | 200 | 54.873 | 64.124 | 97.80 | 1004.02 |
| [cold-300](benchmarks/target/audit/cold-300.json) | 120 | 285 | 300 | 36.763 | 39.23 | 99.47 | 1004.10 |
| [200](benchmarks/target/audit/200.json) | 40 | 170 | 200 | 33.632 | 24.191 | 97.31 | 1004.00 |
| [300](benchmarks/target/audit/300.json) | 120 | 285 | 300 | 31.348 | 25.319 | 100.29 | 1000.67 |
| [repeat-200](benchmarks/target/audit/repeat-200.json) | 40 | 170 | 200 | 40 | 31.0 | 95.53 | 1003.17 |

[Verified cutoffs and status histories](benchmarks/target/audit/verified.json) cover the standard four runs. The repeat passed the same count, capacity, payment, order journal, window, link and ping reconciliation checks. [Wave p95s](benchmarks/target/audit/location-waves.json) use consecutive 100-response groups in each simulator trace and nearest rank. All five runs completed with zero recorded request failures. The first cold 200 run exceeded the earlier 50 ms location target. These data cannot establish a consistently sub-50 ms cold start.
