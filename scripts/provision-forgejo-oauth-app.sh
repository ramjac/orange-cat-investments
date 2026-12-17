#!/usr/bin/env bash
set -euo pipefail

# Provision the Forgejo OAuth2 Authorization Code application used by the
# Employee Portal sign-in flow (Phase 13, 7.54) and sync the confidential
# client credentials into OpenBao KV-v2 so External Secrets Operator projects
# them into the oci-core-secrets / oci-dev-secrets Kubernetes Secrets.
#
# The Employee BFF reads FORGEJO_OAUTH_CLIENT_ID / FORGEJO_OAUTH_CLIENT_SECRET
# (optional secretKeyRefs) and fails safe (OAuth endpoints return 503) until
# this script has run. No credentials are ever committed to the repository.
#
# Usage:
#   ./scripts/provision-forgejo-oauth-app.sh [--client-id ID --client-secret SECRET]
#
# Without --client-id/--client-secret the script attempts to create (or reuse)
# the OAuth2 application through the Forgejo API over a short-lived
# port-forward. If the deployed Forgejo build does not expose an application
# management API, register the application manually first:
#   Forgejo UI -> Settings -> Applications -> Manage OAuth2 Applications
#   Redirect URI: https://employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback
#                 https://dev.employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback
# then re-run with --client-id/--client-secret.
#
# Requires: kubectl with a KUBECONFIG pointing at a cluster where Forgejo is
# deployed in the oci-internal namespace and OpenBao runs in oci-core.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi
if ! command -v kubectl >/dev/null 2>&1 && [[ -x "/home/ramjac/.local/bin/kubectl" ]]; then
    export PATH="/home/ramjac/.local/bin:${PATH}"
fi

APP_NAME="oci-employee-portal"
REDIRECT_URIS="https://employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback,https://dev.employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback"

CLIENT_ID=""
CLIENT_SECRET=""
while [[ $# -gt 0 ]]; do
    case "$1" in
        --client-id)
            CLIENT_ID="${2:-}"
            shift 2
            ;;
        --client-secret)
            CLIENT_SECRET="${2:-}"
            shift 2
            ;;
        *)
            echo "ERROR: unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

command -v kubectl >/dev/null 2>&1 || {
    echo "ERROR: kubectl is required to provision the Forgejo OAuth2 application." >&2
    exit 1
}
kubectl get namespace oci-internal >/dev/null 2>&1 || {
    echo "ERROR: namespace 'oci-internal' not found. Is KUBECONFIG pointing at the test cluster?" >&2
    exit 1
}

echo "=============================================================="
echo "  Forgejo OAuth2 Application Provisioning (7.54)"
echo "=============================================================="

# --- 1. Mint or accept confidential-client credentials ---------------------

if [[ -n "${CLIENT_ID}" && -n "${CLIENT_SECRET}" ]]; then
    echo "Using provided OAuth2 client credentials."
elif [[ -n "${CLIENT_ID}" || -n "${CLIENT_SECRET}" ]]; then
    echo "ERROR: --client-id and --client-secret must be provided together." >&2
    exit 2
