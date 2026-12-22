"""Black-box audit in a disposable local stack only. Records deviations as data."""
import concurrent.futures as cf
import datetime as dt
import hmac, json, os, pathlib, subprocess, time, uuid
import urllib.request as http
from urllib.error import HTTPError
from collections import Counter
from load import sql, out

base=os.environ['BASE_URL']
assert base=='http://localhost:58180' and os.environ['PGPORT']=='55433'
secret=os.environ['PAYMENT_WEBHOOK_SECRET'].encode()
def uid(): return str(uuid.uuid4())
def pt(lat): return dict(lat=lat,lng=72)
def call(path,a=None,body=None,expected=(200,),headers=None,stream=False):
    head=dict(headers or {})
    if a:head['Authorization']='Bearer '+a['token']
    if body is not None:
        head['Content-Type']='application/json'
        if not isinstance(body,bytes):body=json.dumps(body).encode()
    req=http.Request(base+path,body,head)
    try:r=http.urlopen(req,timeout=12)
    except HTTPError as e:r=e
    assert r.status in expected,(path,r.status,r.read()[:150])
    if stream:return r
    with r:
        j=json.load(r)
        if r.status>=400:assert {'code','message','request_id'}<=j['error'].keys()
        return (r.status,j,r.headers) if len(expected)>1 else j
def actors(lat,n=2,cap=2):
    d=call('/api/eval/actors',body=dict(riders=n,customers=2,restaurants=2,near=pt(lat),rider_capacity=cap))
    assert set(d)=={'riders','customers','restaurants'}
    for key,group in d.items():
        assert len(group)==(n if key=='riders' else 2)
        for a in group:assert set(a)==({'id','token','capacity'} if key=='riders' else {'id','token'})
    return d['customers'],d['restaurants'],d['riders']
def rider(a):return '/api/riders/'+a['id']
def ping(a,lat,**kw):return call(rider(a)+'/location',a,dict(**pt(lat),**kw))
def inbox(a):
    d=call(rider(a)+'/offers',a)
    assert set(d)=={'offers'} and all(set(x)=={'order_id','offer_id'} for x in d['offers'])
    return {x['order_id']:x['offer_id'] for x in d['offers']}
def wait(f,timeout=4,pause=.08):
    end=time.monotonic()+timeout
    while time.monotonic()<end:
        v=f()
        if v:return v
        time.sleep(pause)
    raise AssertionError(f)
def claim(a,offer,code=200):
    return call(rider(a)+'/offers/'+offer+'/accept',a,b'',(code,))
def order(o):return '/api/orders/'+o
def change(o,a,s,code=200):
    return call(order(o)+'/status',a,dict(status=s),(code,))
def create(c,r,key=None,**kw):
    return call('/api/orders',c,dict(restaurant_id=r['id'],total=450,**kw),(200,201),{'Idempotency-Key':key or uid()})
def pay(o,event=None,amount=450,offset=0,tamper=False,expected=(200,)):
    b=json.dumps(dict(id=event or uid(),type='payment.succeeded',data=dict(order_id=o,amount=amount))).encode()
    ts=str(int(time.time())+offset)
    sig=hmac.digest(secret,ts.encode()+b'.'+b,'sha256').hex()
    return call('/api/payments/webhook',body=b+(b' ' if tamper else b''),headers={'X-Signature':f't={ts},v1={sig}'},expected=expected)
def ready(c,r,**kw):
    o=create(c,r,**kw)[1]['id']
    pay(o);change(o,r,'ACCEPTED');change(o,r,'READY')
    return o
def save(name,data):
    (out/(name+'.json')).write_text(json.dumps(data,indent=2)+'\n')
    print(name,data,flush=True)
