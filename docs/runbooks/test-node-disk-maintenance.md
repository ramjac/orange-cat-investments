# Runbook: Test Node Disk Maintenance & `DiskPressure` Recovery

This runbook documents the root causes of disk exhaustion on single-node MicroK8s test hosts (such as `thinker`) and the repeatable, safety-guarded cleanup procedure to reclaim storage and clear `node.kubernetes.io/disk-pressure:NoSchedule` taints.

---

## 1. Anatomy of Test-Node Disk Exhaustion

On Ubuntu Server installations using the default LVM layout (e.g., `100 GiB` `/dev/mapper/ubuntu--vg-ubuntu--lv` on a larger `931.5 GiB` NVMe drive), all `microk8s-hostpath` PersistentVolumeClaims, MicroK8s `containerd` layers, `:32000` registry blobs, and `/var/log/journal` share `/`. Because `microk8s-hostpath` does not enforce hard PVC quota limits, runaway directories can exhaust `/` and trigger kubelet `DiskPressure` evictions.

### Primary Storage Bloat Sources

| Source | Typical Location / Pod | Why It Grows | Reclaim Method |
| :--- | :--- | :--- | :--- |
| **`oci-dev` WAL Staging Backlog** | `oci-dev/postgres-dev-0` (`/var/lib/postgresql/wal_archive`) | PostgreSQL runs `archive_timeout=60s` copying 16 MB WAL segments locally (`exit 0`). If `pgbackrest` hits `ERROR: [029]` (AES-256-CBC cipher mismatch after secret rotation against stale `archive.info` in `oci-dev` Garage S3), segments accumulate unboundedly (40+ GB in days). | Automated via `./scripts/prune-test-node.sh --reset-dev-wal-stanza` (no `sudo` required) |
| **Forgejo CI Runner DinD Cache** | `oci-internal/deployment/forgejo-runner` (`daemon` container `/var/lib/docker`) | Repeated CI builds accumulate 10–15+ GB of idle BuildKit layers and dangling build images inside `forgejo-runner-docker-pvc`. | Automated via `./scripts/prune-test-node.sh` (skips if CI job is active) |
| **In-Cluster `:32000` Registry** | `container-registry/deployment/registry` (`/var/lib/registry`) | Every CI commit pushes 16+ `:sha-<commit>` images plus Cosign `.sig`/`.att`/`.sbom` artifacts. | Automated via `./scripts/prune-test-node.sh` (preserves active cluster images, `k8s/` manifest refs, protected tags, newest `N` `:sha-*` tags, and their Cosign signatures) |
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

### 2.3 Recovering from `oci-dev` PgBackRest Cipher Mismatch (`ERROR: [029]`)
If `oci-dev/postgres-dev-0` logs `ERROR: [029]: unable to load info file '/pgbackrest/postgres-dev/archive/oci/archive.info'`, pass `--reset-dev-wal-stanza`. Historical `ERROR: [029]` entries in old log files only produce a warning on routine runs — they never trigger an automatic wipe, so a previously recovered incident cannot delete today's healthy backups:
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

### 3.2 Expand the Root LVM Volume (Permanent Headroom)
Ubuntu Server defaults to a `100 GiB` logical volume even on `1 TB` NVMe drives (`lsblk` shows unallocated capacity in `ubuntu-vg`). Expanding online with `-r` resizes both the LV and ext4 filesystem without rebooting:
```bash
# Inspect free space in ubuntu-vg
sudo vgs

# Expand root LV by +200 GiB online (or use -l +100%FREE)
sudo lvextend -L +200G -r /dev/mapper/ubuntu--vg-ubuntu--lv

# Verify new filesystem capacity
df -h /
```
