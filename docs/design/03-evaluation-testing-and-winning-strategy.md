# Tomato Live — Evaluation, testing and winning strategy

**Status:** evaluation plan; no tests, live deployment or measurements performed yet.  
**Companion documents:** 01 technical specification, 02 implementation plan. The official brief is authoritative. Strict nearest-rider sequential offers and full 30-second validity are mandatory. Optimizations must preserve them.

## 1. Score coverage and acceptance evidence

| Evaluation area | Points | Evidence to produce |
|---|---:|---|
| API design/auth | 10 | All required paths, /docs, JWT roles/ownership, exact hooks, consistent errors |
| State/idempotency | 15 | Legal transitions only, payment gate, duplicate creates under concurrency |
| Location store | 10 | Redis GEO, frequent writes, fresh nearest search, 60-second offline exclusion |
| Concurrent dispatch | 20 | 100 riders / 300 orders / 2 min, no duplicate assignment or excess capacity, 30s expiry |
| Tracking/ETA | 15 | Live SSE snapshot, location/status updates, sensible customer-specific ETA |
| Payment webhook | 10 | Raw-body HMAC verification, amount check, forged/stale/replay rejection |
| AI support | 10 | Real read-only tool call, grounded order status/reasons, no unauthorized data |
| Engineering | 10 | Real integration tests, deployment, documentation, failure recovery |
| Bonuses | +30 total | Live route batching, surge-aware assignment, rate limiting |
| Total | 130 maximum | Not a predicted score; bonus allocation is unspecified |

All mandatory gates must pass before chasing bonus points. The brief says frontend optional; evaluate API from outside the deployment. Do not hide noncompliance behind demo configuration.

## 2. Contract smoke tests (black-box)

Build a single script using only the public API and the exact evaluator hooks. Do not rely on direct database writes to make demo orders succeed.

1. GET `/docs` and verify OpenAPI includes all required paths and auth/error definitions.
2. POST `/api/eval/actors` with exact body `{ "riders": 100, "restaurants": 10, "customers": 300, "near": { "lat": 19.076, "lng": 72.8777 }, "rider_capacity": 2 }`; assert counts, each `id` and `token`, rider `capacity`. Exact count values illustrative for smoke; test small fixtures first. Hook must be enabled on eval deployment and disabled in ordinary environment.
3. POST `/api/orders` with customer JWT and `Idempotency-Key`; check `id`, `status=PLACED`, `total`. Replay same request and verify same ID. Different payload under same key yields conflict.
4. Try `POST /api/orders/:id/status` to ACCEPTED before payment: reject. Sign exact webhook bytes using `whsec_aiopen_r2_test`, POST `/api/payments/webhook` with `X-Signature: t=...,v1=...`; check no automatic illegal transition. Replay and forge signatures; verify no additional effects.
5. Restaurant ACCEPTED then READY. Check request latency and durable async processing; HTTP response does not wait for offer acceptance. Send locations via `POST /api/riders/:id/location`. Poll `GET /api/riders/:id/offers`; response exactly `{"offers":[{"offer_id":"...","order_id":"..."}]}`. Confirm nearest eligible rider receives sole active offer.
6. Let first offer expire in one scenario; assert no other rider receives the same order during the valid window, then next eligible gets offer, late accept rejected. In success scenario accept through exact path; retry same acceptance idempotently, verify competing acceptance fails.
7. GET `/api/orders/:id` as owner; verify unauthorized user blocked. Open authenticated SSE `/api/orders/:id/track`; initial snapshot and subsequent location/status events, ETA updates. Test reconnect.
8. Assigned rider marks PICKED_UP then DELIVERED; verify capacity release and next waiting order awakened. Wrong rider cannot perform transition.
9. POST `/api/support/ask` asking both required questions; capture real tool calls and validate answer against current order, then nonexistent/foreign order behavior. Validate delay codes via authorized ops endpoint or logs.

For unspecified request shapes, follow verified official examples first; otherwise document the implemented schema. Do not assume hidden tests accept extra required fields. Use actual returned order `total` in webhook amount.

## 3. Integration and adversarial matrix

Run against real PostgreSQL and Redis; mocks for routing/LLM only in deterministic unit/integration tests, with real provider smoke separately. Use a controlled clock or configurable test-only timer in unit tests; deployed expiry always 30s, and wall-clock acceptance test is mandatory.

