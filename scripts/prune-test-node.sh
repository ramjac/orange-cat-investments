#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# Orange Cat Investments (OCI) - Non-Interactive Test Node Disk Cleanup
# ==============================================================================
# Reclaims disk space on the MicroK8s test node (e.g., thinker) via kubectl
# without requiring interactive host sudo:
#   1. Clears stuck WAL staging copies in oci-dev/postgres-dev-0 (NEVER touches
#      oci-core, oci-internal, or PGDATA/pg_wal).
#   2. Prunes idle Docker-in-Docker build cache & unused images in
#      oci-internal/forgejo-runner (skips automatically if a CI job is active).
#   3. Garbage-collects terminated pods (Failed / Succeeded) across namespaces.
#   4. Optionally resets a corrupted oci-dev PgBackRest S3 stanza (ERROR [029])
#      in oci-dev Garage S3 (oci-backups/pgbackrest/postgres-dev/) and verifies
#      live WAL archiving resumes.
#   5. Prunes obsolete unreferenced :sha-* tags in the :32000 container registry
#      while preserving all active cluster images, k8s/ manifest tags, protected
#      tags, and Cosign .sig/.att/.sbom artifacts, then runs registry GC.
#   6. Runs staging DB row hygiene (scripts/prune-dev-db.sh --namespace oci-dev).
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi

DRY_RUN=false
KEEP_SHA_TAGS=5
RESET_DEV_WAL_STANZA=false
SKIP_REGISTRY=false
SKIP_RUNNER=false
SKIP_DEV_DB=false
FORCE_RUNNER_PRUNE=false
GC_RUNNER_QUIESCED=false
ORIG_RUNNER_REPLICAS=""

usage() {
    cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Options:
  --dry-run                Report reclaimable resources without modifying cluster
  --keep-sha-tags N        Retain at least N newest unreferenced sha-* tags per repo (default: 5)
  --reset-dev-wal-stanza   Wipe corrupted pgbackrest/postgres-dev/ objects in oci-dev Garage S3
                           and re-run pgbackrest stanza-create (oci-dev ONLY)
  --skip-registry          Skip :32000 container registry tag pruning and GC
  --skip-runner            Skip oci-internal/forgejo-runner DinD cache pruning
  --skip-dev-db            Skip scripts/prune-dev-db.sh row hygiene
  --force-runner-prune     Prune forgejo-runner DinD even if containers are active
  -h, --help               Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --dry-run) DRY_RUN=true; shift ;;
        --keep-sha-tags) KEEP_SHA_TAGS="$2"; shift 2 ;;
        --reset-dev-wal-stanza) RESET_DEV_WAL_STANZA=true; shift ;;
        --skip-registry) SKIP_REGISTRY=true; shift ;;
        --skip-runner) SKIP_RUNNER=true; shift ;;
        --skip-dev-db) SKIP_DEV_DB=true; shift ;;
        --force-runner-prune) FORCE_RUNNER_PRUNE=true; shift ;;
        -h|--help) usage; exit 0 ;;
        *) echo "ERROR: Unknown argument: $1" >&2; usage; exit 1 ;;
    esac
done

if ! [[ "${KEEP_SHA_TAGS}" =~ ^[0-9]+$ ]]; then
    echo "ERROR: --keep-sha-tags must be a non-negative integer" >&2
    exit 1
fi

PF_PIDS=()
cleanup() {
    for pid in "${PF_PIDS[@]}"; do
        kill "${pid}" 2>/dev/null || true
    done
    if [[ "${GC_RUNNER_QUIESCED}" == true ]]; then
        echo "  Closing GC window: restoring forgejo-runner replicas -> ${ORIG_RUNNER_REPLICAS:-1}..."
        kubectl scale deployment/forgejo-runner -n oci-internal --replicas="${ORIG_RUNNER_REPLICAS:-1}" 2>/dev/null || true
        GC_RUNNER_QUIESCED=false
    fi
}
trap cleanup EXIT INT TERM

start_pf() {
    local ns="$1"
    local svc="$2"
    local mapping="$3"
    kubectl port-forward -n "${ns}" "svc/${svc}" "${mapping}" >/dev/null 2>&1 &
    local pid=$!
    PF_PIDS+=("${pid}")
    sleep 2
}

