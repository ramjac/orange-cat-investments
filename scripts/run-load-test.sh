#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

# Phase 12 (7.48): edge traffic terminates on Envoy Gateway at standard
# :80/:443 after the MicroK8s nginx-ingress retirement. All URLs below use the
# https:// scheme; the simulator dials *.oci.local through OCI_INGRESS_IP while
# preserving SNI/Host, so load reaches the Envoy :443 listener directly.
TARGET_HOST="${1:-192.168.1.246}"
CONCURRENCY="${2:-32}"
DURATION_SECONDS="${3:-600}"
TOKENS_FILE="${TOKENS_FILE:-${REPO_ROOT}/forgejo-sim-tokens.json}"
FORGEJO_URL="${FORGEJO_URL:-https://forgejo.oci.local}"
BROKER_URL="${BROKER_URL:-https://broker-api-dev.sim.oci.local}"
BANK_URL="${BANK_URL:-https://bank-api-dev.sim.oci.local}"
BFF_URL="${BFF_URL:-https://dev.api.oci.local}"
CUST_BFF_URL="${CUST_BFF_URL:-https://dev.api.oci.local}"
MAILPIT_URL="${MAILPIT_URL:-https://dev.mail.oci.local}"
export MAILPIT_URL

# Phase 12 (7.52): firmware OTA actions sign release payloads with this ECDSA
# key. When unset (or unreadable) the simulator fails bob_publish_and_rollout_firmware
# fast instead of publishing unsigned releases that oci-worker would reject
# into events.facilities.ota_triggered.v1.dlq.
export COSIGN_KEY_FILE="${COSIGN_KEY_FILE:-}"
# Phase 18 (7.71): auto-detect the workstation key provisioned by
# scripts/generate-cosign-sim-key.sh.
if [[ -z "${COSIGN_KEY_FILE}" && -f "${REPO_ROOT}/.cosign-sim.key" ]]; then
    COSIGN_KEY_FILE="${REPO_ROOT}/.cosign-sim.key"
    export COSIGN_KEY_FILE
fi
if [[ -z "${COSIGN_KEY_FILE}" ]]; then
    echo "WARNING: COSIGN_KEY_FILE is unset; bob_publish_and_rollout_firmware will fail fast (unsigned releases are refused)." >&2
elif [[ ! -f "${COSIGN_KEY_FILE}" ]]; then
    echo "WARNING: COSIGN_KEY_FILE=${COSIGN_KEY_FILE} not found; bob_publish_and_rollout_firmware will fail fast." >&2
fi

# Phase 18 (7.71): pre-flight node telemetry. metrics-server must be enabled
# (microk8s enable metrics-server) for the runbook's per-node CPU/memory capture.
if command -v kubectl >/dev/null 2>&1 && ! kubectl top nodes >/dev/null 2>&1; then
    echo "WARNING: 'kubectl top nodes' failed - enable metrics-server on the target cluster (microk8s enable metrics-server); node CPU/memory telemetry will be unavailable." >&2
fi

SIMULATOR_BIN="/tmp/simulator"
sim_stale=1
if [[ -x "${SIMULATOR_BIN}" ]]; then
    # Rebuild whenever any simulation source is newer than the cached binary,
    # so a stale driver cannot silently run an old build.
    newest_src=$(find "${REPO_ROOT}/simulation" -name '*.go' -newer "${SIMULATOR_BIN}" 2>/dev/null | head -1)
    [[ -z "${newest_src}" ]] && sim_stale=0
fi
if [[ "${sim_stale}" -eq 1 ]]; then
    echo "Building simulation driver binary..."
    if command -v go >/dev/null 2>&1; then
        go build -o "${SIMULATOR_BIN}" "${REPO_ROOT}/simulation/cmd/simulator"
    elif [[ -x "/home/ramjac/.local/bin/go" ]]; then
        /home/ramjac/.local/bin/go build -o "${SIMULATOR_BIN}" "${REPO_ROOT}/simulation/cmd/simulator"
    fi
fi

