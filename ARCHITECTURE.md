# Tomato Live Architecture

Tomato Live is a single-deployable Go delivery backend backed by PostgreSQL (source of truth), Redis (cache and distributed quotas), Caddy (public TLS and unbuffered SSE), and an optional OpenAI-compatible or native Ollama LLM endpoint for tool selection.

## System Diagram

```mermaid
flowchart LR
    C["Clients / Evaluators"] -->|HTTPS 443| E["Caddy Reverse Proxy"]
    E -->|HTTP 8080, flush_interval -1| H
    subgraph A["Go API Process (cmd/api)"]
        H["HTTP Handlers & JWT Auth"]
        W["4 Dispatch Workers"]
        R["Offline Recovery"]
        S["Surge Forecaster (10s)"]
        G["SSE Watch Loop (250ms)"]
    end
    H --> P[("PostgreSQL 17 (State & GiST)")]
    W --> P
    R --> P
    S --> P
    G --> P
    H --> D[("Redis 7 (GEO & Rate Limits)")]
    R --> D
    H -.->|read-only tool choice, 3s timeout| L["LLM Endpoint (Gemini Flash-Lite / Ollama)"]
```

## Dispatch & Expiry Sequence

```mermaid
sequenceDiagram
    participant R as Restaurant
    participant API as HTTP API
    participant DB as PostgreSQL
    participant W as Dispatch Worker
    participant A as Rider A
    participant B as Rider B

    R->>API: POST /api/orders/:id/status (READY)
    API->>DB: TX: status=READY + event + jobs row
    W->>DB: Claim due job (SKIP LOCKED, 5s lease)
    W->>DB: Search GiST (0.5->1->2->3 km), lock nearest rider
    DB-->>W: Insert PENDING offer (expires_at = +30s), trigger reserved_count +1
    A->>API: POST /offers/:offerA/accept (after 30s)
    API->>DB: Lock order -> rider -> offer, check clock_timestamp()
    DB-->>API: Expired -> 409 OFFER_EXPIRED
    W->>DB: Release offer A (EXPIRED, reserved_count -1), enqueue retry
    W->>DB: Offer next untried rider B (PENDING, +30s)
    B->>API: POST /offers/:offerB/accept
    DB-->>API: ACTIVE assignment, reserved -1, active +1, route plan
```

## Data Model

Schema lives in [migrations/001.sql](migrations/001.sql), [002.sql](migrations/002.sql), and [003.sql](migrations/003.sql).

| Table | Purpose | Key Constraints & Indexes |
| --- | --- | --- |
| `actors` | All accounts (`admin`, `restaurant`, `customer`, `rider`) | UUID PK, role `CHECK` |
| `riders` | Live position, freshness, capacity, derived slot counts, route JSON | PK → `actors`; `CHECK(active_count >= 0 AND reserved_count >= 0 AND active_count + reserved_count <= capacity)`; triggers block direct count edits; GiST `available_position` on `point(lng, lat)` where free slots > 0 |
| `orders` | Lifecycle, payment status, coordinates, total, idempotency, optional `promised_at` | `UNIQUE(customer_id, idempotency_key)`; `CHECK(status IN ('PLACED','CANCELLED') OR payment_status='PAID')`; trigger journals changes |
| `payment_events` | Processed webhook receipts | `id` PK, `order_id UNIQUE` → `orders` (prevents replay and double payment) |
| `offers` | 30-second rider reservations | Partial `UNIQUE(order_id) WHERE status='PENDING'`; `UNIQUE(id, order_id, rider_id)` for composite FK; `AFTER` trigger adjusts `riders.reserved_count` |
| `assignments` | Active and historical order custody | Partial `UNIQUE(order_id) WHERE state='ACTIVE'`; composite FK `(offer_id, order_id, rider_id)` → `offers`; `AFTER` trigger adjusts `riders.active_count`; trigger journals changes |
| `jobs` | Durable async dispatch queue | `order_id` PK → `orders`; `lease_token`, `lease_until`, `attempts`, `attempt_round`, `priority`, `ready_since`, `search_km`; indexes on `run_at`, `(priority DESC, ready_since, order_id)`, `(ready_since, order_id)`, and parked jobs |
| `events` | Durable order/assignment journal for SSE catch-up and `/ops` | `bigserial` PK, indexed on `(order_id, id)` |
| `budgets` | Batch detour allowance and `late_risk` flag | `order_id` PK → `orders`; `CHECK(used_seconds <= least(480, original_seconds * 0.25))` |
| `batches` | Logged optimized two-order insertions | `planned_km`, `baseline_km`, planned `path` JSON |
| `zones` | H3 resolution-8 surge pressure | `cell` PK, smoothed `ratio`, generated `initial_km` (`0.5`, `1`, or `2` km) |
| `service_environment` | Pins each DB to evaluation vs. normal mode | Singleton boolean PK |

