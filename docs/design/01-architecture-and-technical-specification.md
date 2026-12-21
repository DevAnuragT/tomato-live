# Tomato Live — Architecture and technical specification

**Status:** agreed design baseline · Software Engineer (Backend), Build  
**Authority:** the supplied hackathon problem statement overrides every design suggestion in this file.  
**Implementation status:** specification only; no code or performance claims have been verified.

## 1. Objective and non-negotiable contract

Build a backend for 50,000 orders/day in one city. A READY order is offered asynchronously to the nearest available rider within a radius. A rider has 30 seconds to accept; if the offer expires, move to the next eligible rider. No order can have two active assignments, and a rider cannot exceed capacity. Customers receive live location, status and ETA. Payments are verified before restaurant acceptance. AI support uses real data through tool calls. Frontend optional.

**Policy freeze:** the submitted API always uses sequential, nearest-eligible-rider offers. No simultaneous offers for a single order, early timeout, weighted-distance override, or hidden evaluator-specific dispatch policy. Adaptive parallel offers and weighted ranking may be studied in an isolated simulator only; they never create real offers. Adaptivity in the submitted service means radius expansion when no candidate is found, event-driven scheduling, efficient routing, and surge-aware queueing. The original 30-second window is never shortened for surge. Genuine cancellation, offline status, or explicit loss of eligibility may invalidate an offer; no arbitrary early expiry. Prefer waiting the full window when validity is uncertain.

Score: M1–M7 plus engineering = 100 points; bonus = up to 30 points total. Exact split of bonus points is unspecified. No expected score is guaranteed.

## 2. System architecture

```mermaid
flowchart TD
  A[Customer / Restaurant / Rider / Admin] --> H[Go HTTP API: JWT, validation, limits]
  H --> O[Orders and payments]
  H --> L[Location ingestion]
  H --> S[Tracking SSE]
  H --> AI[AI support: authorized read tools]
  O --> P[(PostgreSQL: authoritative state)]
  O --> Q[Durable job queue and outbox]
  Q --> W[Dispatch workers]
  W --> R[(Redis: GEO, latest locations, cache)]
  W --> P
  W --> E[Route planner: optional OSRM]
  L --> R
  L --> P
  L --> T[ETA and location event processing]
  T --> S
  E --> T
  P --> Q
  Q --> S
  AI --> P
  AI --> R
```

Use a modular monolith in Go + Chi, pgx/sqlc, PostgreSQL, Redis, SSE, OpenAPI/Swagger UI, Docker. OSRM is optional, with a deterministic Haversine fallback; H3 supports zonal aggregation. LLM uses structured tool calling with read-only authorization. No Kafka/Kubernetes requirement. Isolate worker pools (dispatch, outbox, ETA, recovery, AI) with bounded queues and timeouts. PostgreSQL is the source of truth for business state and heartbeat freshness; Redis is an acceleration layer, not a distributed lock authority.

Order API writes the READY transition, dispatch job, and durable status event in one transaction, then returns. No dispatch, routing or LLM call in the HTTP status transition. Queue workers perform dispatch independently. Rider location handler persists the authoritative heartbeat and updates Redis; tracking/routing work is asynchronous. Reconcile cross-store partial failures; never accept an expired/stale offer merely because Redis appears healthy.

## 3. API contract

All paths below are literal requirements. `/docs` serves accessible OpenAPI documentation. UUIDs, integer minor-unit money, UTC timestamps, and Bearer JWTs are proposed conventions. Request schemas not explicitly specified in the brief must be documented and checked against any official supplemental examples before freezing; do not introduce avoidable required fields. Use strict validation without rejecting benign additional fields unnecessarily. IDs returned by actor hooks must work across all endpoints.

