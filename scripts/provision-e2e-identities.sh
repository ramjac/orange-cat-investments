#!/usr/bin/env bash
set -euo pipefail

# Provision dev-only browser E2E identities (ZITADEL customers in oci-dev and
# Forgejo employees in oci-internal matching workforce.employees emails) and
# store credentials in OpenBao (secret/oci-dev/e2e) plus a local gitignored
# JSON file (default: ./e2e-credentials.json) consumed by the Playwright suite.
#
# STRICT PRODUCTION GUARD: Refuses to run against oci-core or production hosts.
#
# Usage:
#   ./scripts/provision-e2e-identities.sh [--out path/to/e2e-credentials.json]

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi
if ! command -v kubectl >/dev/null 2>&1 && [[ -x "/home/ramjac/.local/bin/kubectl" ]]; then
    export PATH="/home/ramjac/.local/bin:${PATH}"
fi

OUT_FILE="${REPO_ROOT}/e2e-credentials.json"
while [[ $# -gt 0 ]]; do
    case "$1" in
        --out)
            OUT_FILE="${2:-}"
            shift 2
            ;;
        --env|--namespace)
            if [[ "${2:-}" == *"oci-core"* || "${2:-}" == *"prod"* ]]; then
                echo "REFUSED: provision-e2e-identities.sh is strictly restricted to oci-dev (cannot target '${2:-}')." >&2
                exit 1
            fi
            shift 2
            ;;
        *)
            echo "ERROR: unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

if [[ "${TARGET_NAMESPACE:-oci-dev}" == *"oci-core"* ]]; then
    echo "REFUSED: TARGET_NAMESPACE='${TARGET_NAMESPACE}' targets production oci-core." >&2
    exit 1
fi

command -v kubectl >/dev/null 2>&1 || {
    echo "ERROR: kubectl is required." >&2
    exit 1
}
kubectl get namespace oci-dev >/dev/null 2>&1 || {
    echo "ERROR: namespace 'oci-dev' not found." >&2
    exit 1
}
kubectl get namespace oci-internal >/dev/null 2>&1 || {
    echo "ERROR: namespace 'oci-internal' not found." >&2
    exit 1
}

echo "=============================================================="
echo "  Dev E2E Identity Provisioning (oci-dev only)"
echo "=============================================================="

TMP_ZITADEL="$(mktemp /tmp/zitadel-e2e.XXXXXX.json)"
cleanup() { rm -f "${TMP_ZITADEL}"; }
trap cleanup EXIT

# 1. Ensure ZITADEL oci-dev OIDC app + Arthur/Chloe passwords
"${REPO_ROOT}/scripts/bootstrap-zitadel-oidc.sh" --env oci-dev --auto --creds-out "${TMP_ZITADEL}"

# 2. Ensure Forgejo OAuth2 app is provisioned if not yet synced to oci-dev-secrets
if ! kubectl get secret oci-dev-secrets -n oci-dev -o jsonpath='{.data.FORGEJO_OAUTH_CLIENT_ID}' 2>/dev/null | grep -q .; then
    "${REPO_ROOT}/scripts/provision-forgejo-oauth-app.sh"
fi

# 3. Ensure Forgejo employee accounts whose emails match workforce.employees
#    (required so internal/app/employeebff/role_resolver.go grants veterinary/hr/facilities roles).
ADMIN_PWD="$(kubectl get secret starter-admin-credentials -n oci-internal -o jsonpath='{.data.ADMIN_PASSWORD}' 2>/dev/null | base64 -d 2>/dev/null || true)"
if [[ -z "${ADMIN_PWD}" ]]; then
    echo "ERROR: starter-admin-credentials missing in oci-internal." >&2
    exit 1
fi

PF_PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
kubectl port-forward -n oci-internal svc/forgejo-service "${PF_PORT}:3000" >/dev/null 2>&1 &
PF_PID=$!
trap 'cleanup; kill "${PF_PID}" 2>/dev/null || true' EXIT
for _ in $(seq 1 20); do
    if curl -sf --connect-timeout 1 "http://127.0.0.1:${PF_PORT}/api/v1/version" >/dev/null 2>&1; then
        break
    fi
    sleep 0.25
done

