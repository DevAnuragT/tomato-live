"""Local Compose benchmark harness. All workload writes use HTTP. SQL is read-only."""
import json
import os
import pathlib
import subprocess
import tempfile
import time
from urllib.parse import urlsplit, unquote

db_url = urlsplit(os.environ["DATABASE_URL"])
pg_env = dict(os.environ, PGHOST=db_url.hostname, PGPORT=str(db_url.port or 5432),
              PGUSER=unquote(db_url.username), PGPASSWORD=unquote(db_url.password or ""),
              PGDATABASE=db_url.path[1:])
revision = subprocess.check_output(["git","rev-parse","HEAD"],text=True).strip()

def sql(query):
    return subprocess.check_output(
        ["psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-c", query],
        env=pg_env, text=True
    ).strip()

def benchmark(binary, count, seconds, lat, hold=0):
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
    command = [binary,"--base-url",os.getenv("BASE_URL","http://localhost:58080"),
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
    report["api_commit"] = revision
    report["center_lat"] = lat
    report["samples"] = len(samples)
    report["peak"] = dict(zip(["jobs_including_expiry","waiting","occupied","active","counter_errors","overlap","retries"],map(max,zip(*samples))))
    report["database"] = json.loads(sql(prefix+"""
    SELECT json_build_object(
      'offered',count(*),'delivered',count(*) FILTER(WHERE o.status='DELIVERED'),
      'unpaid',count(*) FILTER(WHERE payment_status<>'PAID'),
      'assignment_count',(SELECT count(*) FROM assigned),
      'distinct_assigned',(SELECT count(distinct order_id) FROM assigned),
      'invalid_windows',(SELECT count(*) FROM offers_here WHERE expires_at-created_at<>interval '30 seconds'),
      'offer_ms_p50_p95_p99',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch from (f.t-o.ready_at))*1000),
      'batches',(SELECT count(*) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'baseline_km',(SELECT sum(baseline_km) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'planned_km',(SELECT sum(planned_km) FROM batches b JOIN cohort c ON b.order_id=c.id),
      'invalid_history',(SELECT count(*) FROM (SELECT order_id FROM events JOIN cohort ON cohort.id=events.order_id
        WHERE kind='order' GROUP BY order_id HAVING string_agg(events.status,',' ORDER BY events.id)<>'PLACED,PLACED,ACCEPTED,READY,PICKED_UP,DELIVERED') invalid))
    FROM cohort o JOIN (SELECT order_id,min(created_at) t FROM offers_here GROUP BY order_id) f ON o.id=f.order_id"""))
    dest = pathlib.Path(os.getenv("OUTPUT_DIR","bin/results")) / f"{count}.json"
    dest.parent.mkdir(parents=True,exist_ok=True)
    dest.write_text(json.dumps(report,indent=2)+"\n")
    print(dest, report["peak"],report["database"],flush=True)
    db = report["database"]
    assert not proc.returncode and not report["peak"]["overlap"] and not report["peak"]["counter_errors"]
    assert db["delivered"]==db["assignment_count"]==db["distinct_assigned"]==count
    assert not (db["invalid_history"] or db["unpaid"] or db["invalid_windows"])

if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        binary = tmp+"/simulator"
        subprocess.run(["go","build","-o",binary,"./cmd/simulator"],check=True)
        benchmark(binary,200,40,19.1)
        benchmark(binary,300,120,19.2)
        benchmark(binary,220,10,19.3,18)
