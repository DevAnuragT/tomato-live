"""Check all histories starting from each order. Count HTTP completions by the release deadline."""
import json, datetime, pathlib, os
from load import out,sql
assert os.environ['PGPORT']=='55433' and os.environ['PGHOST']=='127.0.0.1'
checks={}
for tag,lat in [('200',18.9),('300',19.2),('cold-200',20.1),('cold-300',20.4)]:
    data=json.loads((out/(tag+'.json')).read_text())
    sim=data['simulator']
    n=sim['orders']
    db=data['database']
    assert n==db['orders']==db['paid_delivered']==db['distinct_assigned']==db['assignment_count']==db['offer_count']
    assert db['peak_slots_per_rider']<=2 and db['riders_moving']==100
    assert db['committed_pings']==sim['latency_ms']['location']['n']
    assert not any([data['exit'],data['failed'],data['peaks']['bad_counters'],db['offers_with_invalid_window'],db['bad_links_or_late']])
    assert sim['requests']==data['trace_count']
    rows=[json.loads(x) for x in pathlib.Path('bin/audit',tag+'.jsonl').read_text().splitlines()]
    def ts(t):return datetime.datetime.fromisoformat(t).timestamp()
    deadline=ts(sim['started'])+sim['window_s']
    counts={k:sum(1 for r in rows if r['kind']==k and 200<=r['status']<300 and ts(r['at'])<=deadline) for k in ('create','READY','accept','DELIVERED')}
    assert counts==data['cutoff']
    history=sql(f"""select count(*) from orders o where pickup_lat={lat} and
    (select string_agg(status,',' order by id) from events where order_id=o.id and kind='order')
    is distinct from 'PLACED,PLACED,ACCEPTED,READY,PICKED_UP,DELIVERED'""")
    checks[tag]=dict(responses_by_window_end=counts,invalid_or_missing_histories=int(history))
    assert history=='0'
print(json.dumps(checks,indent=2))
(out/'verified.json').write_text(json.dumps(checks,indent=2)+'\n')