| Method and path | Authentication and behavior |
|---|---|
| POST `/api/orders` | Customer JWT; required `Idempotency-Key` header; create order with status PLACED; return JSON including `id`, `status`, `total`. |
| POST `/api/orders/:id/status` | Authorized actor; enforce legal transitions and payment gate. |
| POST `/api/riders/:id/location` | Matching rider JWT; validate coordinates; update last-seen and latest position. |
| POST `/api/riders/:id/offers/:offerId/accept` | Matching rider JWT; transactional acceptance; safe replay of an already-successful acceptance. |
| GET `/api/orders/:id` | Customer owner, owning restaurant, assigned rider or authorized admin as applicable; includes `id`, `status`, `total`. |
| GET `/api/orders/:id/track` | Owning customer (or authorized admin if documented); authenticated SSE with immediate snapshot and ongoing events. |
| GET `/api/riders/:id/offers` | Matching rider JWT; exact response `{"offers":[{"offer_id":"...","order_id":"..."}]}`; only currently valid pending offers. |
| POST `/api/eval/actors` | Enabled by evaluation env flag; exact request/response below. Isolate deployment and test data. |
| POST `/api/payments/webhook` | Signed provider request; verify raw-body HMAC; no customer JWT required. |
| POST `/api/support/ask` | Customer JWT; grounded, read-only order tools; ops classification separately authorized. |
| GET `/docs` | Public API docs. |

Proposed supplemental endpoints: login/registration or seeded credentials for ordinary users, admin metrics and delay classifications, health/readiness, and an authenticated operations demo. They never replace required endpoints.

### 3.1 Exact evaluator hooks

`POST /api/eval/actors` request:

```json
{"riders":100,"restaurants":10,"customers":300,"near":{"lat":19.076,"lng":72.8777},"rider_capacity":2}
```

Response (example IDs/tokens, not credentials):

```json
{"riders":[{"id":"r1","token":"jwt","capacity":2}],"restaurants":[{"id":"s1","token":"jwt"}],"customers":[{"id":"c1","token":"jwt"}]}
```

Honor counts, requested rider capacity, and near coordinates; generate unique actors and valid role-scoped tokens. Document whether generated riders begin online; preferable to seed a fresh location near the supplied coordinates so they are usable, with normal 60-second expiry thereafter. This is an assumption, subject to official examples. Do not add undisclosed extra auth to this hook if the evaluator contract only specifies the env flag. Bound resource use generously enough for the provided workload. Disable the hook outside the evaluation environment.

`POST /api/payments/webhook` exact shape:

```json
{"id":"evt_1","type":"payment.succeeded","data":{"order_id":"order_id","amount":49900}}
```

Header: `X-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>`.

Set `PAYMENT_WEBHOOK_SECRET=whsec_aiopen_r2_test` in evaluation deployment only. Do not use a real production secret or include private credentials in the public repo. Amount above is illustrative; the actual amount must match the order's returned `total` using the same units.

### 3.2 Proposed unspecified payloads

These are design assumptions, not official requirements: order creation `{restaurant_id, total, delivery_location:{lat,lng}}`; restaurant location from its record; status `{status}`; location `{lat,lng, timestamp?, speed?}`; support `{order_id, question}`. Accept an empty acceptance body. If official examples specify other names, adopt those; use reasonable compatibility aliases where unambiguous, without weakening validation. Server-side compute price from items if a price catalogue exists; otherwise validate positive bounded total and document mock-commerce semantics. Do not require an unrelated menu/cart system. Restaurant/customer actor locations should be seeded or resolved for minimal test requests; explicit coordinates take precedence, with no fabricated real customer location.

Consistent error JSON: `{"error":{"code":"OFFER_EXPIRED","message":"The offer has expired","request_id":"..."}}`. HTTP 400 invalid input, 401 unauthenticated, 403 forbidden, 404 missing or intentionally concealed resource, 409 illegal transition/conflict, 429 rate limit, 503 temporary service outage. Successful creation 201; repeat same idempotency key returns original resource and documented success status. Repeated successful acceptance by same rider is idempotent; another rider cannot claim it. Exact unspecified success codes are assumptions; test hooks should return straightforward 2xx responses.

## 4. State machine, authorization and payments