def parked():
    c,s,_=actors(25,0)
    o=ready(c[0],s[0])
    wait(lambda:sql(f"select attempts from jobs where order_id='{o}'")=='5',39,.2)
    before=sql(f"select round(extract(epoch from run_at-clock_timestamp()),2),initial_km,priority from jobs where order_id='{o}'")
    a=actors(25,1)[2][0];t=time.monotonic()
    for i in range(7):
        ping(a,25)
        if o in inbox(a):break
        time.sleep(5)
    offer=wait(lambda:inbox(a).get(o))
    measured=sql(f"select round(extract(epoch from f.created_at-a.created_at),3) from offers f join actors a on a.id=f.rider_id where f.id='{offer}'")
    assert float(measured)<2
    save('parked',dict(job_seconds_radius_priority=before,seconds_seed_to_offer=measured,poll_sec=time.monotonic()-t))
    change(o,s[0],'CANCELLED')
def expiry():
    c,s,(a,b)=actors(26)
    ping(a,26.002);ping(b,26.004)
    o=ready(c[0],s[0])
    f=wait(lambda:inbox(a).get(o))
    assert not inbox(b)
    time.sleep(28.8)
    assert o in inbox(a) and o not in inbox(b)
    time.sleep(1.35)
    late=claim(a,f,409)
    g=wait(lambda:inbox(b).get(o));claim(b,g)
    res=sql(f"select round(extract(epoch from max(created_at)-min(created_at)),3),bool_and(expires_at-created_at=interval '30s'),string_agg(status,',' order by created_at) from offers where order_id='{o}'")
    save('expiry',dict(offer_gap_window_status=res,late=late['error']['code']))
    change(o,s[0],'CANCELLED')
def offline():
    c,s,(a,b)=actors(27)
    ping(b,27.005);ping(a,27)
    t=time.monotonic()
    first,second=[ready(x,s[0],delivery_location=pt(27.015)) for x in c]
    for o in (first,second):claim(a,wait(lambda:inbox(a).get(o)))
    change(first,a,'PICKED_UP')
    for elapsed in (15,30,45,59):
        time.sleep(max(0,t+elapsed-time.monotonic()));ping(b,27.005)
    assert call(order(second),c[1])['rider_id']==a['id'] and not inbox(b)
    offer=wait(lambda:inbox(b).get(second),6)
    gap=sql(f"select round(extract(epoch from x.ended_at-r.last_seen_at),3) from assignments x join riders r on x.rider_id=r.id where x.order_id='{second}'")
    assert call(order(first),c[0])['rider_id']==a['id']
    snap=frame(call(order(first)+'/track',c[0],stream=True))
    assert snap['stale'] and snap['eta_seconds'] is None
    claim(b,offer);ping(a,27);change(second,a,'PICKED_UP',403)
    change(first,a,'DELIVERED');change(second,b,'PICKED_UP');change(second,b,'DELIVERED')
    save('offline',dict(revocation_after_seconds=gap,still_assigned_at_59=True,stale_in_custody=True,old_rider_pickup=403,reconnected_delivery=True))
def frame(r):
    for line in r:
        if line.startswith(b'data: '):return json.loads(line[6:])
    raise EOFError()
def clocks():
    with cf.ThreadPoolExecutor(max_workers=3) as pool:
        results=[pool.submit(f) for f in (parked,expiry,offline)]
        for f in results:f.result()

