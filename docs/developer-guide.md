# Developer Guide: From Clone to a Running Stack

One authoritative, security-aware path for a new developer. Start with the
tier that matches the work; escalate only when the tier cannot exercise the
behaviour you are changing. The home-server quickstart in the
[README](../README.md) covers the same ground at a higher level; this guide
is the detailed, tiered version.

| Tier | What it gives you | When to use it |
|---|---|---|
| 1. Unit / dev loop | `go test`, one service at a time, no containers | Most code changes, debugging one handler or service |
| 2. Local full stack | Compose Postgres/Valkey/RabbitMQ + all 10 Go services + both Vue portals | Cross-service behaviour, BFF-to-BLL-to-domain flows, UI work |
| 3. `oci-dev` staging | The real cluster: ZITADEL, Forgejo, COTS, Meilisearch, simulator | Auth, COTS, and end-to-end persona flows that Tier 2 cannot run |

Tier 3 targets `oci-dev` only. Never point the simulator, seed scripts, or
chaos tooling at `oci-core`.

## Prerequisites

| Tool | Version | Notes |
|---|---|---|
| Git | Any recent version | Clone only |
| Go | Follow `go.mod` (`go 1.26.11`, `toolchain go1.27.5`) | `GOTOOLCHAIN` auto-downloads the pinned toolchain; do not install an older Go and expect tests to pass |
| Node.js | Current LTS | No `engines` pin exists in `web/*/package.json`; the portals use Vue 3.4 and Vite |
| Docker or Podman | With Compose v2 (`docker compose`) | Tier 2 only. Older `docker-compose` (v1 binary) works identically |
| `psql` (optional) | PostgreSQL 16 client | Only for manually re-applying `scripts/init.sql`; the compose file applies it on first boot |
| `kubectl` (Tier 3 only) | Any recent version | Access to the `thinker` test cluster |

Clone:

```bash
git clone https://github.com/ramjac/orange-cat-investments.git
cd orange-cat-investments
```

## Tier 1: Unit / Dev Loop

No containers required.

```bash
go test -race ./...          # full suite; use a package path while iterating
go test -race ./pkg/envelope/... ./internal/app/customerbff/...
go vet ./...
gofmt -l .                   # should print nothing
```

### Single-service loop

Run one service in a terminal while you edit it. The BFFs, BLLs, and worker
do not read `DATABASE_URL` and start without a database:

```bash
PORT=8081 go run ./cmd/employee-bff    # Tier 2 BFF, :8081
PORT=8083 go run ./cmd/customer-bff    # Tier 2 BFF, :8083
PORT=8085 go run ./cmd/customer-bll    # Tier 3 BLL, :8085
PORT=8086 go run ./cmd/internal-bll    # Tier 3 BLL, :8086
HEALTH_PORT=8080 go run ./cmd/worker   # Tier 5 worker, :8080/healthz
```

Domain APIs (Tier 4) are the exception: `cmd/workforce-api`,
`cmd/facilities-api`, `cmd/core-invest-api`, and `cmd/ops-api` exit
immediately without `DATABASE_URL` or `DATABASE_URL_FILE`. For a single
domain API, start only Postgres from the compose file and set the URL
manually:

```bash
docker compose -f docker-compose.dev.yaml up -d postgres
DATABASE_URL="postgres://oci:catnip@localhost:5432/oci?sslmode=disable" PORT=50051 go run ./cmd/workforce-api
```

Set `VALKEY_ADDR=localhost:6379` (Tier 2) and
`RABBITMQ_URL=amqp://guest:guest@localhost:5672/` (Tier 3/5) when the
service you are running needs them; `scripts/run-local-dev.sh` exports all
of these defaults for the full stack.

## Tier 2: Local Full Stack

### 1. Start infrastructure

```bash
docker compose -f docker-compose.dev.yaml up -d
docker compose -f docker-compose.dev.yaml ps   # wait for health: healthy
```

`docker-compose.dev.yaml` provides Postgres 16 (`oci` / `catnip` / `oci`),
Valkey 7.2, and RabbitMQ 3.13 with the management UI on `:15672`. On first
boot against an empty volume it applies `scripts/init.sql` automatically.
To reset the local database and re-apply the schema, stop with volumes:

