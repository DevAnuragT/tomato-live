"""Independent recomputation for two accepted orders, with a closer and a farther rider."""

import json
import math
import sys
from pathlib import Path

from workload import ROOT, guard

sys.path.insert(0, str(Path("audit").resolve()))
import probes as p


def evaluate(lat, offset):
    customers, shops, (near, far) = p.actors(lat)
    p.ping(near, lat + 0.0001)
    p.ping(far, lat + 0.004)
    ids = []
    for i, delta in enumerate((0.015, offset)):
        oid = p.ready(customers[i], shops[0], delivery_location=p.pt(lat + delta))
        offer = p.wait(lambda oid=oid: p.inbox(near).get(oid))
        assert oid not in p.inbox(far)
        p.claim(near, offer)
        ids.append(oid)
    info = p.call(p.order(ids[1]), near)
    assert info["rider_id"] == near["id"]
    route = info["route"]
    assert len(route) == 4 and all(s["lng"] == 72 for s in route)
    speed = float(p.sql(f"SELECT speed_kmh FROM riders WHERE id='{near['id']}'"))

    def costs(stops):
        km = 0
        y = lat + 0.0001
        out = {}
        for index, stop in enumerate(stops, 1):
            km += 6371 * math.radians(abs(y - stop["lat"]))
            y = stop["lat"]
            if stop["kind"] == "dropoff":
                out[stop["order_id"]] = (km, km * 1.3 * 3600 / speed + 30 * index)
        return out

    path = costs(route)
    independent = []
    result = []
    for oid in ids:
        solo = costs([s for s in route if s["order_id"] == oid])[oid]
        independent.append(solo[0])
        db_solo, charged, risk = p.sql(
            f"SELECT original_seconds,used_seconds,late_risk FROM budgets WHERE order_id='{oid}'"
        ).split("|")
        assert abs(solo[1] - float(db_solo)) < 0.01
        extra = path[oid][1] - solo[1]
        allowance = min(480, 0.25 * solo[1])
        result.append(
            {
                "solo_s": round(solo[1], 2),
                "predicted_s": round(path[oid][1], 2),
                "added_s": round(extra, 2),
                "allowance_s": round(allowance, 2),
                "charged_s": round(float(charged), 2),
                "risk": risk == "t",
                "detour_pct": round(100 * (path[oid][0] / solo[0] - 1), 2),
                "fits": extra <= allowance and path[oid][0] <= solo[0] * 1.2,
            }
        )
    logged = int(p.sql(f"SELECT count(*) FROM batches WHERE rider_id='{near['id']}'"))
    saving = 100 * (1 - max(v[0] for v in path.values()) / sum(independent))
    if offset > 0:
        assert logged == 1 and saving >= 15 and all(x["fits"] for x in result)
    else:
        assert (
            logged == 0
            and [s["order_id"] for s in route] == [ids[0]] * 2 + [ids[1]] * 2
        )
        assert result[0]["added_s"] == 0 and not result[1]["fits"] and result[1]["risk"]
    for stop in route:
        p.change(
            stop["order_id"],
            near,
            "PICKED_UP" if stop["kind"] == "pickup" else "DELIVERED",
        )
    return {
        "nearest_for_both": True,
        "batch_rows": logged,
        "route": [s["kind"] + str(ids.index(s["order_id"]) + 1) for s in route],
        "modeled_savings_pct": round(saving, 2),
        "orders": result,
    }


if __name__ == "__main__":
    guard()
    report = {"coincident": evaluate(43, 0.015), "opposite": evaluate(44, -0.015)}
    (ROOT / "batch-policy.json").write_text(json.dumps(report, indent=2) + "\n")
    print(report)