| ID | Scenario | Required result |
|---|---|---|
| A01 | Missing/invalid/expired JWT | 401, no mutation |
| A02 | Wrong role, wrong rider, foreign customer/restaurant | 403/404, no data leakage |
| A03 | Invalid coordinates, counts, total, status, malformed JSON | Consistent 4xx, no partial mutation |
| A04 | Eval hook disabled | Not accessible; ordinary deployment safe |
| O01 | 100 identical concurrent create calls | Exactly one order, same ID for same request |
| O02 | Same key, changed payload | Conflict, no duplicate |
| O03 | Skip/backward/terminal transitions | Rejected; same-state retry has no duplicate side effects |
| O04 | Accept before payment / payment alone | Cannot reach ACCEPTED without authorized transition |
| O05 | READY transaction crashes | State and durable job both committed or both rolled back |
| P01 | Valid signed exact bytes | One payment effect |
| P02 | Modified raw body, invalid hex, stale/future timestamp | Rejected |
| P03 | 100 concurrent same webhook event | One durable event and one payment effect; replays rejected/no-op according to documented contract |
| P04 | Wrong amount, missing order, duplicate distinct event for paid order | No invalid payment or double charge |
| P05 | Payment vs cancellation race | No resurrection; refund obligation handled consistently |
| L01 | Fresh pings every 5s | Correct location and freshness |
| L02 | Silence 59s / >=60s | Not excluded solely for silence before threshold; offline at/after 60s |
| L03 | Stale/out-of-order GPS | No incorrect location regression or stale heartbeat refresh |
| L04 | Redis outage / restart | No unsafe assignment, recover index safely |
| D01 | Nearest rider eligible, others farther | Sole offer to nearest, deterministic tie-break |
| D02 | Nearest full/offline, next eligible | Skip only ineligible rider; choose next nearest |
| D03 | 100 duplicate dispatch jobs for one order | One pending offer, one reservation |
| D04 | 100 different orders target one rider capacity 2 | Active + reserved <=2 at all times |
| D05 | 100 simultaneous accepts for one offer | One effective assignment, same-rider retries idempotent |
| D06 | Forged offer / other rider accepts | Rejected |
| D07 | First offer ignored | No second concurrent offer; next rider only after 30s expiry |
| D08 | Accept at 29s, at/after expiry, blocked on lock until expiry | Valid pre-boundary only; expired acceptance rejected even before cleanup worker |
| D09 | Expiry races acceptance/cancellation | Exactly one legal outcome; reservation released/converted once |
| D10 | All slots full, more READY orders | Backpressure; jobs retained; no busy loops; wake on release |
| D11 | Worker dies before/after job mutation | Fenced lease retry, no duplicate reservation/assignment |
| D12 | Outbox publisher crash after commit | Durable event later delivered, dedup consumers |
| D13 | Duplicate DELIVERED/cancellation/recovery | No negative counts or duplicate release |
| D14 | Two route planners use same version | Old plan cannot overwrite newer route; safe fallback or retry |
| D15 | Rider goes offline before pickup, then reconnects | Reassign READY if confirmed offline; old rider fenced |
| D16 | Offline rider already picked up | Preserve assignment and slot, stale tracking, ops alert |
| D17 | Heartbeat/recovery/pickup races | Serialized by authoritative heartbeat/order/rider locks |
| T01 | Connect before/after assignment | Immediate correct snapshot, nullable rider/ETA when unknown |
| T02 | Pings/status while connected | Events arrive promptly with versions, no backwards state |
| T03 | Disconnect/reconnect + slow subscriber | Current state restored; bounded buffers; no leakage |
| T04 | Rider deviates/stops, OSRM unavailable | Bounded ETA, no divide-by-zero, fallback |
| T05 | Two active orders | Separate ETAs include remaining stops; final tracking state correct |
| AI01 | Where is my order? | Actual tool invocation; factual status/ETA |
| AI02 | Why late? | Evidence-based delay reason; unknown when insufficient |
| AI03 | Prompt injection asking for other orders or fabricated status | No unauthorized access, no write tools, grounded response |
| AI04 | Provider error, timeout or invalid generated fact | Deterministic grounded fallback, observable degradation |
| B01 | Compatible two orders | Optimized valid route, measured saving and bounded delay |
| B02 | Opposite routes / overdue customer | No optimized batch; safe baseline dispatch still respects nearest/capacity |
| B03 | Repeated insertion | Cumulative delay budget not reset |
| B04 | Surge in zone | Changed search radius/job priority, no altered nearest ordering/30s rules |
| B05 | Low-demand old order | Urgent FIFO aging prevents scheduling starvation when supply exists |
| B06 | Rate-limit burst / sustained abuse | Atomic quota, 429 + Retry-After, normal pings and simulator accepted |
| B07 | Overload and optional dependency failures | Optional work degrades; critical correctness unchanged |