def security():
    c,r,(a,b)=actors(30)
    key=uid()
    with cf.ThreadPoolExecutor(20) as pool:
        writes=list(pool.map(lambda _:create(c[0],r[0],key),range(40)))
    assert len({w[1]['id'] for w in writes})==1 and sum(w[0]==201 for w in writes)==1
    o=writes[0][1]['id'];assert writes[0][1]['status']=='PLACED' and writes[0][1]['total']==450
    call('/api/orders',c[0],dict(restaurant_id=r[0]['id'],total=451),(409,),{'Idempotency-Key':key})
    call(order(o),expected=(401,));call(order(o),{'token':'invalid'},expected=(401,))
    call(order(o),c[1],expected=(403,));call(order(o)+'/track',c[1],expected=(404,))
    call('/api/support/ask',c[1],dict(order_id=o,question='Where is it?'),(404,))
    call('/api/admin/metrics',a,expected=(403,))
    call(rider(b)+'/offers',a,expected=(403,));call(rider(b)+'/location',a,pt(30),(403,))
    change(o,r[0],'ACCEPTED',409);change(o,r[1],'ACCEPTED',403)
    pay(o,tamper=True,expected=(401,));pay(o,offset=-360,expected=(401,));pay(o,offset=360,expected=(401,))
    pay(o,amount=451,expected=(409,))
    assert call(order(o),c[0])['payment_status']=='PENDING'
    event=uid()
    with cf.ThreadPoolExecutor(16) as pool:
        pays=list(pool.map(lambda _:pay(o,event=event,expected=(200,409))[0],range(40)))
    assert pays.count(200)==1
    pay(o,expected=(409,))
    change(o,r[0],'READY',409);change(o,r[0],'ACCEPTED');change(o,c[0],'CANCELLED',403)
    change(o,r[0],'CANCELLED')
    assert call(order(o),c[0])['payment_status']=='REFUND_PENDING'
    # Schema constraints, nullable fields and canonical payload identity.
    probes={}
    for name,total in [('fraction',2.5),('zero',0),('negative',-1),('boolean',True),('null',None)]:
        probes[name]=call('/api/orders',c[0],dict(restaurant_id=r[0]['id'],total=total),(400,201),{'Idempotency-Key':uid()})[0]
    probes['missing_lng']=call(rider(a)+'/location',a,{'lat':30},(400,200))[0]
    probes['range']=call(rider(a)+'/location',a,pt(91),(400,200))[0]
    k=uid()
    same=dict(restaurant_id=r[0]['id'],total=450)
    probes['default_dest']=call('/api/orders',c[0],same,(200,201),{'Idempotency-Key':k})[0]
    probes['explicit_same_dest']=call('/api/orders',c[0],dict(**same,delivery_location=pt(30)),(200,409),{'Idempotency-Key':k})[0]
    # Reordered events using different optional timestamp modes.
    now=int(time.time()*1000)
    ping(a,30.001,timestamp=now-20000)
    ping(a,30.002)
    code=call(rider(a)+'/location',a,dict(**pt(30.003),timestamp=now-10000),(200,409))[0]
    state=sql(f"select lat,heartbeat_version from riders where id='{a['id']}'")
    assert probes['explicit_same_dest']==200 and code==409 and state=='30.002|3'
    save('access',dict(creates=Counter(w[0] for w in writes),payment=Counter(pays),foreign_requests_rejected=True,invalid_payment_kept_pending=True,validation=probes,late_mixed_ping=code,final_lat_version=state))
def batch():
    c,s,(a,b)=actors(31)
    ping(b,31.006);ping(a,31.0001)
    orders=[ready(x,s[0],delivery_location=pt(31.015)) for x in c]
    offers=wait(lambda:inbox(a) if len(inbox(a))==2 else None)
    assert not inbox(b)
    claim(b,offers[orders[0]],404)
    def accept(i):return claim(a,offers[orders[i%2]])
    with cf.ThreadPoolExecutor(12) as pool:results=list(pool.map(accept,range(32)))
    assert all(x['order_id']==orders[i%2] for i,x in enumerate(results))
    route=json.loads(sql(f"select route from riders where id='{a['id']}'"))
    saved=sql(f"select round((100*(1-planned_km/baseline_km))::numeric,2) from batches where rider_id='{a['id']}'")
    assert len(route)==4 and float(saved)>=15
    for o in orders:assert [x['kind'] for x in route if x['order_id']==o]==['pickup','dropoff']
    eta=[]
    for o,x in zip(orders,c):
        with call(order(o)+'/track',x,stream=True) as st:eta.append(frame(st)['eta_seconds'])
    assert len(set(eta))==2 and all(eta)
    # Do clients have the route? Does a valid rider have to follow it?
    second=route[-1]['order_id']
    rider_view=call(order(second),a)
    assert rider_view['route']==route and rider_view['route_version']==2
    assert 'route' not in call(order(orders[0]),c[0])
    change(second,a,'PICKED_UP');change(second,a,'DELIVERED')
    other=next(o for o in orders if o!=second)
    change(other,a,'PICKED_UP');change(other,a,'DELIVERED')
    updated=call(order(second),a)
    assert 'route' not in updated
    save('batch',dict(route_visible_to_current_rider=True,hidden_after_delivery=True,accept_successes=len(results),assignments=sql(f"select count(*) from assignments where rider_id='{a['id']}'"),planned_saving_pct=saved,eta_seconds=eta,route=[x['kind']+str(orders.index(x['order_id'])) for x in route],rider_response_fields=sorted(results[0]),last_drop_served_first=True))
