"""Run the exact read-only ranking SELECT against the live fleet during the silent window."""

import json
import sys
import time
from pathlib import Path

import psycopg
from workload import ROOT, guard, percentiles

guard()
lat = float(sys.argv[1])
raw = Path("internal/app/jobs.go").read_text()
sql = raw.split("err := tx.QueryRow(ctx, `WITH RECURSIVE search", 1)[1].split("`", 1)[0]
sql = "WITH RECURSIVE search" + sql
assert sql.endswith("WHERE id IS NOT NULL")
with psycopg.connect(autocommit=True) as db:

    def count():
        return db.execute(
            """select count(*) from riders join actors using(id) where actors.lat=%s
        and last_seen_at>statement_timestamp()-interval '60 seconds'""",
            (lat,),
        ).fetchone()[0]

    assert count() == 3000
    db.execute("PREPARE rank(float8,float8,float8,uuid,integer,float8) AS " + sql)
    result = {}
    for key, offset in [("center", 0), ("empty", 0.10), ("edge", 0.030)]:
        qry = f"EXECUTE rank({lat + offset},72,3,'00000000-0000-0000-0000-000000000000',1,.5)"
        times = []
        rows = set()
        for _ in range(100):
            t = time.perf_counter()
            row = db.execute(qry).fetchall()
            times.append(1000 * (time.perf_counter() - t))
            rows.add(len(row))
        plan = db.execute("EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) " + qry).fetchone()[0][
            0
        ]
        result[key] = {
            "client_ms": percentiles(times),
            "row_counts": sorted(rows),
            "plan": plan,
        }
        print(key, result[key]["client_ms"])
    assert count() == 3000
    (ROOT / "rank.json").write_text(json.dumps(result, indent=2) + "\n")
