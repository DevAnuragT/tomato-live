"""Disposable local HTTP stress driver. Production code and dispatch policy are untouched."""

import asyncio as aio
import hashlib
import hmac
import json
import math
import os
import random
import sys
import time
import uuid
from collections import Counter, defaultdict
from pathlib import Path

import aiohttp
import psycopg
from psycopg.rows import dict_row

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from benchmark_checks import provenance

ROOT = Path(os.getenv("STRESS_OUTPUT", "benchmarks/stress"))
BASE = "http://localhost:58180"
clock = time.monotonic


def guard():
    if (
        os.getenv("COMPOSE_PROJECT_NAME"),
        os.getenv("PGHOST"),
        os.getenv("PGPORT"),
        os.getenv("BASE_URL"),
    ) != ("tomato-stress", "127.0.0.1", "55433", BASE):
        raise SystemExit("Use the isolated stress stack")
    if not __debug__:
        raise SystemExit("Assertions required")
    ROOT.mkdir(parents=True, exist_ok=True)


def percentiles(values):
    v = sorted(values)
    if not v:
        return {"n": 0}
    return {
        "n": len(v),
        **{
            key: round(v[math.ceil(q * len(v)) - 1], 3)
            for key, q in [("p50", 0.50), ("p95", 0.95), ("p99", 0.99), ("max", 1)]
        },
    }


async def until(when):
    await aio.sleep(max(0, when - clock()))


def auth(a):
    return {"Authorization": "Bearer " + a["token"]} if a else {}