Order status: `PLACED -> ACCEPTED -> READY -> PICKED_UP -> DELIVERED`. `CANCELLED` terminal. Restaurant owning order may accept only after verified payment; restaurant marks READY; current assigned rider may pick up/deliver. Customer may cancel pre-restaurant-acceptance; restaurant/admin may cancel before pickup (proposed policy, subject to any official clarification). No ordinary cancellation after pickup; escalate to operations. Admin never bypasses payment or state invariants. A repeated legal transition already performed may return existing state idempotently; illegal jumps or backward transitions are rejected. Separate payment state (`PENDING`, `PAID`, optionally `FAILED`, `REFUND_PENDING`, `REFUNDED`), offer state, and assignment state. Cancellation releases active reservations/assignments once, cancels jobs/offers, and records refund obligation if paid; do not claim a real refund is executed by the mock provider.

Creation idempotency: unique `(customer_id, idempotency_key)` plus canonical validated payload hash. Same key and same semantic request returns original order, different hash returns conflict. Insert in a transaction; on unique conflict read existing result safely. Retain key for the evaluation lifetime at minimum.

Webhook: limit body size, preserve raw bytes, parse timestamp and hex signature, reject malformed/out-of-window timestamps (initial tolerance 300s, configurable), compute HMAC-SHA256, constant-time comparison, then parse event. Verify type, order existence, exact amount. In one transaction lock order, record unique provider event ID, mark paid and insert outbox event. A replay is explicitly rejected (proposed `409 WEBHOOK_REPLAY`) with no duplicate side effects; a distinct event for an already-paid order cannot charge/credit again. Check evaluator's expected acknowledgement semantics if published; legitimate retry acknowledgement may be 2xx only if documented as an idempotent no-op and consistent with replay rejection. Payment must never automatically skip restaurant acceptance. Handle paid-after-cancel safely (record payment and refund obligation, not resurrect order). Audit without logging secrets or JWTs.

## 5. Data model and invariants

Use migrations and foreign keys, constraints, appropriate indexes, UTC `timestamptz`. Suggested fields (not executable SQL):

| Table | Key fields and constraints |
|---|---|
| actors | id, role, password hash/credential metadata, created_at; role enum |
| restaurants | actor_id PK/FK, lat, lng |
| riders | actor_id PK/FK, capacity, active_count, reserved_count, last_seen_at, heartbeat_version, route_version; CHECK counts >=0 and active+reserved <= capacity |
| orders | id, customer_id, restaurant_id, pickup/dropoff coords, status, payment_status, total, created_at, ready_at, promised_at nullable, version, current_eta; CHECK total >0 |
| idempotency_keys | customer_id, key, request_hash, order_id; unique pair |
| payment_events | provider_event_id unique, order_id, amount, body_hash, received_at |
| offers | id, order_id, rider_id, status, created_at, expires_at, attempt_round, route_version; partial unique order_id WHERE status=PENDING; index rider_id/status/expires_at |
| assignments | id, order_id, rider_id, state, assigned_at, ended_at, reason; partial unique order_id WHERE state=ACTIVE; index rider_id/state |
| rider_route | rider_id, version, remaining stops, estimated arrival times; version synchronized with riders |
| batching_budget | order_id, original_eta_seconds, cumulative_added_seconds, promised_at; never reset on replan |
| dispatch_jobs | id, order_id, kind, run_at, priority, urgent, state, lease_until, lease_token, attempts; unique active logical job; indexes for due jobs and expiry |
| outbox | id, aggregate_id, aggregate_version, event_type, payload, published_at, retry metadata; unique business event identity |
| order_history | id, order_id, from/to state, actor_id, timestamp, reason; immutable audit |

Use Redis GEO key for rider coordinates, sorted-set last-seen index for candidate cleanup, latest-location hashes with bounded TTL, per-zone cached counters, rate-limit buckets, route cache and best-effort tracking pub/sub. Redis restart must not change assignment counts. Durable state and an authoritative heartbeat timestamp remain in PostgreSQL. Only count active assignments and reservations according to their transactional lifecycle. Periodically audit count reconciliation; alert on discrepancies rather than silently masking bugs.

