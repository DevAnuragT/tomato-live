# Tomato Live — Implementation and agent execution plan

**Status:** implementation blueprint, not implemented.  
**Required companion:** `01-architecture-and-technical-specification.md` is the technical source of truth; the official problem statement overrides both.  
**Goal:** finish the 100-point foundation, then the three bonus features (up to 30 points total), then polish. Never trade contract compliance for a bonus.

## 1. Repository and collaboration rules

Create a new public GitHub repository after the brief unlocks. Do not reuse a prior project repository. Keep authentic incremental commits; never fabricate history, benchmarks or tests. Do not commit credentials, model API keys, real customer data or deployment tokens. Evaluation environment explicitly enables actor hook and sets the required public test webhook secret. Production-like environment disables the hook and uses private secrets.

Place these three documents under `docs/design/`, and preserve a copy of the exact official brief in `docs/problem-statement.md` if permitted by contest rules. Use `README.md` for how to run, deploy, test and evaluate; OpenAPI at `/docs` is mandatory. Each agent reads all three docs, owns a bounded module and records decisions/deviations in a PR. A single lead controls migrations, shared types, endpoint signatures, lock order and integration. Agents must not independently add mandatory fields or change 30-second offers, distance ordering, payment state, offline threshold or safety invariants. No adaptive parallel offers in deployable code; experimental simulator only if time permits.

Suggested layout:

```text
cmd/api/main.go
cmd/simulator/main.go
internal/
  config/          # env, validation, feature settings
  platform/        # pgx pool, Redis, clock, logging, metrics, HTTP helpers
  auth/            # JWT, actor and role checks
  orders/          # create, idempotency, state machine, history
  payments/        # exact signed webhook, transaction and replay protection
  actors/          # role records + evaluation hook
  locations/       # authoritative heartbeat and Redis GEO
  dispatch/        # sequential nearest policy, offers, reservations, recovery
  jobs/            # durable queue, leases, priority and wakeups
  routing/         # Haversine, optional OSRM, cache, route insertion
  tracking/        # event fanout, SSE, ETA
  surge/           # H3 zones, demand/supply counters
  support/         # LLM provider, read-only tools, grounded fallback
  ratelimit/       # Redis token bucket and overload control
  outbox/          # durable publishing and deduplication
  observability/   # metrics and health
  testutil/        # isolated DB/Redis fixtures, fake clock/providers
  db/              # generated sqlc queries and shared transaction helpers
migrations/
api/openapi.yaml
web/               # optional lightweight ops dashboard
scripts/           # smoke/deploy/simulator helpers
integration/
loadtest/
docs/design/
Dockerfile
compose.yaml
Makefile
.env.example
.github/workflows/ci.yml
README.md
```

Choose Go dependencies compatible with the selected pinned toolchain. Do not assume dependency versions or cloud prices from this plan; verify during setup. Keep optional OSRM/H3 and frontend isolated, with predictable fallbacks. Baseline deployable = API + worker in one Go process, PostgreSQL, Redis.

## 2. Phase gates and task dependencies

| Gate | Deliverables | Required evidence before moving on |
|---|---|---|
| G0 Contract freeze | Exact brief, OpenAPI skeleton, config, DB migrations, module interfaces, error conventions, CI skeleton | Lead reviews exact paths, hook shapes, state transitions, lock hierarchy and assumptions |
| G1 Foundation | Auth, actors, orders, idempotency, payment verification, legal transitions, transactional READY job | Integration tests for duplicate orders, invalid transitions, unauthorized roles, forged/replayed webhooks |
| G2 Dispatch | Redis location + heartbeat, nearest selection, queue leases, reservations, offer acceptance/expiry, pickup/delivery release | Concurrency and 30s timeout tests against real PostgreSQL/Redis, no capacity violations |
| G3 Complete core | SSE, ETA, offline recovery, AI tools + ops delay codes, docs, deployed smoke tests | Every mandatory endpoint works end-to-end; first simulator profile passes |
| G4 Bonuses | Constrained route insertion, surge-aware assignment, rate limiting | Live demonstrations of each, no baseline regression |
| G5 Release | Load tests, optional dashboard, docs, deploy and walkthrough | Public URL and repo verified, evaluation flags and secret set, results reproducible |

Critical dependency chain: shared schema/interfaces -> payment & state machine -> READY job -> dispatch and accept -> tracking and simulator -> full-system tests. Location service, auth, AI provider adapter and routing adapter can be developed in parallel after G0. Optional frontend depends on stable APIs and actual metrics. Do not merge G4 logic that breaks G2. If implementation time runs short, skip dashboard, rider-derived traffic, optional OSRM deployment, and experimental simulator policies before sacrificing mandatory reliability or working bonuses.