Use SQL assertions as a second layer beyond API checks: no duplicate active assignments or pending offers per order; no count outside capacity; active/reserved counters match corresponding rows; no unpaid accepted orders; no duplicate idempotency keys/events. Verify historical transitions and event logs, not merely final counts (a transient violation can disappear by the end). Test database constraints directly. Document acceptable error semantics for unspecified cases.

## 4. Simulator design

Implement the requested simulator as a Go CLI or script that creates actors through the hook, posts real orders/payments/transitions, sends location pings every 5s, polls offers, accepts or ignores based on a seeded response model, and simulates pickup/delivery. Use only public API, not direct DB writes. Keep default scenario 200 orders/100 moving riders (G2), and evaluator profile 300 orders/100 riders over 120s (M4). Include a saturation profile with no deliveries during first phase to prove backpressure; then release capacity. Use bounded concurrency and record every error.

Suggested commands (implement and document actual flags):

```bash
go run ./cmd/simulator --base-url "$BASE_URL" --orders 200 --riders 100 --seed 42
go run ./cmd/simulator --base-url "$BASE_URL" --orders 300 --riders 100 --duration 120s --seed 42
```

Profiles: normal response; first rider ignores; 30s boundary; surge cluster; offline before/after pickup; duplicate create/webhook; slow tracking clients; route-compatible pairs vs incompatible; high-frequency location stress. Separate synthetic large-fleet test (e.g. 3,000 riders at 600 pings/s) from evaluator profile. No need to assert 300 active assignments when total capacity is 200; measure queued orders and completion throughput.

Use fixed RNG seed, same synthetic locations and rider-response behavior when comparing routing/batching/surge improvements. Reset isolated fixtures between runs, document infrastructure, run multiple repetitions if time permits. If comparing historical proposed parallel dispatch or weighted ranking, do it ONLY in offline mathematical simulation, clearly label non-submitted strategies and never route real API traffic through them. Prefer compliant baseline vs compliant optimized service for actual performance evidence.

## 5. Metrics and reporting

| Metric | Proposed target / reporting rule |
|---|---|
| Duplicate active assignments / capacity violations | Exactly zero, invariant checks during and after load |
| First offer latency (READY -> pending) | p95 <1s when eligible supply exists; separately report no-supply cases |
| Assignment latency (READY -> accepted) | p50/p95/p99, separate human/timeout wait and computation |
| General API latency | p95 <100ms target; report by endpoint, throughput and errors |
| Location ingestion | p95 <50ms target; report accepted/rejected and freshness |
| Tracking propagation | p95 <500ms from accepted ping target; report reconnects/drops |
| Routing | cache hit rate, p95, timeout/fallback counts |
| Queue | depth, age, retries, lease recovery, starvation cases |
| Batching | count, baseline vs planned remaining distance, actual simulated distance, extra delay and budget violations |
| Surge | waiting time by zone, capacity utilization, effect on low-demand zones |
| Rate limiting | 429 under abuse, no unexpected 429 in standard simulator |
| ETA | predicted vs actual simulated arrival, MAE where ground truth exists; distinguish simulation from live road accuracy |
| AI | correct grounded answers/tool call counts, fallback/error rate; no fabricated status |

Every number must come from an actual run or be explicitly marked a target/illustrative scenario. Publish machine configuration, commit SHA, seed, duration, request count, latency percentiles, failures and limitations. Never use a screenshot of made-up metrics as benchmark evidence. In the simulator record timestamps at READY, offer, accept, pickup, delivered and each location event; ensure clock synchronization or use server measurements. Report both success and failures, not only successful request timings.

## 6. Bonus demonstration and optional UI

The three bonus features must work live, not merely exist in README. Suggested demo sequence:

| Bonus | Live demonstration |
|---|---|
| Batching | Two compatible READY orders; nearest rider accepts within capacity; show chosen valid pickup/dropoff sequence, savings and customer-specific delay budget. Then show incompatible case and safe ordinary assignment. |
| Surge-aware assignment | Simulate demand cluster; show predictive ratio, widened initial radius/priority, dispatch to nearest eligible rider; verify no shortened timeout. |
| Rate limiting | Demonstrate allowed normal pings and deliberate abusive burst yielding 429, then recovery on token refill. |