Lock ordering for all mutations: order rows in deterministic ID order, then rider rows in ID order, then offer/assignment/job details as needed. Never hold a rider lock and subsequently acquire another order lock out of order. Claim queue leases in short separate transactions; process business transactions with the same global order. Any multi-order operation requiring extra locks must preidentify them and retry if the set/version changes. No external I/O while holding locks.

## 6. Algorithms — approved compliant implementation

### A1. Sequential nearest dispatch with adaptive radius

Policy: one PENDING offer per order, valid for 30 seconds. Redis GEO returns nearest candidates sorted by distance; authoritative PostgreSQL checks rider freshness, capacity and reservation state. Initial radius 0.5 km, expand to 1/2/3 km (configurable maximum) only if no untried eligible candidate exists in the current radius. Surge may increase the initial radius but cannot skip closer candidates. Search radius is a limit, not an order of preference; use a stable distance then ID tie-break. If no candidates anywhere, park job and use wakeup/backoff. Do not use a hard top-K cutoff that hides eligible riders behind full/offline ones; page or widen candidate retrieval within configured limits. Skip previously expired offers in the current round; only after exhausting eligible riders may a new round retry, with cooldown. Newly available nearer riders are considered on the next offer, never displace an existing valid offer.

```text
handle_dispatch(order_id, lease_token):
  if not READY or active assignment or active offer: return
  get bounded geo candidate pages (in increasing distance)
  for candidate in distance order:
    transaction: lock order then rider; validate lease, status, absence of pending offer
    check current authoritative heartbeat (<60s), capacity, candidate still eligible
    reserve 1 slot; create PENDING offer with expires_at = db_clock + 30s
    schedule durable expiry job; write offer event; commit; return
  if no eligible candidate in radius: expand until configured max
  park with bounded retry; wake on supply changes
```

Nearest is measured using fresh straight-line GEO distance (explicit metric in README). Real-world position changes during computation cannot be frozen globally; rank a consistent candidate snapshot and recheck eligibility before commit. If nearest becomes unavailable, retry next. Strict mode uses hard reservation to avoid overbooking while the offer is outstanding; capacity is active + reserved. Accept converts reserved to active, expiry/cancellation releases reservation once. At the expiry boundary use `clock_timestamp()` after acquiring locks. No sleep for 30s in worker; schedule a due job instead. Only exceptional invalidation (cancellation, offline) can terminate validity early. Complexity: spatial lookup output-sensitive, O(K) candidate validation, bounded work per attempt; DB lock contention depends on fleet concentration.

### A2. Rider ranking

Submitted policy: ascending geo distance among available riders, deterministic ID tie-break. Availability means valid actor, fresh heartbeat and free unreserved capacity. Keep optional weighted score `0.5*T + 0.2*L + 0.2*D + 0.1*F` (normalized pickup time, workload, detour, fairness penalty) only in offline simulation/diagnostic comparison, not a production assignment decision. Do not make OSRM a dispatch dependency or skip a nearer rider due to road ETA, surge origin or a score. Multi-factor ranking is an experiment, not a claimed implemented bonus.

### A3. Hybrid routing

Use Redis/Haversine for cheap proximity, and optional OSRM table/route calls for travel-time estimates of selected rider and remaining route. Batch matrix queries, preserve directionality, cache approximate cell-pair results with short TTL; distinguish approximate cache hits from exact routes. Haversine fallback uses configurable road multiplier and bounded speed (initial 1.3 and 25 km/h; illustrative). Circuit breaker and total routing time budget (initial 150ms per optional task), no live dependency on public demo routing servers. For normal dispatch the selected rider is not changed by this computation. Time estimates never fabricate live traffic. Routing profile and map coverage documented. Validate lat/lng; Redis GEO latitude supported range is narrower than full WGS84; reject unsupported positions consistently.

