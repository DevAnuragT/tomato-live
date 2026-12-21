import os
import subprocess
import unittest
from benchmark_checks import INVALID_HISTORY, cutoff, provenance

class TestBenchmark(unittest.TestCase):
    def test_missing_history(self):
        q = """WITH cohort(id) AS (VALUES (1),(2)),
        events(order_id,id,kind,status) AS (SELECT 1,i,'order',status FROM
        unnest(ARRAY['PLACED','PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED'])
        WITH ORDINALITY t(status,i)) SELECT """ + INVALID_HISTORY
        self.assertEqual(subprocess.check_output(['psql','-XAtc',q],text=True).strip(),'1')

    def test_provenance(self):
        with self.assertRaises(ValueError):
            provenance('http://localhost:1')
        self.assertTrue(provenance(os.environ['BASE_URL'])['api_image'].startswith('sha256:'))

    def test_drain(self):
        counts = cutoff(['{"kind":"offer_seen"}',
                         '{"kind":"create","at":"2026-01-01T00:01:59Z","status":201}',
                         '{"kind":"DELIVERED","at":"2026-01-01T00:02:01Z","status":200}'],
                        dict(started='2026-01-01T00:00:00Z',window_s=120))
        self.assertEqual((counts['create'],counts['DELIVERED']),(1,0))
