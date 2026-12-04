# OCI Networking, Security, Load & Chaos Engineering Audit Report (`thinker` Cluster)

**Audit Date:** 2026-12-04  
**Cluster Under Test:** `thinker` (`192.168.1.246`, MicroK8s `v1.34.9`, 16 vCPU, 32 GiB RAM, 931.5 GiB NVMe / 98 GiB root LV)  
**Branch:** `ops/test-node-disk-maintenance` (based on `main` @ `dec9302`)  
**Execution Host:** External developer workstation $\rightarrow$ `thinker` Envoy Gateway (`192.168.1.246:31994` HTTPS / `:31719` HTTP)  
**Allowed Scope & Safety Verification:** All load tests and chaos mutations were strictly isolated to `oci-dev`, `oci-internal` (excluding `forgejo-runner`), and `external-sim` (`*-dev` mocks). **Zero** chaos mutations or load traffic targeted `oci-core` workloads or unsuffixed `external-sim` mocks.

---

## 1. Executive Summary & Health Scorecard

Following OCI's major networking, zero-trust security, and data-lifecycle upgrades (Phases 8–11: **Envoy Gateway API + TLS**, **Zero-Trust `NetworkPolicy` microsegmentation**, **SPIFFE CSI ephemeral mTLS**, **OpenBao dynamic DB credentials**, **Coraza OWASP CRS WAF**, **embedded OPA/Rego policy engine**, **Kyverno admission control**, **PgBouncer transaction pooling**, **Garage S3 + PgBackRest PITR**, and **Mailpit SMTP**), we executed:
1. **Pre-Flight Disk & Edge Networking Diagnostics** on `thinker`, leading to creation and execution of [`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh) and [`docs/runbooks/test-node-disk-maintenance.md`](../runbooks/test-node-disk-maintenance.md).
2. **External High-Concurrency Load Testing** (`1w HTTP` vs. `1w HTTPS`, `16w HTTPS / 180s` = `6,320` actions, `32w HTTPS / 300s` = `13,430` actions) + a concurrent **25-request Coraza OWASP CRS WAF probe**.
3. **39-Scenario Chaos & Observability Audit** across `oci-dev` (20 workloads), `oci-internal` (7 COTS/Mailpit/DB workloads), `external-sim` `-dev` mocks (10 scenarios), and Zero-Trust Networking / SPIFFE + `dbpool` resilience (2 scenarios), plus empirical verification of the legacy [`scripts/run-chaos-suite.sh`](../../scripts/run-chaos-suite.sh) `NetworkPolicy` defect.

### Scorecard

| Pillar | Verdict | Headline Evidence |
| :--- | :---: | :--- |
| **Edge Gateway & TLS (`Phase 9`)** | **P0 DEFECTS FOUND (FIXED ON BRANCH)** | `k8s/ha/lan/tls/gateway.yaml` omitted `certgen` (`secret/envoy` missing), `envoy-gateway-config` (`shutdown-manager` defaulted to `gateway-dev:latest`), and `/certs` mount on `envoy-gateway`. Once booted, Envoy `1.32.2` **NACKed the entire `:443` listener** due to invalid mid-label wildcard `hostname: "dev.*.oci.local"`. After fixing on branch, HTTPS TLS overhead was negligible (`57.2ms` vs `57.3ms` HTTP P50). |
| **Zero-Trust Security Controls** | **STRONG (2 CHAOS/CONNTRACK GAPS)** | Coraza WAF blocked **25/25** OWASP CRS probes (`403`/`413`) with **0** CWE-532 log leaks and live Prometheus telemetry; OPA/Rego enforced denials (`emp-human-rick`); SPIFFE mTLS & `dbpool` recovered cleanly from pod kills (`D2`); **0** internal IP/DB leaks in HTTP responses across all 39 chaos scenarios. However, `scripts/run-chaos-suite.sh` `NetworkPolicy` scenarios are broken by Kubernetes' additive union, and Calico conntrack preserves established gRPC HTTP/2 streams across live `NetworkPolicy` patches (`D1`). |
| **High-Concurrency Performance** | **DEGRADED AT COTS & DB TIERS** | All 21 custom Go/infra pods in `oci-dev` had **0 restarts / 0 OOMKills** across `19,750+` load-test actions. However, **`oci-internal/nextcloud` OOMKilled 5×** under 16w/32w WebDAV load (driving ~400+ HTTP `500`s and `7.5s–9.9s` P95/P99 tail latency), `postgres-dev` hit **23.2% CPU CFS throttling** (`limits.cpu: 500m`), `pgbouncer` evicted server connections amid `zitadel` `age=0s` churn, and `events.facilities.ota_triggered.v1.dlq` accumulated **60** messages. |
| **Monitoring & Alerting** | **MAJOR PROGRESS + 5 NEW BLIND SPOTS** | **19/19** Gatus probes green at baseline (vs. 8/18 in Nov 2026); Loki CRI pod logs working across **39/39** scenarios; Prometheus fired availability/error/upstream alerts across `A1`–`D2`. **New gaps:** all 3 `pgbackrest:9854` targets permanently `DOWN` (`connection refused`); no Prometheus scrape/alerts for Envoy Gateway (`:19001`), PgBouncer, Garage S3 (`:3903`), OpenBao/ExternalSecrets, or Coraza WAF attack spikes; `oci-dev` & `mailpit` lack Gatus probes; `envoy`/`alloy`/`tempo`/`kube-state-metrics` lack memory limits (`+Inf`). |
| **Node Disk & Day-2 Operations** | **P0 INCIDENT RESOLVED & AUTOMATED** | `thinker` `/` hit **100% (`95G / 98G`, `0B` free, `DiskPressure: True`, 981 evictions)** due to `43 GB` of stuck `oci-dev` WAL files (PgBackRest `ERROR [029]` cipher mismatch) + `13.8 GB` `forgejo-runner` DinD cache + `2,536` terminated pod stubs. [`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh) reclaimed **56.3 GiB** (`42%` used, `54.1 GiB` free), restored `oci-dev` PgBackRest (`0` queued WALs under 32w load), and dropped post-chaos disk to `52%` (`45 GiB` free). |