```bash
docker compose -f docker-compose.dev.yaml down -v
docker compose -f docker-compose.dev.yaml up -d
```

To re-apply the schema against a running container instead:

```bash
PGPASSWORD=catnip psql -h localhost -U oci -d oci -f scripts/init.sql
```

### 2. Start all 10 backend services

```bash
./scripts/run-local-dev.sh
```

This exports the defaults above plus inter-service URLs and launches, in
tier order: workforce-api `:50051`, facilities-api `:50052`,
core-invest-api `:50053`, ops-api `:50054`, customer-bll `:8085`,
internal-bll `:8086`, employee-bff `:8081`, pebble-proxy `:8082`,
customer-bff `:8083`, and worker `:8080`. Logs go to `logs/local-dev/`.
Ctrl+C stops all services. To run tiers independently instead, see
README section 6.3, Option B.

### 3. Start the web portals

In separate terminals:

```bash
cd web/employee-portal && npm install && npm run dev   # http://localhost:5173
cd web/customer-portal && npm install && npm run dev   # http://localhost:5174
```

`npm run dev` first regenerates the theme from `config/branding.yaml`, then
starts Vite. The Vite dev servers proxy `/api` to the matching BFF
(`:8081` employee, `:8083` customer), so the BFFs must be running.

### What Tier 2 cannot do