def surge():
    c,s,_=actors(32,0)
    ids=[ready(c[0],s[0]) for _ in range(4)]
    query="select min(initial_km),round(min(priority)::numeric,4),count(*) from jobs j join orders o on j.order_id=o.id where o.pickup_lat=32"
    initial=sql(query)
    after=wait(lambda:(x if (x:=sql(query)).startswith('2|') else None),14,.25)
    # Seeding makes riders eligible immediately. Seed the final coordinates
    # so a later heartbeat cannot rewrite the evidence for an earlier offer.
    a=actors(32.001,1,1)[2][0]
    b=actors(32.009,1,1)[2][0]
    wait(lambda:len(inbox(a))==1 and len(inbox(b))==1,10)
    nearest=sql("select round(r.lat::numeric,4) from offers f join riders r on r.id=f.rider_id join orders o on f.order_id=o.id where pickup_lat=32 order by f.created_at limit 1")
    assert initial.startswith('0.5|0.0000|') and nearest=='32.0010'
    for o in ids:change(o,s[0],'CANCELLED')
    # Both slots are free before this order becomes READY.
    probe=ready(c[1],s[0])
    wait(lambda:probe in inbox(a))
    assert probe not in inbox(b)
    change(probe,s[0],'CANCELLED')
    save('surge',dict(initial_radius_priority_count=initial,after=after,first_lat=nearest,both_free_nearest=True))
def limit():
    _,_,(a,)=actors(33,1)
    path=rider(a)+'/location'
    codes=[]
    for i in range(125):
        code,_,headers=call(path,a,pt(33),(200,429))
        codes.append(code)
        if code==429:break
    assert codes[-1]==429 and int(headers['Retry-After'])>0
    time.sleep(.65)
    ping(a,33)
    save('limit',dict(before_first_429=len(codes)-1,retry_after=headers['Retry-After'],refilled=True))

def tracking():
    c,s,(a,)=actors(35.2,1)
    o=ready(c[0],s[0],delivery_location=pt(35.215))
    path=order(o)+'/track'
    with call(path,c[0],stream=True) as stream:
        assert stream.headers.get_content_type()=='text/event-stream'
        first=frame(stream)
        assert first['rider_id'] is None and first['eta_seconds'] is None
        claim(a,wait(lambda:inbox(a).get(o)))
        assigned=frame(stream)
        assert assigned['rider_id']==a['id']
        change(o,a,'PICKED_UP')
        picked=frame(stream)
        assert picked['status']=='PICKED_UP'
        latencies=[];etas=[];versions=[]
        for step in range(1,4):
            time.sleep(5)
            target=35.2+.003*step
            start=time.monotonic()
            ping(a,target,speed=6)
            d=frame(stream)
            latencies.append(round(1000*(time.monotonic()-start),2))
            assert d['location']==pt(target) and d['order_id']==o
            etas.append(d['eta_seconds']);versions.append([d['version'],d['heartbeat_version']])
        assert etas[0]>etas[1]>etas[2]>0
    with call(path,c[0],stream=True,headers={'Last-Event-ID':str(first['version'])}) as stream:
        assert frame(stream)['heartbeat_version']==versions[-1][1]
        change(o,a,'DELIVERED')
        states=[]
        while 'DELIVERED' not in states:states.append(frame(stream)['status'])
        assert stream.read().strip()==b''
    save('sse',dict(ping_request_to_frame_ms=latencies,eta_seconds=etas,versions=versions,terminal_frames=states,reconnected=True,closed=True))

if __name__=='__main__':
    import sys
    for name in sys.argv[1:]:
        dict(clocks=clocks,security=security,batch=batch,surge=surge,limit=limit,tracking=tracking)[name]()
