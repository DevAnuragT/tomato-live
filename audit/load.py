"""Run the unchanged simulator and check it independently. Requires unused 18.9 and 19.2 test zones."""
import json, os, pathlib, subprocess, time, datetime, math
import sys
sys.path.insert(0,str(pathlib.Path(__file__).resolve().parents[1]/'scripts'))
from benchmark_checks import provenance, cutoff
out=pathlib.Path(__file__).parent/'verification'
out.mkdir(exist_ok=True)
def sql(q):
    return subprocess.check_output(['psql','-XAt','-v','ON_ERROR_STOP=1','-c',q],text=True).strip()
def pct(numbers):
    v=sorted(numbers)
    return [round(v[math.ceil(len(v)*p)-1],3) for p in (.5,.95,.99)]
def profile(n,seconds,lat,cold=False):
    prefix='cold-' if cold else ''
    build=provenance(os.environ['BASE_URL'])
    restart_ms=None
    if cold:
        import urllib.request
        assert os.environ['COMPOSE_PROJECT_NAME']=='tomato-audit'
        assert os.environ['COMPOSE_FILE']==str(pathlib.Path('bin/audit/compose.yaml').resolve())
        t=time.monotonic()
        subprocess.run(['docker','compose','restart','api'],check=True)
        while time.monotonic()-t<25:
            try:
                with urllib.request.urlopen(os.environ['BASE_URL']+'/readyz',timeout=1) as r:
                    data=json.load(r)
                    if data['ready'] and data['redis']:break
            except OSError:pass
            time.sleep(.05)
        else:raise RuntimeError('API not ready')
        restart_ms=round((time.monotonic()-t)*1000,2)
    tag=f'bin/audit/{prefix}{n}.jsonl'
    start=time.monotonic()
    proc=subprocess.Popen(['bin/audit/sim','--base-url',os.environ['BASE_URL'],'--orders',str(n),'--riders','100','--duration',f'{seconds}s','--lat',str(lat),'--seed','42','--trace',tag],stdout=subprocess.PIPE,text=True)
    samples=[]
    while True:
        samples.append(list(map(int,sql(f"""select (select count(*) from jobs),
         (select count(*) from jobs j where not exists(select from offers where order_id=j.order_id and status='PENDING')),
         coalesce(sum(active_count+reserved_count),0),
         count(*) filter(where active_count+reserved_count>capacity or
         active_count<>(select count(*) from assignments where rider_id=r.id and state='ACTIVE') or
         reserved_count<>(select count(*) from offers where rider_id=r.id and status='PENDING'))
         from riders r join actors a using(id) where a.lat={lat}""").split('|'))))
        if proc.poll() is not None: break
        time.sleep(.25)
    report=json.load(proc.stdout)
    elapsed=time.monotonic()-start
    records=[json.loads(line) for line in open(tag) if '"status"' in line]
    def times(kind): return [x['ms'] for x in records if x['kind']==kind]
    def stamp(r):return datetime.datetime.fromisoformat(r['at']).timestamp()
    created=[stamp(x) for x in records if x['kind']=='create']
    check=json.loads(sql(f"""with o as (select * from orders where pickup_lat={lat}),
    f as (select offers.* from offers join o on order_id=o.id),
    a as (select assignments.* from assignments join o on order_id=o.id),
    changes as (select rider_id,created_at t,1 d from f union all select rider_id,ended_at,-1 from a),
    occupancy as (select rider_id,sum(d) over(partition by rider_id order by t,d) slots from changes)
    select json_build_object('orders',count(*),'paid_delivered',count(*) filter(where status='DELIVERED' and payment_status='PAID'),
    'offer_count',(select count(*) from f),'assignment_count',(select count(*) from a),
    'distinct_assigned',(select count(distinct order_id) from a),
    'offers_with_invalid_window',(select count(*) from f where expires_at-created_at<>interval '30s'),
    'bad_links_or_late',(select count(*) from a left join f on f.id=a.offer_id where f.id is null or f.status<>'ACCEPTED' or f.order_id<>a.order_id or f.rider_id<>a.rider_id or a.assigned_at>=f.expires_at or a.ended_at is null),
    'peak_slots_per_rider',(select max(slots) from occupancy),
    'batch_count',(select count(*) from batches b join o on o.id=b.order_id),
    'latency_ms_ready_offer',(select percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from f.created_at-o.ready_at)*1000) from f join o on f.order_id=o.id),
    'committed_pings',(select sum(heartbeat_version-1) from riders join actors using(id) where actors.lat={lat}),
    'riders_moving',(select count(*) from riders r join actors x using(id) where x.lat={lat} and heartbeat_version>2 and (r.lat,r.lng)<>(x.lat,x.lng))) from o"""))
    result=dict(simulator=report,exit=proc.returncode,wall_including_samples_s=elapsed,trace_count=len(records),failed=sum(not 200<=x['status']<300 for x in records),create_span_s=max(created)-min(created),trace_ms={k:pct(times(k)) for k in ('location','accept','offers','READY')},samples=len(samples),peaks=dict(zip(['jobs','waiting','occupied','bad_counters'],map(max,zip(*samples)))),database=check)
    assert provenance(os.environ['BASE_URL'])==build
    result['build']=build
    with open(tag) as trace:result['cutoff']=cutoff(trace,report)
    if cold:result['restart_to_ready_ms']=restart_ms
    (out/f'{prefix}{n}.json').write_text(json.dumps(result,indent=2)+'\n')
    print(n,check,flush=True)
if __name__=='__main__':
    import sys
    cold=sys.argv[1:]==['--cold']
    lat1,lat2=(20.1,20.4) if cold else (18.9,19.2)
    assert os.environ['BASE_URL']=='http://localhost:58180' and os.environ['PGPORT']=='55433' and sql(f'select count(*) from orders where pickup_lat in ({lat1},{lat2})')=='0'
    subprocess.run(['go','build','-o','bin/audit/sim','./cmd/simulator'],check=True)
    profile(200,40,lat1,cold)
    profile(300,120,lat2,cold)
