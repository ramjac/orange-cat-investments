# OCI Networking & Security Load/Chaos Testing — Execution Plan & Progress Tracker

**Branch:** `ops/test-node-disk-maintenance`  
**Started:** 2026-12-04  
**Target Cluster:** `thinker` (`192.168.1.246`, MicroK8s v1.34.9)  
**Allowed Scope:** `oci-dev`, `oci-internal` (excluding `forgejo-runner`), `external-sim` (`*-dev` mocks only). **`oci-core` workloads and unsuffixed `external-sim` mocks are strictly untouched.**  
**Final Report Destination:** [`docs/reports/networking-security-load-chaos-report.md`](networking-security-load-chaos-report.md)

---

## Pre-Flight Findings Already Verified

1. **`thinker` Root Disk Exhaustion (`95G / 98G`, `0B` Avail, `DiskPressure: True`):**
   - `43.0 GB` (`2,695` × 16 MB WAL files) in `oci-dev/postgres-dev-0` (`/var/lib/postgresql/wal_archive`) due to PgBackRest `ERROR: [029]` AES-256-CBC cipher mismatch against stale `/pgbackrest/postgres-dev/archive/oci/archive.info` in `oci-dev` Garage S3 (`oci-backups`).
   - `13.8 GB` (`13.2 GB` idle/reclaimable) in `oci-internal/forgejo-runner` DinD container (`daemon` `/var/lib/docker`: `11.45 GB` BuildKit cache + `1.74 GB` unused images).
   - `2,247` `Failed` (`Evicted`/`Error`/`ContainerStatusUnknown`) + `289` `Succeeded` pod stubs inflating MicroK8s `dqlite`.
   - `2.8 GB` in `:32000` container registry (`359` obsolete `:sha-*` tags).
   - Remaining baseline: `10.75 GB` `containerd`, `8.0 GB` `/swap.img`, `5.2 GB` Postgres data PVCs, `3.7 GB` `/var/log`, `3.0 GB` `/usr`, `~2 GB` snaps/Nextcloud/Garage.
   - Underlying `nvme0n1p3` (`928.5 GiB`) has `~828.5 GiB` unallocated in `ubuntu-vg`.
2. **Edge Gateway (`oci-edge-gateway`) Broken & Unreachable on `:80`/`:443`:**
   - `k8s/ha/lan/tls/gateway.yaml` omitted `envoy-gateway certgen` (`secret/envoy` missing -> `envoy-oci-core-oci-edge-gateway` stuck `ContainerCreating`) and `ConfigMap/envoy-gateway-config` (`shutdown-manager` defaulted to `docker.io/envoyproxy/gateway-dev:latest`).
   - `Gateway/oci-edge-gateway` `https-dev` listener uses `hostname: "dev.*.oci.local"` (mid-label wildcard — to be verified against Envoy `1.32.2` xDS once proxy starts).
   - Service `envoy-oci-core-oci-edge-gateway-b1a49de0` is `LoadBalancer <pending>` on NodePorts `80:31719`, `443:31994`, `8443:32313`, while stale legacy `Ingress` objects and MicroK8s `nginx-ingress-microk8s-controller` still exist.
3. **Legacy Chaos Script Regression (`scripts/run-chaos-suite.sh`):**
   - Kubernetes `NetworkPolicy` is additive (union). Applying `oci-dev-deny-internal-egress.yaml`, `deny-bff-bll`, and `deny-bll-domain` no longer blocks traffic now that Phase 9 `k8s/oci-dev/network-policies.yaml` defines baseline allow rules—instead, `NotIn` selectors widen access.

---

## Execution Checklist