---

## 2. Pre-Flight Investigation: `thinker` Disk Exhaustion & Recovery

### 2.1 Root-Cause Breakdown (`95G / 98G`, 100% Full)

| Consumer | Size | Reclaimable | Root Cause |
| :--- | ---: | ---: | :--- |
| `oci-dev-postgres-dev-wal-pvc` (`/var/lib/postgresql/wal_archive`) | **43.0 GB** | **43.0 GB** | `2,695` × 16 MB WAL segments stuck behind PgBackRest `ERROR: [029]: unable to load info file '/pgbackrest/postgres-dev/archive/oci/archive.info' ... FormatError` (AES-256-CBC cipher key rotation mismatch against stale S3 objects in `oci-dev` Garage `oci-backups`). |
| `oci-internal/forgejo-runner` (`daemon` `/var/lib/docker`) | **13.8 GB** | **13.2 GB** | `11.45 GB` idle BuildKit cache (`197` entries) + `1.74 GB` unused build images (`34` images, `0` active). |
| MicroK8s `containerd` (`overlayfs` snapshots + blobs) | **10.75 GB** | — | `9.31 GiB` unpacked snapshots + `1.44 GiB` content blobs across 151 image refs. |
| `/swap.img` | **8.0 GB** | — | Default Ubuntu swapfile on `/`. |
| PostgreSQL data PVCs (`internal` / `core` / `dev`) | **5.2 GB** | — | `2.4 GB` + `1.5 GB` + `1.3 GB`. |
| `/var/log` (`journal` `3.1G` + `syslog*`/`kern.log*` `0.6G`) | **3.7 GB** | **~3.0 GB** | Requires interactive `sudo journalctl --vacuum-size=500M`. |
| `/usr` OS packages | **3.0 GB** | — | Base Ubuntu 26.04.1 LTS packages. |
| `container-registry` (`:32000` `registry-claim`) | **2.8 GB** | **~2.0 GB** | `342` obsolete unreferenced `:sha-*` manifests across 16 OCI repos. |
| Snaps (`952M`), Nextcloud (`683M`), Garage (`485M`), `dqlite` (`2,536` dead pods) | **~4.4 GB** | **~1.5 GB** | `2,247` `Failed` + `289` `Succeeded` pods + 5 disabled snap revisions. |

