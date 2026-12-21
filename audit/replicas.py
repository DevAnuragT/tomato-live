"""Two live API containers, one disposable database, one Redis."""
import concurrent.futures, os, pathlib, subprocess
import probes as p
from recovery import compose, isready

def main():
    if os.environ.get('COMPOSE_PROJECT_NAME')!='tomato-audit' or os.environ.get('COMPOSE_FILE')!=str(pathlib.Path('bin/audit/compose.yaml').resolve()):
        raise SystemExit('disposable stack only')
    one=p.base
    two='http://localhost:58181'
    cid=compose('run','--rm','-d','--no-deps','-p','127.0.0.1:58181:8080','api')
    try:
        p.base=two
        p.wait(isready,15)
        c,s,rs=p.actors(39,4,1)
        a,b=sorted(rs[:2],key=lambda x:x['id'])
        far,excluded=rs[2:]
        p.ping(far,39.022)
        for i in range(121):
            p.base=one if i%2==0 else two
            code=p.call(p.rider(excluded)+'/location',excluded,p.pt(39.030),(200,429))[0]
            assert code==(200 if i<120 else 429)
        first=p.ready(c[0],s[0])
        f=p.wait(lambda:p.inbox(a).get(first))
        with concurrent.futures.ThreadPoolExecutor(12) as pool:
            backlog=list(pool.map(lambda i:p.ready(c[i%2],s[0]), range(10)))
        p.wait(lambda:len(p.inbox(far))==1)
        assert not p.inbox(excluded)
        assert len(p.inbox(b))==1
        urls=[base+p.rider(a)+'/offers/'+f+'/accept' for base in (one,two)]
        def accept(i):
            req=p.http.Request(urls[i%2],b'',{'Authorization':'Bearer '+a['token']})
            with p.http.urlopen(req,timeout=6) as r:
                assert r.status==200 and p.json.load(r)['order_id']==first
        with concurrent.futures.ThreadPoolExecutor(16) as pool:
            list(pool.map(accept,range(32)))
        p.wait(lambda:p.sql("select count(*) from jobs j join orders o on j.order_id=o.id where pickup_lat=39 and attempts>0")=='8')
        state=p.sql("""select sum(active_count),sum(reserved_count),max(active_count+reserved_count),
        (select count(*) from assignments join orders on orders.id=order_id where pickup_lat=39),
        (select count(*) from jobs j join orders o on j.order_id=o.id where pickup_lat=39 and attempts>0)
        from riders join actors using(id) where actors.lat=39""")
        p.save('replicas',dict(first_tie_by_id=True,outside_3km_excluded=True,within_3km_after_full=True,
           first_429=121,successful_repeated_accepts=32,active_reserved_peak_assignments_parked=state))
        assert state=='1|2|1|1|8'
        for o in backlog+[first]:p.change(o,s[0],'CANCELLED')
        assert p.sql('select sum(active_count+reserved_count) from riders join actors using(id) where actors.lat=39')=='0'
    finally:
        p.base=one
        subprocess.run(['docker','stop',cid],check=True,stdout=subprocess.DEVNULL)
if __name__=='__main__':main()
