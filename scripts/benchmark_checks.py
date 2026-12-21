"""Tie a local measurement to the running Compose API, independent of Git HEAD."""
import datetime
import hashlib
import json
from pathlib import Path
import subprocess
from urllib.parse import urlsplit

INVALID_HISTORY = """(SELECT count(*) FROM cohort c WHERE (
    SELECT string_agg(e.status,',' ORDER BY e.id) FROM events e
    WHERE e.kind='order' AND e.order_id=c.id)
    IS DISTINCT FROM 'PLACED,PLACED,ACCEPTED,READY,PICKED_UP,DELIVERED')"""

def output(*command):
    return subprocess.check_output(command, text=True).strip()

def provenance(base):
    api = urlsplit(base)
    port = output('docker','compose','port','api','8080')
    if api.hostname not in ('127.0.0.1','localhost') or port != f'127.0.0.1:{api.port}':
        raise ValueError("benchmark URL must match this loopback Compose API")
    cid = output('docker','compose','ps','-q','api')
    manifest = output('docker','exec',cid,'cat','/api-source.sha256')
    shipped = dict(line.split('  ',1)[::-1] for line in manifest.splitlines())
    paths = [Path('go.mod'),Path('go.sum')]
    for root in ('cmd/api','internal','migrations'):
        paths.extend(p for p in Path(root).rglob('*') if p.is_file())
    local = {str(p):hashlib.sha256(p.read_bytes()).hexdigest() for p in paths}
    if local != shipped:
        raise ValueError("running image inputs differ from checkout, rebuild before measuring")
    return dict(api_image=output('docker','inspect','-f','{{.Image}}',cid),
                source_manifest_sha256=hashlib.sha256(manifest.encode()).hexdigest(),
                checkout_head=output('git','rev-parse','HEAD'),
                checkout_dirty=bool(output('git','status','--porcelain')))

def cutoff(trace, report):
    def stamp(v):
        return datetime.datetime.fromisoformat(v.replace('Z','+00:00')).timestamp()
    end = stamp(report['started']) + report['window_s']
    counts = dict.fromkeys(('create','READY','accept','DELIVERED'),0)
    for line in trace:
        item = json.loads(line)
        if item['kind'] in counts and 200 <= item['status'] < 300 and stamp(item['at']) <= end:
            counts[item['kind']] += 1
    return counts
