"""Compare the live API description to the original text and exercise all operations."""

import hashlib
import json
import os
import re
import subprocess
import sys
import urllib.request
from pathlib import Path

from workload import BASE, ROOT, guard

guard()
brief = Path("docs/problem-statement.md").read_bytes()
original = Path("tomato-live-complete-docs/00-problem-statement.md")
if original.exists():
    assert brief == original.read_bytes()
assert (
    hashlib.sha256(brief).hexdigest()
    == "1275b84e7bfc243efaed88b0032d44b3bc931f1a75400a159f3e839d321391a2"
)
source = brief.decode()
secret = re.search(r"to `(whsec_[^`]+)`", source)[1]
assert os.environ["PAYMENT_WEBHOOK_SECRET"] == secret
with urllib.request.urlopen(BASE + "/openapi.json", timeout=5) as live:
    spec = json.load(live)
assert spec == json.loads(Path("internal/app/openapi.json").read_text())
methods = re.findall(r"`(POST|GET) (/api/[^`]+)`", source)
assert len(set(methods)) == 10
checks = {}
for verb, path in methods:
    key = re.sub(r":(\w+)", r"{\1}", path)
    op = spec["paths"][key][verb.lower()]
    headers = {
        p["name"] for p in op["parameters"] if p["in"] == "header" and p["required"]
    }
    if path == "/api/orders":
        assert "Idempotency-Key" in headers
    if path == "/api/payments/webhook":
        assert "X-Signature" in headers
    if path.endswith("/track"):
        assert "text/event-stream" in op["responses"]["200"]["content"]
    sec = op.get("security", spec["security"])
    public = path in {"/api/eval/actors", "/api/payments/webhook"}
    assert sec == ([] if public else [{"bearerAuth": []}])
    checks[verb + " " + path] = {
        "required_headers": sorted(headers),
        "bearer": not public,
    }
assert "/docs" in source
smoke = json.loads(
    subprocess.check_output(
        [
            sys.executable,
            "scripts/smoke.py",
            "--base-url",
            BASE,
            "--lat",
            sys.argv[1],
            "--require-model",
        ],
        text=True,
    )
)
assert smoke["admin_checked"]
(ROOT / "smoke.json").write_text(json.dumps(smoke) + "\n")
(ROOT / "contract.json").write_text(
    json.dumps(
        {
            "brief_sha256": hashlib.sha256(brief).hexdigest(),
            "served_spec_matches_source": True,
            "fixture_matches": True,
            "operations": checks,
            "docs_and_live_smoke_passed": True,
        },
        indent=2,
    )
    + "\n"
)
