# Disk Hygiene Runbook (Phase 19 / 7.70)

Automated disk hygiene for the `thinker` test cluster. A 1-hour 32-worker
load test grew the node root filesystem by **+3.69 GiB** (73.80 → 77.49 GiB)
while `imageFs` stayed flat, so the growth was hostpath PVC data, not
container images. This runbook documents the in-cluster automation that
reclaims it, the measured storage budget, and the alert ladder.

## Safety invariants

- **Never delete `oci-core` data.** All GC in this runbook is dev-only
  (`oci-dev`) or cache-only (runner DinD, terminated pods).
- **`oci-backups` is never GC'd.** It holds PgBackRest WAL archives. The
  `dev-disk-hygiene` CronJob only touches `oci-statements` and
  `oci-firmware`.
- Hygiene jobs are **idempotent**, support **dry-run**, and are **capped
  per run** (`GARAGE_HYGIENE_MAX_DELETIONS=10000`).
- The runner DinD prune **skips when CI containers are active**.

## Schedules (all UTC)

| Job | Namespace | Schedule | What it reclaims |
|---|---|---|---|
| `dev-db-retention` | `oci-dev` | Daily 03:30 | Postgres rows (keep 500) |
| `dev-disk-hygiene` | `oci-dev` | Daily 03:45 | Garage objects >7 days in `oci-statements`, `oci-firmware` (S3 `ListObjectsV2`) |
| `registry-retention` | `container-registry` | Daily 05:15 | Harbor/registry GC (CI quiesced) |
| `cluster-hygiene` | `oci-internal` | Sunday 04:30 | forgejo-runner DinD `docker system prune -a -f --volumes`; Failed/Succeeded pods cluster-wide; hostpath attribution report |

Prometheus retention is already bounded (`--storage.tsdb.retention.time=3d`,
`--storage.tsdb.retention.size=2GB`); Loki retention is 72h. No changes
needed there.

## PVC budget (measured 2026-12-23, hostpath)

Kubelet volume stats do not report hostpath PVC usage, so the
`cluster-hygiene` init container (`hostpath-attribution`) prints a
per-PVC `du -sh` report on every run.

| PVC (hostpath dir) | Size | Budget | Notes |
|---|---|---|---|
| `oci-internal-forgejo-runner-docker` | 14.5 GiB | 15 GiB | Dominant consumer; weekly DinD prune |
| `oci-core-garage-data` | 4.0 GiB | 5 GiB | Prod-like; never GC'd by hygiene |
| `container-registry-registry-claim` | 2.8 GiB | 4 GiB | Daily registry GC |
| `oci-internal-erpnext-frappe-bench-data` | 1.5 GiB | 2 GiB | |
| `oci-internal-nextcloud-data` | 1.0 GiB | 1.5 GiB | |
| `oci-internal-postgres-internal-data` | 809 MiB | 1.5 GiB | |
| `oci-internal-frappe-hr-bench-data` | 694 MiB | 1 GiB | |
| `oci-dev-garage-data` | 633 MiB | 1 GiB | Daily Garage object GC |
| `oci-dev-postgres-dev-data` | 331 MiB | 500 MiB | Daily row retention |
| `oci-core-garage-meta` | 148 MiB | 250 MiB | |
| `oci-internal-forgejo-data` | 140 MiB | 250 MiB | |

Hostpath total: ~27.8 GiB. If any PVC exceeds its budget, check the
`cluster-hygiene` attribution log first, then run the manual equivalent
below.

## Alert ladder

| Alert | Threshold | Meaning |
|---|---|---|
| `NodeFilesystemHighUsage` | < 30% free, 10m | Early warning; hygiene jobs should have caught this |
| `NodeFilesystemAlmostFree` | 80% used | Investigate immediately |
| `NodeFilesystemCritical` | 90% used | Emergency: run manual equivalents now |

## Manual equivalents

Workstation-side (never on `thinker` for load tests, but these scripts run
against the cluster):

```bash
./scripts/prune-test-node.sh        # runner DinD prune + registry GC + dev DB prune
./scripts/prune-dev-db.sh --namespace oci-dev --keep-rows 500
```

Trigger a hygiene run on demand:

```bash
export KUBECONFIG="$(pwd)/thinker-kube.config"
kubectl create job --from=cronjob/dev-disk-hygiene dev-disk-hygiene-manual -n oci-dev
kubectl create job --from=cronjob/cluster-hygiene cluster-hygiene-manual -n oci-internal
kubectl logs job/dev-disk-hygiene-manual -n oci-dev --tail=20
kubectl logs job/cluster-hygiene-manual -n oci-internal -c cluster-hygiene --tail=20
```

Dry-run the Garage GC without deleting (edit the Job env before creating,
or set `GARAGE_HYGIENE_DRY_RUN=1` / `GARAGE_RETENTION_DAYS=0` in a debug
pod using the CronJob's container spec).

## Gotchas learned during implementation

- Garage v1.0.1's **admin API has no object-listing endpoint** — object
  listing/deletion goes through the S3 API (`ListObjectsV2`) with SigV4
  signing using the `BLOBSTORE_*` keys.
- The `bitnamilegacy/kubectl` image ships a default `~/.kube/config`
  pointing at `localhost:8080`; the `cluster-hygiene` job builds an
  explicit kubeconfig from the mounted serviceaccount token.
- The kube-apiserver is reached via the `kubernetes` Service VIP
  (`10.152.183.1:443`), which kube-proxy DNATs to the host apiserver
  (`192.168.1.246:16443`). Calico evaluates egress against the post-DNAT
  destination, so the `cluster-hygiene` egress policy allows the host IP
  on 16443 (see `k8s/oci-internal/network-policies.yaml`).