## 3. Agent ownership

Use isolated branches/worktrees. Lead creates initial repo, migrations and interface contracts before parallel work. Integrate small PRs frequently; avoid multiple agents editing the same schema/generated output.

| Role | Ownership | Deliverables and acceptance |
|---|---|---|
| Lead / integrator | config, DB schema, contracts, wiring, CI, deployment | G0, common transaction and error helpers, authoritative invariant review, clean merges, final deployment |
| Agent A — orders & security | auth, actors, orders, payments | M1/M2/M6, exact eval actors & webhook, state ownership, idempotency under races, tests |
| Agent B — dispatch | jobs, locations, dispatch, recovery | M3/M4, single pending offer, nearest rider, 30s clock, transactional slot accounting, fenced leases, recovery tests |
| Agent C — routing & realtime | routing, tracking, ETA, batching | M5 + batching bonus; initial snapshot, event stream, deterministic fallback, route version validation, delay constraints |
| Agent D — support & optimization | support, surge, ratelimit | M7 + surge/rate limit bonuses, tool-call authorization, safe overload handling; depends on shared read interfaces |
| Testing / review agent | integration, loadtest, simulator, adversarial review | Independent black-box tests, state invariants, race tests, fault injection, reproducible metrics; may review but not silently alter production modules |
| Optional presentation agent | web, README demo visuals | Real metrics and tracking only; no simulated result masquerading as production benchmark; clearly labeled simulation |

Small team / limited credits: lead + A/B/C, with lead handling D and a separate review pass. Parallelize only after contracts freeze. Agent outputs must be code, tests, a concise change summary, commands run, known failures and assumptions. No blanket instruction to rewrite repository or change stack. Lead decides conflicting proposals.

### Reusable coding-agent kickoff prompt

```text
You are working on Tomato Live, India AI Open Backend Build.
Read docs/problem-statement.md and all three docs/design files before editing.
The official brief overrides all proposals. Own only the assigned module.
Do not implement parallel offers, shortened offer windows, non-nearest ranking,
unsafe capacity changes, or evaluator-specific dispatch behavior. Exactly one
active offer per order; full 30s validity unless genuinely invalidated.
Do not hold DB locks during external routing/LLM calls.
Write tests with real PostgreSQL/Redis for transactional guarantees. Follow the
shared migration/lock order/API contracts. Document any unspecified choices.
Before changing shared contracts, report the conflict to the lead.
Return changed files, tests run and results, unresolved issues, and review notes.
Never claim tests or benchmarks that you did not run.
```

## 4. Interface freeze checklist

Lead publishes interfaces before agent branches diverge. Names below are suggested, not a second source of truth for API request shapes.

- `OrderService.Create(ctx, customer, key, request)` / `Transition(ctx, actor, orderID, status)`.
- `PaymentService.HandleWebhook(ctx, rawBytes, signature)` with verification before mutation.
- `LocationService.Ingest(ctx, rider, ping)`; `Nearby(ctx, point, radius, cursor)`; authoritative heartbeat check via transaction helper.
- `JobQueue.EnqueueTx`, `Claim`, `Ack`, `Reschedule`, `WakeNearby`; fenced lease verification before mutation.
- `DispatchService.TryOffer`, `Accept`, `Expire`, `RecoverOffline`; owns reservation/assignment mutations.
- `RoutePlanner.Estimate`, `PlanInsertion`; pure computation or bounded optional network call outside DB locks, route version in result.
- `TrackingService.Snapshot`, `Subscribe`, `Publish`; monotonic aggregate version and bounded subscriber buffers.
- `SupportTools` read-only and actor-scoped; separate provider adapter interface for real model and test mock.
- `Outbox.AppendTx` and idempotent consumers; versioned event envelope `event_id`, `type`, `aggregate_id`, `version`, `occurred_at`, `payload`.

Define whether ownership check failure is 403 or concealed 404, precise error JSON, supported coordinates, monetary units, status body, eval hook actor location seeding and replay acknowledgement. Verify any published examples before freeze. Document decisions; don't add extra evaluator prerequisites. Lead owns transaction boundaries: order, rider, then detail locks; deterministic ordering for multi-order actions. No worker can claim a lease and retain its claim transaction while doing routing/HTTP.

## 5. Implementation work packages

### P0 mandatory

