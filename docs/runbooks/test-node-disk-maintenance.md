# Runbook: Test Node Disk Maintenance & `DiskPressure` Recovery

This runbook documents the root causes of disk exhaustion on single-node MicroK8s test hosts (such as `thinker`) and the repeatable, safety-guarded cleanup procedure to reclaim storage and clear `node.kubernetes.io/disk-pressure:NoSchedule` taints.

---

## 1. Anatomy of Test-Node Disk Exhaustion

On Ubuntu Server installations using the default LVM layout (e.g., `100 GiB` `/dev/mapper/ubuntu--vg-ubuntu--lv` on a larger `931.5 GiB` NVMe drive), all `microk8s-hostpath` PersistentVolumeClaims, MicroK8s `containerd` layers, `:32000` registry blobs, and `/var/log/journal` share `/`. Because `microk8s-hostpath` does not enforce hard PVC quota limits, runaway directories can exhaust `/` and trigger kubelet `DiskPressure` evictions.

### Primary Storage Bloat Sources

| Source | Typical Location / Pod | Why It Grows | Reclaim Method |
| :--- | :--- | :--- | :--- |
| **`oci-dev` WAL Staging Backlog** | `oci-dev/postgres-dev-0` (`/var/lib/postgresql/wal_archive`) | PostgreSQL runs `archive_timeout=60s` copying 16 MB WAL segments locally (`exit 0`). If `pgbackrest` hits `ERROR: [029]` (AES-256-CBC cipher mismatch after secret rotation against stale `archive.info` in `oci-dev` Garage S3), segments accumulate unboundedly (40+ GB in days). | **Automatic (Phase 17 / 7.68):** the `pgbackrest` sidecar self-heals `ERROR: [029]` (stanza repair + bounded WAL drain, see §2.3) and `scripts/init-openbao.sh` no longer rotates the repository cipher. Manual fallback: `./scripts/prune-test-node.sh --reset-dev-wal-stanza` (no `sudo` required) |
| **Forgejo CI Runner DinD Cache** | `oci-internal/deployment/forgejo-runner` (`daemon` container `/var/lib/docker`) | Repeated CI builds accumulate 10–15+ GB of idle BuildKit layers and dangling build images inside `forgejo-runner-docker-pvc`. | Automated via `./scripts/prune-test-node.sh` (skips if CI job is active) |
| **In-Cluster `:32000` Registry** | `container-registry/deployment/registry` (`/var/lib/registry`) | Every CI commit pushes 16+ `:sha-<commit>` images plus Cosign `.sig`/`.att`/`.sbom` artifacts. | **Automatic (Phase 17 / 7.68):** daily `registry-retention` CronJob (`k8s/registry/registry-retention-cronjob.yaml`) runs registry GC with CI quiesced. Deeper tag-level pruning via `./scripts/prune-test-node.sh` (preserves active cluster images, `k8s/` manifest refs, protected tags, newest `N` `:sha-*` tags, and their Cosign signatures) |
| **Terminated Pod Stubs** | All namespaces (`Evicted`, `Error`, `ContainerStatusUnknown`, `Completed`) | DiskPressure eviction storms leave thousands of `Failed`/`Succeeded` pod objects in MicroK8s `dqlite` and kubelet pod directories. | Automated via `./scripts/prune-test-node.sh` |
| **Staging DB Row Bloat** | `oci-dev/postgres-dev-0` (`oci_dev` database) | High-concurrency load tests append tens of thousands of synthetic rows. | Automated via `./scripts/prune-dev-db.sh --namespace oci-dev --keep-rows 500` |
| **Host Journals & Old Snaps** | `/var/log/journal`, `/var/log/syslog*`, `/var/lib/snapd` | Systemd journal defaults and disabled prior Snap revisions (`microk8s`, `lxd`, `core22`, `core24`, `snapd`) accumulate 3–5 GB. | Optional interactive host `sudo` cleanup (§3) |

### Why `DiskPressure` Cascades Across OCI Security Components