### A4. Dynamic constrained batching (bonus)

The nearest eligible rider is offered first regardless of batching benefit. If selected rider has one active order and capacity for another, evaluate legal insertion into remaining stops. If neither picked up, four stops yield six valid permutations (pickup before corresponding delivery); if already picked up, enumerate only remaining stops. Start from current rider location. Choose the feasible route minimizing remaining travel distance/time. Compare against independent remaining travel (consistent starts and assumptions; do not count already-travelled legs). No waiting to form a batch. Optimize outside locks, store route version; accept only against a valid plan or safe non-optimized fallback. If route version changed, recalculate outside transaction within offer deadline. Never let routing block mandatory acceptance: if optimization cannot be used, append new order's pickup/dropoff after existing commitments, respecting precedence and capacity, and mark late risk if necessary. This is ordinary sequential service, not an optimized batch or claimed saving. Bonus batching only if constraints pass; no policy overriding nearest rider or silently rejecting an otherwise valid capacity slot.

Initial constraints (tunable, not official): at least 15% distance saving, 20% individual detour cap; delay budget for each existing order = min(25% of its current unbatched remaining ETA, original remaining cumulative budget capped at 8 minutes, promised deadline slack where available). Original total budget = min(25% of original ETA, 8min); subtract all previously added batching delay, never reset budget after replanning. For the new order compare to reasonable standalone ETA and apply analogous constraints. Clamp negative slack to zero; do not add delay to already overdue orders. Only batch READY, paid orders. Keep customer-specific ETA and audit route decisions. For K candidates, constant-sized permutations give O(K) computation excluding routing; submitted policy evaluates only the selected rider's relevant stops. Routing failure => safe baseline route.

### A5. Hybrid adaptive ETA

Initial ETA = remaining route travel + pickup/dropoff service buffers + any known preparation/assignment uncertainty. Before assignment show status and nullable/clearly approximate ETA, not fictitious rider. For batched route, sum all stops preceding this customer's dropoff. Use server timestamps, validated GPS speed, EMA `v = 0.2*v_new + 0.8*v_prev`, clamp adjustment, avoid near-zero divisions, filter implausible jumps. Track progress against cached route (bounded local segment search; not universally O(1) for full polyline); re-route on meaningful deviation, pickup, route change or sustained slowdown. Each 5s ping can update local ETA; coalesce expensive work, cap OSRM calls. Optional H3 zone speed ratios from recent moving riders with adequate samples; exclude restaurant waits and avoid double-counting slowdown already reflected in individual speed. Sparse data uses baseline. ETA is estimate, promised deadline stored separately. Offline shows last location with stale flag and uncertain ETA; terminal events final.

### A6. Predictive surge (bonus)

H3 zones share ETA aggregation. For zone `S=(Q+lambda*T)/max(1,C+mu*T)` with Q waiting READY orders, C currently usable unreserved slots, lambda recent READY arrivals/min, mu predicted released slots/min, T initially 5 min. Update from events with periodic bounded reconciliation, snapshot ~10s, smoothing/hysteresis. Initial ratio bands <1 / 1–2 / >2; use wider initial search radius (0.5/1/2 km), prioritize jobs with aging and make batching evaluation more likely within same constraints. Do not shorten 30s offers, send multiple offers per order, prefer farther rider or block nearest on zone-supply penalty. Cross-zone supply is advisory for ops and search coverage only. No surge pricing. If no nearby free slots, park jobs rather than flood offers. Redis counters are estimates; PostgreSQL authoritative eligibility. Fallback normal sequential dispatch. O(1) incremental aggregation at fixed resolution, O(Z) periodic zone reconciliation excluding event queries.

### A7. Durable priority queue