Auth and COTS flows cannot be exercised end-to-end locally (see
[Local IdP / COTS expectations](#local-idpcots-expectations)). Use Tier 3
for those.

## Tier 3: `oci-dev` Staging Verification

`oci-dev` is the staging mirror of the custom OCI workloads on the
`thinker` test cluster, reached via `dev.*.oci.local` hostnames
(`dev.employee-bff.oci.local`, `dev.customer-bff.oci.local`,
`dev.employee.oci.local`, `dev.customer.oci.local`, `dev.auth.oci.local`,
and others in `k8s/oci-dev/http-routes.yaml`).

### 1. Get cluster access

```bash
ssh thinker "microk8s config" > ~/.kube/config
kubectl get ns oci-dev
```

Hostnames resolve only on networks configured for `*.oci.local` DNS. If
DNS is unavailable, use a port-forward instead of the hostname:

```bash
kubectl port-forward -n oci-dev svc/oci-employee-bff-dev-service 8081:8081
```

### 2. Seed development fixtures

`scripts/seed-dev.sh` populates `scripts/seed-dev.sql` fixtures. It
hard-refuses `oci-core` and any non-dev database name, and it needs either
a `DEV_DATABASE_URL` pointing at a dev database (`oci_dev` or a `*_dev`
name) or `kubectl` access to `postgres-dev` in `oci-dev`:

```bash
DEV_DATABASE_URL="postgres://<user>:<password>@<host>:5432/oci_dev?sslmode=require" ./scripts/seed-dev.sh
# or, with kubectl configured:
./scripts/seed-dev.sh
```

Never set `DEV_DATABASE_URL` to a production database; the script validates
the URL and aborts on `oci`, `oci-core`, or `prod` hosts.

### 3. Run the simulator against `oci-dev`

The simulator is an external client: run it from your workstation, not on
`thinker`, so it does not consume the target's CPU. See the
[Platform Simulator Guide](../simulation/README.md) for the full flag
reference.

```bash
go run ./simulation/cmd/simulator -list-personas
go run ./simulation/cmd/simulator -mode live \
  -bff-url https://dev.employee-bff.oci.local \
  -cust-bff-url https://dev.customer-bff.oci.local
```

## Local IdP / COTS Expectations

ZITADEL (customer OIDC), Forgejo (employee OAuth2), ERPNext/Frappe HR,
Snipe-IT, Nextcloud, and Meilisearch exist only on the `thinker` `oci-dev`
cluster. There are no local containers for them in
`docker-compose.dev.yaml`, and none should be added casually: their
production wiring involves OpenBao/ESO secrets and mTLS that do not map
onto a laptop.

Consequences for local development:

- The BFFs start locally, but real OIDC/OAuth2 login, CSRF-bound session
  flows, and COTS-backed sagas (onboarding, offboarding, payroll, asset
  assignment) cannot complete end-to-end in Tier 2. Verify those in Tier 3.
- Unit tests use in-memory or mock implementations of these dependencies;
  a green Tier 1 run does not prove an IdP or COTS flow works.
- Do not add local mock IdPs or COTS proxies to production code paths.
  Mocks belong in `simulation/` and `cmd/mock-*` (in `external-sim`).

## Local Security Exceptions

> **Local-only relaxations. Deliberate, dev-only, never production.**
>
> - Plaintext credentials: Postgres `oci` / `catnip`, RabbitMQ
>   `guest` / `guest`, no Valkey password.
> - `sslmode=disable` on the local `DATABASE_URL`.
> - No mTLS between local services (no SPIFFE X.509-SVIDs, no
>   `GetCertificate`/`GetClientCertificate` reload).
> - No Kyverno admission policies, Trivy image scans, Cosign signature
>   checks, or Gateway API TLS locally.
>
> These exist so day-to-day development is not blocked by PKI and secret
> bootstrap. CI (Forgejo Actions) remains the enforcement point: the
> scanner and contract gates run there, and `scripts/verify-ci-contracts.sh`
> fails on plaintext secrets in `k8s/` manifests. **None of these defaults
> may be copied into `k8s/` manifests or production configuration.**

## Local Security Tooling

CI runs these scanners in `.forgejo/workflows/ci.yaml`; run them locally
before pushing so violations surface early. Install once:

```bash
# govulncheck and golangci-lint (v2), from the Go toolchain in go.mod
go install golang.org/x/vuln/cmd/govulncheck@latest
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest

# gitleaks (pinned version used by CI)
curl -fsSL https://github.com/gitleaks/gitleaks/releases/download/v8.21.2/gitleaks_8.21.2_linux_x64.tar.gz \
  | tar -C /usr/local/bin -xz gitleaks

# semgrep
pip3 install semgrep
```

Then, from the repository root:

```bash
golangci-lint run
govulncheck ./...
semgrep --config .semgrep.yml --error
gitleaks detect --no-git --config .gitleaks.toml
```

`semgrep` and `gitleaks` use the committed `.semgrep.yml` and
`.gitleaks.toml` configs. If a tool is missing locally, install it rather
than skipping the check: a skipped scanner is indistinguishable from a
passing one.

### Pre-commit hooks

`.pre-commit-config.yaml` runs Gitleaks, ShellCheck, and `gofmt`/`go vet`
on changed files at commit time so secrets and lint failures surface
before CI. Install once:

```bash
pip3 install pre-commit
pre-commit install
pre-commit run --all-files   # verify the whole tree before first commit
```

The Go hook delegates to `scripts/check-changed-go.sh`, which gofmt-checks
the staged files and vets the packages containing them.

## Troubleshooting

- **Port already in use**: a previous `run-local-dev.sh` or Vite instance
  is still running. Check `lsof -i :8081` (or your platform equivalent)
  and stop the stale process; `docker compose -f docker-compose.dev.yaml ps`
  shows container state.
- **Domain API exits immediately**: `DATABASE_URL` is unset. Start
  Postgres (`docker compose -f docker-compose.dev.yaml up -d postgres`)
  or run through `scripts/run-local-dev.sh`, which exports it.
- **Schema looks stale**: `docker compose -f docker-compose.dev.yaml down -v`
  wipes volumes; the next `up -d` re-applies `scripts/init.sql` on an
  empty volume. Existing volumes are never re-initialized.
- **Portal shows a blank page**: `npm run dev` runs `generate-theme` first;
  if it fails, run `node scripts/generate-theme.js` directly to see the
  error.
- **Tier 3 hostname does not resolve**: you are off the `*.oci.local` DNS
  network. Use the `kubectl port-forward` path above, or connect through
  the workstation setup in
  [Live Demo & Hardware Walkthrough](DEMO_WALKTHROUGH.md).

## Related Documentation

- [Project Overview & Quickstart](../README.md)
- [Developer & Agent Conventions](../AGENTS.md)
- [System Architecture Reference](architecture/system-architecture.md)
- [Platform Simulator Guide](../simulation/README.md)