When kubelet crosses its `imagefs`/`nodefs` eviction threshold (`<1 GiB` available), it taints the node `node.kubernetes.io/disk-pressure:NoSchedule` and evicts pods without `system-node-critical` priority—including:
* `cert-manager/cert-manager-csi-driver-spiffe-driver` — causes every SPIFFE mTLS pod (`*-api`, `*-bll`, `*-bff`, `oci-worker`, `mock-hardware`) to stall in `ContainerCreating` (`spiffe.csi.cert-manager.io not found`).
* `logging/promtail`, `monitoring/alloy`, `monitoring/grafana` — blinds log ingestion and dashboards during the incident.

---

## 2. Automated Non-Interactive Cleanup (From Developer Workstation)

[`scripts/prune-test-node.sh`](../../scripts/prune-test-node.sh) executes end-to-end cleanup via `kubectl` without requiring interactive host `sudo`.

### 2.1 Preview Reclaimable Space (`--dry-run`)
```bash
./scripts/prune-test-node.sh --dry-run
```

### 2.2 Standard Periodic Maintenance
Prunes idle `forgejo-runner` DinD cache, deletes `oci-dev` WAL staging copies **only for segments already confirmed archived in S3** (a full backlog clear requires `--reset-dev-wal-stanza`), deletes `Failed`/`Succeeded` pods, prunes obsolete `:32000` `:sha-*` registry images (keeping all active cluster images — including digest-pinned `@sha256:` references — `k8s/` manifest tags, protected tags, Cosign signatures, and the 5 newest unreferenced `:sha-*` tags per repo ranked by actual manifest push/creation timestamps), runs registry garbage collection with the CI writer quiesced for the GC window, and prunes `oci-dev` DB rows:
```bash
./scripts/prune-test-node.sh
```

**Scheduled maintenance (Phase 12 / 7.50):** install the following crontab entry on the operator host that holds `thinker-kube.config` so disk reclamation never depends on manual intervention (weekly, Sunday 04:30 local, logged for audit):
```cron
30 4 * * 0 cd /home/ramjac/orange-cat-investments && KUBECONFIG=/home/ramjac/orange-cat-investments/thinker-kube.config ./scripts/prune-test-node.sh >> /tmp/prune-test-node.cron.log 2>&1
```
The script is idempotent and skips destructive steps when a CI job is active or S3 archival cannot be verified, so unattended weekly runs are safe. The one-time root LV expansion (§3.2) is *not* scheduled; it is a permanent host operation.

### 2.3 Recovering from `oci-dev` PgBackRest Cipher Mismatch (`ERROR: [029]`)
> [!NOTE]
> **Phase 17 / 7.68 made this self-healing.** `scripts/init-openbao.sh` now treats the OpenBao KV value (`secret/<namespace>/config` → `PGBACKREST_REPO1_CIPHER_PASS`) as the persistent source of truth and only generates a new repository cipher when none exists, so secret re-projection no longer rotates the cipher out from under an existing stanza. The `pgbackrest` sidecars (`k8s/oci-{core,dev,internal}/postgres-*.yaml`) additionally detect `ERROR: [029]` / "unable to load info file" at stanza-create, `info`, and backup time and run an automatic `stanza-repair` (wipe the stale S3 prefix, re-create the stanza with the current cipher, take a fresh full backup, clear stale local WAL staging, 6h cooldown), plus a bounded routine drain that deletes staged segments already confirmed archived once the queue exceeds 100 segments.

If `oci-dev/postgres-dev-0` still logs `ERROR: [029]: unable to load info file '/pgbackrest/postgres-dev/archive/oci/archive.info'` (e.g. the sidecar repair is within its cooldown or the S3 credentials are unavailable), pass `--reset-dev-wal-stanza`. Historical `ERROR: [029]` entries in old log files only produce a warning on routine runs — they never trigger an automatic wipe, so a previously recovered incident cannot delete today's healthy backups:
```bash
./scripts/prune-test-node.sh --reset-dev-wal-stanza
```