1. Bootstrap service: Go module, config, graceful shutdown, structured logs, request IDs, health/readiness, Docker Compose, migration job, OpenAPI docs. Use timeouts and bounded DB pool; CI gofmt, vet, build, unit/integration tests.
2. Auth/eval actors: valid JWT role/ownership, password hashing where login exists, exact hook JSON and requested capacity, env flag; seed test locations consistently. Ensure hook-generated tokens can exercise all required paths.
3. State/payments: idempotent order creation and request hash; signed webhook exact raw body, timestamp, constant-time signature, amount and event uniqueness; enforce payment before ACCEPTED. Terminal order handling, history and durable job on READY.
4. Location: validate positions, update authoritative heartbeat and Redis GEO/last-seen, out-of-order handling; 60s threshold; load benchmark heartbeat writes. Reconcile partial DB/Redis failures. Diagnostic degraded states cannot exclude valid riders before 60s.
5. Dispatch: job claim/fence, radius search nearest by geo distance, hard reservation, one pending offer, exact 30s expiry via DB clock, atomic acceptance, idempotent release, retries, cancellation/offline recovery. No waiting thread, no duplicate attempts; expiry creates next job. Verify nearest and timestamp boundary tests before bonuses.
6. Tracking: authenticated SSE snapshot and update events, stale flag, heartbeat/reconnection, current assignment version, baseline ETA then hybrid route adapter. Ensure slow clients do not block publisher.
7. AI: real model tool calling, authorization independent of model, factual response validation, delay classifier and deterministic failure fallback. Unit mock plus real deployed smoke call. Document provider setup.
8. Integration: exact endpoints, role access, end-to-end 300/100/120s profile, 200/100 simulator, OpenAPI and deploy health. All mandatory features work without OSRM.

### P1 working bonuses

- Batching: evaluate selected nearest rider's remaining route; valid permutations, percentage/cumulative/deadline constraints, no waiting, no farther-rider override, safe baseline append if no compatible batch. Test version conflicts, existing order delay and real savings.
- Surge: H3 cached zones, predictive ratio with smoothing, initial-radius and job-priority tuning; no early reoffers or multiple offers. Test demand changes, nearest invariance, low-demand urgent aging, lack of supply.
- Rate limiting: distributed atomic token bucket, meaningful endpoint/actor limits and burst sizes, 429/Retry-After, normal workload pass, optional work shedding and local fallback. No evaluator-only correctness bypass.

### P2 optional after gates

OSRM local city coverage, zone speed-based ETA enhancements, richer ops dashboard, comparator simulation of adaptive parallel offers and weighted ranking (not real API). Keep optional dependencies off critical path; report which implemented features are actually working live.

## 6. Time plan

Planning assumes the previously discussed Dec 26 submission deadline; verify the actual date/time in the participant portal and prefer an earlier internal freeze. Dates are targets, not promises of completed work.

| Date / milestone | Focus |
|---|---|
| Dec 21–22 | G0/G1: repo, interfaces, migrations, auth, eval actors, order/payment flows |
| Dec 23 | G2: Redis, queue, strict dispatch, offer/expiry/recovery, race tests |
| Dec 24 | G3: tracking, ETA, AI tools, deploy baseline, simulator |
| Dec 25 | G4: batching, surge, rate limiting, regression/load tests |
| Dec 26 | G5: final deploy, docs, evaluator smoke, walkthrough; dashboard only if core stable |

Use a release freeze before final submission. If any P0 gate fails, stop optional work. Fix contract and invariant failures before visual polish. Keep deployed environment accessible for the organizer-required evaluation window; confirm exact duration in official rules. No deployment provider has been selected or priced yet.

## 7. Deployment and release checklist

- Docker multi-stage build and pinned base/runtime, nonroot process, environment configuration, migrations applied once; private DB/Redis networking, TLS public endpoint, persistent PostgreSQL volume, Redis reconnection strategy.
- Env examples (names proposed): `DATABASE_URL`, `REDIS_URL`, `JWT_SECRET`, `EVAL_ACTORS_ENABLED`, `PAYMENT_WEBHOOK_SECRET`, `OSRM_URL` optional, `LLM_API_KEY`, `LLM_MODEL`, `MAX_DISPATCH_RADIUS_KM`, limiter and worker bounds. Evaluation sets webhook secret exactly to `whsec_aiopen_r2_test`; actual secrets live in platform settings.
- Readiness distinguishes optional provider degradation from required dependencies. Configure SSE proxy to avoid buffering, use sensible connection/timeouts, graceful shutdown for workers and streams. Never make optional OSRM required for process boot.
- CI starts real PostgreSQL/Redis, migrates, runs `go test ./...`, `go test -race ./...` (subject to platform), integration tests, build, lint/vet. Record commands actually run. DB tests need isolated schemas/fixtures.
- Verify public base URL, `/docs`, hooks, signed payment, complete order lifecycle, nearest offer, SSE and model tool call from outside deployment network. Verify 30s expiry in wall-clock smoke test. Check public repository creation time and committed docs; no private data or secrets.
- Record release commit, deployment URL, schema version, simulator seeds and measured results. Do not change API after final smoke without rerunning contract tests.
