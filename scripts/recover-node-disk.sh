#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# Orange Cat Investments (OCI) - Host-Level Test Node Disk Recovery (Phase 17)
# ==============================================================================
# Reclaims disk space directly on the test node (e.g., thinker) over SSH with
# host sudo ONLY. Unlike scripts/prune-test-node.sh, this path never depends on
# workload pods being schedulable or Running: it breaks the DiskPressure
# chicken-and-egg where the kubelet evicts the very pods that hold or reclaim
# the bloat (runbook test-node-disk-maintenance.md sections 4-5).
#
# Host-level reclaim steps (all idempotent):
#   1. systemd journal vacuum to 500 MB.
#   2. Removal of disabled prior snap revisions.
#   3. apt package cache clean.
#   4. Stale rotated/compressed logs older than 7 days.
#   5. Orphan kubelet pod-log directories (best effort: pod UIDs are
#      cross-checked against every pod still present in the API in any
#      phase, via the local API server, which is a system-cluster-critical
#      static pod and survives eviction storms; the step is skipped entirely
#      when the API cannot be reached).
#
# It NEVER touches PVC data, PGDATA, registry blobs, or S3 objects. Pod-level
# and cluster-level reclamation (WAL staging, registry GC, pod stub GC) remain
# the job of scripts/prune-test-node.sh once pods can be scheduled again.
# ==============================================================================

JOURNAL_VACUUM_SIZE="500M"
ROTATED_LOG_MAX_AGE_DAYS=7
POD_LOG_MIN_AGE_MINUTES=60

DRY_RUN=false
ASSUME_YES=false
SKIP_POD_LOGS=false

usage() {
    cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Run directly on the test node (e.g., via 'ssh ramjac@thinker'). Requires sudo
for host-level cleanup; you will be prompted for the sudo password (TTY).

Options:
  --dry-run            Report reclaimable space without modifying the host
  --yes                Skip the interactive confirmation prompt
  --skip-pod-logs      Skip orphan kubelet pod-log directory cleanup
  -h, --help           Show this help
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --dry-run) DRY_RUN=true; shift ;;
        --yes|-y) ASSUME_YES=true; shift ;;
        --skip-pod-logs) SKIP_POD_LOGS=true; shift ;;
        -h|--help) usage; exit 0 ;;
        *) echo "ERROR: Unknown argument: $1" >&2; usage; exit 1 ;;
    esac
done

if [[ "$(uname -s)" != "Linux" ]]; then
    echo "ERROR: this script must run on the Linux test node itself (via SSH)." >&2
    exit 1
fi

if ! command -v df >/dev/null 2>&1; then
    echo "ERROR: df not available." >&2
    exit 1
fi

avail_bytes() {
    df --output=avail -B1 / | tail -n 1 | tr -d ' '
}

human() {
    awk -v b="$1" 'BEGIN {
        if (b >= 1073741824) printf "%.1f GiB", b / 1073741824;
        else if (b >= 1048576) printf "%.1f MiB", b / 1048576;
        else printf "%d B", b;
    }'
}

echo "=== OCI host-level disk recovery (Phase 17 / 7.68) ==="
echo "Host: $(hostname)   Mode: $([[ "${DRY_RUN}" == true ]] && echo DRY-RUN || echo LIVE)"
echo ""
echo "--- Current root filesystem ---"
df -h /
echo ""

# ---------------------------------------------------------------------------
# Privileges: sudo is required for host cleanup. Prompt once up front so the
# password is asked interactively (non-interactive sudo on thinker needs a
# TTY password and would otherwise fail mid-script).
# ---------------------------------------------------------------------------
SUDO=""
if [[ "$(id -u)" -ne 0 ]]; then
    if ! command -v sudo >/dev/null 2>&1; then
        echo "ERROR: not root and sudo is unavailable." >&2
        exit 1
    fi
    echo "This script needs sudo for host-level cleanup."
    if ! sudo -v; then
        echo "ERROR: sudo authentication failed." >&2
        exit 1
    fi
    SUDO="sudo"
fi

