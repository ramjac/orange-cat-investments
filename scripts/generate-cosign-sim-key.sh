#!/usr/bin/env bash
# Phase 18 (7.71): provision the workstation Cosign (ECDSA P-256) signing key
# used by the simulator's bob_publish_and_rollout_firmware action.
#
# Usage: scripts/generate-cosign-sim-key.sh [--sync-dev] [--force]
#   (default)   create .cosign-sim.key / .cosign-sim.pub (git-ignored) if absent
#   --sync-dev  also publish the public key to ConfigMap/oci-cosign-pub in oci-dev
#               and ConfigMap/oci-cosign-pub-dev in external-sim (the trust anchor
#               mounted only by mock-hardware-dev); oci-core and the shared
#               external-sim/oci-cosign-pub used by non-dev mock-hardware are refused
#   --force     regenerate the keypair even if one exists
#
# The private key never leaves the workstation and is never committed.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
KEY_FILE="${COSIGN_KEY_FILE:-${REPO_ROOT}/.cosign-sim.key}"
PUB_FILE="${KEY_FILE%.key}.pub"
SYNC_DEV=0
FORCE=0

for arg in "$@"; do
    case "${arg}" in
        --sync-dev) SYNC_DEV=1 ;;
        --force) FORCE=1 ;;
        *) echo "ERROR: unknown argument ${arg}" >&2; exit 2 ;;
    esac
done

command -v openssl >/dev/null 2>&1 || { echo "ERROR: openssl is required" >&2; exit 1; }

if [[ -f "${KEY_FILE}" && "${FORCE}" -eq 0 ]]; then
    echo "Cosign sim key already present: ${KEY_FILE}"
else
    umask 077
    tmp="$(mktemp -d)"
    trap 'rm -rf "${tmp}"' EXIT
    openssl ecparam -name prime256v1 -genkey -noout -out "${tmp}/ec.key" 2>/dev/null
    openssl pkcs8 -topk8 -nocrypt -in "${tmp}/ec.key" -out "${KEY_FILE}" 2>/dev/null
    chmod 600 "${KEY_FILE}"
    echo "Generated Cosign sim key: ${KEY_FILE}"
fi
openssl pkey -in "${KEY_FILE}" -pubout -out "${PUB_FILE}" 2>/dev/null
echo "Public key: ${PUB_FILE}"

if [[ "${SYNC_DEV}" -eq 1 ]]; then
    command -v kubectl >/dev/null 2>&1 || { echo "ERROR: kubectl is required for --sync-dev" >&2; exit 1; }
    # The oci-dev worker verifies with oci-dev/oci-cosign-pub, and mock-hardware-dev
    # is the only consumer of external-sim/oci-cosign-pub-dev. The workstation key
    # must never replace the shared external-sim/oci-cosign-pub (non-dev
    # mock-hardware trust anchor) or the oci-core key.
    sync_pub() {
        local ns="$1" cm="$2"
        if [[ "${ns}" == "oci-core" ]]; then
            echo "ERROR: refusing to overwrite oci-core cosign public key" >&2
            exit 1
        fi
        kubectl create configmap "${cm}" \
            --namespace "${ns}" \
            --from-file=cosign.pub="${PUB_FILE}" \
            --dry-run=client -o yaml | kubectl apply -f - >/dev/null
        echo "Synced ConfigMap/${cm} in ${ns}"
    }
    sync_pub oci-dev oci-cosign-pub
    sync_pub external-sim oci-cosign-pub-dev
fi

echo "Export for load tests: export COSIGN_KEY_FILE=${KEY_FILE}"
