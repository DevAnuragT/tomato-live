"""Post-load checks against only the disposable audit stack."""
import concurrent.futures
import json
import os
import pathlib
import subprocess
import tempfile
import time
import urllib.request

import probes as p
import benchmark

def guard():
    if os.environ.get('COMPOSE_PROJECT_NAME')!='tomato-audit' or os.environ.get('COMPOSE_FILE')!=str(pathlib.Path('bin/audit/compose.yaml').resolve()):
        raise SystemExit('audit project required')
    result=subprocess.run(['docker','compose','run','--rm','--no-deps','-e','EVAL_ACTORS_ENABLED=false',
                          'api','migrate'],capture_output=True,text=True,timeout=30)
    assert result.returncode!=0 and 'public payment fixture requires' in result.stderr
    assets={}
    for path in ['/docs','/docs/swagger-ui-bundle.js','/docs/swagger-ui.css','/docs/init.js','/openapi.json']:
        with urllib.request.urlopen(p.base+path,timeout=5) as r:
            raw=r.read()
            assert r.status==200
            assets[path]=len(raw)
            if path=='/docs':
                assert b'https://' not in raw and "default-src 'self'" in r.headers['Content-Security-Policy']
            if path=='/openapi.json':
                assert raw==pathlib.Path('internal/app/openapi.json').read_bytes()
    p.save('runtime',dict(rejected_public_secret_outside_eval=True,local_assets_bytes=assets))

def fanout():
    # Sixteen orders with four streams each. Verify every stream receives
    # the next authorized status without relying on an event-log cursor.
    group=p.call('/api/eval/actors',body=dict(riders=0,restaurants=1,customers=16,near=p.pt(41),rider_capacity=1))
    restaurant=group['restaurants'][0]
    def subscribe(owner):
        o=p.create(owner,restaurant)[1]['id']
        streams=[]
        for _ in range(4):
            r=p.call(p.order(o)+'/track',owner,stream=True)
            s=p.frame(r)
            assert s['order_id']==o and s['status']=='PLACED'
            streams.append(r)
        return o,owner,streams
    def cancel(item):
        o,owner,streams=item
        start=time.monotonic()
        p.change(o,owner,'CANCELLED')
        for r in streams:
            with r:
                frame=p.frame(r)
                assert frame['order_id']==o and frame['status']=='CANCELLED'
                assert r.read().strip()==b''
        return (time.monotonic()-start)*1000
    with concurrent.futures.ThreadPoolExecutor(max_workers=16) as pool:
        subscriptions=list(pool.map(subscribe,group['customers']))
        time.sleep(1)
        elapsed=list(pool.map(cancel,subscriptions))
    p.save('fanout',dict(orders=len(elapsed),streams=len(elapsed)*4,terminal_frames=64,
                          max_cancel_to_four_closed_ms=round(max(elapsed),2)))

def smoke_benchmark():
    # Exercise the full benchmark wrapper on a small separate cohort, including its SQL.
    benchmark.pg_env=dict(os.environ)
    with tempfile.TemporaryDirectory() as temp:
        binary=temp+'/sim'
        subprocess.run(['go','build','-o',binary,'./cmd/simulator'],check=True)
        os.environ['OUTPUT_DIR']=temp
        benchmark.benchmark(binary,5,2,42.1)
        row=json.loads(pathlib.Path(temp,'5.json').read_text())
        assert row['database']['invalid_history']==0 and row['responses_by_window_end']['create']==5
        p.save('harness',dict(api_image=row['api_image'],database=row['database'],
                              cutoff=row['responses_by_window_end'],completed=row['delivered']))

if __name__=='__main__':
    guard()
    fanout()
    smoke_benchmark()
