#!/usr/bin/env bash
set -euo pipefail

# Bootstrap the ZITADEL OIDC customer identity plane (Phase 13, 7.53) and sync
# the confidential client credentials into OpenBao KV-v2 so External Secrets
# Operator projects them into the oci-core-secrets / oci-dev-secrets Kubernetes
# Secrets consumed by the customer BFF (ZITADEL_CLIENT_ID / ZITADEL_CLIENT_SECRET
# optional secretKeyRefs). Until this runs the customer BFF fails safe: OIDC is
# disabled and self-asserted login stays blocked in production.
#
# Seeded investor accounts (single source of truth: simulation/persona.go and
# scripts/seed-dev.sql). The customer BFF resolves the session identity from the
# ZITADEL preferred_username claim, so both human users MUST be created with
# their canonical customer IDs as preferred_username:
#
#   Arthur Pendelton   arthur@oci.local   preferred_username 018e0000-0000-7000-8000-000000000099
#   Chloe Spark        chloe@oci.local    preferred_username 018e0000-0000-7000-8000-000000000098
#
# IMPORTANT: the ZITADEL masterkey (ZITADEL_MASTERKEY) is the symmetric key that
# encrypts ZITADEL's secrets at rest; it is NOT an API credential and cannot
# authenticate Management API calls. Provisioning happens through the ZITADEL
# console (initial admin user created by start-from-init) or, once a service
# account PAT exists, through the Management API. No credentials are ever
# committed to this repository.
#
# Usage:
#   ./scripts/bootstrap-zitadel-oidc.sh                 # show per-env steps + current sync status
#   ./scripts/bootstrap-zitadel-oidc.sh --env oci-core --client-id ID --client-secret SECRET
#   ./scripts/bootstrap-zitadel-oidc.sh --client-id ID --client-secret SECRET   # both envs
#   ./scripts/bootstrap-zitadel-oidc.sh --org-id ORG --management-token PAT     # identity provisioning
#
# Credentials may also be supplied via ZITADEL_CLIENT_ID / ZITADEL_CLIENT_SECRET
# environment variables. When both environments share one set of credentials
# (identical client registered in each ZITADEL instance) a single --env all run
# syncs them to both OpenBao paths; otherwise run once per environment.
#
# --org-id / --management-token (also ZITADEL_ORG_ID / ZITADEL_MANAGEMENT_TOKEN
# env vars) sync ZITADEL_ORG_ID and ZITADEL_MANAGEMENT_TOKEN into the same
# OpenBao paths; External Secrets Operator projects them into the
# oci-core-secrets / oci-dev-secrets Secrets consumed by the customer BLL,
# which uses the service-account PAT to provision investor identities during
# registration (ZITADEL User v2beta API, POST /v2beta/users/human).
#
# Requires: kubectl with a KUBECONFIG pointing at the test cluster where ZITADEL
# runs in oci-core / oci-dev and OpenBao runs in oci-core.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi
if ! command -v kubectl >/dev/null 2>&1 && [[ -x "/home/ramjac/.local/bin/kubectl" ]]; then
    export PATH="/home/ramjac/.local/bin:${PATH}"
fi

# Arthur Pendelton (long-term value investor) and Chloe Spark (active trader)
# are seeded in scripts/seed-dev.sql against postgres-core with the customer
# IDs below; the ZITADEL human users must carry them as preferred_username so
# the customer BFF session maps onto the seeded portfolios and bank accounts.
ARTHUR_EMAIL="arthur@oci.local"
CHLOE_EMAIL="chloe@oci.local"
ARTHUR_CUSTOMER_ID="018e0000-0000-7000-8000-000000000099"
CHLOE_CUSTOMER_ID="018e0000-0000-7000-8000-000000000098"

ENV_TARGET="all"
CLIENT_ID="${ZITADEL_CLIENT_ID:-}"
CLIENT_SECRET="${ZITADEL_CLIENT_SECRET:-}"
ORG_ID="${ZITADEL_ORG_ID:-}"
MANAGEMENT_TOKEN="${ZITADEL_MANAGEMENT_TOKEN:-}"
while [[ $# -gt 0 ]]; do
    case "$1" in
        --env)
            ENV_TARGET="${2:-}"
            shift 2
            ;;
        --client-id)
            CLIENT_ID="${2:-}"
            shift 2
            ;;
        --client-secret)
            CLIENT_SECRET="${2:-}"
            shift 2
            ;;
        --org-id)
            ORG_ID="${2:-}"
            shift 2
            ;;
        --management-token)
            MANAGEMENT_TOKEN="${2:-}"
            shift 2
            ;;
        *)
            echo "ERROR: unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