> [!IMPORTANT]
> **Built-In Safety Guards:**
> * `scripts/prune-test-node.sh` **never** deletes WAL archives, S3 backups, or database rows in `oci-core` or `oci-internal`.
> * Never touches PostgreSQL's live `PGDATA/pg_wal` directory (only `/var/lib/postgresql/wal_archive/0*` staging copies in `oci-dev`).
> * Automatically skips `forgejo-runner` Docker pruning if an active CI container is running (`docker ps -q` non-empty).
> * Verifies remote archival before touching the WAL queue: routine runs delete only staged segments strictly older than the `pgbackrest archive-get` stop segment; if S3 status cannot be verified the queue is left intact to protect point-in-time recovery.
> * After a `--reset-dev-wal-stanza` repository wipe, creates and verifies a fresh **full** backup before reporting recovery, so PITR never lacks a base backup until the next UTC day.
> * Runs `/bin/registry garbage-collect` **without** `--delete-untagged` and explicitly preserves Cosign `.sig`/`.att`/`.sbom` artifacts for all kept image digests so Kyverno `verify-oci-image-signatures` in `oci-core` remains intact.
> * Quiesces `oci-internal/forgejo-runner` (scaled to 0) for the complete GC window and restores its replica count via an exit trap, so mark-and-sweep cannot delete blobs uploaded by concurrent pushes.

### 2.4 Post-Cleanup Verification
```bash
export KUBECONFIG="$(pwd)/thinker-kube.config"

# 1. Confirm DiskPressure cleared and taint removed
kubectl describe node thinker | grep -A 8 Conditions:

# 2. Confirm SPIFFE CSI driver and observability DaemonSets recovered
kubectl get pods -n cert-manager -l app.kubernetes.io/name=cert-manager-csi-driver-spiffe
kubectl get pods -n logging
kubectl get pods -n monitoring

# 3. Confirm oci-dev WAL archiving is draining cleanly
kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c \
  'export PGBACKREST_CONFIG_PATH=/tmp/pgbackrest && pgbackrest --stanza=oci info && ls -1 /var/lib/postgresql/wal_archive/0* 2>/dev/null | wc -l'
```

---

## 3. Optional Interactive Host Maintenance (Requires `sudo` TTY on `thinker`)

When logged directly into `thinker` over SSH (`ssh ramjac@thinker`), an administrator can reclaim additional host OS space and permanently eliminate the 100 GiB LVM ceiling:

### 3.1 Trim Systemd Journals & Disabled Snap Revisions (~4 GB)
```bash
# Cap systemd journal at 500 MB
sudo journalctl --vacuum-size=500M

# Remove disabled prior snap revisions
snap list --all | awk '/disabled/{print $1, $3}' | while read -r snapname rev; do
  sudo snap remove "$snapname" --revision="$rev"
done
```

### 3.2 Expand the Root LVM Volume (Permanent Headroom — Phase 17 / 7.68 fix 1: DONE)
Ubuntu Server defaults to a `100 GiB` logical volume even on `1 TB` NVMe drives (`lsblk` shows unallocated capacity in `ubuntu-vg`). Expanding online with `-r` resizes both the LV and ext4 filesystem without rebooting. This was the single highest-impact fix for the recurring `DiskPressure` incident.

**Status: completed by the operator (partial expansion).** The operator grew the root LV into the stranded `ubuntu-vg` capacity but deliberately did **not** consume the entire volume group (`-l +100%FREE`); the resulting headroom is judged sufficient. The commands below are retained for future test hosts or for a further expansion:
```bash
# Inspect free space in ubuntu-vg
sudo vgs

# Consume ALL free volume-group capacity into the root LV (or expand by a chosen size, e.g. -L +200G)
sudo lvextend -l +100%FREE -r /dev/mapper/ubuntu--vg-ubuntu--lv

# Verify new filesystem capacity and record the headroom below
df -h /
```

**Post-expansion headroom record (`thinker`, observed via the kubelet Summary API on 2026-12-10):**

| Date | Operator | Root FS capacity | Used | Avail | `DiskPressure` |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 2026-12-10 | ramjac (partial `lvextend`) | ~492 GiB (`527,836,135,424` B) | ~408 GiB | ~62.5 GiB | `False` |
| 2026-12-13 | post-redeploy observation | 501.4 GiB | 49.4 GiB | 430.6 GiB | `False` |