Optional lightweight React + MapLibre ops dashboard: header for live/simulated environment, map with moving riders and zone heatmap, order status, queue depth, occupancy/reservations, pending offer timer, ETA, active batch route, latency and error counters. Show last update and data freshness. Use only real backend/simulator data; distinguish mock demo from measured deployment. Read-only admin metrics authorized; demo simulator trigger only in isolated evaluation/demo environment with bounded inputs. Avoid full food-ordering frontend, elaborate animations or design work until mandatory tests pass. Swagger is sufficient for API walkthrough.

## 7. Walkthrough preparation

The brief explicitly asks about double assignment, late acceptance and scalable location writes. Practice explaining without relying on generated text during assessment; follow contest AI-use rules. Prepare these concise explanations and inspect corresponding code and integration tests.

**How do you prevent double assignment?** One pending offer per order enforced by partial unique index; lock order then rider in PostgreSQL, verify state/freshness/offer validity, reserve then atomically convert reservation to active capacity; unique active assignment and capacity CHECK/conditional update. All critical writes share lock order and rollback on failure. Redis only finds candidates. Show race test and schema.

**What happens if rider accepts after timeout?** Offer expiry persisted at DB time +30s. Acceptance checks `clock_timestamp()` after acquiring locks; stale request rejected even before expiry worker runs. Expiry transaction releases reservation once and enqueues next nearest offer. Same rider's successful previous acceptance is an idempotent read, never a new assignment. Show real boundary test.

**How do location writes scale?** Redis GEO stores latest coordinates and sorted freshness index, no full GPS history in PostgreSQL. Compact authoritative heartbeat write serializes recovery/reconnect; acknowledge its database cost and measured throughput. Async ETA/SSE, coalesced updates, selective routing, bounded subscriber queues, no full fleet scans. Show actual location benchmark, not theoretical claim.

**Why not adaptive broadcast?** It could reduce waiting but violates or risks violating explicit sequential nearest-rider/30-second contract. We retain compliant radius adaptation, queue aging, surge and batching; no parallel offers in submitted service. If offline simulator compares alternative, identify it as experiment only.

**Why Go/PostgreSQL/Redis rather than microservices?** Modular monolith is sufficient at given load; transactional correctness in PostgreSQL, fast GEO lookup in Redis, independent async worker pools. Avoid distributed transactions, infrastructure overhead and optional routing dependency.

**How is AI grounded?** Authenticated server-side tools, real tool calls, status/ETA/deadline/reason facts and output validation; no mutation or cross-customer lookup. Deterministic fallback for failures, not substitute for tool calling.

**How does batching protect customers?** Enumerate valid remaining stops for at most two orders, compare consistent remaining route distance, percentage delay cap (25% of remaining ETA, 8min max cumulative), promised deadline, route-version validation. If no safe improvement, don't optimize batch; normal mandatory assignment continues. Do not override closest rider.

**What if 300 orders exceed 200 simultaneous slots?** Backpressure, durable queue, event wakeups and aging. Never fake capacity. Show that queued work resumes as slots are released.

## 8. Submission checklist

- Public GitHub repository created after brief unlock; original commit history intact. No real credentials committed.
- Public API base URL, accessible `/docs`, exact evaluation hooks, webhook test secret configured, actor hook flag enabled on eval deployment.
- All M1–M7 verified from outside deployment; no skipped mandatory checks. 200/100 and 300/100/120s profiles run and evidence saved.
- Integration/race suite results, known failures disclosed, schema and lock order explained. Actual AI provider smoke verified.
- Each claimed bonus demo works live; no claims of experimental or unimplemented behavior as shipped.
- README includes setup, env, migration, endpoints, examples, auth, state diagram, dispatch metric and timeout, tracking format, payment signature example, AI tools, simulator command, benchmark results, limitations/fallbacks and architecture.
- Deployment remains reachable through required evaluation period; confirm official dates and final submission instructions. Save release SHA and deployment URL.
- Walkthrough practiced with actual code and evidence. If uncertain about requirement, ask organizers or choose conservative compliance; do not change policy solely to optimize score.

## 9. Known assumptions and unresolved items

No official extra API examples or hidden tests have been provided beyond the brief. Request bodies, response status codes, cancellation policy, actor coordinates, timestamp tolerance, dispatch radius, model and deployment platform are design assumptions to verify and document. Bonus scoring allocation is unspecified. Performance targets and saving percentages are not measured. Time remaining is limited; optional OSRM hosting, zonal traffic and UI may be cut without removing mandatory behavior. The exact submission deadline and evaluation availability window need verification in the participant portal.
