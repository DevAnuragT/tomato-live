"""Burst and prolonged-custody workload. Called by workload.py."""

import asyncio as aio
import datetime as dt
import json
import time
from collections import Counter

import aiohttp


def check_clocks(result, baseline, wall, monotonic):
    # macOS monotonic time pauses during sleep. Expiry and freshness use
    # database wall time, so the workload no longer represents continuous load.
    jump = (wall - baseline[0]) - (monotonic - baseline[1])
    if abs(jump) >= 5:
        result["clock_jump_s"] = round(jump, 3)
        raise RuntimeError(
            f"wall/monotonic clock divergence {jump:.3f}s, repeat on an awake host"
        )


async def saturate(test, mode):
    baseline = (time.time(), time.monotonic())
    total = test.orders
    observer = aiohttp.ClientSession(
        connector=aiohttp.TCPConnector(limit=total),
        timeout=aiohttp.ClientTimeout(total=280, sock_connect=8, sock_read=24),
    )
    frames = Counter()
    stop = aio.Event()
    states = [set() for _ in test.ids]
    versions = [0] * total
    points = [set() for _ in test.ids]

    async def connect(i, label):
        t = time.monotonic()
        url = "http://localhost:58180/api/orders/" + test.ids[i] + "/track"
        headers = {"Authorization": "Bearer " + test.customers[i]["token"]}
        if versions[i]:
            headers["Last-Event-ID"] = str(versions[i])
        r = await observer.get(url, headers=headers)
        test.codes[label][str(r.status)] += 1
        assert r.status == 200 and r.content_type == "text/event-stream"
        event = await frame(r, i)
        assert event and "heartbeat_version" in event
        test.times[label].append(1000 * (time.monotonic() - t))
        return r

    async def frame(r, i):
        async for line in r.content:
            if not line.startswith(b"data: "):
                continue
            check_clocks(test.result, baseline, time.time(), time.monotonic())
            data = json.loads(line[6:])
            assert data["order_id"] == test.ids[i] and data["version"] >= versions[i]
            versions[i] = data["version"]
            states[i].add(data["status"])
            frames[data["status"]] += 1
            if data.get("location"):
                points[i].add((data["rider_id"], data["heartbeat_version"]))
                assert data["eta_seconds"] is not None and not data["stale"]
                # DB timestamp to client receipt. Clocks may differ slightly.
                ms = (
                    time.time() - dt.datetime.fromisoformat(data["as_of"]).timestamp()
                ) * 1000
                test.times["snapshot_age"].append(ms)
            return data
        return None

    async def read(r, i, terminal):
        async with r:
            while await frame(r, i):
                pass
        assert terminal and "DELIVERED" in states[i]

    async def monitor(streams):
        readers = [aio.create_task(read(r, i, False)) for i, r in enumerate(streams)]
        await aio.sleep(35)
        for task in readers:
            task.cancel()
        for done in await aio.gather(*readers, return_exceptions=True):
            assert isinstance(done, aio.CancelledError), repr(done)
        begin = time.monotonic()
        streams = await aio.gather(*(connect(i, "sse_reconnect") for i in range(total)))
        test.result["all_streams_resynced_s"] = round(time.monotonic() - begin, 3)
        await aio.gather(*(read(r, i, True) for i, r in enumerate(streams)))

    async def ride(i):
        # Poll every second and stagger movers within each five-second wave.
        tick = 0
        while not stop.is_set():
            target = test.start + tick + i / test.count
            await aio.sleep(max(0, target - time.monotonic()))
            if stop.is_set():
                break
            if tick % 5 == 0:
                await test.ping(i, tick // 5 + 1, "movement")
            await test.poll(i, True)
            tick += 1

    async with observer:
        await aio.gather(*(test.ping(i, 0, "initial") for i in range(test.count)))
        streams = await aio.gather(*(connect(i, "sse_open") for i in range(total)))
        before = await test.stats()
        test.start = time.monotonic()
        sample = aio.create_task(test.sample(stop))
        live = aio.create_task(monitor(streams))
        movers = [aio.create_task(ride(i)) for i in range(test.count)]
        async with aio.timeout(260):
            await aio.gather(
                *(
                    test.status(oid, test.restaurants[i % 10], "READY")
                    for i, oid in enumerate(test.ids)
                )
            )
            test.result["ready_barrier_to_last_response_ms"] = round(
                1000 * (time.monotonic() - test.start), 3
            )
            while len(test.done) < total:
                check_clocks(test.result, baseline, time.time(), time.monotonic())
                for task in [sample, live, *movers, *test.tasks]:
                    if task.done():
                        task.result()
                await aio.sleep(0.25)
            stop.set()
            await aio.gather(*movers, *test.tasks, live, sample)
        test.result["elapsed_s"] = round(time.monotonic() - test.start, 3)
        test.result["streams"] = {
            "status_frames": dict(frames),
            "terminal": sum("DELIVERED" in s for s in states),
            "saw_pickup": sum("PICKED_UP" in s for s in states),
            "multiple_positions": sum(len(p) > 1 for p in points),
            "min_versions": min(map(len, points)),
        }
        test.result["ignored"] = len(test.ignored)
        await test.phase("saturation", before)
        await test.check()
        test.write(mode)
        assert (
            len(test.ignored)
            == test.result["database"]["expired"]
            == len(range(0, total, 11))
        )
        assert (
            test.result["peak"]["occupied"] == 200
            and test.result["peak"]["waiting"] >= total - 200
        )
        assert all("DELIVERED" in s for s in states) and min(map(len, points)) > 1