The 2026-12-10 record predates the operator's namespace wipe + from-scratch redeploy (~2026-12-12, baseline ~27 GiB used); the 2026-12-13 row is after the disk-regrowth fixes of §4.4 and a `prune-test-node.sh` run.

The original README acceptance target (`>100 GiB` free) was superseded by the operator decision that the partial expansion is sufficient; re-expansion toward `-l +100%FREE` remains available via the commands above if growth resumes.

---

## 4. Root Cause & Permanent Remediation (Why Disk Pressure Recurs)

> [!NOTE]
> `scripts/prune-test-node.sh` and the weekly crontab in §2.2 are a **band-aid, not a fix**. Disk pressure on `thinker` has recurred repeatedly even after automated pruning, because the script can only reclaim space on pods that are still `Running` — and the largest consumers sit on pods that `DiskPressure` itself evicts. This section records the underlying root causes and the permanent remediation so recurring manual/cron cleanup is no longer required.

### 4.1 Observed Failure Signature (2026-12-07 incident)

| Symptom | Observation |
| :--- | :--- |
| Root filesystem saturated | `nodefs` `105 GiB` capacity, `0 bytes` available, `~100 GiB` used |
| Pressure returns after prune | Deleting `12,501` `Failed`/`Succeeded` pod stubs cleared `DiskPressure` for only a few minutes before it flipped back to `True` |
| Reclaim targets unreachable | `postgres-dev-0` (WAL staging), `container-registry/registry` (`:32000` blobs), and `forgejo-runner` (DinD cache) were all `Evicted`/`ContainerStatusUnknown`, so prune steps 1, 2, 5, and 6 were skipped |
| kubelet thrashing | Repeated `EvictionThresholdMet: Attempting to reclaim ephemeral-storage` and `InvalidDiskCapacity: invalid capacity 0 on image filesystem` |

### 4.2 Root Causes

1. **Undersized root LV with stranded capacity.** Ubuntu's default installer provisions a `~100 GiB` root LV (`/dev/mapper/ubuntu--vg-ubuntu--lv`) on a `931.5 GiB` NVMe, leaving `~828 GiB` unallocated in `ubuntu-vg`. Every growth source — `microk8s-hostpath` PVCs, containerd image layers, `:32000` registry blobs, WAL staging, and journald — shares that one small filesystem with **zero headroom**.
2. **No storage quota on `microk8s-hostpath`.** PVCs are unbounded, so a single runaway directory (e.g. the `oci-dev` WAL staging backlog) can consume the entire volume.
3. **Unbounded growth with no built-in retention.**
   * The `:32000` registry accumulates `16+` images per CI commit plus Cosign `.sig`/`.att`/`.sbom` artifacts; nothing prunes between manual runs.
   * `oci-dev` PgBackRest `ERROR: [029]` (cipher mismatch after secret rotation) silently stalls WAL archival, letting `/var/lib/postgresql/wal_archive` grow `40+ GB`.
   * `forgejo-runner` BuildKit/DinD layers accumulate `10–15+ GB`.
   * Eviction storms leave thousands of `Failed`/`Succeeded` pod objects in MicroK8s `dqlite` and kubelet pod directories.
4. **Recovery chicken-and-egg.** At `100%` disk the kubelet taints the node `node.kubernetes.io/disk-pressure:NoSchedule` and evicts the very pods that hold or reclaim the bloat. Those pods cannot reschedule, so the automated prune script can only delete pod stubs — the large consumers remain and the disk refills.
5. **No early warning.** Usage goes `0% → 100% → evictions` with no alert at `80%`, so every occurrence is a reactive incident rather than a scheduled reclaim.

### 4.3 Permanent Remediation (eliminate the weekly manual prune)

