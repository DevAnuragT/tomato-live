"""Stop ONLY the disposable audit stack's services for recovery checks."""
import os, pathlib, subprocess, time
import probes as p

def compose(*args):
    return subprocess.check_output(['docker','compose',*args], text=True, timeout=35).strip()

def isready(redis=True):
    try:
        d=p.call('/readyz')
        return d['ready'] and d['redis']==redis
    except OSError:
        return False

def crash():
    c,s,(a,)=p.actors(36,1,1)
    # Hold the rider, wait for an independently committed claim AND an actual worker lock wait.
    proc=subprocess.Popen(['psql','-XAtq','-v','ON_ERROR_STOP=1'],text=True,stdin=subprocess.PIPE,stdout=subprocess.PIPE)
    try:
        proc.stdin.write(f"BEGIN; SELECT id FROM riders WHERE id='{a['id']}' FOR UPDATE;\n")
        proc.stdin.flush()
        assert proc.stdout.readline().strip()==a['id']
        o=p.ready(c[0],s[0])
        p.wait(lambda:p.sql(f"""select exists(select from jobs where order_id='{o}' and lease_token is not null)
            and exists(select from pg_stat_activity where wait_event_type='Lock' and query like 'SELECT 1 FROM riders WHERE id=%heartbeat_version=%')""")=='t',2,.03)
        compose('kill','-s','SIGKILL','api')
        assert p.sql(f"select count(*) from offers where order_id='{o}'")=='0'
    finally:
        proc.communicate('ROLLBACK;\n',timeout=5)
        compose('start','api')
    p.wait(isready,20)
    f=p.wait(lambda:p.inbox(a).get(o),10)
    p.claim(a,f)
    result=p.sql(f"""select (select count(*) from offers where order_id=o.id),
        (select count(*) from assignments where order_id=o.id),active_count,reserved_count,
        round(extract(epoch from f.created_at-o.ready_at),3)
        from orders o join offers f on f.order_id=o.id join riders r on r.id=f.rider_id where o.id='{o}'""")
    assert result.startswith('1|1|1|0|')
    p.change(o,a,'PICKED_UP');p.change(o,a,'DELIVERED')
    p.save('crash',dict(blocked_worker=True,offers_before_restart=0,offers_assignments_active_reserved_ready_to_offer_s=result))

def redis():
    try:
        compose('stop','redis')
        p.wait(lambda:isready(False))
        c,s,(a,)=p.actors(37,1,1)
        p.ping(a,37.001)
        o=p.ready(c[0],s[0])
        p.claim(a,p.wait(lambda:p.inbox(a).get(o)))
        p.change(o,a,'PICKED_UP');p.change(o,a,'DELIVERED')
        assert p.call(p.order(o),c[0])['status']=='DELIVERED'
    finally:
        compose('start','redis')
    p.wait(isready,20)
    p.wait(lambda:compose('exec','-T','redis','redis-cli','--raw','zscore','tomato:geo',a['id']),25,.4)
    p.save('redis',dict(delivered_without_cache=True,geo_repopulated=True))

if __name__=='__main__':
    if os.environ.get('COMPOSE_PROJECT_NAME')!='tomato-audit' or os.environ.get('COMPOSE_FILE')!=str(pathlib.Path('bin/audit/compose.yaml').resolve()):
        raise SystemExit('disposable stack only')
    assert isready()
    crash()
    redis()
