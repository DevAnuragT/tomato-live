# Oracle A1 evaluation deployment

This package targets one always-on Ubuntu ARM64 VM. It creates no cloud resources, registers no domain and makes no DNS changes. There is no dependency on a developer laptop. This is an isolated evaluation environment with a public actor hook and public mock payment fixture. Never use customer data, real payments or production credentials in it.

## Prerequisites

1. Use an approved VM within the account's [Oracle Always Free allowances](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm). Verify Always Free eligibility for the shape and storage in the home region and check remaining allowance before proceeding. Stop if a charge, paid upgrade or unapproved resource is required. No provisioning commands are included.
2. Point the registered DuckDNS label at the VM's public IPv4 address in the DuckDNS account. Correct any stale IPv6 record. Confirm public resolution before starting Caddy and update the record if the address changes. No DNS token is needed on the VM when the record is maintained manually. See the [DuckDNS specification](https://www.duckdns.org/spec.jsp).
3. Allow TCP 80 and 443 to the VM in both OCI network rules and the host firewall. Restrict SSH to the administrator's source. Keep 5432, 6379, 8080 and 2019 closed externally. Allow outbound DNS, time synchronization and HTTPS for packages, certificates and Gemini. Check the VM clock. Do not disable the firewall or flush OCI rules.
4. Use a trusted checkout of the reviewed revision in a root-controlled directory. Keep the Git credentials separate. Copy only the repository inputs, never an existing development environment file. Commands below assume the repository root on the VM.

## Install and configure

```sh
sudo ./deploy/a1/install.sh
sudoedit deploy/a1/.env
sudo ./deploy/a1/deploy.sh
```

The installer targets a fresh Ubuntu ARM64 host. It uses the [official Docker apt repository](https://docs.docker.com/engine/install/ubuntu/) if Docker is absent. On an existing host verify Engine, Buildx and Compose v2 or newer first. It enables Docker at boot, generates independent random database, Redis and JWT secrets, and copies the evaluation webhook value from the brief. The gitignored environment file is created exclusively with mode 0600. A rerun preserves it. [Template](.env.example) contains no credentials. Use unquoted single-line values. Keep the generated hex passwords URL-safe. Changing the file alone does not rotate passwords in an initialized database.

Set DOMAIN to just the registered hostname and LLM_API_KEY to a restricted Gemini key from the approved secure location. Use a non-billed project with available free quota. No paid fallback is configured. The [Gemini compatibility endpoint](https://ai.google.dev/gemini-api/docs/openai) is the base URL, excluding /chat/completions. The default [Gemini 3.1 Flash-Lite](https://ai.google.dev/gemini-api/docs/models/gemini-3.1-flash-lite) model and endpoint are configurable. Only use a trusted endpoint, since the API sends the bearer key there. All provider tool calls are constrained to four argument-free, read-only operations. The authenticated server binds the order, rechecks ownership and renders facts. Outages or invalid calls use the existing grounded fallback. A fallback fails the external model check.

The deployment script checks the private file, resolves DNS, validates Compose, builds natively, starts services, waits for health and checks HTTPS readiness. Avoid printing resolved Compose config or container environment. The file and Docker daemon require privileged access. PostgreSQL uses a separate non-superuser application role. Internal data connections stay on the single-host Docker network. PostgreSQL, Redis AOF and Caddy state use named volumes. Only Caddy publishes ports. Caddy proxies SSE with immediate flushing. The API process owns the persistent dispatch, forecast and recovery loops. All services restart unless explicitly stopped. An unhealthy status alone does not force a restart.

## Verify from a separate network

From a matching checkout with Python 3, use an unused test area. This writes actors and one order, calls the model twice and takes at least 30 seconds. The external test needs no SSH token, Gemini key, database access or administrator credentials.

```sh
python3 deploy/a1/verify.py "$REGISTERED_HOSTNAME" --lat 24.6
```

The check requires normal TLS verification, no redirects, healthy API and Redis, exact OpenAPI contents, docs, actor shape, roles, idempotency, order lifecycle, signed webhook plus tamper and replay rejection, location updates, nearest offer, reoffer, late rejection, SSE movement and reconnect, and correct model-selected tracking and delay tools. Confirm the intended model in the VM configuration and provider usage separately. A public response alone does not identify the upstream model. Do not share tokens, request bodies or environment files.

## Operations

Use `sudo docker compose --env-file deploy/a1/.env -f deploy/a1/compose.yaml ps` and inspect service health after boot. Verify free disk space, clock sync, TLS renewal, database backups and worker progress. Back up PostgreSQL and the secret file separately before updates. Rebuild with the deployment script, then repeat external verification. Keep the last known-good checkout and compatible database backup for rollback. Avoid deleting volumes. This is a single-host deployment with no automatic failover. Stop the public evaluation stack after the approved evaluation period.