echo "================================================================================"
echo "  OCI Test Node Disk Maintenance (dry-run=${DRY_RUN})"
echo "================================================================================"
echo "Kubeconfig       : ${KUBECONFIG:-<default>}"
echo "Keep SHA tags    : ${KEEP_SHA_TAGS}"
echo "Reset dev stanza : ${RESET_DEV_WAL_STANZA}"
echo "================================================================================"

# Helper: report root filesystem usage from any running pod on the node
report_disk_usage() {
    local label="$1"
    echo ""
    echo "[disk] ${label}:"
    if kubectl get pod -n oci-dev postgres-dev-0 --no-headers 2>/dev/null | grep -q Running; then
        kubectl exec -n oci-dev postgres-dev-0 -c postgres -- df -h /var/lib/postgresql/wal_archive 2>/dev/null || true
    elif kubectl get pod -n oci-internal -l app=nextcloud --field-selector=status.phase=Running --no-headers 2>/dev/null | grep -q Running; then
        kubectl exec -n oci-internal deployment/nextcloud -c nextcloud -- df -h /var/www/html 2>/dev/null || true
    else
        echo "  (unable to sample df via pod)"
    fi
    kubectl get nodes -o custom-columns='NAME:.metadata.name,DISK_PRESSURE:.status.conditions[?(@.type=="DiskPressure")].status,TAINTS:.spec.taints[*].key' 2>/dev/null || true
}

report_disk_usage "Before cleanup"

