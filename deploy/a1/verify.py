#!/usr/bin/env python3
"""External HTTPS check. Writes a paid test order on the authorized evaluation VM."""

import argparse
import json
import os
import re
import subprocess
import sys
import urllib.request
from pathlib import Path


class Direct(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("hostname", help="registered label.duckdns.org, without a scheme")
parser.add_argument("--lat", type=float, required=True, help="unused test latitude")
args = parser.parse_args()
if not re.fullmatch(
    r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.duckdns\.org", args.hostname
):
    parser.error("expected one DuckDNS hostname")
root = Path(__file__).resolve().parents[2]
origin = "https://" + args.hostname
opener = urllib.request.build_opener(Direct())
with opener.open(origin + "/readyz", timeout=10) as response:
    health = json.load(response)
    if not (health["ready"] and health["redis"]):
        sys.exit("unhealthy API or cache")
with opener.open(origin + "/openapi.json", timeout=10) as response:
    if json.load(response) != json.loads(
        (root / "internal/app/openapi.json").read_text()
    ):
        sys.exit("deployed API definition differs from checkout")
brief = (root / "docs/problem-statement.md").read_text()
env = dict(os.environ)
env.pop("ADMIN_TOKEN", None)
env["PAYMENT_WEBHOOK_SECRET"] = re.search(r"to `(whsec_[^`]+)`", brief)[1]
subprocess.run(
    [
        sys.executable,
        str(root / "scripts/smoke.py"),
        "--base-url",
        origin,
        "--lat",
        str(args.lat),
        "--verify-expiry",
        "--require-model",
    ],
    check=True,
    env=env,
)
