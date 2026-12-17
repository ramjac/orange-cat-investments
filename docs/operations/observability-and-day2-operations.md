# Observability & Day-2 Operations Guide

This guide documents OCI's telemetry pipelines, continuous delivery promotion workflow, and Day-2 operational procedures.

---

## 1. Observability Stack Architecture

OCI runs a unified, self-hosted observability stack across the **`monitoring`** and **`logging`** namespaces:

```mermaid
flowchart LR
    PODS["OCI Pods (Go, Vue, COTS)\nOTel SDK + JSON slog"] -->|"OTLP gRPC/HTTP (:4317/:4318)"| ALLOY["Grafana Alloy DaemonSet\n(monitoring)"]
    PODS -->|"/var/log/pods (CRI stdout/stderr)"| PROMTAIL["Promtail DaemonSet\n(logging)"]
    EXPORTERS["Exporters & Native Metrics\n(Postgres, Valkey, RMQ :15692,\nMeili, Forgejo, Nextcloud, ZITADEL,\nkube-state-metrics, kubelet)"] -->|"Scrape"| PROM["Prometheus\n(3d / 2GB TSDB)"]

    ALLOY -->|"remote_write"| PROM
    ALLOY -->|"OTLP gRPC"| TEMPO["Grafana Tempo\n(Distributed Traces)"]
    PROMTAIL -->|"Loki Push"| LOKI["Grafana Loki\n(Pod & Host Logs)"]

    GATUS["Gatus (:80 -> status.oci.local)\n25 HTTP & TCP Probes"] -->|"3 Consecutive Failures"| EBFF["Employee BFF Incident Hub\n(SSE + Pebble Watch)"]
    PROM -->|"Firing Alerts"| AM["Alertmanager (:9093)"]
    AM -->|"SMTP :1025"| MAILPIT["Mailpit (mail.oci.local)"]
    AM -->|"Critical Webhooks"| EBFF

    PROM & TEMPO & LOKI --> GRAFANA["Grafana (grafana.oci.local)\n4 Provisioned Dashboards"]
```

### 1.1 Metrics & OpenTelemetry Business Instrumentation
* **Ingestion:** All Go services export OTLP metrics and traces via [`pkg/telemetry`](../../pkg/telemetry/telemetry.go) to `alloy.monitoring.svc.cluster.local:4317`, which batch-writes metrics to Prometheus (`k8s/monitoring/alloy.yaml`) and traces to Tempo.
* **Custom Business, Security & Upstream Metrics ([`pkg/telemetry/metrics.go`](../../pkg/telemetry/metrics.go)):**
  * Customer & Banking: `oci.customer.onboarding.total`, `oci.customer.bank_linking.total`, `oci.upstream.requests.total` (`service`, `status`).
  * Trading: `oci.trading.order_execution.latency` (ms), `oci.trading.bracket_order_fills.total`.
  * Feline & Care: `oci.feline.behavioral_events.total`, `oci.feline.inference.confidence`, `oci.feline.care_schedule_updates.total`, `oci.feline.emergency_hold_toggles.total`.
  * Operations & Security: `oci.operational.pebble_mtta.duration` (s), `oci.waf.blocked_requests.total` (`rule_id`, `category`, `target`), `oci.authz.policy_evaluations.total` (`policy`, `action`, `decision`), `oci.pki.spiffe_reloads.total`, `oci.pki.spiffe_auth_denials.total`, `oci.audit.records_appended.total`, `oci.audit.chain_valid`, `oci.audit.verified_records`, `oci.feline.zoomie_index`, and `oci.habitat.{temperature_celsius,humidity_percent,light_lux,noise_db}`.
  * *CI Contract Check #8:* Every `Record*` helper in `pkg/telemetry/metrics.go` must have at least one non-test caller.
* **Provisioned Grafana Dashboards (`https://grafana.oci.local`):**
  * Exposed via Gateway API `HTTPRoute/grafana-http-route` on `oci-edge-gateway` with zero-trust `k8s/monitoring/network-policies.yaml` microsegmentation.
  * Auto-provisions 4 ConfigMap JSON dashboards: *OCI Platform RED & Multi-Tier Latency* (`oci-red-multi-tier`), *Zero-Trust Security & WAF* (`oci-zero-trust-security`), *Quantitative Trading, Zoomie Index & Feline Habitat Telemetry* (`oci-quant-zoomie-habitat`), and *Stateful Data Plane* (`oci-stateful-data-plane`).
