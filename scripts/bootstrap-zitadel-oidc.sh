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
#   ./scripts/bootstrap-zitadel-oidc.sh --env oci-dev --auto [--creds-out path]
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
AUTO_MODE=0
CREDS_OUT=""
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
        --auto)
            AUTO_MODE=1
            shift
            ;;
        --creds-out)
            CREDS_OUT="${2:-}"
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
env_post_logout_redirect() {
    case "$1" in
        oci-core) echo "https://customer.oci.local/" ;;
        oci-dev) echo "https://dev.customer.oci.local/" ;;
    esac
}
env_portal_origin() {
    case "$1" in
        oci-core) echo "https://customer.oci.local" ;;
        oci-dev) echo "https://dev.customer.oci.local" ;;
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

# --- Automated ZITADEL API provisioning (--auto) ----------------------------

auto_provision_env() {
    local ns="$1"
    local eso_sec openbao_path host_domain redirect_uri post_logout_uri portal_origin
    eso_sec="$(env_eso_secret "${ns}")"
    openbao_path="$(env_openbao_path "${ns}")"
    host_domain="$(env_console_domain "${ns}")"
    redirect_uri="$(env_redirect "${ns}")"
    post_logout_uri="$(env_post_logout_redirect "${ns}")"
    portal_origin="$(env_portal_origin "${ns}")"

    local pat org_id existing_cid existing_csec
    pat="${MANAGEMENT_TOKEN}"
    org_id="${ORG_ID}"

    local bao_json=""
    bao_json="$(bao_authed bao kv get -format=json "${openbao_path}" 2>/dev/null || true)"
    if [[ -n "${bao_json}" ]]; then
        eval "$(printf '%s' "${bao_json}" | python3 -c '
import json, shlex, sys
doc = json.load(sys.stdin)
d = doc.get("data", {})
if isinstance(d.get("data"), dict):
    d = d["data"]
for k, envk in [("ZITADEL_MANAGEMENT_TOKEN", "_B_PAT"), ("ZITADEL_ORG_ID", "_B_ORG"), ("ZITADEL_CLIENT_ID", "_B_CID"), ("ZITADEL_CLIENT_SECRET", "_B_CSEC")]:
    print(f"{envk}={shlex.quote(str(d.get(k, "")))}")
')"
        [[ -z "${pat}" ]] && pat="${_B_PAT:-}"
        [[ -z "${org_id}" ]] && org_id="${_B_ORG:-}"
        existing_cid="${_B_CID:-}"
        existing_csec="${_B_CSEC:-}"
    else
        existing_cid=""
        existing_csec=""
    fi

    if [[ -z "${pat}" ]]; then
        pat="$(kubectl get secret "${eso_sec}" -n "${ns}" -o jsonpath='{.data.ZITADEL_MANAGEMENT_TOKEN}' 2>/dev/null | base64 -d 2>/dev/null || true)"
    fi
    if [[ -z "${org_id}" ]]; then
        org_id="$(kubectl get secret "${eso_sec}" -n "${ns}" -o jsonpath='{.data.ZITADEL_ORG_ID}' 2>/dev/null | base64 -d 2>/dev/null || true)"
    fi
    if [[ -z "${pat}" ]]; then
        echo "ERROR: ZITADEL_MANAGEMENT_TOKEN not found in OpenBao '${openbao_path}' or secret '${ns}/${eso_sec}'." >&2
        echo "Provide --management-token PAT --org-id ORG once, or bootstrap ZITADEL via console first." >&2
        return 1
    fi

    local pf_port pf_pid=""
    pf_port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
    kubectl port-forward -n "${ns}" svc/zitadel-service "${pf_port}:8080" >/dev/null 2>&1 &
    pf_pid=$!
    trap 'kill "${pf_pid}" 2>/dev/null || true; wait "${pf_pid}" 2>/dev/null || true' RETURN

    for _ in $(seq 1 20); do
        if python3 -c "import socket; socket.create_connection(('127.0.0.1', ${pf_port}), timeout=0.5).close()" 2>/dev/null; then
            break
        fi
        sleep 0.25
    done

    local provision_out
    provision_out="$(Z_PORT="${pf_port}" Z_HOST="${host_domain}" Z_PAT="${pat}" Z_ORG="${org_id}" \
        Z_REDIRECT="${redirect_uri}" Z_POST_LOGOUT="${post_logout_uri}" Z_ORIGIN="${portal_origin}" \
        Z_NS="${ns}" Z_EX_CID="${existing_cid}" Z_EX_CSEC="${existing_csec}" \
        Z_CREDS_OUT="${CREDS_OUT}" Z_ARTHUR_EMAIL="${ARTHUR_EMAIL}" Z_CHLOE_EMAIL="${CHLOE_EMAIL}" \
        Z_ARTHUR_ID="${ARTHUR_CUSTOMER_ID}" Z_CHLOE_ID="${CHLOE_CUSTOMER_ID}" \
        python3 - <<'PY'
import json, os, secrets, sys, urllib.error, urllib.request

base = f"http://127.0.0.1:{os.environ['Z_PORT']}"
host = os.environ["Z_HOST"]
pat = os.environ["Z_PAT"]
org_id = os.environ.get("Z_ORG", "")

def api(method, path, body=None, use_org=True):
    data = json.dumps(body).encode() if body is not None else None
    headers = {
        "Host": host,
        "Authorization": f"Bearer {pat}",
        "Content-Type": "application/json",
    }
    if use_org and org_id:
        headers["x-zitadel-orgid"] = org_id
    req = urllib.request.Request(base + path, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            raw = resp.read().decode()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()

# Resolve org_id if missing
if not org_id:
    code, doc = api("GET", "/management/v1/orgs/me", use_org=False)
    if code != 200:
        raise RuntimeError(f"GET /management/v1/orgs/me failed ({code}): {doc}")
    org_id = doc["org"]["id"]

# Ensure domain policy leaves preferred_username un-suffixed when possible
code, dom = api("GET", "/management/v1/policies/domain")
if code == 200:
    pol = dom.get("policy", {})
    if pol.get("isDefault") or pol.get("userLoginMustBeDomain"):
        api("PUT", "/management/v1/policies/domain", {
            "userLoginMustBeDomain": False,
            "validateOrgDomains": False,
            "smtpSenderAddressMatchesInstanceDomain": False,
        })

# Ensure project 'OCI Platform'
code, prjs = api("POST", "/management/v1/projects/_search", {"queries": [{"nameQuery": {"name": "OCI Platform", "method": "TEXT_QUERY_METHOD_EQUALS"}}]})
project_id = ""
if code == 200 and prjs.get("result"):
    project_id = prjs["result"][0]["id"]
if not project_id:
    code, created = api("POST", "/management/v1/projects", {"name": "OCI Platform"})
    if code != 200:
        raise RuntimeError(f"Create project failed ({code}): {created}")
    project_id = created["id"]

# Ensure OIDC app 'oci-customer-portal'
code, apps = api("POST", f"/management/v1/projects/{project_id}/apps/_search", {"queries": [{"nameQuery": {"name": "oci-customer-portal", "method": "TEXT_QUERY_METHOD_EQUALS"}}]})
app = apps["result"][0] if (code == 200 and apps.get("result")) else None

client_id = os.environ.get("Z_EX_CID", "")
client_secret = os.environ.get("Z_EX_CSEC", "")
desired_redirect = os.environ["Z_REDIRECT"]
desired_post_logout = os.environ["Z_POST_LOGOUT"]
desired_origin = os.environ["Z_ORIGIN"]

if not app:
    code, created = api("POST", f"/management/v1/projects/{project_id}/apps/oidc", {
        "name": "oci-customer-portal",
        "redirectUris": [desired_redirect],
        "postLogoutRedirectUris": [desired_post_logout],
        "responseTypes": ["OIDC_RESPONSE_TYPE_CODE"],
        "grantTypes": ["OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"],
        "appType": "OIDC_APP_TYPE_WEB",
        "authMethodType": "OIDC_AUTH_METHOD_TYPE_BASIC",
        "accessTokenType": "OIDC_TOKEN_TYPE_BEARER",
        "idTokenUserinfoAssertion": True,
        "allowedOrigins": [desired_origin],
    })
    if code != 200:
        raise RuntimeError(f"Create OIDC app failed ({code}): {created}")
    client_id = created["clientId"]
    client_secret = created["clientSecret"]
else:
    app_id = app["id"]
    oidc_cfg = app.get("oidcConfig", {})
    client_id = oidc_cfg.get("clientId", client_id)
    redirects = list(oidc_cfg.get("redirectUris") or [])
    post_logouts = list(oidc_cfg.get("postLogoutRedirectUris") or [])
    origins = list(oidc_cfg.get("allowedOrigins") or [])
    if desired_redirect not in redirects or desired_post_logout not in post_logouts or not oidc_cfg.get("idTokenUserinfoAssertion"):
        if desired_redirect not in redirects:
            redirects.append(desired_redirect)
        if desired_post_logout not in post_logouts:
            post_logouts.append(desired_post_logout)
        if desired_origin not in origins:
            origins.append(desired_origin)
        api("PUT", f"/management/v1/projects/{project_id}/apps/{app_id}/oidc_config", {
            "redirectUris": redirects,
            "postLogoutRedirectUris": post_logouts,
            "responseTypes": ["OIDC_RESPONSE_TYPE_CODE"],
            "grantTypes": ["OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"],
            "appType": "OIDC_APP_TYPE_WEB",
            "authMethodType": "OIDC_AUTH_METHOD_TYPE_BASIC",
            "idTokenUserinfoAssertion": True,
            "allowedOrigins": origins,
        })
    if not client_secret:
        code, sec_doc = api("POST", f"/management/v1/projects/{project_id}/apps/{app_id}/oidc_config/_generate_client_secret", {})
        if code != 200:
            raise RuntimeError(f"Generate OIDC client secret failed ({code}): {sec_doc}")
        client_secret = sec_doc["clientSecret"]

creds_out = {}
if os.environ["Z_NS"] == "oci-dev":
    seeded = [
        ("arthur", os.environ["Z_ARTHUR_ID"], os.environ["Z_ARTHUR_EMAIL"], "Arthur", "Pendelton"),
        ("chloe", os.environ["Z_CHLOE_ID"], os.environ["Z_CHLOE_EMAIL"], "Chloe", "Spark"),
    ]
    code, ulist = api("POST", "/v2beta/users", {"query": {"offset": "0", "limit": 100}})
    existing_by_uname = {u.get("username"): u for u in (ulist.get("result") or [])} if code == 200 else {}
    for key, cust_id, email, given, family in seeded:
        pwd = f"Oci!{secrets.token_urlsafe(14)}9a"
        u = existing_by_uname.get(cust_id)
        if not u:
            code, cu = api("POST", "/v2beta/users/human", {
                "username": cust_id,
                "profile": {"givenName": given, "familyName": family, "displayName": f"{given} {family}"},
                "email": {"email": email, "isVerified": True},
                "password": {"password": pwd, "changeRequired": False},
            })
            if code not in (200, 201):
                raise RuntimeError(f"Create ZITADEL human {email} failed ({code}): {cu}")
            uid = cu["userId"]
        else:
            uid = u["userId"]
            if os.environ.get("Z_CREDS_OUT"):
                code, pw_res = api("POST", f"/v2beta/users/{uid}/password", {
                    "newPassword": {"password": pwd, "changeRequired": False}
                })
                if code != 200:
                    raise RuntimeError(f"Set password for {email} failed ({code}): {pw_res}")
        creds_out[key] = {
            "customer_id": cust_id,
            "username": cust_id,
            "email": email,
            "password": pwd,
        }

if os.environ.get("Z_CREDS_OUT"):
    with open(os.environ["Z_CREDS_OUT"], "w", encoding="utf-8") as fh:
        json.dump(creds_out, fh, indent=2)
    os.chmod(os.environ["Z_CREDS_OUT"], 0o600)

print(json.dumps({
    "org_id": org_id,
    "pat": pat,
    "client_id": client_id,
    "client_secret": client_secret,
}))
PY
)"
    eval "$(printf '%s' "${provision_out}" | python3 -c '
import json, shlex, sys
d = json.load(sys.stdin)
print("ORG_ID=" + shlex.quote(d["org_id"]))
print("MANAGEMENT_TOKEN=" + shlex.quote(d["pat"]))
print("CLIENT_ID=" + shlex.quote(d["client_id"]))
print("CLIENT_SECRET=" + shlex.quote(d["client_secret"]))
')"
    sync_client "${ns}"
    sync_management "${ns}"
}

# --- Drive the requested environment(s) ---------------------------------------

SELECTED_ENVS=()
case "${ENV_TARGET}" in
    all) SELECTED_ENVS=(oci-core oci-dev) ;;
    *) SELECTED_ENVS=("${ENV_TARGET}") ;;
esac

if [[ "${AUTO_MODE}" -eq 1 ]]; then
    for ns in "${SELECTED_ENVS[@]}"; do
        kubectl get namespace "${ns}" >/dev/null 2>&1 || {
            echo "ERROR: namespace '${ns}' not found. Is KUBECONFIG pointing at the test cluster?" >&2
            exit 1
        }
        auto_provision_env "${ns}"
    done
    echo "Automated ZITADEL OIDC provisioning complete for: ${SELECTED_ENVS[*]}."
    exit 0
fi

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