## Concurrency & Correctness Invariants

- **Strict lock order:** `order` → `job` (when claimed) → `rider` → `offer` / `assignment`. One rider lock is released before trying another. No external HTTP/LLM calls occur inside database transactions.
- **No double assignment:** `READY` and job creation commit in one transaction. Workers claim via `FOR UPDATE SKIP LOCKED` with a 5-second UUID lease token, lock the order, validate the token, and rely on partial unique indexes (`one_pending`, `one_active`) plus the composite FK from `assignments` to `offers`.
- **Derived capacity accounting:** Migration `003.sql` blocks direct writes to `riders.active_count` and `riders.reserved_count`. Triggers on `offers` and `assignments` update counts atomically inside the rider lock, guarded by the table `CHECK`.
- **Exact 30-second expiry:** Acceptance checks database `clock_timestamp()` **after** acquiring locks, so a request queued before expiry still fails with `409 OFFER_EXPIRED` once the deadline passes.
- **Retry & wakeups:** Empty searches back off with jitter (`2–2.4 s`, `4–4.8 s`, `7–8 s`). Supply events wake up to 128 nearby parked jobs via `wake_supply()` without altering offer expiry deadlines or the 15-minute urgent FIFO tier.
- **Location freshness & custody:** Each ping runs one atomic CTE ([heartbeat.sql](internal/app/heartbeat.sql)) with monotonic timestamp fencing and no GPS history table. Silence ≥ 60 s marks a rider unavailable; unpicked work is revoked, while picked-up custody stays with the rider with `stale: true` and `eta_seconds: null`.

## Key Trade-offs

| Decision | Trade-off Chosen | Why |
| --- | --- | --- |
| **PostgreSQL GiST ranking** over Redis GEO | Slightly higher write/index work per ping (`~0.9 ms` avg rank at 3,000 riders) | Avoids stale-cache dispatch omitting a closer eligible rider; Redis GEO stays maintained as a reconciled cache |
| **Single Go binary** (HTTP + workers + SSE + surge) | Single-process SSE connection limits (512/process, 8/actor) | Simple deployable with zero broker/outbox hop; PostgreSQL leases already allow safe multi-replica workers |
| **Fixed `3.0 km` max radius** (default) | Orders with no rider inside 3 km remain queued until supply arrives | Configurable via `MAX_DISPATCH_RADIUS_KM`; avoids offering implausibly distant riders under default city assumptions |
| **In-lock 2-order batch planner** | Bounded CPU enumeration inside the rider lock (max 6 sequences) | Guarantees atomic capacity/route updates without external OSRM calls under lock; sequential fallback preserves nearest selection and sets `late_risk` |
| **Strict read-only tool selection** for AI support | Concise, templated answers instead of free-form LLM prose | Sends only allowlisted intent words, binds the order server-side, eliminates hallucinated statuses, and blocks prompt injection |
| **Bounded parallel tool calls disabled** | Single tool call per request (`parallel_tool_calls: false`, `temperature: 0`) | Ensures Gemini 3.1 Flash-Lite reliably returns one validated call without triggering unnecessary fallback |
| **Exact `X-Signature` raw body & `STALE_LOCATION` monotonic guard** | Equal integer Unix-second pings return `409` | Prevents out-of-order overwrites and signature ambiguity; millisecond/RFC3339 timestamps avoid same-second collisions |
| **Public VM (`E5.Flex` x86_64) vs. ARM64 A1 package** | Temporary Oracle Free Trial x86_64 VM used for live evaluation | Mumbai `ap-mumbai-1` `AD-1` had zero free `A1.Flex` and `E2.1.Micro` capacity; `Dockerfile` is arch-agnostic, and `deploy/a1/` remains intact for ARM64 |
| **Local synthetic benchmarks vs. production SLA** | Cold-start location p95 varied (`54.87 ms` vs `40.00 ms` local; `2.06 s` vs `332 ms` over public HTTPS on 1 OCPU) | Reported as observed; no claim of sustained production SLA without dedicated multi-zone infrastructure |

## Related Documentation

- [README.md](README.md) — setup, API contract, test logins, feature status, AI usage log, and walkthrough notes
- [TARGETED_REVIEW.md](TARGETED_REVIEW.md) & [STRESS_REPORT.md](STRESS_REPORT.md) — measured load and retry comparisons
- [AUDIT_REPORT.md](AUDIT_REPORT.md) — earlier 17-finding remediation record
- [deploy/a1/README.md](deploy/a1/README.md) — Oracle deployment and external verification runbook