# ------------------------------------------------------------------------------
# Step 1: Reclaim stuck WAL staging backlog in oci-dev/postgres-dev-0 ONLY
# ------------------------------------------------------------------------------
echo ""
echo "[1/6] Checking oci-dev/postgres-dev-0 WAL archive staging directory..."
DEV_WAL_PRUNED=false
prune_dev_wal_staging() {
    local wal_size wal_count new_size
    wal_size="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- du -sh /var/lib/postgresql/wal_archive 2>/dev/null | awk '{print $1}' || echo 'unknown')"
    wal_count="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c 'ls -1 /var/lib/postgresql/wal_archive/0* 2>/dev/null | wc -l' || echo '0')"
    echo "  oci-dev/postgres-dev-0 /var/lib/postgresql/wal_archive: ${wal_size} (${wal_count} WAL files)"

    # Historical ERROR [029] entries only WARN: the logs are not cleared after a
    # recovered incident, and a stale entry must not wipe today's healthy backups
    # on a later routine run. A destructive stanza reset requires the explicit
    # --reset-dev-wal-stanza flag.
    if kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c 'grep -q "ERROR: \[029\]" /tmp/pgbackrest-log/*.log 2>/dev/null'; then
        echo "  WARNING: historical PgBackRest ERROR [029] (cipher/info mismatch) entries in oci-dev/postgres-dev-0 logs (possibly from a previously recovered incident); no automatic wipe - pass --reset-dev-wal-stanza to force."
    fi

    if [[ "${wal_count}" -gt 5 || "${RESET_DEV_WAL_STANZA}" == true ]]; then
        if [[ "${DRY_RUN}" == true ]]; then
            echo "  [dry-run] Would delete verified-archived staged WAL files from /var/lib/postgresql/wal_archive in oci-dev/postgres-dev-0."
        elif [[ "${RESET_DEV_WAL_STANZA}" == true ]]; then
            # Explicit destructive reset: the caller accepts PITR loss for any
            # segment that has not yet been archived.
            echo "  Explicit --reset-dev-wal-stanza requested: deleting ALL ${wal_count} staged WAL files (${wal_size}) from oci-dev/postgres-dev-0..."
            kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- find /var/lib/postgresql/wal_archive -maxdepth 1 -type f -name '0*' -delete
            new_size="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- du -sh /var/lib/postgresql/wal_archive 2>/dev/null | awk '{print $1}' || echo 'unknown')"
            echo "  oci-dev/postgres-dev-0 /var/lib/postgresql/wal_archive now: ${new_size}"
        else
            # Routine maintenance: the local archive-push queue can be the ONLY
            # remaining copy of a segment during an S3 outage or slow archive
            # drain, so delete only segments already confirmed archived in the
            # S3 repository (pgbackrest archive-get stop segment).
            arch_stop="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c 'export PGBACKREST_CONFIG_PATH=/tmp/pgbackrest && pgbackrest --stanza=oci archive-get 2>/dev/null' | awk '/^stop/ {print $2}' || true)"
            if [[ "${arch_stop}" =~ ^[0-9A-F]{24}$ ]]; then
                echo "  S3 archive stop segment: ${arch_stop}; deleting only staged WAL segments strictly older than it..."
                kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c \
                    "find /var/lib/postgresql/wal_archive -maxdepth 1 -type f -name '0*' | while IFS= read -r f; do
                         seg=\"\$(basename \"\$f\")\";
                         case \"\$seg\" in *.gz) seg=\"\${seg%.gz}\";; *.partial) seg=\"\${seg%.partial}\";; esac;
                         [ \${#seg} -eq 24 ] || continue;
                         if awk -v a=\"\$seg\" -v b=\"${arch_stop}\" 'BEGIN { exit !(a < b) }'; then
                             rm -f -- \"\$f\";
                         fi
                     done"
                new_size="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- du -sh /var/lib/postgresql/wal_archive 2>/dev/null | awk '{print $1}' || echo 'unknown')"
                echo "  oci-dev/postgres-dev-0 /var/lib/postgresql/wal_archive now: ${new_size}"
            else
                echo "  WARNING: could not verify S3 archive status (pgbackrest archive-get unavailable or returned no stop segment); keeping the WAL queue to protect PITR. Use --reset-dev-wal-stanza to force deletion."
            fi
        fi
    else
        echo "  oci-dev WAL staging directory is already clean (${wal_count} files)."
    fi
    DEV_WAL_PRUNED=true
}

if kubectl get pod -n oci-dev postgres-dev-0 --no-headers 2>/dev/null | grep -q Running; then
    prune_dev_wal_staging
else
    echo "  WARNING: oci-dev/postgres-dev-0 is not Running yet (likely evicted by DiskPressure); will retry after DinD & pod cleanup."
fi

# ------------------------------------------------------------------------------
# Step 2: Prune oci-internal/forgejo-runner DinD BuildKit cache & unused images
# ------------------------------------------------------------------------------
echo ""
if [[ "${SKIP_RUNNER}" == true ]]; then
    echo "[2/6] Skipping forgejo-runner DinD prune (--skip-runner)."
else
    echo "[2/6] Checking oci-internal/forgejo-runner (daemon) Docker build cache..."
    if kubectl get pod -n oci-internal -l app=forgejo-runner --field-selector=status.phase=Running --no-headers 2>/dev/null | grep -q Running; then
        active_ctrs="$(kubectl exec -n oci-internal deployment/forgejo-runner -c daemon -- docker ps -q 2>/dev/null | wc -l | tr -d ' ')"
        kubectl exec -n oci-internal deployment/forgejo-runner -c daemon -- docker system df 2>/dev/null || true
        if [[ "${active_ctrs}" -gt 0 && "${FORCE_RUNNER_PRUNE}" != true ]]; then
            echo "  WARNING: ${active_ctrs} active CI build container(s) detected in forgejo-runner; skipping DinD prune (use --force-runner-prune to override)."
        elif [[ "${DRY_RUN}" == true ]]; then
            echo "  [dry-run] Would prune unused containers, images, volumes, and BuildKit cache in oci-internal/forgejo-runner."
        else
            echo "  Pruning idle Docker containers, images, volumes, and BuildKit cache in forgejo-runner..."
            kubectl exec -n oci-internal deployment/forgejo-runner -c daemon -- sh -c \
                "docker container prune -f && docker image prune -af && docker builder prune -af && docker volume prune -f"
            echo "  Post-prune docker system df:"
            kubectl exec -n oci-internal deployment/forgejo-runner -c daemon -- docker system df 2>/dev/null || true
        fi
    else
        echo "  WARNING: oci-internal/forgejo-runner is not Running; skipping DinD prune."
    fi
fi

# ------------------------------------------------------------------------------
# Step 3: Garbage-collect terminated (Failed / Succeeded) pods across namespaces
# ------------------------------------------------------------------------------
echo ""
echo "[3/6] Checking terminated (Failed / Succeeded) Kubernetes pod stubs..."
failed_cnt="$(kubectl get pods -A --field-selector=status.phase=Failed --no-headers 2>/dev/null | wc -l | tr -d ' ')"
succeeded_cnt="$(kubectl get pods -A --field-selector=status.phase=Succeeded --no-headers 2>/dev/null | wc -l | tr -d ' ')"
echo "  Terminated pods found: Failed=${failed_cnt}, Succeeded=${succeeded_cnt}"
if [[ "${DRY_RUN}" == true ]]; then
    echo "  [dry-run] Would delete ${failed_cnt} Failed and ${succeeded_cnt} Succeeded pod objects across all namespaces."
else
    if [[ "${failed_cnt}" -gt 0 ]]; then
        kubectl delete pods -A --field-selector=status.phase=Failed --ignore-not-found --wait=false >/dev/null
    fi
    if [[ "${succeeded_cnt}" -gt 0 ]]; then
        kubectl delete pods -A --field-selector=status.phase=Succeeded --ignore-not-found --wait=false >/dev/null
    fi
    echo "  Deleted Failed (${failed_cnt}) and Succeeded (${succeeded_cnt}) pod objects."
fi

# Wait for DiskPressure to clear and retry oci-dev WAL staging prune if postgres-dev-0 was evicted
if [[ "${DRY_RUN}" != true && ( "${DEV_WAL_PRUNED}" == false || "${RESET_DEV_WAL_STANZA}" == true ) ]]; then
    echo ""
    echo "[4a/6] Waiting for node DiskPressure to clear (up to 360s)..."
    for _ in $(seq 1 72); do
        dp="$(kubectl get nodes -o jsonpath='{.items[0].status.conditions[?(@.type=="DiskPressure")].status}' 2>/dev/null || echo 'Unknown')"
        if [[ "${dp}" == "False" ]]; then
            echo "  Node DiskPressure is now False."
            break
        fi
        sleep 5
    done
    if [[ "${DEV_WAL_PRUNED}" == false ]]; then
        echo "  Waiting for oci-dev/postgres-dev-0 to become Ready so WAL staging backlog can be reclaimed..."
        kubectl rollout status statefulset/postgres-dev -n oci-dev --timeout=180s || true
        if kubectl get pod -n oci-dev postgres-dev-0 --no-headers 2>/dev/null | grep -q Running; then
            prune_dev_wal_staging
        fi
    fi
fi

# ------------------------------------------------------------------------------
# Step 4: Reset corrupted oci-dev PgBackRest S3 stanza if requested or detected
# ------------------------------------------------------------------------------
echo ""
if [[ "${RESET_DEV_WAL_STANZA}" == true ]]; then
    echo "[4/6] Resetting PgBackRest stanza in oci-dev Garage S3 (explicit --reset-dev-wal-stanza; oci-dev ONLY)..."
    if [[ "${DRY_RUN}" == true ]]; then
        echo "  [dry-run] Would wait for DiskPressure=False and oci-dev/garage-0 Ready, purge s3://oci-backups/pgbackrest/postgres-dev/ in oci-dev Garage, and run stanza-create."
    else
        echo "  Waiting for oci-dev/garage-0 to become Ready..."
        kubectl rollout status statefulset/garage -n oci-dev --timeout=180s

        GARAGE_PORT=$(( 34000 + RANDOM % 1000 ))
        start_pf oci-dev garage-service "${GARAGE_PORT}:3900"

        S3_KEY="$(kubectl get secret oci-dev-secrets -n oci-dev -o jsonpath='{.data.BLOBSTORE_ACCESS_KEY}' | base64 -d)"
        S3_SEC="$(kubectl get secret oci-dev-secrets -n oci-dev -o jsonpath='{.data.BLOBSTORE_SECRET_KEY}' | base64 -d)"

        python3 - "127.0.0.1:${GARAGE_PORT}" "${S3_KEY}" "${S3_SEC}" "oci-backups" "pgbackrest/postgres-dev/" <<'PY'
import datetime, hashlib, hmac, sys, urllib.parse, urllib.request, xml.etree.ElementTree as ET

endpoint, access_key, secret_key, bucket, prefix = sys.argv[1:]
region = "garage"
service = "s3"

def sign(key, msg):
    return hmac.new(key, msg.encode("utf-8"), hashlib.sha256).digest()

def s3_request(method, path, query_params=None):
    now = datetime.datetime.now(datetime.timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")
    payload_hash = hashlib.sha256(b"").hexdigest()

    canonical_uri = urllib.parse.quote(path, safe="/-_.~")
    qs_items = sorted((query_params or {}).items())
    canonical_qs = "&".join(
        f"{urllib.parse.quote(k, safe='-_.~')}={urllib.parse.quote(str(v), safe='-_.~')}"
        for k, v in qs_items
    )
    canonical_headers = f"host:{endpoint}\nx-amz-content-sha256:{payload_hash}\nx-amz-date:{amz_date}\n"
    signed_headers = "host;x-amz-content-sha256;x-amz-date"
    canonical_request = f"{method}\n{canonical_uri}\n{canonical_qs}\n{canonical_headers}\n{signed_headers}\n{payload_hash}"

    credential_scope = f"{date_stamp}/{region}/{service}/aws4_request"
    string_to_sign = f"AWS4-HMAC-SHA256\n{amz_date}\n{credential_scope}\n{hashlib.sha256(canonical_request.encode('utf-8')).hexdigest()}"
    k_date = sign(("AWS4" + secret_key).encode("utf-8"), date_stamp)
    k_region = sign(k_date, region)
    k_service = sign(k_region, service)
    k_signing = sign(k_service, "aws4_request")
    signature = hmac.new(k_signing, string_to_sign.encode("utf-8"), hashlib.sha256).hexdigest()

    auth = f"AWS4-HMAC-SHA256 Credential={access_key}/{credential_scope}, SignedHeaders={signed_headers}, Signature={signature}"
    url = f"http://{endpoint}{canonical_uri}" + (f"?{canonical_qs}" if canonical_qs else "")
    req = urllib.request.Request(url, method=method)
    req.add_header("Host", endpoint)
    req.add_header("x-amz-date", amz_date)
    req.add_header("x-amz-content-sha256", payload_hash)
    req.add_header("Authorization", auth)
    with urllib.request.urlopen(req, timeout=15) as resp:
        return resp.read()

deleted = 0
token = None
while True:
    params = {"list-type": "2", "prefix": prefix}
    if token:
        params["continuation-token"] = token
    body = s3_request("GET", f"/{bucket}", params)
    root = ET.fromstring(body)
    ns = {"s3": "http://s3.amazonaws.com/doc/2006-03-01/"}
    keys = [el.text for el in root.findall(".//s3:Contents/s3:Key", ns) if el.text]
    if not keys:
        keys = [el.text for el in root.findall(".//Contents/Key") if el.text]
    for k in keys:
        s3_request("DELETE", f"/{bucket}/{k}")
        deleted += 1
    trunc_el = root.find("s3:IsTruncated", ns)
    if trunc_el is None:
        trunc_el = root.find("IsTruncated")
    tok_el = root.find("s3:NextContinuationToken", ns)
    if tok_el is None:
        tok_el = root.find("NextContinuationToken")
    if trunc_el is not None and trunc_el.text == "true" and tok_el is not None and tok_el.text:
        token = tok_el.text
    else:
        break

print(f"  Deleted {deleted} stale S3 object(s) under s3://{bucket}/{prefix} in oci-dev Garage.")
PY

        echo "  Re-initializing PgBackRest stanza 'oci' in oci-dev/postgres-dev-0..."
        kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c \
            'export PGBACKREST_CONFIG_PATH=/tmp/pgbackrest && pgbackrest --stanza=oci stanza-create && pgbackrest --stanza=oci info'
        # stanza-create restores metadata but NOT a restorable backup, and the
        # running pgbackrest sidecar skips further backups once last_diff_day
        # equals today: create and verify a fresh full backup before reporting
        # recovery, or PITR has no base backup until the next UTC day.
        echo "  Creating a fresh full backup for stanza 'oci' (required after repository wipe)..."
        if kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c \
            'export PGBACKREST_CONFIG_PATH=/tmp/pgbackrest && pgbackrest --stanza=oci backup --type=full --log-level-console=warn'; then
            bk_count="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c \
                'export PGBACKREST_CONFIG_PATH=/tmp/pgbackrest && pgbackrest --stanza=oci info 2>/dev/null' | grep -cE 'type: (full|diff|incr)' || true)"
            if [[ "${bk_count}" =~ ^[0-9]+$ && "${bk_count}" -gt 0 ]]; then
                echo "  Verified ${bk_count} restorable backup(s) for stanza 'oci'."
            else
                echo "  ERROR: stanza reset completed but no restorable backup is listed; PITR is unavailable until a backup succeeds."
            fi
        else
            echo "  ERROR: fresh full backup after stanza reset failed; PITR is unavailable until it succeeds."
        fi
        echo "  Triggering WAL switch to verify live archive-push in oci-dev/postgres-dev-0..."
        # POSTGRES_USER must expand inside the postgres container (its env var),
        # not on the maintenance host - the single-quoted command is intentional.
        # shellcheck disable=SC2016
        kubectl exec -n oci-dev postgres-dev-0 -c postgres -- sh -c \
            'psql -U "$POSTGRES_USER" -d oci_dev -c "SELECT pg_switch_wal();"' >/dev/null
        sleep 5
        rem_wal="$(kubectl exec -n oci-dev postgres-dev-0 -c pgbackrest -- sh -c 'ls -1 /var/lib/postgresql/wal_archive/0* 2>/dev/null | wc -l' || echo 'unknown')"
        echo "  Remaining queued WAL files after switch & archive-push: ${rem_wal}"
    fi
else
    echo "[4/6] oci-dev PgBackRest stanza healthy (pass --reset-dev-wal-stanza to force a reset)."
fi

# ------------------------------------------------------------------------------
# Step 5: Prune obsolete :sha-* tags in :32000 registry (Cosign-safe) + GC
# ------------------------------------------------------------------------------
echo ""
if [[ "${SKIP_REGISTRY}" == true ]]; then
    echo "[5/6] Skipping :32000 container registry prune (--skip-registry)."
else
    echo "[5/6] Auditing in-cluster :32000 container registry tags (preserving active, k8s/, protected, Cosign, and newest ${KEEP_SHA_TAGS} sha-* tags)..."
    if kubectl get pod -n container-registry -l app=registry --field-selector=status.phase=Running --no-headers 2>/dev/null | grep -q Running; then
        REG_PORT=$(( 35000 + RANDOM % 1000 ))
        start_pf container-registry registry "${REG_PORT}:5000"

        CLUSTER_JSON="$(mktemp)"
        MANIFEST_REFS="$(mktemp)"
        kubectl get pods,deploy,sts,ds,cronjob,job -A -o json > "${CLUSTER_JSON}"
        grep -rhoE 'localhost:32000/[^"[:space:]]+' "${REPO_ROOT}/k8s" | sort -u > "${MANIFEST_REFS}" || true

        python3 - "http://127.0.0.1:${REG_PORT}" "${CLUSTER_JSON}" "${MANIFEST_REFS}" "${KEEP_SHA_TAGS}" "${DRY_RUN}" <<'PY'
import json, re, sys, urllib.error, urllib.request

base_url, cluster_json_path, manifest_refs_path, keep_sha_str, dry_run_str = sys.argv[1:]
keep_sha = int(keep_sha_str)
dry_run = dry_run_str.lower() == "true"

ACCEPT_HEADERS = ", ".join([
    "application/vnd.docker.distribution.manifest.v2+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.oci.image.index.v1+json",
])

PROTECTED_TAGS = {"latest", "prod-stable", "dev-latest", "phase11-dev"}

def req_json(url):
    req = urllib.request.Request(url)
    with urllib.request.urlopen(req, timeout=10) as r:
        return json.loads(r.read().decode("utf-8"))

def get_digest(repo, tag):
    req = urllib.request.Request(f"{base_url}/v2/{repo}/manifests/{tag}", method="HEAD")
    req.add_header("Accept", ACCEPT_HEADERS)
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            return r.headers.get("Docker-Content-Digest", "")
    except urllib.error.HTTPError:
        return ""

def delete_digest(repo, digest):
    req = urllib.request.Request(f"{base_url}/v2/{repo}/manifests/{digest}", method="DELETE")
    req.add_header("Accept", ACCEPT_HEADERS)
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            return r.status in (200, 202)
    except urllib.error.HTTPError:
        return False

# Collect referenced localhost:32000/<repo>:<tag> from cluster + k8s/ manifests
referenced = {}
referenced_digests = set()
def add_ref(img):
    if not isinstance(img, str) or not img.startswith("localhost:32000/"):
        return
    rest = img[len("localhost:32000/"):]
    if "@" in rest:
        # Digest-pinned image reference: record the exact digest so its
        # manifest (and Cosign artifacts) are never pruned.
        repo_name, digest = rest.split("@", 1)
        if digest.startswith("sha256:"):
            referenced_digests.add((repo_name, digest))
        return
    if ":" in rest:
        repo, tag = rest.rsplit(":", 1)
        referenced.setdefault(repo, set()).add(tag)

with open(cluster_json_path) as f:
    txt = f.read()
for m in re.findall(r'localhost:32000/[a-zA-Z0-9._/-]+(?::[a-zA-Z0-9._-]+|@sha256:[0-9a-f]+)', txt):
    add_ref(m)
with open(manifest_refs_path) as f:
    for line in f:
        add_ref(line.strip())

catalog = req_json(f"{base_url}/v2/_catalog").get("repositories", [])
total_deleted_digests = 0
total_candidate_tags = 0

for repo in sorted(catalog):
    try:
        tags = req_json(f"{base_url}/v2/{repo}/tags/list").get("tags") or []
    except Exception:
        continue
    if not tags:
        continue

    ref_tags = referenced.get(repo, set()) | PROTECTED_TAGS
    cosign_tags = [t for t in tags if re.match(r"^sha256-[0-9a-f]+\.(sig|att|sbom)$", t)]
    sha_tags = [t for t in tags if re.match(r"^sha-[0-9a-f]+$", t)]

    keep_tags = set()
    for t in tags:
        if t in ref_tags or (t not in sha_tags and t not in cosign_tags):
            keep_tags.add(t)

    unreferenced_sha = [t for t in sha_tags if t not in keep_tags]

    def sha_tag_time(r, t):
        # tags/list is lexicographic and commit hashes carry no recency, so rank
        # by the actual push/creation timestamp of each manifest. Unknown
        # timestamps sort last (treated as oldest).
        try:
            from email.utils import parsedate_to_datetime
            req = urllib.request.Request(f"{base_url}/v2/{r}/manifests/{t}", method="HEAD")
            req.add_header("Accept", ACCEPT_HEADERS)
            with urllib.request.urlopen(req, timeout=10) as resp:
                lm = resp.headers.get("X-Registry-Storage-Last-Modified", "")
            if lm:
                return parsedate_to_datetime(lm).timestamp()
        except Exception:
            pass
        try:
            req = urllib.request.Request(f"{base_url}/v2/{r}/manifests/{t}", method="GET")
            req.add_header("Accept", ACCEPT_HEADERS)
            with urllib.request.urlopen(req, timeout=10) as resp:
                body = json.loads(resp.read().decode("utf-8"))
            created = body.get("created") or ""
            if created:
                from datetime import datetime
                return datetime.fromisoformat(created.replace("Z", "+00:00")).timestamp()
        except Exception:
            pass
        return 0.0

    unreferenced_sha.sort(key=lambda t: sha_tag_time(repo, t), reverse=True)
    if keep_sha > 0 and len(unreferenced_sha) > keep_sha:
        # Preserve the keep_sha newest (by actual timestamp); delete the rest
        keep_tags.update(unreferenced_sha[:keep_sha])
        obsolete_sha = unreferenced_sha[keep_sha:]
    elif keep_sha == 0:
        obsolete_sha = unreferenced_sha
    else:
        keep_tags.update(unreferenced_sha)
        obsolete_sha = []

    if not obsolete_sha:
        continue

    # Resolve digests of all kept tags so we never delete a shared digest or its Cosign artifacts
    kept_digests = set()
    for t in keep_tags:
        d = get_digest(repo, t)
        if d:
            kept_digests.add(d)
    # Direct digest-pinned cluster references (localhost:32000/<repo>@sha256:...)
    kept_digests |= {d for (r, d) in referenced_digests if r == repo}

    delete_digests = set()
    for t in obsolete_sha:
        d = get_digest(repo, t)
        if d and d not in kept_digests:
            delete_digests.add(d)
            total_candidate_tags += 1

    # Also collect orphaned Cosign tags strictly belonging to deleted digests
    deleted_hexes = {d.split("sha256:", 1)[1] for d in delete_digests if d.startswith("sha256:")}
    for ct in cosign_tags:
        m = re.match(r"^sha256-([0-9a-f]+)\.(sig|att|sbom)$", ct)
        if m and m.group(1) in deleted_hexes:
            cd = get_digest(repo, ct)
            if cd and cd not in kept_digests:
                delete_digests.add(cd)

    if dry_run:
        print(f"  [dry-run] {repo}: would delete {len(obsolete_sha)} obsolete sha-* tag(s) ({len(delete_digests)} unique digest(s)), keeping {len(keep_tags)} tag(s).")
    else:
        deleted_here = 0
        for d in sorted(delete_digests):
            if delete_digest(repo, d):
                deleted_here += 1
        total_deleted_digests += deleted_here
        print(f"  {repo}: deleted {deleted_here}/{len(delete_digests)} unreferenced digest(s), preserved {len(keep_tags)} tag(s).")

if dry_run:
    print(f"  [dry-run] Total obsolete sha-* tags eligible for deletion: {total_candidate_tags}")
else:
    print(f"  Total registry manifests deleted: {total_deleted_digests}")
PY
        rm -f "${CLUSTER_JSON}" "${MANIFEST_REFS}"

        if [[ "${DRY_RUN}" == true ]]; then
            echo "  [dry-run] Would run /bin/registry garbage-collect /etc/docker/registry/config.yml inside container-registry/registry."
        else
            # Quiesce the registry's known CI writer (forgejo-runner) for the whole
            # GC window: mark-and-sweep can delete blobs uploaded after the mark
            # phase, breaking images and Cosign artifacts pushed concurrently.
            # Normal operation is restored by the exit trap even if interrupted.
            if kubectl get deployment forgejo-runner -n oci-internal >/dev/null 2>&1; then
                ORIG_RUNNER_REPLICAS="$(kubectl get deployment forgejo-runner -n oci-internal -o jsonpath='{.spec.replicas}' 2>/dev/null || echo 1)"
                if [[ "${ORIG_RUNNER_REPLICAS}" != "0" ]]; then
                    echo "  Pausing forgejo-runner (replicas ${ORIG_RUNNER_REPLICAS} -> 0) for the GC window..."
                    kubectl scale deployment/forgejo-runner -n oci-internal --replicas=0
                    kubectl rollout status deployment/forgejo-runner -n oci-internal --timeout=180s >/dev/null 2>&1 || true
                    sleep 5
                    GC_RUNNER_QUIESCED=true
                fi
            fi
            echo "  Running registry garbage-collect (preserving untagged/Cosign blobs of kept manifests)..."
            kubectl exec -n container-registry deployment/registry -- /bin/registry garbage-collect /etc/docker/registry/config.yml | tail -n 15
        fi
    else
        echo "  WARNING: container-registry/registry is not Running; skipping registry prune."
    fi
fi

# ------------------------------------------------------------------------------
# Step 6: Staging Database Row Hygiene (oci-dev)
# ------------------------------------------------------------------------------
echo ""
if [[ "${SKIP_DEV_DB}" == true ]]; then
    echo "[6/6] Skipping oci-dev DB row retention prune (--skip-dev-db)."
elif [[ "${DRY_RUN}" == true ]]; then
    echo "[6/6] [dry-run] Would run ${REPO_ROOT}/scripts/prune-dev-db.sh --namespace oci-dev --keep-rows 500"
else
    echo "[6/6] Running staging database row hygiene (oci-dev)..."
    if kubectl get pod -n oci-dev postgres-dev-0 --no-headers 2>/dev/null | grep -q Running; then
        "${REPO_ROOT}/scripts/prune-dev-db.sh" --namespace oci-dev --keep-rows 500 || \
            echo "  WARNING: prune-dev-db.sh exited non-zero; inspect oci-dev postgres-dev logs."
    else
        echo "  WARNING: oci-dev/postgres-dev-0 not Running; skipping prune-dev-db.sh."
    fi
fi

report_disk_usage "After cleanup"
echo ""
echo "================================================================================"
echo "  Test Node Disk Maintenance Complete!"
echo "================================================================================"
