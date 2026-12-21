"""Local Compose benchmark harness. All workload writes use HTTP. SQL is read-only."""
import argparse
import json
import os
import pathlib
import subprocess
import tempfile
import time
from urllib.request import urlopen
from urllib.parse import urlsplit, unquote

from benchmark_checks import INVALID_HISTORY, provenance, cutoff

def sql(query):
    return subprocess.check_output(
        ["psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-c", query],
        env=pg_env, text=True
    ).strip()

base = os.getenv("BASE_URL", "http://localhost:58080")

def restart_local_api():
    if urlsplit(base).hostname not in ("localhost","127.0.0.1"):
        raise SystemExit("--cold-api is only for the local Compose API")
    started = time.monotonic()
    subprocess.run(["docker", "compose", "restart", "api"], check=True)
    while time.monotonic() - started < 45:
        try:
            with urlopen(base + "/readyz", timeout=1) as response:
                status = json.load(response)
                if status["ready"] and status["redis"]:
                    return round((time.monotonic() - started) * 1000, 2)
        except OSError:
            pass
        time.sleep(.05)
    raise SystemExit("local API did not become ready with Redis")

def benchmark(binary, count, seconds, lat, hold=0, cold=False):
    build = provenance(base)
    restart_ms = restart_local_api() if cold else None
    start = sql("select clock_timestamp()")
    prefix = f"""
    WITH cohort AS (SELECT * FROM orders WHERE created_at >= '{start}' AND pickup_lat={lat}),
    fleet AS (SELECT r.* FROM riders r JOIN actors a ON r.id=a.id
              WHERE a.created_at >= '{start}' AND a.lat={lat}),
    work AS (SELECT j.* FROM jobs j JOIN cohort o ON o.id=j.order_id),
    offers_here AS (SELECT f.* FROM offers f JOIN cohort o ON o.id=f.order_id),
    assigned AS (SELECT a.* FROM assignments a JOIN cohort o ON o.id=a.order_id)
    """
    sample = prefix + """
    SELECT (SELECT count(*) FROM work),
    (SELECT count(*) FROM work w WHERE NOT EXISTS (SELECT FROM offers_here f WHERE f.order_id=w.order_id AND f.status='PENDING')),
    coalesce(sum(active_count+reserved_count),0),coalesce(sum(active_count),0),
    count(*) FILTER (WHERE active_count+reserved_count>capacity OR
      active_count<>(SELECT count(*) FROM assigned WHERE rider_id=r.id AND state='ACTIVE') OR
      reserved_count<>(SELECT count(*) FROM offers_here WHERE rider_id=r.id AND status='PENDING')),
    (SELECT count(*) FROM (SELECT order_id FROM assigned WHERE state='ACTIVE'
       UNION ALL SELECT order_id FROM offers_here WHERE status='PENDING') live GROUP BY true::boolean HAVING count(*)<>count(distinct order_id)) IS NOT NULL,
    (SELECT coalesce(max(attempts),0) FROM work)
    FROM fleet r"""
    sql(sample)
    trace=pathlib.Path(binary).parent / f"{count}.jsonl"
    command = [binary,"--trace",str(trace),"--base-url",base,
               "--orders",str(count),"--duration",f"{seconds}s","--lat",str(lat),"--hold",f"{hold}s"]
    proc = subprocess.Popen(command, stdout=subprocess.PIPE, text=True)
    samples = []
    while True:
        row = sql(sample).replace("|f|","|0|").replace("|t|","|1|")
        samples.append(list(map(int,row.split("|"))))
        if proc.poll() is not None:
            break
        time.sleep(.4)
    report = json.load(proc.stdout)
    if provenance(base) != build:
        raise RuntimeError("API image or checkout changed during measurement")
    report.update(build)
    with trace.open() as log:
        report["responses_by_window_end"] = cutoff(log, report)
    if cold:
        report["compose_restart_to_ready_ms"] = restart_ms
    report["center_lat"] = lat
    report["samples"] = len(samples)
    report["peak"] = dict(zip(["jobs_including_expiry","waiting","occupied","active","counter_errors","overlap","retries"],map(max,zip(*samples))))
    report["database"] = json.loads(sql(prefix+f"""
    SELECT json_build_object(
      'riders',(SELECT count(*) FROM fleet),
      'committed_pings',(SELECT sum(heartbeat_version-1) FROM fleet),
      'min_pings_per_rider',(SELECT min(heartbeat_version-1) FROM fleet),
      'offered',count(*),'delivered',count(*) FILTER(WHERE o.status='DELIVERED'),
      'unpaid',count(*) FILTER(WHERE payment_status<>'PAID'),
      'assignment_count',(SELECT count(*) FROM assigned),
      'distinct_assigned',(SELECT count(distinct order_id) FROM assigned),
      'invalid_windows',(SELECT count(*) FROM offers_here WHERE expires_at-created_at<>interval '30 seconds'),
      'offer_ms_p50_p95_p99',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch from (f.t-o.ready_at))*1000),
      'batches',(SELECT count(*) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'baseline_km',(SELECT sum(baseline_km) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'planned_km',(SELECT sum(planned_km) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'invalid_history',{INVALID_HISTORY})
    FROM cohort o JOIN (SELECT order_id,min(created_at) t FROM offers_here GROUP BY order_id) f ON o.id=f.order_id"""))
    dest = pathlib.Path(os.getenv("OUTPUT_DIR","bin/results")) / f"{count}.json"
    dest.parent.mkdir(parents=True,exist_ok=True)
    dest.write_text(json.dumps(report,indent=2)+"\n")
    print(dest, report["peak"],report["database"],flush=True)
    db = report["database"]
    assert db["riders"] == report["riders"] == report["latency_ms"]["location_initial"]["n"]
    assert db["min_pings_per_rider"] >= 1
    assert db["committed_pings"] == report["latency_ms"]["location"]["n"]
    assert not proc.returncode and not report["peak"]["overlap"] and not report["peak"]["counter_errors"]
    assert db["delivered"]==db["assignment_count"]==db["distinct_assigned"]==count
    assert not (db["invalid_history"] or db["unpaid"] or db["invalid_windows"])

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cold-api", action="store_true",
                        help="restart the local Compose API before each measured profile")
    args = parser.parse_args()
    db_url = urlsplit(os.environ["DATABASE_URL"])
    pg_env = dict(os.environ, PGHOST=db_url.hostname, PGPORT=str(db_url.port or 5432),
                  PGUSER=unquote(db_url.username), PGPASSWORD=unquote(db_url.password or ""),
                  PGDATABASE=db_url.path[1:])
    with tempfile.TemporaryDirectory() as tmp:
        binary = tmp+"/simulator"
        subprocess.run(["go","build","-o",binary,"./cmd/simulator"],check=True)
        benchmark(binary,200,40,19.1,cold=args.cold_api)
        benchmark(binary,300,120,19.2,cold=args.cold_api)
        benchmark(binary,220,10,19.3,18,cold=args.cold_api)