Priority `P=0.4W+0.3U+0.2S+0.1F` normalized waiting age, deadline urgency, surge and freshness. If no food metadata, use age proxy; if no deadline, neutral documented factor. At initially 15min wait switch to urgent FIFO tier ordered by original ready_at and ID, preventing bounded-score starvation when eligible supply and workers exist. Indexed due-time + priority, `FOR UPDATE SKIP LOCKED`, short claim transaction, expiring fenced lease token, retry on transient failure. Verify lease token before business mutations; unique logical jobs and idempotent handlers. Use event-driven wakeup on capacity release, new online rider, meaningful eligibility/location changes, cancellation and expiry; wake bounded local jobs, not whole city. Retry fallback 2/4/8/16/30s with jitter; offer expiry job scheduled precisely at 30s independent of retry backoff. Priority refresh in bounded batches, not global scan per ping. Preserve original age across retries. DB B-tree maintenance O(log N) typical; actual claim cost depends on selectivity/contention.

### A8. Hybrid concurrency

```text
accept(order_id, rider_id, offer_id):
  plan route outside locks (optional)
  BEGIN; lock order; lock rider; lock offer
  if same accepted offer already committed: return same result
  require matching rider and current order READY and no active assignment
  require offer PENDING and db clock < expires_at; require fresh heartbeat
  require reservation exists; validate/replan version or safe baseline route
  convert reserved_count -= 1, active_count += 1 atomically
  insert ACTIVE assignment (unique order), mark offer ACCEPTED
  update rider route/version; write outbox; finish relevant jobs; COMMIT
```

All writes must pass capacity checks and DB constraints. Reserve with `UPDATE ... SET reserved_count=reserved_count+1 WHERE active_count+reserved_count<capacity RETURNING ...`; zero rows means no slot. Release once only on conditional state transition; completion/cancellation/recovery atomic with capacity and outbox. Pessimistic order/rider locking; optimistic route versioning; retries with bounded jitter on deadlock/serialization failures. `clock_timestamp()` after locks (not transaction-start `now()`). Expiry worker locks in same order, verifies offer still pending, marks expired, releases reservation and schedules next offer atomically. Never reset expiry on retry. A repeated success after expiry is an idempotent read, not a new assignment. Outbox at-least-once, consumers deduplicate by event ID/version. No Redis distributed locks for critical correctness.

### A9. Offline detection and recovery

Mandatory offline at >=60s since last valid fresh ping. Earlier 15/30s diagnostic states may appear in operations only; do not exclude or down-rank an otherwise available rider before 60s. Use Redis sorted set to find stale riders in O(log N + K), then verify PostgreSQL heartbeat under rider lock. Persist compact heartbeat timestamp and connection version on accepted fresh pings; coordinates in Redis. Prevent old/out-of-order updates from refreshing freshness using server receipt time and optional client sequence/time validation; handle devices without sequence with documented semantics. Redis/DB failure must not cause false recovery; use authoritative heartbeat reconciliation, suspend unsafe dispatch if spatial data missing.

Pending offer: expire/invalidate if rider truly offline; release reservation; requeue. Assigned before pickup: revoke, release active slot, requeue READY order preserving age; use current assignment ID/version to fence old rider. After pickup: retain assignment and capacity, mark stale tracking, alert ops; never give physical food to a second rider automatically. Reconnect resumes only current active assignments; revoked assignments stay revoked. Serialize recovery against heartbeat, acceptance and pickup; for recovery of multiple orders handle deterministic order locks, not rider-then-order inversion. Make jobs idempotent and verify heartbeat again under lock.

### A10. Adaptive rate limiting (bonus)

Redis atomic token bucket using Lua, per authenticated actor and endpoint; per-IP for unauthenticated auth traffic. Initial per-minute targets: location 60, acceptance 120, status 60, order create 30, order reads 120, AI 10; configurable bursts and limits. Size normal limits to cover legitimate actor workloads and evaluator simulator without arbitrary actor-token bypass. Hook limits appropriate for batch sizes, webhook limits must allow legitimate provider retries. Return consistent 429 + Retry-After. Redis unavailable -> bounded conservative local limiter, not exact global quota. Protect critical endpoints through reserved pool capacity; shed optional route/AI analytics first under overload, without reducing security or correctness. Do not disable mandatory features as normal operation. Deduplicate insignificant location index writes only if freshness and tracking contract maintained; never suppress meaningful updates. Cap SSE subscribers/buffers and slow clients. Token operations O(1) per key, TTL cleanup.