class Load:
    def __init__(self, db, client, lat, count, orders):
        self.db, self.client, self.lat = db, client, lat
        self.count, self.orders = count, orders
        self.times = defaultdict(list)
        self.codes = defaultdict(Counter)
        self.tasks = []
        self.samples = []
        self.seen = set()
        self.done = set()
        self.ignored = set()
        self.orders_by_id = {}
        self.pos = []
        self.result = {
            "lat": lat,
            "riders": count,
            "orders": orders,
            "capacity": 2,
            "seed": 42,
        }

    async def row(self, query, *args):
        async with self.db.cursor() as cur:
            await cur.execute(query, args)
            return await cur.fetchone()

    async def call(
        self, label, path, actor=None, body=None, headers=None, expected=200
    ):
        start = clock()
        code = "transport"
        try:
            async with self.client.request(
                "POST" if body is not None else "GET",
                BASE + "/api/" + path,
                headers={**auth(actor), **(headers or {})},
                data=body if isinstance(body, bytes) else None,
                json=None if isinstance(body, bytes) else body,
            ) as resp:
                data = await resp.json()
                code = resp.status
                if code != expected:
                    raise RuntimeError((label, code, data.get("error", {}).get("code")))
                return data
        finally:
            self.times[label].append((clock() - start) * 1000)
            self.codes[label][str(code)] += 1

    async def prepare(self):
        check = await self.row("select count(*) n from actors where lat=%s", self.lat)
        assert check["n"] == 0, "use a fresh cohort"
        actors = await self.call(
            "seed",
            "eval/actors",
            body={
                "riders": self.count,
                "customers": self.orders,
                "restaurants": 10,
                "rider_capacity": 2,
                "near": {"lat": self.lat, "lng": 72},
            },
        )
        self.riders = actors["riders"]
        self.customers = actors["customers"]
        self.restaurants = actors["restaurants"]
        assert len(self.riders) == self.count and all(
            a["capacity"] == 2 for a in self.riders
        )
        rng = random.Random(42)
        for _ in self.riders:
            radius = math.sqrt(rng.random()) * (0.022 if self.count == 3000 else 0.008)
            angle = rng.random() * 2 * math.pi
            self.pos.append(
                (
                    self.lat + radius * math.cos(angle),
                    72 + radius * math.sin(angle),
                    angle,
                )
            )
        sem = aio.Semaphore(16)

        async def stage(i):
            async with sem:
                c = self.customers[i]
                r = self.restaurants[i % 10]
                angle = 2 * math.pi * i / self.orders
                order = await self.call(
                    "create",
                    "orders",
                    c,
                    {
                        "restaurant_id": r["id"],
                        "total": 500,
                        "delivery_location": {
                            "lat": self.lat + 0.013 * math.sin(angle),
                            "lng": 72 + 0.013 * math.cos(angle),
                        },
                    },
                    {"Idempotency-Key": str(uuid.uuid4())},
                    201,
                )
                oid = order["id"]
                assert order["total"] == 500 and order["status"] == "PLACED"
                self.orders_by_id[oid] = i
                raw = json.dumps(
                    {
                        "id": str(uuid.uuid4()),
                        "type": "payment.succeeded",
                        "data": {"order_id": oid, "amount": 500},
                    }
                ).encode()
                ts = str(int(time.time()))
                sig = hmac.new(
                    os.environ["PAYMENT_WEBHOOK_SECRET"].encode(),
                    ts.encode() + b"." + raw,
                    hashlib.sha256,
                )
                await self.call(
                    "payment",
                    "payments/webhook",
                    body=raw,
                    headers={
                        "X-Signature": f"t={ts},v1={sig.hexdigest()}",
                        "Content-Type": "application/json",
                    },
                )
                await self.status(oid, r, "ACCEPTED")
                return oid

        self.ids = await aio.gather(*(stage(i) for i in range(self.orders)))

    async def status(self, oid, actor, state):
        d = await self.call(
            state, "orders/" + oid + "/status", actor, {"status": state}
        )
        assert d["id"] == oid and d["status"] == state

    async def ping(self, i, tick, label):
        a = self.riders[i]
        y, x, angle = self.pos[i]
        # A ~110 m loop, 0.25 rad per five seconds, ~20 km/h.
        await self.call(
            label,
            "riders/" + a["id"] + "/location",
            a,
            {
                "lat": y + 0.001 * math.cos(angle + 0.25 * tick),
                "lng": x + 0.001 * math.sin(angle + 0.25 * tick),
            },
        )

    async def serve(self, r, offer, stress):
        oid = offer["order_id"]
        i = self.orders_by_id[oid]
        path = "riders/" + r["id"] + "/offers/" + offer["offer_id"] + "/accept"
        if stress and i % 11 == 0 and oid not in self.ignored:
            self.ignored.add(oid)
            await aio.sleep(31)
            d = await self.call("expired_accept", path, r, b"", expected=409)
            assert d["error"]["code"] == "OFFER_EXPIRED"
            return
        delay = 15 + i % 7 if stress and i % 5 == 0 else (0.3 + i % 4 if stress else 0)
        await aio.sleep(delay)
        d = await self.call("accept", path, r, b"")
        assert d == offer
        await aio.sleep(5 if stress else 2)
        await self.status(oid, r, "PICKED_UP")
        await aio.sleep(65 + i % 11 if stress else 10)
        await self.status(oid, r, "DELIVERED")
        self.done.add(oid)

    async def poll(self, i, stress):
        r = self.riders[i]
        inbox = await self.call("inbox", "riders/" + r["id"] + "/offers", r)
        for f in inbox["offers"]:
            assert set(f) == {"offer_id", "order_id"}
            if f["offer_id"] not in self.seen:
                self.seen.add(f["offer_id"])
                self.tasks.append(aio.create_task(self.serve(r, f, stress)))

    async def sample(self, stop):
        while not stop.is_set():
            sample = await self.row(
                """with fleet as (
              select r.* from riders r join actors a using(id) where a.lat=%s),
              live as (select rider_id,count(*) n from assignments where state='ACTIVE' group by 1),
              pending as (select rider_id,count(*) n from offers where status='PENDING' group by 1)
              select sum(active_count)::int active,sum(reserved_count)::int reserved,
              sum(active_count+reserved_count)::int occupied,
              count(*) filter(where last_seen_at>statement_timestamp()-interval '60 seconds') online,
              count(*) filter(where active_count<>coalesce(l.n,0) or reserved_count<>coalesce(p.n,0)
                      or active_count+reserved_count>capacity) bad,
              (select count(*) from jobs j join orders o on o.id=j.order_id where o.pickup_lat=%s
                and not exists(select from offers where order_id=j.order_id and status='PENDING')) waiting,
              (select count(*) from pg_stat_activity where wait_event_type='Lock' and datname=current_database()) locks
              from fleet f left join live l on l.rider_id=f.id left join pending p on p.rider_id=f.id""",
                self.lat,
                self.lat,
            )
            self.samples.append(dict(t=round(clock() - self.start, 3), **sample))
            await aio.sleep(0.5)

    async def stats(self):
        cur = await self.db.execute("""select case
          when query like 'WITH RECURSIVE search%%' then 'rank'
          when query like '%%WITH previous AS MATERIALIZED%%' then 'heartbeat'
          when query like 'WITH urgent AS MATERIALIZED%%' then 'claim'
          when query like 'SELECT o.id,o.order_id FROM offers%%' then 'inbox'
          when query like 'SELECT o.id,o.status,r.id%%' then 'snapshot'
          when query like 'UPDATE jobs SET search_km%%' then 'park'
          when query like 'SELECT o.id,%%WHERE o.id=ANY%%' then 'stream_versions'
          when query like 'WITH waiting AS (%%' then 'forecast'
          when query like 'SELECT %%FROM riders WHERE id=%%heartbeat_version=%%FOR UPDATE%%' then 'lock_candidate'
          end name,calls,rows,total_exec_time ms,shared_blks_hit hits,shared_blks_read reads,wal_bytes::bigint wal
          from pg_stat_statements where dbid=(select oid from pg_database where datname=current_database())
          and query not like 'select case%%'""")
        totals = defaultdict(Counter)
        for row in await cur.fetchall():
            k = row.pop("name")
            if k:
                totals[k].update(row)
        return totals

    async def phase(self, name, before):
        after = await self.stats()
        metrics = {}
        for k, v in after.items():
            diff = v - before[k]
            if diff["calls"]:
                metrics[k] = dict(
                    diff,
                    ms=round(diff["ms"], 2),
                    mean_ms=round(diff["ms"] / diff["calls"], 4),
                )
        self.result.setdefault("sql", {})[name] = metrics
        return after

    async def fleet(self):
        # Schedule from absolute monotonic deadlines. No request completion gates the next launch.
        await aio.gather(*(self.ping(i, 0, "initial") for i in range(self.count)))
        stop = aio.Event()
        before = await self.stats()
        self.start = clock()
        sampler = aio.create_task(self.sample(stop))

        async def release(i):
            await until(self.start + 32 + i / 10)
            await self.status(self.ids[i], self.restaurants[i % 10], "READY")

        releases = [aio.create_task(release(i)) for i in range(self.orders)]
        for phase, start, duration in [("steady", 0, 30), ("mixed", 30, 60)]:
            tasks = []
            schedule = []
            bins = Counter()
            for k in range(duration * 600):
                target = self.start + start + k / 600
                await until(target)
                now = clock()
                schedule.append((now - target) * 1000)
                bins[int(now - self.start - start)] += 1
                i = k % self.count
                tasks.append(
                    aio.create_task(
                        self.ping(i, 1 + start // 5 + k // self.count, phase)
                    )
                )
                if phase == "mixed":
                    tasks.append(aio.create_task(self.poll(i, False)))
            await aio.gather(*tasks)
            elapsed = clock() - self.start - start
            self.result[phase] = {
                "duration_s": duration,
                "elapsed_to_drain_s": round(elapsed, 3),
                "success_per_s": round(
                    self.codes[phase]["200"] / max(duration, elapsed), 2
                ),
                "scheduled_per_second": [bins[n] for n in range(max(bins) + 1)],
                "launch_lag_ms": percentiles(schedule),
            }
            before = await self.phase(phase, before)
            print(
                phase,
                percentiles(self.times[phase]),
                self.result[phase]["success_per_s"],
                flush=True,
            )
        await aio.gather(*releases, *self.tasks)
        stop.set()
        await sampler
        await self.check(19)
        self.write("fleet")
        # Let all rider leases age out naturally. Release every client at one barrier.
        await aio.sleep(61)
        offline = await self.online()
        before = await self.stats()
        start = clock()
        await aio.gather(*(self.ping(i, 19, "reconnect") for i in range(self.count)))
        elapsed = clock() - start
        online = await self.online()
        self.result["reconnect"] = {
            "before": offline,
            "after": online,
            "elapsed_s": round(elapsed, 3),
        }
        await self.phase("reconnect", before)
        self.write("fleet")
        assert offline["online"] == 0 and online["online"] == self.count
        assert online["committed"] == 20 * self.count

    async def online(self):
        return await self.row(
            """select count(*) filter(where last_seen_at>clock_timestamp()-interval '60 seconds') online,
        sum(heartbeat_version-1)::bigint committed,min(heartbeat_version-1) min_pings,max(heartbeat_version-1) max_pings
        from riders join actors using(id) where actors.lat=%s""",
            self.lat,
        )

    async def check(self, waves=None):
        self.result["fleet_at_drain"] = await self.online()
        q = Path(__file__).with_name("check.sql").read_text()
        row = await self.row(q, self.lat)
        self.result["database"] = row
        self.result["samples"] = len(self.samples)
        self.result["peak"] = {
            k: max(s[k] for s in self.samples) for k in self.samples[0] if k != "t"
        }
        self.result["min_online"] = min(s["online"] for s in self.samples)
        self.result["sampled_full_intervals_s"] = round(
            sum(
                b["t"] - a["t"]
                for a, b in zip(self.samples, self.samples[1:])
                if a["occupied"] == b["occupied"] == 2 * self.count
            ),
            2,
        )
        self.result["completed"] = len(self.done)
        assert (
            row["orders"]
            == row["delivered"]
            == row["assigned"]
            == row["distinct_orders"]
            == len(self.done)
            == self.orders
        )
        assert row["peak_slots"] <= 2 and not any(
            row[k]
            for k in (
                "bad_links",
                "overlap",
                "bad_windows",
                "bad_history",
                "outstanding",
            )
        )
        assert (
            self.result["peak"]["bad"] == 0 and self.result["min_online"] == self.count
        )
        if waves:
            assert self.result["fleet_at_drain"]["committed"] == self.count * waves

    def write(self, name):
        self.result["http"] = self.codes
        self.result["ms"] = {k: percentiles(v) for k, v in self.times.items()}
        (ROOT / (name + ".json")).write_text(json.dumps(self.result, indent=2) + "\n")
        (ROOT / (name + "-samples.json")).write_text(
            json.dumps(self.samples, separators=(",", ":")) + "\n"
        )


async def run(mode, lat):
    guard()
    build = provenance(BASE)
    async with (
        await psycopg.AsyncConnection.connect(
            autocommit=True, row_factory=dict_row
        ) as db,
        aiohttp.ClientSession(
            connector=aiohttp.TCPConnector(limit=300, keepalive_timeout=15),
            timeout=aiohttp.ClientTimeout(total=12),
        ) as http,
    ):
        test = Load(
            db,
            http,
            lat,
            3000 if mode == "fleet" else 100,
            220 if mode == "saturation" else 300,
        )
        test.result["build"] = build
        await test.prepare()
        try:
            if mode == "fleet":
                await test.fleet()
            else:
                from saturation import saturate

                await saturate(test, mode)
            assert provenance(BASE) == build
        except BaseException:
            test.write(mode + "-incomplete")
            raise
        print(mode, test.result["database"], flush=True)


if __name__ == "__main__":
    assert sys.argv[1] in ("fleet", "saturation", "burst300")
    aio.run(run(sys.argv[1], float(sys.argv[2])))