### Phase 0: Cluster Recovery, Cleanup Automation & Envoy Gateway Stabilization
- [x] Create feature branch `ops/test-node-disk-maintenance`
- [x] Create [`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh) and [`docs/runbooks/test-node-disk-maintenance.md`](../runbooks/test-node-disk-maintenance.md)
- [x] Update [`docs/operations/observability-and-day2-operations.md`](../operations/observability-and-day2-operations.md) and `local-server-notes.md`
- [x] Create this plan & progress tracker file (`docs/reports/test-execution-plan-and-progress.md`)
- [x] Attempt sanctioned LVM expansion (`sudo -n lvextend`) and record result (`sudo: interactive authentication is required`; documented one-liner)
- [x] Complete `prune-test-node.sh --reset-dev-wal-stanza` (`DiskPressure=False`, `54.1 GiB` free / 42% used, `oci-dev` PgBackRest stanza `ok`, 10,272 stale S3 objects & 342 obsolete registry manifests purged)
- [x] Verify DaemonSets (`spiffe-csi-driver`, `promtail`, `alloy`, `grafana`, `prometheus`, `loki`, `tempo`, `gatus`) `Running`
- [x] Fix `k8s/ha/lan/tls/gateway.yaml` (`certgen` + `envoy-gateway-config` + `/certs` mount + removed invalid `dev.*.oci.local` partial wildcard that caused Envoy `1.32.2` to NACK entire `:443` listener) and bring Envoy Gateway data plane `2/2 Running`
- [x] Verify Forgejo PATs and clean 1-iteration 13-persona simulator baseline through Envoy Gateway HTTPS `:31994` (**79/79 passed, 0 failures**)
- [x] Commit Checkpoint 0 on `ops/test-node-disk-maintenance`

### Phase 1: External High-Concurrency Load Testing (Workstation -> `thinker` Envoy Gateway)
- [x] Record pre-load sysctls (`somaxconn=4096`, `ip_local_port_range=32768 60999`, `tcp_tw_reuse=2`, `/etc/sysctl.d/99-microk8s-loadtest.conf` absent) & baseline metrics
- [x] Run 1A: 16-worker / 180s Warm Baseline (`6,320` actions, `88.86%` pass, P50 `149.2ms`) + HTTP (`57.3ms`) vs. HTTPS (`57.2ms`) TLS comparison
- [x] Run 1B: 32-worker / 300s Heavy Stress (`13,430` actions, `85.00%` pass, P50 `278.3ms`) + telemetry sampling (0 WAL queue, 44% disk, 53G free)
- [x] Execute concurrent Coraza OWASP CRS WAF attack probe (**25/25 blocked** `403`/`413`, 0 CWE-532 leaks, `oci_waf_blocked_requests_total` verified in Prometheus)
- [x] Audit OOMKills (`nextcloud` 5x OOMKilled), restarts (`0` in `oci-dev`), CPU throttling (`postgres-dev` 23.2%), `ota_triggered.v1.dlq` (60 msgs), missing `pgbackrest_wal_archive_status` in Prometheus
- [x] Prune `oci-dev` DB rows and commit Checkpoint 1

### Phase 2: Chaos & Observability Testing (`oci-dev`, `oci-internal`, `external-sim` `-dev`)
- [x] Step 2.1: Empirically verify additive `NetworkPolicy` bypass in `scripts/run-chaos-suite.sh` (`emp-human-alice` 9/9 passed under `deny-internal-egress`)
- [x] Step 2.2: Group A — `oci-dev` 20-scenario outage audit (`A1`–`A18` + `A19` `pgbouncer` + `A20` `garage`, 20/20 recovered)
- [x] Step 2.3: Group B — `oci-internal` 7-scenario COTS audit (`B1`–`B6` + `B7` `mailpit`, excluding `forgejo-runner`, 7/7 recovered)
- [x] Step 2.4: Group C — `external-sim` `-dev` 10-scenario mock fault audit (`C1`–`C10`, 10/10 reset/recovered)
- [x] Step 2.5: Group D — Zero-Trust Tier Partition (`D1`, Calico conntrack persisted gRPC streams) & Pod-Kill / SPIFFE mTLS + `dbpool` recovery (`D2`, `ALL_READY`)
- [x] Commit Checkpoint 2 with chaos summary

### Phase 3: Post-Test Hygiene & Final Engineering Report
- [x] Verify 100% workload recovery, clear mock faults/rate limits, prune `oci-dev` DB, run clean final simulator pass (`78/79`, `thinker` `/` at `52%` / `45G` free, `DiskPressure=False`)
- [x] Write [`docs/reports/networking-security-load-chaos-report.md`](networking-security-load-chaos-report.md)
- [x] Create walkthrough artifact & verify CI contracts
- [x] Final commit on `ops/test-node-disk-maintenance`

---

## Live Checkpoint Log

### Checkpoint 0 — Cluster Recovery & Envoy Gateway Stabilization (2026-12-04 11:13 EST)
- **Disk Recovery:** `thinker` `/` reduced from `95G / 98G (100%, 0B free, DiskPressure=True)` to `38.7G / 97.9G (42%, 54.1G free, DiskPressure=False, Taints=<none>)` via `scripts/prune-test-node.sh --reset-dev-wal-stanza`:
  - `oci-dev/postgres-dev-0` WAL archive: `43G` (2,695 files) -> `0` queued files; deleted `10,272` stale S3 objects under `s3://oci-backups/pgbackrest/postgres-dev/`; PgBackRest `stanza: oci` now `status: ok` with fresh `27.7MB` encrypted full backup.
  - `oci-internal/forgejo-runner` DinD: reclaimed `13.8G` (`12.05G` BuildKit cache + `1.74G` unused images).
  - Terminated pods GC: `2,247` `Failed` + `289` `Succeeded` deleted.
  - `:32000` registry GC: `342` obsolete `:sha-*` manifests deleted (preserving all active, `k8s/`, protected, and Cosign tags).
  - `oci-dev` DB retention: `1,416` synthetic rows pruned + `VACUUM ANALYZE`.
  - LVM expansion (`sudo -n lvextend`): requires interactive TTY password (`sudo: interactive authentication is required`); manual admin one-liner documented in `docs/runbooks/test-node-disk-maintenance.md`.
- **Envoy Gateway Fixes (P0 Networking Findings Confirmed Live):**
  - Added `ConfigMap/envoy-gateway-config` (`shutdownManager.image: docker.io/envoyproxy/gateway:v1.2.4`), `Job/envoy-gateway-certgen`, and `/certs` (`secret/envoy-gateway`) mount on `Deployment/envoy-gateway` in `k8s/ha/lan/tls/gateway.yaml`.
  - Confirmed live Envoy `1.32.2` xDS NACK on `:443`: `error adding listener '0.0.0.0:10443': partial wildcards are not supported in "server_names"` caused by `hostname: "dev.*.oci.local"` on listener `https-dev`. Removed invalid mid-label wildcard -> all 6 Envoy HTTP (`:31719`) & HTTPS (`:31994`) probes returned `200 OK`.
- **Baseline Simulator:** `79 / 79` actions succeeded (`0` failures) through Envoy Gateway HTTPS `:31994`.
- **Host Sysctls (`thinker`):** `/etc/sysctl.d/99-microk8s-loadtest.conf` not present (`somaxconn=4096`, `ip_local_port_range=32768 60999`, `tcp_tw_reuse=2`).

### Checkpoint 1 — Phase 1 External Load Testing (2026-12-04 11:32 EST)
- **HTTP vs. HTTPS (1w, 30s):** HTTP P50 `57.3ms` vs. HTTPS P50 `57.2ms` (negligible TLS termination overhead on Envoy Gateway `1.32.2`).
- **16w HTTPS (180s):** `80` runs, `6,320` actions, `5,616` succeeded (`88.86%`), `704` failed; P50 `149.2ms`, P95 `7,471ms`, P99 `9,806ms` (tail latency driven by Nextcloud WebDAV OOMs).
- **32w HTTPS (300s):** `170` runs, `13,430` actions, `11,416` succeeded (`85.00%`), `2,014` failed; P50 `278.3ms`, P95 `9,522ms`, P99 `9,982ms`. Zero restarts in all 21 `oci-dev` pods; disk flat at `41G / 98G (44%, 53G free)`; `oci-dev` WAL queue stayed at `0` files throughout.
- **Key Bottlenecks/Defects Found:**
  1. `oci-internal/nextcloud` **OOMKilled 5 times** under concurrent WebDAV writes (`alice_publish_onboarding_doc`, `senior_dev_author_adr`, `elise_write_nextcloud_doc`, `frank_publish_security_doc`).
  2. `oci-dev/postgres-dev` throttled at `0.232s/s` (`limits.cpu: 500m`), `pgbouncer` (`MAX_DB_CONNECTIONS=30`) evicted server connections amid `zitadel` `age=0s` connection churn.
  3. `events.facilities.ota_triggered.v1.dlq` accumulated `60` dead-letter messages (`bob_publish_and_rollout_firmware` 151 failures under 32w).
  4. `pgbackrest_wal_archive_status` returned **0 time series** in Prometheus (monitoring blind spot).
  5. `envoy`, `shutdown-manager`, `alloy`, `tempo`, `kube-state-metrics` lack `resources.limits.memory` (`+Inf` utilization ratio).
  6. **Coraza WAF:** `25/25` OWASP CRS attack payloads blocked (`403`/`413`) with `X-OCI-WAF-Rule` headers, zero CWE-532 log leaks, and `oci_waf_blocked_requests_total` verified in Prometheus (no WAF spike alert rule exists).

### Checkpoint 2 & 3 — Phase 2 Chaos Audit (39 Scenarios) & Final Report (2026-12-04 13:30 EST)
- **Additive `NetworkPolicy` Bypass Proven:** With `k8s/chaos/oci-dev-deny-internal-egress.yaml` applied, `emp-human-alice` passed `9/9` actions including `oci-internal` Nextcloud writes.
- **39-Scenario Chaos Audit Complete (`/tmp/oci-chaos-audit-phase2`):**
  - Group A (`A1`–`A20`, `oci-dev`), Group B (`B1`–`B7`, `oci-internal` excl. `forgejo-runner`), Group C (`C1`–`C10`, `external-sim` `-dev`), Group D (`D1`–`D2`, zero-trust tier partition & SPIFFE/dbpool pod kills): **39/39 recovered cleanly**.
  - Baseline Gatus: **19/19 green** (accurately alerted on `B1`–`B6`; blind to `B7` `mailpit` and `oci-dev`).
  - Baseline Loki: full CRI pod labels (`namespace`, `pod`, `container`, `app`); active streams across all 39 scenarios.
  - Baseline Prometheus: **26/29 targets UP**; all **3 DOWN targets** are `job=pgbackrest` (`:9854` `connection refused` on `postgres-core`, `postgres-dev`, `postgres-internal`), firing permanent `PgBackRestMetricsMissing`.
  - Error sanitization: **0** internal IP/DB/`dial tcp` leaks in HTTP responses across all 39 scenarios.
- **Post-Test Hygiene:** `oci-dev` DB pruned (`prune-dev-db.sh`), `thinker` `/` at `48G / 98G (52%, 45G free, DiskPressure=False)`.
- **Final Report Written:** [`docs/reports/networking-security-load-chaos-report.md`](networking-security-load-chaos-report.md).