## 7. Realtime and AI contracts

SSE `text/event-stream`, authenticated ownership, immediate snapshot on connection; include order ID, status, rider location (or null), ETA (or null), last_seen, stale indicator, assignment/event versions. Emit durable status/assignment events and transient coalesced location events. Heartbeats, no proxy buffering, bounded per-client queues, reconnect snapshot; if `Last-Event-ID` is supported, replay available durable events or resync when history unavailable. No guarantee of lossless GPS history. Prevent snapshot/subscribe gap by subscribe-buffer-snapshot-version reconciliation; ignore stale versions. Stop or finalize on delivered/cancelled. Document Bearer token via fetch streaming (native browser EventSource cannot set arbitrary headers; avoid URL JWT). Auth scope checked before subscription and for revoked assignment changes.

AI `POST /api/support/ask`: model calls authorized tools `get_order_status`, `get_dispatch_info`, `get_tracking_eta`, `get_delay_reason`; server validates IDs/ownership independent of model. No write tools. Tool results carry timestamps and uncertainty; answer only from returned facts, with deterministic grounded fallback for provider outage or unrecognized answer. Validate generated structured facts against tool outputs; if unsupported claims, render server-built response. Ops delay codes: PAYMENT_PENDING, RESTAURANT_DELAY, NO_AVAILABLE_RIDER, OFFER_TIMEOUT, RIDER_OFFLINE, DELIVERY_DELAY, UNKNOWN. Classifier derives from actual state, deadlines, offers and freshness; do not equate ordinary prep with lateness. Bound model time, tokens, retries and request volume; redact private data from prompts/logs. Actual tool calling is mandatory in normal operation; fallback is resilience, not a replacement.

## 8. Performance and failure policy

50k orders/day averages ~0.58/s; evaluator 300 in 120s = 2.5/s; 100 riders every 5s = 20 pings/s. Illustrative 3,000 online riders = 600 pings/s. Capacity 100 x 2 = 200 simultaneous assignments/reservations; remaining orders wait until capacity frees. Do not claim all 300 must be simultaneously assigned. Measure realistic peaks separately. Targets, not benchmarks: API p95 <100ms, location p95 <50ms, first offer p95 <1s with eligible supply, tracking propagation p95 <500ms from accepted ping, zero invariant violations. Use bounded pools and separate expensive work; report actual infrastructure, percentiles, queue wait and errors. Heartbeat DB writes are an intentional correctness trade-off; load-test and optimize only without weakening atomic freshness checks.

| Failure | Behavior |
|---|---|
| PostgreSQL unavailable | Fail critical writes safely; no fake success. |
| Redis unavailable | Keep DB correctness; retry location/dispatch safely; pause unsafe spatial selection; local limiting. |
| OSRM unavailable | Haversine/cached approximation, route fallback. |
| AI unavailable | Grounded deterministic answer and observable degradation. |
| Outbox publisher crash | Recover unpublished durable events; deduplicate. |
| Worker crash | Lease expiry + fencing + idempotent job replay. |
| Slow SSE client | Coalesce location or disconnect/resync; protect durable state. |

## 9. Decisions requiring verification

The brief does not define all bodies, success/error codes, cancellation permissions, coordinates for generated actors, maximum search radius, delivery deadline semantics, refund handling, JWT expiry, or webhook timestamp tolerance. The above are explicit implementation defaults, not claims of official requirements. Check any official dashboard/examples before coding; document final choices. Do not invent evaluator behavior. Public repo created after brief unlock, test secret/actor hook isolated, no real credentials. The exact submission deadline should be confirmed in the participant portal; plan assumes the earlier previously discussed Dec 26 deadline. No feature is considered done until its integration tests and live deployment pass.
