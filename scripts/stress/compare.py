"""Compare complete runs only. Use the pre-change stress directory as baseline."""

import json
import sys
from pathlib import Path


def metrics(path):
    data = json.loads(path.read_text())
    n = data["orders"]
    db = data["database"]
    assert (
        n
        == db["delivered"]
        == db["assigned"]
        == db["distinct_orders"]
        == data["completed"]
    )
    assert data["peak"]["bad"] == 0 and db["peak_slots"] <= data["capacity"]
    assert all(
        db[k] == 0
        for k in ("bad_history", "bad_windows", "bad_links", "overlap", "outstanding")
    )
    sql = data["sql"]["mixed" if path.stem == "fleet" else "saturation"]
    if path.stem == "fleet":
        assert data["reconnect"]["after"]["committed"] == 60000
        assert data["http"]["mixed"] == {"200": 36000} and data["http"]["steady"] == {
            "200": 18000
        }
    else:
        assert db["expired"] == data["ignored"] == data["http"]["expired_accept"]["409"]
        assert data["streams"]["terminal"] == data["streams"]["multiple_positions"] == n
    return {
        "riders": data["riders"],
        "orders": n,
        "capacity": data["capacity"],
        "seed": data["seed"],
        "lat": data["lat"],
        "empty": sql.get("park", {}).get("calls", 0),
        "rank": sql["rank"]["calls"],
        "lock_retries": sql["lock_candidate"]["calls"] - sql["lock_candidate"]["rows"],
        "assignment_p95_s": round(db["assigned_ms"][1] / 1000, 3),
        "assignment_max_s": round(db["assigned_ms"][-1] / 1000, 3),
        "peak": data["peak"]["occupied"],
        "full_intervals_s": data["sampled_full_intervals_s"],
        "active_peak": data["peak"]["active"],
        "offered": db["offers"],
        "expired": db["expired"],
        "delivered": db["delivered"],
    }


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Enable assertions")
    baseline, current = map(Path, sys.argv[1:])
    results = {}
    for name in ("fleet", "saturation", "burst300"):
        a, b = (metrics(folder / (name + ".json")) for folder in (baseline, current))
        assert all(
            a[k] == b[k]
            for k in (
                "riders",
                "orders",
                "capacity",
                "seed",
                "lat",
                "offered",
                "expired",
            )
        )
        results[name] = {
            "before": a,
            "after": b,
            "empty_reduction_pct": round(
                100 * (a["empty"] - b["empty"]) / a["empty"], 2
            )
            if a["empty"]
            else None,
        }
    print(json.dumps(results, indent=2))