else
    PF_PORT=$(( 30000 + RANDOM % 15000 ))
    kubectl port-forward -n oci-internal svc/forgejo-service "${PF_PORT}:3000" >/dev/null 2>&1 &
    PF_PID=$!
    trap 'kill "${PF_PID}" 2>/dev/null || true' EXIT
    for _ in $(seq 1 10); do
        if curl -sf --connect-timeout 2 "http://localhost:${PF_PORT}/api/v1/version" >/dev/null 2>&1; then
            break
        fi
        sleep 1
    done

    ADMIN_PWD=$(kubectl get secret starter-admin-credentials -n oci-internal -o jsonpath='{.data.ADMIN_PASSWORD}' 2>/dev/null | base64 -d 2>/dev/null || true)
    if [[ -z "${ADMIN_PWD}" ]]; then
        echo "ERROR: starter-admin-credentials secret missing in oci-internal; cannot authenticate to the Forgejo API." >&2
        exit 1
    fi

    echo "Attempting to provision OAuth2 application '${APP_NAME}' via the Forgejo API..."
    REDIRECT_URIS_JSON=$(REDIRECT_URIS="${REDIRECT_URIS}" python3 -c 'import json,os; print(json.dumps([u.strip() for u in os.environ["REDIRECT_URIS"].split(",") if u.strip()]))')
    CREATE_RESP=$(curl -s -X POST -u "oci-admin:${ADMIN_PWD}" \
        -H "Content-Type: application/json" \
        -d "{\"name\":\"${APP_NAME}\",\"redirect_uris\":${REDIRECT_URIS_JSON},\"confidential_client\":true}" \
        "http://localhost:${PF_PORT}/api/v1/user/applications/oauth2" 2>/dev/null || true)
    kill "${PF_PID}" 2>/dev/null || true
    trap - EXIT

    if [[ -z "${CREATE_RESP}" ]]; then
        echo "ERROR: empty response from Forgejo applications API." >&2
        exit 1
    fi

    CLIENT_ID=$(printf '%s' "${CREATE_RESP}" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("client_id") or d.get("uid",""))' 2>/dev/null || true)
    CLIENT_SECRET=$(printf '%s' "${CREATE_RESP}" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("client_secret") or d.get("sha1",""))' 2>/dev/null || true)

    if [[ -z "${CLIENT_ID}" || -z "${CLIENT_SECRET}" ]]; then
        echo "ERROR: the deployed Forgejo build did not accept API-managed OAuth2 application creation." >&2
        echo "Register the application manually in the Forgejo UI (Settings -> Applications)" >&2
        echo "with redirect URIs:" >&2
        echo "  ${REDIRECT_URIS//,/\\n  }" >&2
        echo "then re-run: $0 --client-id ID --client-secret SECRET" >&2
        exit 1
    fi
    echo "Provisioned OAuth2 application '${APP_NAME}' (client ID: ${CLIENT_ID})."
fi

# --- 2. Sync credentials into OpenBao KV-v2 (read-merge-write) -------------

kubectl get statefulset openbao -n oci-core >/dev/null 2>&1 || {
    echo "ERROR: openbao statefulset not found in oci-core." >&2
    exit 1
}
ROOT_TOKEN=$(kubectl get secret openbao-unseal-keys -n oci-core -o jsonpath='{.data.root_token}' 2>/dev/null | base64 -d 2>/dev/null || true)
if [[ -z "${ROOT_TOKEN}" ]]; then
    echo "ERROR: oci-core/openbao-unseal-keys secret missing root_token; run scripts/init-openbao.sh first." >&2
    exit 1
fi

bao_authed() {
    kubectl exec -i -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" "$@"
}

merge_and_put() {
    local path="$1"
    local current
    local rc=0
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || rc=$?
    if (( rc != 0 )); then
        echo "ERROR: cannot read OpenBao KV path '${path}' (sealed, missing, or auth failure); refusing to overwrite." >&2
        return "${rc}"
    fi
    local merged
    merged="$(printf '%s' "${current}" | NEW_CID="${CLIENT_ID}" NEW_CSEC="${CLIENT_SECRET}" python3 -c '
import json, os, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
data["FORGEJO_OAUTH_CLIENT_ID"] = os.environ["NEW_CID"]
data["FORGEJO_OAUTH_CLIENT_SECRET"] = os.environ["NEW_CSEC"]
print(json.dumps(data))
')"
    printf '%s' "${merged}" | bao_authed bao kv put "${path}" - >/dev/null
    echo "Synced FORGEJO_OAUTH_CLIENT_ID/SECRET into OpenBao ${path}."
}

merge_and_put "secret/oci-core/config"
merge_and_put "secret/oci-dev/config"

# --- 3. Force External Secrets Operator refresh ------------------------------

if kubectl get externalsecret oci-core-secrets -n oci-core >/dev/null 2>&1; then
    kubectl annotate externalsecret oci-core-secrets -n oci-core \
        force-sync="$(date +%s)" --overwrite >/dev/null
    echo "Triggered ESO refresh for oci-core/oci-core-secrets."
fi
if kubectl get externalsecret oci-dev-secrets -n oci-dev >/dev/null 2>&1; then
    kubectl annotate externalsecret oci-dev-secrets -n oci-dev \
        force-sync="$(date +%s)" --overwrite >/dev/null
    echo "Triggered ESO refresh for oci-dev/oci-dev-secrets."
fi

echo "Done. Restart the employee BFF deployments to pick up the new credentials:"
echo "  kubectl rollout restart deployment/oci-employee-bff -n oci-core"
echo "  kubectl rollout restart deployment/oci-employee-bff-dev -n oci-dev"