if [[ -n "${CLIENT_ID}" && -z "${CLIENT_SECRET}" ]] || [[ -z "${CLIENT_ID}" && -n "${CLIENT_SECRET}" ]]; then
    echo "ERROR: --client-id and --client-secret must be provided together." >&2
    exit 2
fi
if [[ -n "${ORG_ID}" && -z "${MANAGEMENT_TOKEN}" ]] || [[ -z "${ORG_ID}" && -n "${MANAGEMENT_TOKEN}" ]]; then
    echo "ERROR: --org-id and --management-token must be provided together." >&2
    exit 2
fi
case "${ENV_TARGET}" in
    oci-core|oci-dev|all) ;;
    *)
        echo "ERROR: --env must be oci-core, oci-dev, or all." >&2
        exit 2
        ;;
esac

command -v kubectl >/dev/null 2>&1 || {
    echo "ERROR: kubectl is required to bootstrap the ZITADEL OIDC plane." >&2
    exit 1
}

env_console() {
    case "$1" in
        oci-core) echo "https://auth.oci.local/ui/console" ;;
        oci-dev) echo "https://dev.auth.oci.local/ui/console" ;;
    esac
}
env_console_domain() {
    case "$1" in
        oci-core) echo "auth.oci.local" ;;
        oci-dev) echo "dev.auth.oci.local" ;;
    esac
}
env_redirect() {
    case "$1" in
        oci-core) echo "https://customer.oci.local/api/v1/customer/auth/oidc/callback" ;;
        oci-dev) echo "https://dev.customer.oci.local/api/v1/customer/auth/oidc/callback" ;;
    esac
}
env_openbao_path() {
    case "$1" in
        oci-core) echo "secret/oci-core/config" ;;
        oci-dev) echo "secret/oci-dev/config" ;;
    esac
}
env_eso_secret() {
    case "$1" in
        oci-core) echo "oci-core-secrets" ;;
        oci-dev) echo "oci-dev-secrets" ;;
    esac
}

print_provisioning_steps() {
    local ns="$1"
    echo "--------------------------------------------------------------"
    echo "  ZITADEL provisioning steps for ${ns}"
    echo "--------------------------------------------------------------"
    echo "1. Sign in to the ZITADEL console: $(env_console "${ns}")"
    echo "   (initial admin user created by start-from-init; rotate the"
    echo "    password after the first login)"
    echo "2. Create OIDC application 'oci-customer-portal':"
    echo "     - Grant type:        Authorization Code (the BFF adds PKCE S256)"
    echo "     - Redirect URI:      $(env_redirect "${ns}")"
    echo "     - Scopes:            openid profile email"
    echo "     - Auth method:       Basic (confidential client secret)"
    echo "3. Create the seeded investor human users:"
    echo "     - ${ARTHUR_EMAIL}  display name 'Arthur Pendelton'"
    echo "       preferred_username: ${ARTHUR_CUSTOMER_ID}"
    echo "     - ${CHLOE_EMAIL}  display name 'Chloe Spark'"
    echo "       preferred_username: ${CHLOE_CUSTOMER_ID}"
    echo "   Set their passwords in the console; verification/setup mail is"
    echo "   delivered to the oci-internal Mailpit relay."
    echo "4. Set the instance domain to $(env_console_domain "${ns}"): the instance"
    echo "   initializes with domain 'localhost' by default; until it is set, every"
    echo "   OIDC endpoint and in-cluster Management API call 404s with"
    echo "   'Instance not found'. (Console: instance settings, primary domain.)"
    echo "5. Create a service account in the organization with user-management"
    echo "   permissions (e.g. ORG_OWNER), then issue a personal access token."
    echo "   The customer BLL uses it to provision investor identities during"
    echo "   registration (ZITADEL User v2beta API, POST /v2beta/users/human)."
    echo "6. Re-run this script with the generated credentials:"
    echo "     $0 --env ${ns} --client-id ID --client-secret SECRET \\"
    echo "       --org-id ORG --management-token PAT"
}

# --- OpenBao KV-v2 sync (read-merge-write; never clobbers sibling keys) ------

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

openbao_has_client() {
    local path="$1"
    local current
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || return 1
    printf '%s' "${current}" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
sys.exit(0 if data.get("ZITADEL_CLIENT_ID") and data.get("ZITADEL_CLIENT_SECRET") else 1)
'
}

openbao_has_management() {
    local path="$1"
    local current
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || return 1
    printf '%s' "${current}" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
sys.exit(0 if data.get("ZITADEL_ORG_ID") and data.get("ZITADEL_MANAGEMENT_TOKEN") else 1)
'
}