if [[ "${DRY_RUN}" != true && "${ASSUME_YES}" != true ]]; then
    read -r -p "Proceed with host-level disk reclaim on $(hostname)? [y/N] " reply
    case "${reply}" in
        [yY]|[yY][eE][sS]) ;;
        *) echo "Aborted."; exit 0 ;;
    esac
    echo ""
fi

TOTAL_BEFORE="$(avail_bytes)"
STEP_REPORT=""

run_step() {
    local name="$1"; shift
    local before after reclaimed
    before="$(avail_bytes)"
    if [[ "${DRY_RUN}" == true ]]; then
        STEP_REPORT+="  [dry-run] ${name}: skipped"$'\n'
        return 0
    fi
    echo "--- ${name} ---"
    if "$@"; then
        after="$(avail_bytes)"
        reclaimed=$((after - before))
        if (( reclaimed < 0 )); then reclaimed=0; fi
        STEP_REPORT+="  ${name}: reclaimed $(human "${reclaimed}")"$'\n'
        echo "  reclaimed: $(human "${reclaimed}")"
    else
        STEP_REPORT+="  ${name}: FAILED (continuing with remaining steps)"$'\n'
        echo "  step failed; continuing" >&2
    fi
    echo ""
}

# ---------------------------------------------------------------------------
# Step 1: systemd journal vacuum
# ---------------------------------------------------------------------------
journal_vacuum() {
    if command -v journalctl >/dev/null 2>&1; then
        ${SUDO} journalctl --vacuum-size="${JOURNAL_VACUUM_SIZE}" || true
    else
        echo "  journalctl not present; skipping"
    fi
}

# ---------------------------------------------------------------------------
# Step 2: disabled snap revisions
# ---------------------------------------------------------------------------
snap_cleanup() {
    if ! command -v snap >/dev/null 2>&1; then
        echo "  snap not present; skipping"
        return 0
    fi
    local removed=0
    while read -r snapname rev; do
        [[ -z "${snapname}" || -z "${rev}" ]] && continue
        echo "  removing disabled snap revision: ${snapname} (${rev})"
        if ${SUDO} snap remove "${snapname}" --revision="${rev}"; then
            removed=$((removed + 1))
        fi
    done < <(snap list --all 2>/dev/null | awk '/disabled/{print $1, $3}')
    if (( removed == 0 )); then
        echo "  no disabled snap revisions"
    fi
}

# ---------------------------------------------------------------------------
# Step 3: apt package cache
# ---------------------------------------------------------------------------
apt_clean() {
    if command -v apt-get >/dev/null 2>&1; then
        ${SUDO} apt-get clean || true
    else
        echo "  apt-get not present; skipping"
    fi
}

# ---------------------------------------------------------------------------
# Step 4: stale rotated/compressed logs (never the active log files)
# ---------------------------------------------------------------------------
stale_logs() {
    ${SUDO} find /var/log -xdev -type f \
        \( -name '*.gz' -o -name '*.old' -o -name '*.[0-9]' -o -name '*-yesterday' \) \
        -mtime "+${ROTATED_LOG_MAX_AGE_DAYS}" -print -delete 2>/dev/null | sed 's/^/  deleted: /' || true
    ${SUDO} find /var/log -xdev -type f -name 'syslog-*' \
        -mtime "+${ROTATED_LOG_MAX_AGE_DAYS}" -print -delete 2>/dev/null | sed 's/^/  deleted: /' || true
}