* **Prometheus Scrape Targets, Alert Rules & Alertmanager ([`k8s/monitoring/prometheus.yaml`](../../k8s/monitoring/prometheus.yaml), [`k8s/monitoring/alertmanager.yaml`](../../k8s/monitoring/alertmanager.yaml)):**
  * Scrapes `oci-core` and `oci-dev` RabbitMQ (`:15692`), ZITADEL (`/debug/metrics`), Forgejo (`/metrics`), Nextcloud (`:9205`), Meilisearch (`:7700`), PgBackRest (`:9854`), PgBouncer (`:9127`), Garage S3 (`:3903`), OpenBao (`:8200/v1/sys/metrics?format=prometheus`), External Secrets Operator (`:8080`), Envoy Gateway control/data plane (`:19001`), Alertmanager (`:9093`), `kube-state-metrics`, and kubelet/cAdvisor.
  * **Resource Contract (CI Check #10):** `requests.memory: 512Mi`, `limits.memory: 2Gi`, `--storage.tsdb.retention.time=3d`, `--storage.tsdb.retention.size=2GB`.
  * **Alertmanager Notification Routing:** Routes all firing alerts over SMTP to `Mailpit` (`mailpit-service.oci-internal.svc.cluster.local:1025` $\rightarrow$ `https://mail.oci.local`), and routes `severity: critical` alerts to both `oncall-critical@oci.local` and authenticated webhooks on `oci-employee-bff` (SSE banner) and `oci-pebble-proxy` (wearable alert + urgent IT ticket).

### 1.2 Distributed Tracing & Centralized Logging
* **Cross-Broker Trace Propagation:** [`pkg/envelope/tracing.go`](../../pkg/envelope/tracing.go) injects W3C `traceparent`/`tracestate` into Watermill `message.Metadata`; [`TraceContextMiddleware`](../../internal/app/worker/tracing_middleware.go) restores parent spans inside `oci-worker`, linking BFF $\rightarrow$ BLL $\rightarrow$ Domain API $\rightarrow$ Outbox $\rightarrow$ RabbitMQ $\rightarrow$ Worker in Grafana Tempo.
* **Centralized Pod Logs (Loki + Promtail):** [`k8s/logging/promtail.yaml`](../../k8s/logging/promtail.yaml) uses `kubernetes_sd_configs` (`role: pod`) with CRI parsing (`- cri: {}`) to ship `/var/log/pods` logs to Loki indexed by `namespace`, `pod`, `container`, and `app` labels.

### 1.3 Gatus Service Status (`status.oci.local`)
* [`k8s/monitoring/gatus.yaml`](../../k8s/monitoring/gatus.yaml) monitors **25 in-cluster endpoints** across `customer-public`, `employee-internal`, `cots-enterprise`, and `platform-infrastructure` (including `mailpit`, `grafana`, `openbao`, `garage`, `pgbouncer`, and `oci-edge-gateway`).
* On 3 consecutive probe failures, Gatus triggers an authenticated webhook to `oci-employee-bff` (`/api/v1/employee/incidents/broadcast`), surfacing real-time alerts in the Employee Portal and Pebble watches.

---

## 2. CI/CD & Gated Promotion Operations

OCI runs a completely self-hosted GitOps pipeline in [`oci-internal`](../../.forgejo/workflows/ci.yaml):

```mermaid
flowchart LR
    DEV["1. Developer Feature Branch\n(Elise Dev -> PR -> Marcus Review)"] -->|"scripts/sync-repo-to-forgejo.sh"| VAL["2. validate-and-test\nSemgrep, govulncheck, golangci-lint,\ngitleaks, verify-ci-contracts.sh,\nOpenAPI, SQL, go vet, go test -race, npm test"]
    VAL -->|"Push to main / planning-next"| BLD["3. deploy-oci-dev\nBuild 16 images -> Trivy gate ->\nSyft SBOM -> Harbor push :sha-<SHA> ->\nCosign sign/attest -> Deploy oci-dev"]
    BLD --> SIM["4. integration-test-gate\nLive 13-persona simulator\nagainst oci-dev"]
    SIM -->|"100% Pass Required"| PROM["5. promote-oci-core\nRetag :prod-stable & Cosign sign ->\nRollout :sha-<SHA> to oci-core &\nexternal-sim -> verify-deployed-images.sh"]
```

### Standard Developer & Release Commands
| Task | Command |
| :--- | :--- |
| **Verify all offline contracts & scanners** | `./scripts/verify-ci-contracts.sh` |
| **Run full monorepo Go race tests** | `go test -v -race ./... && go vet ./...` |
| **Run local 5-tier stack (10 services)** | `./scripts/run-local-dev.sh` |
| **Push local HEAD to Forgejo & trigger CI** | `./scripts/sync-repo-to-forgejo.sh` |
| **Monitor Forgejo Actions run status** | `./scripts/ci-status.sh --wait` |
| **One-command test, sync, wait, verify & sim** | `./scripts/deploy-latest.sh` |
| **Apply Kubernetes manifests (by profile)** | `./scripts/deploy-k8s.sh [--profile all\|dev\|business-only]` |
| **Verify immutable deployed SHA tags** | `./scripts/verify-deployed-images.sh oci-core sha-<COMMIT>` |
| **Prune test node disk bloat & reset `oci-dev` WAL** | `./scripts/prune-test-node.sh [--dry-run\|--reset-dev-wal-stanza]` |

---

## 3. Day-2 Operations & Runbook Index

### 3.1 Secrets & PKI Lifecycle
* **Bootstrap / Reconcile OpenBao & Dynamic DB Roles:** Run `./scripts/init-openbao.sh` (or `--db-only` to refresh Postgres dynamic role configs without overwriting KV-v2 secrets). Unseal keys live in `oci-core/openbao-unseal-keys` (see [`scripts/init-openbao.sh`](../../scripts/init-openbao.sh)).
* **Control Plane & Application CA Rotation:** Follow [Control Plane & Host Certificate Lifecycle Runbook](../runbooks/control-plane-cert-rotation.md) annually for MicroK8s control plane certs; intermediate CA rotation for `cert-manager` is automated hourly by `oci-worker`.

### 3.2 Database Backups, Retention & Migrations
* **Manual / Scheduled Backups:** Run `./scripts/backup-db.sh` or trigger `cronjob/postgres-core-backup-cronjob` (`oci-core`) and `cronjob/postgres-internal-backup-cronjob` (`oci-internal`).
* **Staging Retention Hygiene (`oci-dev`):** `k8s/oci-dev/dev-db-retention-cronjob.yaml` runs daily at `03:30 UTC` retaining baseline seed rows + latest 500 synthetic rows. Run `./scripts/prune-dev-db.sh --dry-run` to preview, or `--namespace oci-dev --keep-rows 500` to prune manually (guarded against `oci-core`).
* **Applying Schema Migrations:** Follow [Database Migrations Protocol](../../scripts/migrations/README.md) (`psql -f scripts/migrations/NNN-<name>.sql` and keep `init.sql` + both Postgres ConfigMaps in sync).

### 3.3 COTS, Simulation, Load Testing & Incident Triage
* **COTS Upgrades & Rollbacks:** Follow [COTS Patching & Lifecycle Runbook](../runbooks/cots-patching-lifecycle.md) and `./scripts/cots-maintenance.sh snapshot`.
* **Regenerate Forgejo Simulation Tokens:** Run `./scripts/provision-forgejo-sim-tokens.sh` if `401` errors occur for `emp-human-elise` or `emp-human-marcus`.
* **Stateful Store Alerts (Valkey, PostgreSQL, Meilisearch):** Follow [Stateful Store Alerts Runbook](../runbooks/stateful-store-alerts.md).
* **Load Testing & Runner Eviction Recovery:** Follow [Cluster Load Testing Runbook](../runbooks/cluster-load-testing.md) (always execute the simulator externally from a workstation using `OCI_INGRESS_IP`).
* **Test Node Disk Maintenance & `DiskPressure` Recovery:** Follow [Test Node Disk Maintenance Runbook](../runbooks/test-node-disk-maintenance.md) and `./scripts/prune-test-node.sh` before running sustained load or chaos tests.
* **Chaos Testing (`oci-dev` only):** Follow [Chaos Engineering Runbook](../runbooks/chaos-engineering.md) and `./scripts/run-chaos-suite.sh`.
* **Monitoring Blind Spots:** Follow [Kubernetes Monitoring Blind Spots Runbook](../runbooks/k8s-monitoring-blind-spots.md).