### 2.2 Cascade Impact & Remediation Executed
- Because `cert-manager-csi-driver-spiffe-driver`, `promtail`, `alloy`, and `grafana` lack `priorityClassName: system-node-critical`, kubelet's `DiskPressure` eviction storm evicted them—blocking every SPIFFE mTLS pod in `oci-core` and `oci-dev` (`spiffe.csi.cert-manager.io not found`) and blinding monitoring.
- Executing [`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh) `--reset-dev-wal-stanza` (zero host `sudo` required) deleted `2,695` staged WALs (`43 GB`), `10,272` stale S3 objects in `oci-dev` Garage, `13.8 GB` of `forgejo-runner` DinD cache, `2,536` terminated pod stubs, `342` obsolete `:32000` registry manifests (preserving all active, `k8s/`, protected, and Cosign `.sig`/`.att`/`.sbom` tags), and `1,416` `oci-dev` DB rows—reducing `/` from **`100%` (`0B` free) to `42%` (`54.1 GiB` free)** and clearing `DiskPressure=False`.
- **LVM Expansion Note:** `nvme0n1p3` (`928.5 GiB`) has `~828.5 GiB` unallocated in `ubuntu-vg`, but `ssh ramjac@thinker "sudo -n lvextend ..."` returned `sudo: interactive authentication is required`. Run interactively when convenient:
  ```bash
  ssh -t ramjac@thinker "sudo lvextend -L +200G -r /dev/mapper/ubuntu--vg-ubuntu--lv"
  ```

---

## 3. Networking & Gateway API Findings

1. **[P0] Broken Envoy Gateway Bootstrap in [`k8s/ha/lan/tls/gateway.yaml`](../../k8s/ha/lan/tls/gateway.yaml):**
   - `envoy-oci-core-oci-edge-gateway` had been `0/2 ContainerCreating` for 5+ days because `gateway.yaml` omitted: (a) `Job/envoy-gateway-certgen` (creating `secret/envoy` and `secret/envoy-gateway`), (b) `/certs` volume mount on `Deployment/envoy-gateway` (without which xDS `:18000` refuses connections), and (c) `ConfigMap/envoy-gateway-config` (without which `shutdown-manager` defaulted to `docker.io/envoyproxy/gateway-dev:latest`). *Fixed on branch `ops/test-node-disk-maintenance`.*
2. **[P0] Invalid Mid-Label Wildcard `dev.*.oci.local` NACKed Entire `:443` HTTPS Listener:**
   - Once Envoy `1.32.2` synced xDS, it rejected `0.0.0.0:10443` with:
     `error adding listener '0.0.0.0:10443': partial wildcards are not supported in "server_names"`.
   - Because all HTTPS listeners share port `443`, `hostname: "dev.*.oci.local"` on `https-dev` broke HTTPS for **every** OCI domain (`oci-core`, `oci-dev`, `oci-internal`, `external-sim`). Removing `hostname: "dev.*.oci.local"` (making `https-dev` the default `:443` fallback chain while `oci.local`, `*.oci.local`, and `*.sim.oci.local` retain explicit SNI matching) immediately restored `200 OK` across all HTTPS routes. *Fixed on branch `ops/test-node-disk-maintenance`.*
3. **[P1] Edge Port `80`/`443` Split-Brain & Legacy `Ingress` Drift:**
   - MicroK8s `nginx-ingress-microk8s-controller` still holds host ports `:80`/`:443` serving 9 stale legacy `Ingress` objects (23–51 days old, missing Phase 11 routes like `dev.mail.oci.local` and `dev.s3.oci.local`), while `service/envoy-oci-core-oci-edge-gateway-b1a49de0` is `LoadBalancer <pending>` on NodePorts `80:31719` and `443:31994`.
   - [`scripts/run-load-test.sh`](../../scripts/run-load-test.sh) still hardcodes `http://...:80` and NGINX Ingress labels.
4. **[P1] Additive `NetworkPolicy` Bypass in [`scripts/run-chaos-suite.sh`](../../scripts/run-chaos-suite.sh):**
   - Empirically verified: applying [`k8s/chaos/oci-dev-deny-internal-egress.yaml`](../../k8s/chaos/oci-dev-deny-internal-egress.yaml) in `oci-dev` left `emp-human-alice` passing **9 / 9 actions** (including Nextcloud WebDAV in `oci-internal`) because Kubernetes `NetworkPolicy` is an additive whitelist union with `bll-services-network-policy`, and `NotIn` selectors inadvertently **widen** pod access.
5. **[P2] Persistent gRPC HTTP/2 Streams Survive Live `NetworkPolicy` Patches (`D1`):**
   - Patching `domain-apis-network-policy` in `oci-dev` to `ingress: []` did not drop already-established BLL $\rightarrow$ Domain API TCP connections under Calico conntrack (`78/79` actions continued over existing HTTP/2 channels). True runtime isolation of compromised pods requires pod restart/eviction or explicit conntrack flush in addition to `NetworkPolicy` updates.
6. **[P2] Envoy Returns `HTTP 500` (Not `503`) When Backends Have 0 Endpoints:**
   - Across `A1`, `A2`, `A3`, `A6`, `A18`, `A20`, and `B7`, Envoy Gateway returned `HTTP 500` (`no_healthy_upstream` / `UH`) instead of `503 Service Unavailable`.

---

## 4. Load Testing Results & Performance Analysis

All load runs were executed externally from the workstation (`OCI_INGRESS_IP=192.168.1.246`) against `oci-dev`, `oci-internal` (`forgejo`, `mailpit`), and `external-sim` (`*-dev`) through Envoy Gateway. Host kernel sysctls on `thinker` were at Ubuntu defaults (`/etc/sysctl.d/99-microk8s-loadtest.conf` absent: `somaxconn=4096`, `ip_local_port_range=32768 60999`).

### 4.1 Throughput, Success Rate & Latency Percentiles

| Load Profile | Runs | Total Actions | Success Rate | P50 | Avg | P90 | P95 | P99 |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| **1w HTTP (`:31719`, 30s)** | 7 | 553 | 98.73% *(546/553)* | **57.3ms** | 60.1ms | 65.7ms | 65.7ms | 65.7ms |
| **1w HTTPS (`:31994`, 30s)** | 7 | 553 | 98.73% *(546/553)* | **57.2ms** | 57.6ms | 61.7ms | 61.7ms | 61.7ms |
| **16w HTTPS (`:31994`, 180s)** | 80 | 6,320 | 88.86% *(5,616/6,320)* | **149.2ms** | 2,298.6ms | 6,965.5ms | 7,471.0ms | 9,806.3ms |
| **32w HTTPS (`:31994`, 300s)** | 170 | 13,430 | 85.00% *(11,416/13,430)* | **278.3ms** | 1,300.1ms | 6,352.5ms | 9,522.3ms | 9,982.1ms |

#### Per-Domain Latency Breakdown (`32w HTTPS / 300s`)

| Domain Tier | Samples | P50 (ms) | Avg (ms) | P95 (ms) | P99 (ms) | Notes |
| :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| **Customer BFF (Passive Retail Invest)** | 170 | 119.2 | 322.5 | 875.4 | 1,061.5 | Smooth scaling under TLS + WAF + SPIFFE mTLS |
| **Ops API & Wearables** | 22 | 53.6 | 1,449.6 | 3,999.9 | 9,623.8 | Occasional tail spikes under DB CPU throttling |
| **Forgejo COTS (Dev)** | 687 | 191.0 | 627.8 | 962.2 | 9,075.2 | Stable P50/P95; tail spikes during Git write contention |
| **Facilities API (IoT & Devices)** | 159 | 297.2 | 1,022.7 | 6,042.1 | 8,357.1 | `bob_publish_and_rollout_firmware` failed 151×; 60 OTA DLQ msgs |
| **Employee BFF (HR & Sagas / Nextcloud)** | 15 | 7,337.1 | 6,858.1 | 9,914.8 | 9,914.8 | **Severely degraded by `nextcloud` 5× OOMKills** |

### 4.2 Security & Infrastructure Behavior Under Load
- **Envoy Gateway TLS Overhead:** Negligible (`57.2ms` HTTPS vs `57.3ms` HTTP P50); zero Envoy restarts or connection drops across `18,464+` HTTPS requests; TCP sockets on `thinker` stayed bounded (`~75` `ESTAB`, `~415` `TIME_WAIT`).
- **Coraza OWASP CRS WAF (`25 / 25` Blocked Under 32w Load):**
  - 5/5 SQLi `UNION SELECT` $\rightarrow$ `HTTP/2 403` (`x-oci-waf-rule: 942110`)
  - 5/5 SQLi tautology $\rightarrow$ `HTTP/2 403` (`x-oci-waf-rule: 942100`)
  - 5/5 XSS `<script>` $\rightarrow$ `HTTP/2 403` (`x-oci-waf-rule: 941100`)
  - 4/4 LFI `../../etc/passwd` $\rightarrow$ `HTTP/2 403` (`x-oci-waf-rule: 930100`)
  - 4/4 RCE `; cat /etc/passwd` $\rightarrow$ `HTTP/2 403` (`x-oci-waf-rule: 932100`)
  - 2/2 Oversized >1 MiB body $\rightarrow$ `HTTP/2 413` (`x-oci-waf-rule: 920420`)
  - **CWE-532 Verified:** Zero raw exploit strings logged in BFF logs; `oci_waf_blocked_requests_total` incremented accurately in Prometheus.
- **OPA/Rego Policy Engine & Single-IP Rate Limiter:** Zero `429` false positives under 32w load; OPA correctly denied unauthorized `emp-human-rick` `toggle_medical_hold` mutations without measurable CPU pressure.
- **Zero Go Service Restarts or OOMKills:** All 21 pods in `oci-dev` (BFFs, BLLs, 4 Domain APIs, `oci-worker-dev`, `pgbouncer`, `postgres-dev`, `garage`, `valkey`, `rabbitmq`, `zitadel`) had **0 restarts** and **0 OOMKills**, and `oci-dev/postgres-dev-0` WAL queue stayed at **`0` files** (`44%` disk flat) throughout the 300s 32-worker stress test.
- **Bottlenecks Identified:**
  1. **`oci-internal/nextcloud` OOMKilled 5×:** Apache/PHP worker processes exceeded container memory limits under concurrent WebDAV writes (`alice_publish_onboarding_doc`, `senior_dev_author_adr`, `elise_write_nextcloud_doc`, `frank_publish_security_doc`), causing ~400+ HTTP `500`s and `7–9.9s` tail latencies.
  2. **`oci-dev/postgres-dev` CPU CFS Throttling (`0.232s/s`):** `limits.cpu: 500m` throttled PostgreSQL 23.2% of wall time under 32w load.
  3. **`pgbouncer` Server Connection Evictions:** `MAX_DB_CONNECTIONS=30` evicted `core-invest` dynamic OpenBao role connections (`closing because: evicted (age=20s)`) while `zitadel` opened/closed `age=0s` `oci_admin` connections rapidly.
  4. **Async OTA DLQ Backlog:** `events.facilities.ota_triggered.v1.dlq` accumulated **60** messages and `bob_publish_and_rollout_firmware` failed `151×` under 32w concurrency.
  5. **Unbounded Container Memory (`+Inf`):** `envoy`, `shutdown-manager`, `alloy`, `tempo`, and `kube-state-metrics` have no `resources.limits.memory`.

---

## 5. 39-Scenario Chaos & Observability Audit Matrix

*Baseline before chaos: **19/19** Gatus probes green, Loki labels `['app', 'container', 'filename', 'job', 'namespace', 'pod', 'stream']`, Prometheus **26/29** targets UP (**3 DOWN**: all three `pgbackrest:9854` endpoints).*

### Group A: `oci-dev` Workloads (20 Scenarios — `A1`–`A20`)

| ID | Target (`oci-dev`) | Sim (Pass/Total) | Extra Probe | Caller Errs | Loki Streams | New Prometheus Alerts | Gatus | Recovery |
| :-: | :--- | :--- | :--- | :-: | :-: | :--- | :--- | :--- |
| A1 | `deploy/oci-customer-portal-dev` | 78/79 (fail 1) | `dev.customer.oci.local/` $\rightarrow$ **500** | 6 | 8 | `DeploymentZeroAvailableReplicas(pending)` | None | READY |
| A2 | `deploy/oci-employee-portal-dev` | 78/79 (fail 1) | `dev.employee.oci.local/` $\rightarrow$ **500** | 17 | 7 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A3 | `deploy/oci-marketing` | 78/79 (fail 1) | `dev.oci.local/` $\rightarrow$ **500** | 4 | 7 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A4 | `deploy/oci-customer-bff-dev` | 58/79 (**fail 21**) | — | 29 | 7 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A5 | `deploy/oci-employee-bff-dev` | 26/79 (**fail 53**) | — | 18 | 7 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A6 | `deploy/oci-pebble-proxy-dev` | 78/79 (fail 1) | `dev.pebble-proxy.oci.local/healthz` $\rightarrow$ **500** | 25 | 8 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A7 | `deploy/customer-bll` | 63/79 (**fail 16**) | — | 96 | 5 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A8 | `deploy/internal-bll` | 31/79 (**fail 48**) | — | 124 | 7 | `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A9 | `deploy/workforce-api` | 60/79 (**fail 19**) | — | 46 | 7 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(firing)` | None | READY |
| A10 | `deploy/facilities-api` | 68/79 (**fail 11**) | — | 32 | 7 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(firing)` | None | READY |
| A11 | `deploy/core-invest-api` | 65/79 (**fail 14**) | — | 100 | 8 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(firing)` | None | READY |
| A12 | `deploy/ops-api` | 64/79 (**fail 15**) | — | 41 | 8 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(pending)` | None | READY |
| A13 | `deploy/oci-worker-dev` | 76/79 (fail 3) | — | 4 | 7 | `DeploymentZeroAvailableReplicas(firing)`, `RabbitMQStagnantConsumers(pending)` ×4 | None | READY |
| A14 | `sts/postgres-dev` | 33/79 (**fail 46**) | — | 42 | 6 | `StatefulSetReplicasUnavailable(pending)`, `ScrapeTargetDown(firing)` | None | READY |
| A15 | `deploy/valkey` | 34/79 (**fail 45**) | — | 59 | 5 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(firing)` | None | READY |
| A16 | `deploy/rabbitmq` | 77/79 (fail 2) | — | 94 | 4 | `DeploymentZeroAvailableReplicas(firing)`, `ScrapeTargetDown(pending)` | None | READY |
| A17 | `deploy/meilisearch` | 76/79 (fail 3) | — | 4 | 6 | `MeilisearchDown(pending)`, `DeploymentZeroAvailableReplicas(firing)` | None | READY |
| A18 | `deploy/zitadel` | 78/79 (fail 1) | `dev.auth.oci.local/debug/healthz` $\rightarrow$ **500** | 0 | 8 | `DeploymentZeroAvailableReplicas(firing)`, `ScrapeTargetDown(firing)` | None | READY |
| A19 | `deploy/pgbouncer` *(new)* | 23/79 (**fail 56**) | — | **0** | 9 | `DeploymentZeroAvailableReplicas(firing)`, `HighHTTP5xxErrorRate(pending)` | None | READY |
| A20 | `sts/garage` *(new)* | 74/79 (**fail 5**) | `dev.s3.oci.local/` $\rightarrow$ **500** | 8 | 6 | `StatefulSetReplicasUnavailable(firing)` *(WAL archive alert blind)* | None | READY |

### Group B: `oci-internal` COTS, Mailpit & DB (7 Scenarios — `B1`–`B7`, Excludes `forgejo-runner`)

| ID | Target (`oci-internal`) | Sim (Pass/Total) | Extra Probe | Caller Errs | Loki Streams | New Prometheus Alerts | New Gatus Unhealthy | Recovery |
| :-: | :--- | :--- | :--- | :-: | :-: | :--- | :--- | :--- |
| B1 | `deploy/forgejo` | 69/79 (**fail 10**) | — | 7 | 8 | `DeploymentZeroAvailableReplicas(firing)`, `ScrapeTargetDown(firing)` | `forgejo-code-review` | READY |
| B2 | `deploy/nextcloud` | 71/79 (**fail 8**) | — | 8 | 8 | `DeploymentZeroAvailableReplicas(firing)`, `ScrapeTargetDown(firing)` | `nextcloud-workspace` | READY |
| B3 | `deploy/snipe-it` | 78/79 (fail 1) | — | 1 | 6 | `DeploymentZeroAvailableReplicas(firing)` | `snipe-it-inventory` | READY |
| B4 | `deploy/erpnext-frappe` | 78/79 (fail 1) | — | 2 | 8 | `DeploymentZeroAvailableReplicas(firing)` | `erpnext-frappe-hr` | READY |
| B5 | `deploy/frappe-hr` | 77/79 (fail 2) | — | 1 | 8 | `DeploymentZeroAvailableReplicas(firing)` | `frappe-hr-service` | READY |
| B6 | `sts/postgres-internal` | 68/79 (**fail 11**) | — | 126 | 3 | `StatefulSetReplicasUnavailable(pending)` | `nextcloud-workspace` | READY |
| B7 | `deploy/mailpit` *(new)* | 76/79 (**fail 3**) | `dev.mail.oci.local/api/v1/messages` $\rightarrow$ **500** | 70 | 9 | `DeploymentZeroAvailableReplicas(firing)` | **None** *(no probe)* | READY |

### Group C (`external-sim` `-dev` Mocks) & Group D (Zero-Trust Security / Resilience)

| ID | Target | Mode / Fault | Sim (Pass/Total) | Caller Errs | Loki Streams | New Prometheus Alerts | Recovery |
| :-: | :--- | :--- | :--- | :-: | :-: | :--- | :--- |
| C1 | `mock-bank-dev` | `{"outage":true}` | 76/79 (fail 3) | 12 | 8 | None *(already firing/below 50s)* | FAULT_RESET |
| C2 | `mock-bank-dev` | `{"latency_ms":6500}` | 77/79 (fail 2) | 14 | 1 | `UpstreamBankOrBrokerTimeoutSpike(pending)` | FAULT_RESET |
| C3 | `mock-bank-dev` | `{"reject_transfers":true}` | 78/79 (fail 1) | 13 | 7 | `UpstreamBankOrBrokerTimeoutSpike(firing)` | FAULT_RESET |
| C4 | `mock-bank-dev` | `scale=0` | 76/79 (fail 3) | 13 | 8 | `DeploymentZeroAvailableReplicas(firing)` | READY |
| C5 | `mock-broker-dev` | `{"outage":true}` | 72/79 (fail 7) | 14 | 6 | `HighHTTP5xxErrorRate(pending)` | FAULT_RESET |
| C6 | `mock-broker-dev` | `{"latency_ms":6500}` | 73/79 (fail 6) | 14 | 5 | `HighHTTP5xxErrorRate(firing)` | FAULT_RESET |
| C7 | `mock-broker-dev` | `{"reject_orders":true}` | 75/79 (fail 4) | 6 | 7 | `UpstreamBankOrBrokerErrorSpike(pending)` | FAULT_RESET |
| C8 | `mock-broker-dev` | `{"halted_symbols":[...]}` | 76/79 (fail 3) | 5 | 9 | `UpstreamBankOrBrokerTimeoutSpike(firing)` | FAULT_RESET |
| C9 | `mock-broker-dev` | `scale=0` | 72/79 (fail 7) | 14 | 2 | `DeploymentZeroAvailableReplicas(firing)` | READY |
| C10 | `mock-broker-dev` | `-fault-scenarios` | 0/0 (suite pass) | 5 | 8 | `HighHTTP5xxErrorRate(pending)` | SUITE_DONE |
| D1 | `domain-apis-network-policy` | `ingress: []` partition | 78/79 (fail 1) | 4 | 8 | Existing gRPC HTTP/2 streams persisted across conntrack | NETPOL_RESTORED |
| D2 | `pgbouncer` + `workforce-api` + `internal-bll` + `emp-bff` | Simultaneous pod kills | 73/79 (fail 6) | 18 | 8 | Clean SPIFFE SVID mount + `dbpool` reconnect, 0 crash loops | ALL_READY |

---

## 6. Monitoring & Observability Blind Spots

1. **[P0] All 3 `pgbackrest:9854` Prometheus Targets Permanently `DOWN`:**
   - Every PostgreSQL pod (`postgres-core-0`, `postgres-dev-0`, `postgres-internal-0`) refused Prometheus scrapes on `:9854` (`dial tcp ...:9854: connect: connection refused`), triggering permanent `ScrapeTargetDown` (×3) and `PgBackRestMetricsMissing (firing)`. The `nc -l -p 9854` subshell in [`postgres-dev.yaml`](../../k8s/oci-dev/postgres-dev.yaml#L195-L199) (and `postgres-core.yaml` / `postgres-internal.yaml`) is failing inside `woblerr/pgbackrest:2.54.2`, leaving PITR WAL archiving alerts completely blind (which allowed the 43 GB `oci-dev` WAL explosion to go undetected!).
2. **[P1] Domain APIs Logged `0` Errors When `pgbouncer` Went Down (`A19`):**
   - Scaling `pgbouncer` to `0` caused **56/79** simulator failures, yet all 4 Domain APIs logged `0` matching error lines (`caller_err_lines=0`).
3. **[P1] Phase 8–11 Infrastructure Missing Prometheus Scrape / Alert Coverage:**
   - **Envoy Gateway (`:19001`):** Proxy pod exposes rich `/stats/prometheus` metrics, but `k8s/monitoring/prometheus.yaml` has no alert rules for Envoy `5xx` spikes, xDS NACKs, or downstream connection saturation.
   - **PgBouncer (`:5432`):** No `pgbouncer_exporter` sidecar or pool saturation / eviction alerts.
   - **Garage S3 (`:3903`), OpenBao (`:8200`), ExternalSecrets:** No scrape/alert rules for S3 bucket errors, sealed OpenBao vault, or failed `ExternalSecret` dynamic DB credential syncs.
   - **Coraza WAF:** `oci_waf_blocked_requests_total` is exported to Prometheus, but no Prometheus alert fires on sustained WAF attack spikes.
4. **[P2] Gatus Probe Gaps:** All 19 existing probes are green at baseline and accurately alerted on `B1`–`B6`, but `mailpit` (`B7`), `envoy-gateway`, `pgbouncer`, `garage`, `openbao`, and `oci-dev` workloads have zero Gatus coverage.
5. **[P2] Minor Vendor String in `customer-bll` Server Logs:** `C5` logged `"alpaca api error (503)"` in internal BLL logs (zero leaks in HTTP responses).

---

## 7. Prioritized Remediation Roadmap

| Priority | Issue | Target File(s) | Recommended Fix |
| :---: | :--- | :--- | :--- |
| **P0** | Envoy Gateway `certgen`, `/certs` mount, `shutdown-manager` image, and `dev.*.oci.local` wildcard NACK | [`k8s/ha/lan/tls/gateway.yaml`](../../k8s/ha/lan/tls/gateway.yaml) | **Fixed on branch `ops/test-node-disk-maintenance`**; next disable MicroK8s `nginx-ingress` addon (or bind Envoy Gateway via MetalLB / hostPort `80`/`443`) and delete stale legacy `Ingress` objects. |
| **P0** | All 3 `pgbackrest:9854` metrics endpoints `DOWN` + `status 1` startup lie | [`k8s/oci-core/postgres-core.yaml`](../../k8s/oci-core/postgres-core.yaml), [`k8s/oci-dev/postgres-dev.yaml`](../../k8s/oci-dev/postgres-dev.yaml), [`k8s/oci-internal/postgres-internal.yaml`](../../k8s/oci-internal/postgres-internal.yaml) | Replace broken `nc -l -p 9854` loop with a reliable minimal HTTP exporter (e.g., `python3` / `socat` / `pgbackrest_exporter`), initialize `pgbackrest_wal_archive_status 0` until first successful `stanza-create` + `archive-push`, and alert on queued WAL file count. |
| **P0** | `thinker` 100 GiB root LV headroom & DaemonSet `DiskPressure` protection | [`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh), [`k8s/ha/lan/tls/csi-driver-spiffe.yaml`](../../k8s/ha/lan/tls/csi-driver-spiffe.yaml), [`k8s/logging/promtail.yaml`](../../k8s/logging/promtail.yaml), [`k8s/monitoring/alloy.yaml`](../../k8s/monitoring/alloy.yaml) | Run `sudo lvextend -L +200G -r /dev/mapper/ubuntu--vg-ubuntu--lv` interactively on `thinker`, schedule periodic `./scripts/prune-test-node.sh`, and add `priorityClassName: system-node-critical` to SPIFFE CSI, Promtail, and Alloy DaemonSets. |
| **P1** | `oci-internal/nextcloud` 5× OOMKilled under concurrent WebDAV load | [`k8s/oci-internal/nextcloud.yaml`](../../k8s/oci-internal/nextcloud.yaml) | Raise Nextcloud memory limit (or tune Apache `MaxRequestWorkers` / PHP `memory_limit`) so concurrent `internal-bll` WebDAV writes do not OOMKill the container. |
| **P1** | `oci-dev/postgres-dev` 23.2% CPU throttling & `pgbouncer` `MAX_DB_CONNECTIONS=30` eviction churn | [`k8s/oci-dev/postgres-dev.yaml`](../../k8s/oci-dev/postgres-dev.yaml), [`k8s/oci-dev/pgbouncer.yaml`](../../k8s/oci-dev/pgbouncer.yaml) | Increase `postgres-dev` CPU limit from `500m` to `1000m`, increase `pgbouncer` `MAX_DB_CONNECTIONS` (e.g. `60`), and configure ZITADEL connection pooling to stop `age=0s` connection churn. |
| **P1** | `events.facilities.ota_triggered.v1.dlq` (60 msgs) & `bob_publish_and_rollout_firmware` concurrency failures | [`internal/app/internalbll/facilities.go`](../../internal/app/internalbll/facilities.go) | Inspect unique-constraint / concurrency handling on firmware release creation and OTA event worker retries under parallel workers. |
| **P1** | Legacy [`scripts/run-chaos-suite.sh`](../../scripts/run-chaos-suite.sh) additive `NetworkPolicy` bypass & [`scripts/run-load-test.sh`](../../scripts/run-load-test.sh) port-80/NGINX hardcoding | [`scripts/run-chaos-suite.sh`](../../scripts/run-chaos-suite.sh), [`scripts/run-load-test.sh`](../../scripts/run-load-test.sh) | Update `run-load-test.sh` to support HTTPS/Envoy Gateway ports & `MAILPIT_URL`; deprecate or rewrite `run-chaos-suite.sh` to patch existing zero-trust policies rather than adding `NotIn` policies. |
| **P2** | Missing Prometheus alerts (WAF spikes, Envoy `5xx`/xDS, PgBouncer, Garage, OpenBao) + missing `limits.memory` on `envoy`/`alloy`/`tempo` | [`k8s/monitoring/prometheus.yaml`](../../k8s/monitoring/prometheus.yaml), [`k8s/monitoring/gatus.yaml`](../../k8s/monitoring/gatus.yaml), [`k8s/monitoring/alloy.yaml`](../../k8s/monitoring/alloy.yaml), [`k8s/monitoring/tempo.yaml`](../../k8s/monitoring/tempo.yaml) | Add Prometheus alert rules for `oci_waf_blocked_requests_total`, Envoy `5xx`, and OpenBao seal/ESO sync; add Gatus probe for `mailpit`; set explicit `resources.limits.memory` on `alloy`, `tempo`, `kube-state-metrics`, and Envoy proxy. |
