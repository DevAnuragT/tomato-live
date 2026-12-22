#!/usr/bin/env python3
"""Initialize an evaluation-only environment. Never overwrite existing secrets."""

import os
import re
import secrets
import stat
from pathlib import Path

here = Path(__file__).resolve().parent
destination = here / ".env"
template = (here / ".env.example").read_text()
fixture = re.search(
    r"to `(whsec_[^`]+)`", (here.parents[1] / "docs/problem-statement.md").read_text()
)[1]
for key in ("JWT_SECRET", "POSTGRES_PASSWORD", "REDIS_PASSWORD", "APP_PASSWORD"):
    template = template.replace(f"{key}=\n", f"{key}={secrets.token_hex(32)}\n")
template = template.replace(
    "PAYMENT_WEBHOOK_SECRET=\n", f"PAYMENT_WEBHOOK_SECRET={fixture}\n"
)
try:
    fd = os.open(destination, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
except FileExistsError:
    details = destination.lstat()
    if (
        not stat.S_ISREG(details.st_mode)
        or stat.S_IMODE(details.st_mode) != 0o600
        or details.st_uid != os.geteuid()
    ):
        raise SystemExit(
            "Expected a private, owner-only regular .env file with mode 0600"
        )
    print("Keeping existing deployment environment")
else:
    with os.fdopen(fd, "w") as f:
        f.write(template)
    print("Set DOMAIN and LLM_API_KEY in deploy/a1/.env before deploying")