echo "================================================================================"
echo "  Orange Cat Investments (OCI) - External Cluster Load Test"
echo "================================================================================"
echo "Target Cluster Ingress : ${TARGET_HOST}:443 (Envoy Gateway / oci-edge-gateway)"
echo "Concurrency Workers    : ${CONCURRENCY} parallel instances"
echo "Duration               : ${DURATION_SECONDS} seconds ($(( DURATION_SECONDS / 60 )) minutes)"
echo "Mode                   : Live ingress traffic against oci-dev & external-sim"
echo "Mailpit API            : ${MAILPIT_URL}"
echo "Cosign Key File        : ${COSIGN_KEY_FILE:-<unset, firmware OTA action will fail>}"
echo "Start Time             : $(date -u '+%Y-%m-%d %H:%M:%S UTC')"
echo "================================================================================"

START_EPOCH=$(date +%s)
END_EPOCH=$(( START_EPOCH + DURATION_SECONDS ))

LOG_DIR="/tmp/oci_load_test"
mkdir -p "${LOG_DIR}"
rm -f "${LOG_DIR}"/*.log

pids=()

for i in $(seq 1 "${CONCURRENCY}"); do
    (
        worker_id="$i"
        worker_log="${LOG_DIR}/worker_${worker_id}.log"
        worker_tokens="${LOG_DIR}/tokens_${worker_id}.json"
        if [[ -n "${TOKENS_FILE}" && -f "${TOKENS_FILE}" ]]; then
            cp "${TOKENS_FILE}" "${worker_tokens}"
        else
            rm -f "${worker_tokens}"
        fi
        iter=0
        while [ "$(date +%s)" -lt "${END_EPOCH}" ]; do
            iter=$(( iter + 1 ))
            extra_args=()
            if [[ -f "${worker_tokens}" ]]; then
                extra_args+=("-tokens-file" "${worker_tokens}")
            fi
            if [[ -n "${FORGEJO_URL}" ]]; then
                extra_args+=("-forgejo-url" "${FORGEJO_URL}")
            fi
            if [[ -n "${BROKER_URL}" ]]; then
                extra_args+=("-broker-url" "${BROKER_URL}")
            fi
            if [[ -n "${BANK_URL}" ]]; then
                extra_args+=("-bank-url" "${BANK_URL}")
            fi
            OCI_INGRESS_IP="${TARGET_HOST}" "${SIMULATOR_BIN}" \
                -mode live \
                -bff-url "${BFF_URL}" \
                -cust-bff-url "${CUST_BFF_URL}" \
                "${extra_args[@]}" \
                -delay 20 \
                -verbose=false >> "${worker_log}" 2>&1 || true
        done
        echo "Worker ${worker_id} finished ${iter} iterations." >> "${worker_log}"
    ) &
    pids+=($!)
done

echo "All ${CONCURRENCY} workers dispatched. Running sustained load test..."

# Wait for all workers to complete
for pid in "${pids[@]}"; do
    wait "${pid}" || true
done

ACTUAL_END_EPOCH=$(date +%s)
TOTAL_ELAPSED=$(( ACTUAL_END_EPOCH - START_EPOCH ))

echo ""
echo "================================================================================"
echo "  Load Test Completed!"
echo "================================================================================"
echo "Total Elapsed Time   : ${TOTAL_ELAPSED} seconds"
echo "Worker Logs Directory: ${LOG_DIR}"
TOTAL_RUNS=$(grep -c "Simulation Execution Summary" "${LOG_DIR}"/*.log 2>/dev/null | awk -F: '{s+=$2} END {print s}' || echo 0)
TOTAL_ACTIONS=$(grep "Total Actions Executed" "${LOG_DIR}"/*.log 2>/dev/null | awk '{s+=$NF} END {print s}' || echo 0)
SUCCESSFUL_ACTIONS=$(grep "Successful Actions" "${LOG_DIR}"/*.log 2>/dev/null | awk '{s+=$NF} END {print s}' || echo 0)
echo "Total Completed Runs : ${TOTAL_RUNS}"
echo "Total Live Actions   : ${TOTAL_ACTIONS}"
echo "Successful Actions   : ${SUCCESSFUL_ACTIONS}"
echo "================================================================================"