sync_client() {
    local ns="$1"
    local path
    path="$(env_openbao_path "${ns}")"
    local current merged
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || {
        echo "ERROR: cannot read OpenBao KV path '${path}' (sealed, missing, or auth failure); refusing to overwrite." >&2
        return 1
    }
    merged="$(printf '%s' "${current}" | NEW_CID="${CLIENT_ID}" NEW_CSEC="${CLIENT_SECRET}" python3 -c '
import json, os, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
data["ZITADEL_CLIENT_ID"] = os.environ["NEW_CID"]
data["ZITADEL_CLIENT_SECRET"] = os.environ["NEW_CSEC"]
print(json.dumps(data))
')"
    printf '%s' "${merged}" | bao_authed bao kv put "${path}" - >/dev/null
    echo "Synced ZITADEL_CLIENT_ID/SECRET into OpenBao ${path}."

    local eso_ns="$1" eso_secret
    eso_secret="$(env_eso_secret "${eso_ns}")"
    if kubectl get externalsecret "${eso_secret}" -n "${eso_ns}" >/dev/null 2>&1; then
        kubectl annotate externalsecret "${eso_secret}" -n "${eso_ns}" \
            force-sync="$(date +%s)" --overwrite >/dev/null
        echo "Triggered ESO refresh for ${eso_ns}/${eso_secret}."
    fi
}

sync_management() {
    local ns="$1"
    local path
    path="$(env_openbao_path "${ns}")"
    local current merged
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || {
        echo "ERROR: cannot read OpenBao KV path '${path}' (sealed, missing, or auth failure); refusing to overwrite." >&2
        return 1
    }
    merged="$(printf '%s' "${current}" | NEW_ORGID="${ORG_ID}" NEW_MTOKEN="${MANAGEMENT_TOKEN}" python3 -c '
import json, os, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
data["ZITADEL_ORG_ID"] = os.environ["NEW_ORGID"]
data["ZITADEL_MANAGEMENT_TOKEN"] = os.environ["NEW_MTOKEN"]
print(json.dumps(data))
')"
    printf '%s' "${merged}" | bao_authed bao kv put "${path}" - >/dev/null
    echo "Synced ZITADEL_ORG_ID/ZITADEL_MANAGEMENT_TOKEN into OpenBao ${path}."

    local eso_ns="$1" eso_secret
    eso_secret="$(env_eso_secret "${eso_ns}")"
    if kubectl get externalsecret "${eso_secret}" -n "${eso_ns}" >/dev/null 2>&1; then
        kubectl annotate externalsecret "${eso_secret}" -n "${eso_ns}" \
            force-sync="$(date +%s)" --overwrite >/dev/null
        echo "Triggered ESO refresh for ${eso_ns}/${eso_secret}."
    fi
}

# --- Drive the requested environment(s) ---------------------------------------

SELECTED_ENVS=()
case "${ENV_TARGET}" in
    all) SELECTED_ENVS=(oci-core oci-dev) ;;
    *) SELECTED_ENVS=("${ENV_TARGET}") ;;
esac

if [[ -z "${CLIENT_ID}" && -z "${ORG_ID}" ]]; then
    # No credentials supplied: report sync status and print provisioning steps.
    rc=0
    for ns in "${SELECTED_ENVS[@]}"; do
        if openbao_has_client "$(env_openbao_path "${ns}")"; then
            echo "${ns}: ZITADEL client credentials already synced to $(env_openbao_path "${ns}")."
        else
            echo "${ns}: ZITADEL client credentials NOT yet synced."
            print_provisioning_steps "${ns}"
            rc=1
        fi
        if openbao_has_management "$(env_openbao_path "${ns}")"; then
            echo "${ns}: ZITADEL management identity (org + service-account PAT) already synced."
        else
            echo "${ns}: ZITADEL management identity NOT yet synced (registration stays session-only)."
        fi
    done
    exit "${rc}"
fi

for ns in "${SELECTED_ENVS[@]}"; do
    kubectl get namespace "${ns}" >/dev/null 2>&1 || {
        echo "ERROR: namespace '${ns}' not found. Is KUBECONFIG pointing at the test cluster?" >&2
        exit 1
    }
    if [[ -n "${CLIENT_ID}" ]]; then
        sync_client "${ns}"
    fi
    if [[ -n "${ORG_ID}" ]]; then
        sync_management "${ns}"
    fi
done

echo "Done. Restart the customer BFF and customer BLL deployments to pick up the new credentials:"
echo "  kubectl rollout restart deployment/oci-customer-bff -n oci-core"
echo "  kubectl rollout restart deployment/oci-customer-bff-dev -n oci-dev"
echo "  kubectl rollout restart deployment/oci-customer-bll -n oci-core"
echo "  kubectl rollout restart deployment/oci-customer-bll -n oci-dev"