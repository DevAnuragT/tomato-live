#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
[[ $EUID == 0 && $(uname -m) == aarch64 ]] || { echo "Requires root on ARM64 Linux" >&2; exit 1; }
[[ -f .env && ! -L .env && $(stat -c '%u:%a' .env) == 0:600 ]] || {
    echo "Expected root-owned deploy/a1/.env with mode 0600" >&2
    exit 1
}
# Disable inherited Compose and application overrides. Never source the secret file.
compose() {
    env -i HOME="$HOME" PATH="$PATH" docker compose --env-file .env -f compose.yaml "$@"
}
domain=$(sed -n 's/^DOMAIN=//p' .env)
[[ $domain =~ ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.duckdns\.org$ ]] || {
    echo "Set a registered DuckDNS hostname in DOMAIN" >&2
    exit 1
}
getent ahostsv4 "$domain" >/dev/null
grep -qx 'EVAL_ACTORS_ENABLED=true' .env
grep -Eq '^LLM_BASE_URL=https://[a-zA-Z0-9.-]+(/[a-zA-Z0-9._/-]+)?$' .env || {
    echo "Configure a trusted HTTPS Gemini-compatible endpoint" >&2
    exit 1
}
compose config -q
compose up --build -d --wait --wait-timeout 180
curl -fsS --retry 12 --retry-all-errors --retry-delay 5 --max-time 8 "https://$domain/readyz" |
    python3 -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d["ready"] and d["redis"] else 1)'
echo "HTTPS readiness passed. Run the external contract check."