ensure_forgejo_employee() {
    local username="$1" email="$2" full_name="$3" role="$4"
    local pwd
    pwd="Oci!$(python3 -c 'import secrets; print(secrets.token_urlsafe(14))')9a"

    if ! kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user list 2>/dev/null | awk '{print $2}' | grep -qx "${username}"; then
        echo "Creating Forgejo E2E user '${username}' (${email})..." >&2
        kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user create \
            --username "${username}" \
            --password "${pwd}" \
            --email "${email}" \
            --must-change-password=false >/dev/null
    else
        echo "Updating Forgejo E2E user '${username}' (${email})..." >&2
        kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user change-password \
            -u "${username}" -p "${pwd}" --must-change-password=false >/dev/null
    fi
    # Align Forgejo email & full name with workforce.employees for role_resolver.go
    local patch_payload
    patch_payload="$(UNAME="${username}" EMAIL="${email}" FULL_NAME="${full_name}" python3 -c 'import json,os; print(json.dumps({"login_name": os.environ["UNAME"], "source_id": 0, "email": os.environ["EMAIL"], "full_name": os.environ["FULL_NAME"], "active": True, "must_change_password": False}))')"
    curl -sf -X PATCH -u "oci-admin:${ADMIN_PWD}" \
        -H "Content-Type: application/json" \
        -d "${patch_payload}" \
        "http://127.0.0.1:${PF_PORT}/api/v1/admin/users/${username}" >/dev/null
    printf '%s\t%s\t%s\t%s\n' "${username}" "${pwd}" "${email}" "${role}"
}

ELENA_ROW="$(ensure_forgejo_employee "emp-human-elena" "elena.rostova@oci.local" "Dr. Elena Rostova" "veterinary")"
ALICE_ROW="$(ensure_forgejo_employee "emp-human-alice" "alice.vance@oci.local" "Alice Vance" "hr")"
BOB_ROW="$(ensure_forgejo_employee "emp-human-bob" "bob.builder@oci.local" "Bob Builder" "facilities")"

ROOT_TOKEN="$(kubectl get secret openbao-unseal-keys -n oci-core -o jsonpath='{.data.root_token}' 2>/dev/null | base64 -d 2>/dev/null || true)"
PEBBLE_GW_TOKEN="$(kubectl get secret oci-dev-secrets -n oci-dev -o jsonpath='{.data.PEBBLE_GATEWAY_TOKEN}' 2>/dev/null | base64 -d 2>/dev/null || true)"
if [[ -z "${PEBBLE_GW_TOKEN}" && -n "${ROOT_TOKEN}" ]]; then
    PEBBLE_GW_TOKEN="$(kubectl exec -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" \
        bao kv get -field=PEBBLE_GATEWAY_TOKEN secret/oci-dev/config 2>/dev/null || true)"
    if [[ -z "${PEBBLE_GW_TOKEN}" ]]; then
        PEBBLE_GW_TOKEN="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
        kubectl exec -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" \
            bao kv patch secret/oci-dev/config "PEBBLE_GATEWAY_TOKEN=${PEBBLE_GW_TOKEN}" >/dev/null
    fi
    kubectl -n oci-dev annotate externalsecret oci-dev-secrets force-sync="$(date +%s)" --overwrite >/dev/null 2>&1 || true
fi

mkdir -p "$(dirname "${OUT_FILE}")"
Z_FILE="${TMP_ZITADEL}" ELENA_ROW="${ELENA_ROW}" ALICE_ROW="${ALICE_ROW}" BOB_ROW="${BOB_ROW}" PEBBLE_GW_TOKEN="${PEBBLE_GW_TOKEN}" OUT_FILE="${OUT_FILE}" python3 - <<'PY'
import json, os

with open(os.environ["Z_FILE"], "r", encoding="utf-8") as fh:
    customers = json.load(fh)

def parse_emp(row):
    u, p, e, r = row.split("\t")
    return {"username": u, "password": p, "email": e, "role": r}

doc = {
    "environment": "oci-dev",
    "customers": customers,
    "employees": {
        "elena": parse_emp(os.environ["ELENA_ROW"]),
        "alice": parse_emp(os.environ["ALICE_ROW"]),
        "bob": parse_emp(os.environ["BOB_ROW"]),
    },
    "pebble_gateway_token": os.environ.get("PEBBLE_GW_TOKEN", ""),
}
with open(os.environ["OUT_FILE"], "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
os.chmod(os.environ["OUT_FILE"], 0o600)
PY

# Sync into OpenBao secret/oci-dev/e2e for optional operator lookup
if [[ -n "${ROOT_TOKEN}" ]]; then
    kubectl exec -i -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" \
        bao kv put secret/oci-dev/e2e - < "${OUT_FILE}" >/dev/null
    echo "Synced E2E identity fixture metadata to OpenBao secret/oci-dev/e2e."
fi

echo "Wrote dev E2E credentials to ${OUT_FILE}."