> [!NOTE]
> **Phase 17 / 7.68 status:** all six fixes are complete — fixes 2–6 are implemented in this repository (manifests, scripts, and CI contract check #41 in `scripts/verify-ci-contracts.sh`), and fix 1 (root LV expansion) was performed by the operator as a partial expansion of the stranded `ubuntu-vg` capacity, recorded in §3.2. The remaining `[cluster]` staged tests (alert firing at `80%`, simulated WAL-backlog auto-reclaim) are recorded in the Phase 17 walkthrough once run against `thinker`.

| # | Fix | Type | Status | Effect |
| :--- | :--- | :--- | :--- | :--- |
| 1 | **Expand the root LV** (§3.2) | One-time host op | **Done** (operator, 2026-12-10; partial expansion of the stranded `ubuntu-vg` capacity, recorded in §3.2) | Converts stranded volume-group capacity into root-FS headroom; the single highest-impact change |
| 2 | **Node disk-usage alerting** — `node_filesystem_saturation_alerts` group in `k8s/monitoring/prometheus.yaml`: `NodeFilesystemAlmostFree` (warning, `<20%` free, 5m) / `NodeFilesystemCritical` (critical, `<10%` free, 2m) from kubelet/cadvisor `container_fs` root series | Manifest | **Implemented** | Catches saturation before kubelet evictions fire |
| 3 | **Registry retention/GC as a recurring in-cluster Job** — `k8s/registry/registry-retention-cronjob.yaml` (daily 05:15 UTC, CI quiesced via init containers, applied by `scripts/deploy-k8s.sh`) | Manifest | **Implemented** | Stops `:32000` blob accumulation between runs |
| 4 | **Fix the PgBackRest `ERROR: [029]` cipher mismatch** — `scripts/init-openbao.sh` keeps the repository cipher stable in OpenBao KV, and the `pgbackrest` sidecars self-heal (`stanza-repair` + bounded WAL drain) | Code/config | **Implemented** | Removes the `40+ GB` WAL backlog source |
| 5 | **Ephemeral-storage `requests`/`limits` on high-growth pods** — postgres `{core,dev,internal}` manifests, `forgejo-runner` (runner + DinD daemon), `:32000` registry addon (patched by `scripts/deploy-k8s.sh`), retention CronJob containers | Manifest | **Implemented** | Makes kubelet accounting correct and keeps reclaim paths schedulable under pressure |
| 6 | **Host-level (SSH) recovery path** that does not depend on evicted pods — `scripts/recover-node-disk.sh` (§5) | Script/runbook | **Implemented** | Breaks the chicken-and-egg when the disk is already full |
| 7 | **Atomic `archive_command` + truncated WAL self-heal + `pg_wal` backlog alerting** — `k8s/oci-{core,dev,internal}/postgres-*.yaml` & `k8s/monitoring/prometheus.yaml` | Manifest | **Implemented** | Prevents 0-byte `ENOSPC` staging files from deadlocking PostgreSQL `archive_command` / `pgbackrest` and accumulating 400+ GiB of unrecyclable `pgdata/pg_wal`; exposes `pgbackrest_pg_wal_ready_files` and bounds daily `.dump`/`.sql` files to 7 days |

Keep the weekly `prune-test-node.sh` crontab (§2.2) as **defense-in-depth**; with fixes 1–6 in place it should become a rare manual fallback rather than a weekly necessity.

> [!NOTE]
> All fixes 1–6 are now in place (fix 1 recorded in §3.2). The weekly `prune-test-node.sh` crontab is defense-in-depth only; if `thinker` returns to `DiskPressure` anyway, treat it as a new signal (regrowth outpacing retention) and re-check the §3.2 headroom record.

### 4.4 December 2026 Post-Redeploy Regrowth (~2–4 GiB/day)

After the operator wiped all namespaces and redeployed from scratch (~2026-12-12, baseline ~27 GiB used), root-FS usage climbed ~2–4 GiB/day again with `DiskPressure` still `False`. The 2026-12-13 investigation (kubelet Summary API, Prometheus `container_fs_usage_bytes`, in-pod inspection) found four concurrent causes, all fixed on branch `fix/test-node-disk-growth`:

| Cause | Evidence | Fix |
| :--- | :--- | :--- |
| Loki: no retention, `/loki` on an uncapped `emptyDir`, OOM-looping at 512Mi | 364 restarts in 37h; 1.8 GiB of chunks and growing | `retention_enabled: true` + `limits_config.retention_period: 72h`, memory limit 1Gi, `emptyDir.sizeLimit: 5Gi` |
| promtail: positions in container `/tmp` | 170 OOM restarts; every restart lost positions and re-ingested all logs into Loki (duplicate-chunk amplifier); 128Mi limit too small | positions on a `/positions` `emptyDir` (survives container restarts), memory limit 512Mi |
| `registry-retention` CronJob dead since creation | both daily runs hit `activeDeadlineSeconds`: init image `bitnami/kubectl:1.31` was removed from docker.io (`manifest unknown` → `ErrImagePull` → pod stuck in Init; GC never ran) | init image pinned to `bitnamilegacy/kubectl:1.31` (verified pullable on-node, functional against the v1.34 API); a manual verification job completed end-to-end (quiesce → tag retention → GC → restore) in ~1 min, exit 0 |
| 440 `Failed`/`Succeeded` pod stubs from the redeploy waves + their `/var/log/pods` dirs | heaviest in monitoring, external-sim, cert-manager, external-secrets, envoy | `./scripts/prune-test-node.sh` (reclaimed ~1.1 GiB of DinD cache; stub log dirs reclaimed by kubelet) |

Ruled out during the investigation: oci-dev WAL staging (0 files — the Phase 17 self-heal works), oci-dev DB bloat (`dev-db-retention` healthy), forgejo-runner DinD (near-clean between CI runs), registry blobs (867 MB, all tags current), Prometheus TSDB (capped at 2 GB).

> [!NOTE]
> Loki 2.9 schema gotcha: the retention *period* lives under `limits_config` (`retention_period`), while the compactor only takes `retention_enabled` — putting `retention_period` under `compactor` makes Loki refuse to start (`field retention_period not found in type compactor.Config`). Contract check #41 item 6 in `scripts/verify-ci-contracts.sh` guards both invariants.

---

## 5. Host-Level (SSH) Disk Recovery — No Pod Dependency (Phase 17 / 7.68 fix 6)

When `/` is already saturated, the kubelet taints the node and evicts the very pods `scripts/prune-test-node.sh` needs to reclaim space (the chicken-and-egg in §4.2 item 4). `scripts/recover-node-disk.sh` breaks that cycle: it runs **directly on the node** with host `sudo` only and never requires a workload pod to be `Running` or schedulable.

### 5.1 Run the Recovery (From an SSH Session on `thinker`)
```bash
ssh ramjac@thinker
cd ~/orange-cat-investments   # or wherever the repo lives on the node

# 1. Preview (read-only: df snapshot + top consumers, no changes)
./scripts/recover-node-disk.sh --dry-run

# 2. Reclaim host-level space (prompts for sudo + confirmation)
./scripts/recover-node-disk.sh
```

Steps performed (all idempotent, per-step reclaimed bytes reported):
1. systemd journal vacuum to `500M`.
2. Disabled prior snap revision removal.
3. `apt-get clean` package cache.
4. Stale rotated/compressed logs older than 7 days (never active log files).
5. Orphan kubelet pod-log directories under `/var/log/pods` — pod UIDs are cross-checked against `Running` pods via the local API server (a `system-cluster-critical` static pod that survives eviction storms); the step is skipped entirely when the API cannot be reached, and never touches directories younger than 60 minutes.

It **never** touches PVC data, `PGDATA`, registry blobs, or S3 objects.

### 5.2 After Host Recovery
```bash
# 1. Confirm DiskPressure cleared and the taint removed
kubectl describe node thinker | grep -A 8 Conditions:

# 2. Once the reclaim-critical pods reschedule, run the cluster-level prune
#    from the workstation for WAL staging, registry GC, and pod stub cleanup
./scripts/prune-test-node.sh --dry-run && ./scripts/prune-test-node.sh
```

### 5.3 When Saturation Recurs
* Verify `NodeFilesystemAlmostFree` (warning at `80%` usage) fired in Prometheus **before** evictions — if it did not, check the `monitoring` stack and the `container_fs` root series (`id="/"`, device `>10Gi`).
* Re-run §5.1, then §5.2.
* The root LV expansion (§3.2) has been performed (partial, operator-judged sufficient). If saturation recurs despite the headroom and alerting, re-expand toward `-l +100%FREE` with the §3.2 commands — alerting and host recovery only buy time.