# ---------------------------------------------------------------------------
# Step 5: orphan kubelet pod-log directories (best effort, read-only API check)
# ---------------------------------------------------------------------------
pod_logs() {
    if [[ ! -d /var/log/pods ]]; then
        echo "  /var/log/pods not present; skipping"
        return 0
    fi

    local kubectl_cmd=""
    if command -v microk8s >/dev/null 2>&1 && microk8s kubectl version --client >/dev/null 2>&1; then
        kubectl_cmd="microk8s kubectl"
    elif command -v kubectl >/dev/null 2>&1; then
        kubectl_cmd="kubectl"
    fi
    if [[ -z "${kubectl_cmd}" ]]; then
        echo "  no kubectl client available; skipping orphan pod-log cleanup"
        return 0
    fi

    # Protect every pod UID still present in the API, in any phase: a
    # Pending pod can run long-lived init containers and an Unknown pod may
    # still have active containers writing nested logs while the root
    # directory mtime is already old, so a Running-only filter could delete
    # live logs.
    local live_uids
    if ! live_uids="$(${kubectl_cmd} get pods -A -o jsonpath='{range .items[*]}{.metadata.uid}{"\n"}{end}' 2>/dev/null)"; then
        echo "  Kubernetes API not reachable; skipping orphan pod-log cleanup (retry after the control plane recovers)"
        return 0
    fi

    local removed=0 scanned=0
    while IFS= read -r poddir; do
        scanned=$((scanned + 1))
        local dirname uid
        dirname="$(basename "${poddir}")"
        uid="${dirname##*_}"
        # Directory naming is <namespace>_<pod>_<uid>; only act on UUID-shaped
        # suffixes so unexpected directory names are never touched.
        if ! [[ "${uid}" =~ ^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$ ]]; then
            continue
        fi
        if grep -qxF "${uid}" <<<"${live_uids}"; then
            continue
        fi
        # Never race a pod that is still being created: require the directory
        # to be older than the minimum age.
        if [[ -n "$(find "${poddir}" -maxdepth 0 -mmin "+${POD_LOG_MIN_AGE_MINUTES}" 2>/dev/null)" ]]; then
            echo "  removing orphan pod logs: ${dirname}"
            if ${SUDO} rm -rf -- "${poddir}"; then
                removed=$((removed + 1))
            fi
        fi
    done < <(find /var/log/pods -mindepth 1 -maxdepth 1 -type d 2>/dev/null)

    # Drop dangling /var/log/containers symlinks pointing at removed logs.
    if [[ -d /var/log/containers ]]; then
        ${SUDO} find /var/log/containers -xtype l -delete 2>/dev/null || true
    fi
    echo "  scanned ${scanned} pod-log dirs, removed ${removed} orphan dirs"
}

if [[ "${DRY_RUN}" == true ]]; then
    echo "--- Dry run: reporting top consumers under / (depth 2, may take a minute) ---"
    ${SUDO} du -x -h -d 2 / 2>/dev/null | sort -rh | head -n 15 || true
    echo ""
fi

run_step "systemd journal vacuum (${JOURNAL_VACUUM_SIZE})" journal_vacuum
run_step "disabled snap revision removal" snap_cleanup
run_step "apt package cache clean" apt_clean
run_step "stale rotated logs (> ${ROTATED_LOG_MAX_AGE_DAYS}d)" stale_logs
if [[ "${SKIP_POD_LOGS}" != true ]]; then
    run_step "orphan kubelet pod-log directories" pod_logs
fi

TOTAL_AFTER="$(avail_bytes)"
RECLAIMED=$((TOTAL_AFTER - TOTAL_BEFORE))
if (( RECLAIMED < 0 )); then RECLAIMED=0; fi

echo "=== Recovery summary ==="
printf '%s' "${STEP_REPORT}"
echo "Root filesystem free before: $(human "${TOTAL_BEFORE}")"
echo "Root filesystem free after:  $(human "${TOTAL_AFTER}")"
echo "Total reclaimed this run:    $(human "${RECLAIMED}")"
echo ""
echo "Next steps (runbook test-node-disk-maintenance.md):"
echo "  1. kubectl describe node <node> | grep -A 8 Conditions:   (DiskPressure should clear)"
echo "  2. Once pods reschedule, run ./scripts/prune-test-node.sh from the workstation for"
echo "     cluster-level reclamation (WAL staging, registry GC, pod stubs)."
echo "  3. If saturation recurs, verify the NodeFilesystemAlmostFree alert fired at 80%"
echo "     (k8s/monitoring/prometheus.yaml) and consider the one-time root LV expansion"
echo "     (runbook section 3.2)."