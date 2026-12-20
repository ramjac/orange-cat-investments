#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# COTS API Token Bootstrap (Phase 13, 7.55) - Live COTS API Provisioning
# ==============================================================================
# Idempotently mints live API credentials for the internal COTS plane
# (Forgejo, ERPNext/Frappe HR, Snipe-IT) and syncs them into OpenBao KV-v2 so
# External Secrets Operator projects them into the oci-core-secrets /
# oci-dev-secrets / app-secrets Kubernetes Secrets consumed by internal-bll
# (FRAPPE_API_KEY/SECRET, FORGEJO_API_TOKEN, SNIPEIT_API_TOKEN,
# SNIPEIT_DEPLOY_ASSET_ID) and by the COTS apps themselves (FRAPPE_ADMIN_PASSWORD).
#
# What it does (credential sync always covers both consumer environments,
# oci-core and oci-dev, because the minted credentials are shared):
#   1. Forgejo: ensures the machine user 'oci-bll' exists, mints a fresh
#      access token, and removes superseded 'oci-bll-cots-*' tokens.
#   2. ERPNext/Frappe HR: ensures a Frappe site exists for each instance
#      (erpnext.oci.local on erpnext-service, frappe-hr.oci.local on
#      frappe-hr-service) with ERPNext installed, then obtains the
#      Administrator API key/secret through the REST API (login +
#      frappe.core.doctype.user.user.generate_keys).
#   3. Snipe-IT: runs pending migrations, creates the admin + oci_bll
#      superusers, mints a Passport personal access token for oci_bll, and
#      seeds the deploy-pool laptop asset checked out during onboarding.
#   4. Monitoring: syncs GF_SECURITY_ADMIN_PASSWORD and MEILI_METRICS_KEY
#      into secret/monitoring/config (grafana + prometheus meili exporter).
#   5. Ensures the ESO OpenBao policies/roles for the monitoring and
#      external-sim SecretStores exist.
#
# No credentials are ever committed to this repository. Generated secrets
# live exclusively in OpenBao and are projected at runtime by ESO.
#
# Usage:
#   ./scripts/bootstrap-cots-tokens.sh                          # status + defaults (both envs)
#   ./scripts/bootstrap-cots-tokens.sh --env oci-core           # accepted, but sync covers both envs (shared creds)
#   ./scripts/bootstrap-cots-tokens.sh --frappe-admin-password PW
#   ./scripts/bootstrap-cots-tokens.sh --grafana-admin-password PW
#
# --frappe-admin-password: reuse an existing Frappe Administrator password
#   (required when a site already exists on this cluster). When omitted the
#   script reuses FRAPPE_ADMIN_PASSWORD from OpenBao oci-internal/config if
#   present, otherwise it generates one.
#
# Requires: kubectl with a KUBECONFIG pointing at the test cluster (falls
# back to ./thinker-kube.config), python3, curl.
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi
if ! command -v kubectl >/dev/null 2>&1 && [[ -x "/home/ramjac/.local/bin/kubectl" ]]; then
    export PATH="/home/ramjac/.local/bin:${PATH}"
fi

FORGEJO_MACHINE_USER="oci-bll"
FORGEJO_TOKEN_PREFIX="oci-bll-cots"
FRAPPE_DEPLOY="erpnext-frappe"
FRAPPE_SITE="erpnext.oci.local"
FRAPPE_DB="erpnext"
FRAPPE_HR_DEPLOY="frappe-hr"
FRAPPE_HR_SITE="frappe-hr.oci.local"
FRAPPE_HR_DB="frappe_hr"
SNIPER_MACHINE_USER="oci_bll"
SNIPER_ASSET_TAG="MBP-DEPLOY-POOL"
SNIPER_MODEL_NAME='Apple MacBook Pro 16 (M3 Max)'
PG_MAINT_DB="oci_admin"

ENV_TARGET="all"
FRAPPE_ADMIN_PW="${FRAPPE_ADMIN_PASSWORD:-}"
GRAFANA_ADMIN_PW="${GF_SECURITY_ADMIN_PASSWORD:-}"
while [[ $# -gt 0 ]]; do
    case "$1" in
        --env)
            ENV_TARGET="${2:-}"
            shift 2
            ;;
        --frappe-admin-password)
            FRAPPE_ADMIN_PW="${2:-}"
            shift 2
            ;;
        --grafana-admin-password)
            GRAFANA_ADMIN_PW="${2:-}"
            shift 2
            ;;
        *)
            echo "ERROR: unknown argument: $1" >&2
            exit 2
            ;;
    esac
done
case "${ENV_TARGET}" in
    oci-core|oci-dev|all) ;;
    *)
        echo "ERROR: --env must be oci-core, oci-dev, or all." >&2
        exit 2
        ;;
esac
# The COTS credentials are single shared secrets (rotated and the previous
# tokens revoked on every run), so the KV sync always covers both consumer
# environments regardless of --env; the flag is kept for call-site
# compatibility and noted at sync time.
if [[ "${ENV_TARGET}" != "all" ]]; then
    echo "NOTE: COTS credentials are shared; syncing all consumer environments (not just '${ENV_TARGET}')."
fi

command -v kubectl >/dev/null 2>&1 || {
    echo "ERROR: kubectl is required to bootstrap COTS tokens." >&2
    exit 1
}
command -v python3 >/dev/null 2>&1 || {
    echo "ERROR: python3 is required to bootstrap COTS tokens." >&2
    exit 1
}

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
    kubectl exec -i -n oci-core openbao-0 -c openbao -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" "$@"
}

# kv_field <path> <key>: print the current value of a KV-v2 field (empty when absent).
kv_field() {
    local path="$1" key="$2" current
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || return 0
    printf '%s' "${current}" | KV_KEY="${key}" python3 -c '
import json, os, sys
try:
    doc = json.load(sys.stdin)
except Exception:
    sys.exit(0)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
print(data.get(os.environ["KV_KEY"], ""), end="")
' 2>/dev/null || true
}

# kv_merge_put <path> <KEY=VAL>...: read-merge-write; never clobbers sibling keys.
kv_merge_put() {
    local path="$1"; shift
    local current merged rc probe
    probe="$(bao_authed bao kv get -format=json "${path}" 2>&1)" && rc=0 || rc=$?
    if [[ "${rc}" -ne 0 ]]; then
        # A KV path that does not exist yet is expected on first bootstrap;
        # create it fresh. Any other failure (sealed, auth) must abort so a
        # live secret is never clobbered by an empty write.
        if ! printf '%s' "${probe}" | grep -qi "no value found"; then
            echo "ERROR: cannot read OpenBao KV path '${path}' (sealed or auth failure); refusing to overwrite." >&2
            return 1
        fi
        current='{}'
    else
        current="${probe}"
    fi
    # The KEY=VALUE pairs are passed as individual argv entries (not a
    # whitespace-joined env string) so values containing spaces survive
    # intact.
    merged="$(printf '%s' "${current}" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
data = doc.get("data", {})
if "data" in data and isinstance(data["data"], dict):
    data = data["data"]
for pair in sys.argv[1:]:
    key, _, val = pair.partition("=")
    data[key] = val
print(json.dumps(data))
' "$@")"
    printf '%s' "${merged}" | bao_authed bao kv put "${path}" - >/dev/null
    echo "  merged $(printf '%s\n' "$@" | grep -o '^[A-Z_]*=' | tr -d '=' | tr '\n' ' ')into ${path}"
}

# ensure_esso_role <role> <policy-hcl-stdin> <sa> <ns>
ensure_eso_role() {
    local role="$1" sa="$2" ns="$3"
    local policy
    policy="$(cat)"
    printf '%s' "${policy}" | bao_authed bao policy write "${role}" - >/dev/null
    bao_authed bao write "auth/kubernetes/role/${role}" \
        bound_service_account_names="${sa}" \
        bound_service_account_namespaces="${ns}" \
        policies="${role}" \
        ttl=1h >/dev/null
    echo "  ensured OpenBao policy+role ${role} (ns ${ns})"
}

# ---------------------------------------------------------------------------
echo "=============================================================="
echo "  COTS API Token Bootstrap (7.55)"
echo "=============================================================="

# --- 1. OpenBao ESO policies/roles for monitoring + external-sim -----------
echo "[1/5] Ensuring ESO OpenBao policies and roles..."
ensure_eso_role eso-monitoring-reader "eso-store-sa" "monitoring" <<'HCL'
path "secret/data/monitoring/*" {
  capabilities = ["read"]
}
path "secret/metadata/monitoring/*" {
  capabilities = ["read", "list"]
}
HCL
ensure_eso_role eso-sim-reader "eso-store-sa" "external-sim" <<'HCL'
path "secret/data/external-sim/*" {
  capabilities = ["read"]
}
path "secret/metadata/external-sim/*" {
  capabilities = ["read", "list"]
}
HCL

# --- 2. Forgejo machine user + access token --------------------------------
echo "[2/5] Provisioning Forgejo machine user '${FORGEJO_MACHINE_USER}'..."
PF_PORT=$(( 30000 + RANDOM % 15000 ))
kubectl port-forward -n oci-internal svc/forgejo-service "${PF_PORT}:3000" >/dev/null 2>&1 &
PF_PID=$!
trap 'kill "${PF_PID}" 2>/dev/null || true' EXIT
for _ in $(seq 1 15); do
    if curl -sf --connect-timeout 2 "http://localhost:${PF_PORT}/api/v1/version" >/dev/null 2>&1; then
        break
    fi
    sleep 1
done

FG_USER_EXISTS="$(kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user list 2>/dev/null | awk '{print $2}' | grep -cx "${FORGEJO_MACHINE_USER}" || true)"
if [[ "${FG_USER_EXISTS}" != "1" ]]; then
    FG_PWD="$(python3 -c 'import secrets; print(secrets.token_urlsafe(24))')"
    kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user create \
        --username "${FORGEJO_MACHINE_USER}" \
        --password "${FG_PWD}" \
        --email "${FORGEJO_MACHINE_USER}@oci.local" \
        --must-change-password=false >/dev/null
    echo "  created Forgejo machine user '${FORGEJO_MACHINE_USER}'"
else
    echo "  Forgejo machine user '${FORGEJO_MACHINE_USER}' already exists"
fi

FG_TOKEN_NAME="${FORGEJO_TOKEN_PREFIX}-$(date +%Y%m%d%H%M%S)"
FORGEJO_API_TOKEN="$(kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user generate-access-token \
    -u "${FORGEJO_MACHINE_USER}" -t "${FG_TOKEN_NAME}" --scopes all --raw | tr -d '\r\n')"
if [[ -z "${FORGEJO_API_TOKEN}" ]]; then
    echo "ERROR: failed to generate Forgejo access token." >&2
    exit 1
fi

# Remove superseded tokens (keep the freshly minted one, identified by SHA1).
FG_TOKEN_SHA="$(printf '%s' "${FORGEJO_API_TOKEN}" | sha1sum | awk '{print $1}')"
FG_LISTED="$(curl -sf -H "Authorization: token ${FORGEJO_API_TOKEN}" \
    "http://localhost:${PF_PORT}/api/v1/users/${FORGEJO_MACHINE_USER}/tokens" 2>/dev/null || true)"
if [[ -n "${FG_LISTED}" ]]; then
    while IFS=$'\t' read -r tid tname tsha; do
        [[ -z "${tid}" ]] && continue
        if [[ "${tname}" == ${FORGEJO_TOKEN_PREFIX}* && "${tsha}" != "${FG_TOKEN_SHA}" ]]; then
            curl -sf -X DELETE -H "Authorization: token ${FORGEJO_API_TOKEN}" \
                "http://localhost:${PF_PORT}/api/v1/users/${FORGEJO_MACHINE_USER}/tokens/${tid}" >/dev/null 2>&1 || true
            echo "  removed superseded Forgejo token ${tid} (${tname})"
        fi
    done < <(echo "${FG_LISTED}" | python3 -c "import json,sys; [print(str(t['id']) + '\t' + t['name'] + '\t' + t.get('sha1','')) for t in json.load(sys.stdin)]" 2>/dev/null || true)
fi

# Verify the token authenticates.
FG_VERIFY="$(curl -sf -H "Authorization: token ${FORGEJO_API_TOKEN}" "http://localhost:${PF_PORT}/api/v1/user" 2>/dev/null | python3 -c 'import json,sys; print(json.load(sys.stdin).get("login",""))' 2>/dev/null || true)"
if [[ "${FG_VERIFY}" != "${FORGEJO_MACHINE_USER}" ]]; then
    echo "ERROR: Forgejo token verification failed (got login='${FG_VERIFY}')." >&2
    exit 1
fi
echo "  minted + verified Forgejo access token '${FG_TOKEN_NAME}'"

# Grant site-admin to the machine user: the OnboardingSaga / OffboardingEngine
# create and delete Forgejo user accounts through admin APIs that only site
# admins may call ("user should be the site admin"). This Forgejo build's
# Edit-User API ignores is_admin, so the flag is set directly in the Forgejo
# database (idempotent UPDATE).
FG_IS_ADMIN="$(kubectl exec -n oci-internal deployment/forgejo -- forgejo admin user list 2>/dev/null | awk -v u="${FORGEJO_MACHINE_USER}" '$2==u {print $5}')"
if [[ "${FG_IS_ADMIN}" == "true" ]]; then
    echo "  Forgejo machine user '${FORGEJO_MACHINE_USER}' is already site-admin"
else
    INT_PG_PASS="$(kv_field secret/oci-internal/config POSTGRES_PASSWORD)"
    if [[ -z "${INT_PG_PASS}" ]]; then
        echo "WARNING: POSTGRES_PASSWORD missing in OpenBao secret/oci-internal/config; cannot grant Forgejo site-admin." >&2
    fi
    FG_DB_NAME="$(kubectl exec -n oci-internal deployment/forgejo -- sh -c "grep -m1 -E '^[[:space:]]*NAME[[:space:]]*=' /etc/gitea/app.ini 2>/dev/null" 2>/dev/null | awk -F= '{print $2}' | tr -d '[:space:]')"
    [[ -z "${FG_DB_NAME}" ]] && FG_DB_NAME="forgejo"
    FG_GRANT_OUT="$(kubectl exec -i -n oci-internal postgres-internal-0 -c postgres -- \
        env PGPASSWORD="${INT_PG_PASS}" psql -U oci_admin -d "${FG_DB_NAME}" -tA \
        -c "UPDATE \"user\" SET is_admin = true WHERE name = '${FORGEJO_MACHINE_USER}' RETURNING is_admin;" 2>/dev/null || true)"
    if [[ "${FG_GRANT_OUT}" == "t" ]]; then
        echo "  granted site-admin to Forgejo machine user '${FORGEJO_MACHINE_USER}'"
    else
        echo "WARNING: could not grant site-admin to Forgejo machine user '${FORGEJO_MACHINE_USER}'." >&2
    fi
fi
kill "${PF_PID}" 2>/dev/null || true
trap - EXIT

# --- 3. Frappe / ERPNext sites + API keys ----------------------------------
echo "[3/5] Provisioning Frappe/ERPNext sites + API keys..."
INT_PG_PASS="$(kv_field secret/oci-internal/config POSTGRES_PASSWORD)"
if [[ -z "${INT_PG_PASS}" ]]; then
    echo "ERROR: FRAPPE bootstrap requires POSTGRES_PASSWORD in OpenBao secret/oci-internal/config." >&2
    exit 1
fi
if [[ -z "${FRAPPE_ADMIN_PW}" ]]; then
    FRAPPE_ADMIN_PW="$(kv_field secret/oci-internal/config FRAPPE_ADMIN_PASSWORD)"
fi
if [[ -z "${FRAPPE_ADMIN_PW}" ]]; then
    FRAPPE_ADMIN_PW="$(python3 -c 'import secrets; print(secrets.token_urlsafe(12))')"
    echo "  generated new Frappe Administrator password (stored in OpenBao, never printed)"
fi

# Ensure the PostgreSQL maintenance database named after the superuser exists;
# Frappe v15 opens its root connection to database=<root_login> before
# creating the site database.
kubectl exec -n oci-internal postgres-internal-0 -c postgres -- sh -c \
    "psql -U oci_admin -d oci_internal -tAc \"SELECT 1 FROM pg_database WHERE datname='${PG_MAINT_DB}'\" | grep -q 1 || \
     psql -U oci_admin -d oci_internal -c \"CREATE DATABASE ${PG_MAINT_DB} OWNER oci_admin\"" >/dev/null

provision_frappe_site() {
    local deploy="$1" site="$2" db="$3"
    local has_site
    has_site="$(kubectl exec -n oci-internal "deployment/${deploy}" -- sh -c \
        "test -d /home/frappe/frappe-bench/sites/${site} && echo yes || echo no" 2>/dev/null || echo no)"
    if [[ "${has_site}" != "yes" ]]; then
        echo "  creating Frappe site ${site} (db ${db}) on ${deploy}..."
        # shellcheck disable=SC2016  # $SITE/$DB/$PGPW/$APW expand in the pod's sh
        kubectl exec -n oci-internal "deployment/${deploy}" -- \
            env PGPW="${INT_PG_PASS}" APW="${FRAPPE_ADMIN_PW}" SITE="${site}" DB="${db}" sh -c '
cd /home/frappe/frappe-bench
bench set-config -g db_host postgres-internal-service >/dev/null
bench set-config -g db_port 5432 >/dev/null
bench set-config -g redis_cache "redis://valkey-service.oci-core.svc.cluster.local:6379" >/dev/null
bench set-config -g redis_queue "redis://valkey-service.oci-core.svc.cluster.local:6379" >/dev/null
bench new-site "$SITE" --db-type postgres --db-name "$DB" \
--db-root-username oci_admin --db-root-password "$PGPW" \
--admin-password "$APW" --install-app erpnext --set-default \
>/tmp/new-site.log 2>&1 || { tail -5 /tmp/new-site.log; exit 1; }
# The frappe-core validate_link_filters PostgreSQL incompatibility is
# patched by install_frappe_hrms (which runs after site provisioning).
chown -R frappe:root /home/frappe/frappe-bench/sites
'
        echo "  Frappe site ${site} created"
    else
        echo "  Frappe site ${site} already exists"
    fi

    # Obtain the Administrator API key/secret through the REST API via a
    # local port-forward (the workstation cannot resolve cluster DNS names).
    local svc keys pf_port pf_pid ready
    svc="${deploy/erpnext-frappe/erpnext-service}"
    svc="${svc/frappe-hr/frappe-hr-service}"
    pf_port=$(( 31000 + RANDOM % 4000 ))
    kubectl port-forward -n oci-internal "svc/${svc}" "${pf_port}:8000" >/dev/null 2>&1 &
    pf_pid=$!
    ready=false
    for _ in $(seq 1 20); do
        if PF_PORT="${pf_port}" python3 -c '
import os, socket
s = socket.create_connection(("localhost", int(os.environ["PF_PORT"])), timeout=2)
s.close()
' 2>/dev/null; then
            ready=true
            break
        fi
        sleep 1
    done
    if [[ "${ready}" != "true" ]]; then
        kill "${pf_pid}" 2>/dev/null || true
        wait "${pf_pid}" 2>/dev/null || true
        echo "ERROR: port-forward to ${svc} did not become ready." >&2
        return 1
    fi
    # Probe the REST API for the Administrator API key/secret. Returns
    # "APIKEY<TAB>APISECRET" on success, empty on any failure.
    frappe_probe_keys() {
        SITE="${site}" APW="${FRAPPE_ADMIN_PW}" PF_PORT="${pf_port}" python3 - <<'PYEOF'
import json, os, sys, urllib.request

site = os.environ["SITE"]
apw = os.environ["APW"]
base = "http://localhost:" + os.environ["PF_PORT"]

def req(method, path, data=None, cookie=None):
    headers = {
        "Accept": "application/json",
        "Content-Type": "application/json",
        "X-Frappe-Site-Name": site,
    }
    if cookie:
        headers["Cookie"] = cookie
    body = json.dumps(data).encode() if data is not None else None
    r = urllib.request.Request(base + path, data=body, headers=headers, method=method)
    resp = urllib.request.urlopen(r, timeout=15)
    set_cookie = resp.headers.get("Set-Cookie")
    cookie2 = cookie
    if set_cookie:
        pair = set_cookie.split(";")[0]
        cookie2 = pair if not cookie else (cookie if pair in cookie else cookie + "; " + pair)
    return resp.read().decode(), cookie2

try:
    _, cookie = req("POST", "/api/method/login", {"usr": "Administrator", "pwd": apw})
    raw, _ = req("POST", "/api/method/frappe.core.doctype.user.user.generate_keys",
                 {"user": "Administrator"}, cookie)
    doc = json.loads(raw)
    print(doc["message"]["api_key"] + "\t" + doc["message"]["api_secret"])
except Exception:
    sys.exit(0)
PYEOF
    }
    keys="$(frappe_probe_keys)" || true
    if [[ -z "${keys}" ]]; then
        # The site may predate this bootstrap with an unknown Administrator
        # password; realign it to the bootstrap-managed password and retry.
        echo "  login failed for ${site}; resetting Administrator password and retrying..."
        # shellcheck disable=SC2016  # $SITE/$APW expand in the pod's sh
        kubectl exec -n oci-internal "deployment/${deploy}" -- \
            env APW="${FRAPPE_ADMIN_PW}" SITE="${site}" sh -c \
            'cd /home/frappe/frappe-bench && bench --site "$SITE" set-admin-password "$APW" >/dev/null 2>&1' || true
        sleep 3
        keys="$(frappe_probe_keys)" || true
    fi
    kill "${pf_pid}" 2>/dev/null || true
    wait "${pf_pid}" 2>/dev/null || true
    if [[ -z "${keys}" ]]; then
        echo "ERROR: failed to obtain API keys for Frappe site ${site} (or delete the site: kubectl exec -n oci-internal deployment/${deploy} -- rm -rf /home/frappe/frappe-bench/sites/${site} and re-run)." >&2
        return 1
    fi
    if [[ "${deploy}" == "${FRAPPE_DEPLOY}" ]]; then
        FRAPPE_API_KEY="${keys%%	*}"
        FRAPPE_API_SECRET="${keys#*	}"
    fi
    # The Frappe-HR site is provisioned for its own sake; only the
    # ERPNext Administrator keys are consumed and synced to OpenBao,
    # so the HR keys obtained above are intentionally dropped.
    echo "  obtained API key for ${site}"
}
provision_frappe_site "${FRAPPE_DEPLOY}" "${FRAPPE_SITE}" "${FRAPPE_DB}"
provision_frappe_site "${FRAPPE_HR_DEPLOY}" "${FRAPPE_HR_SITE}" "${FRAPPE_HR_DB}"

# Seed Frappe Activity Type reference records for the workforce service's
# valid timesheet task codes (internal/service/workforce/timesheets_payroll.go):
# Timesheet TimeLogs link to Activity Type by name, and ERPNext v15 ships the
# DocType but no records. Runs against the site the internal-bll Frappe client
# targets (FRAPPE_SITE) using the Administrator API keys just obtained.
seed_frappe_activity_types() {
    local deploy="$1" site="$2" fkey="$3" fsecret="$4"
    local pyfile out
    pyfile="$(mktemp)"
    cat > "${pyfile}" <<'PYEOF'
import json, os, sys, urllib.error, urllib.parse, urllib.request

site = os.environ["SITE"]
base = "http://localhost:8000"
headers = {
    "Accept": "application/json",
    "Content-Type": "application/json",
    "X-Frappe-Site-Name": site,
    "Authorization": "token " + os.environ["FKEY"] + ":" + os.environ["FSECRET"],
}

codes = ["habitat_maintenance", "feline_feeding", "veterinary_assist", "admin", "invest_ops"]
seeded = 0
for code in codes:
    quoted = urllib.parse.quote(code)
    probe = urllib.request.Request(base + "/api/resource/Activity%20Type/" + quoted, headers=headers)
    try:
        urllib.request.urlopen(probe, timeout=15)
        continue
    except urllib.error.HTTPError as exc:
        if exc.code != 404:
            raise
    body = json.dumps({"activity_type": code, "disabled": 0}).encode()
    create = urllib.request.Request(base + "/api/resource/Activity%20Type", data=body, headers=headers, method="POST")
    urllib.request.urlopen(create, timeout=15)
    seeded += 1
print("SEEDED " + str(seeded))
PYEOF
    out="$(kubectl exec -i -n oci-internal "deployment/${deploy}" -- \
        env SITE="${site}" FKEY="${fkey}" FSECRET="${fsecret}" python3 - < "${pyfile}" 2>&1)"
    rm -f "${pyfile}"
    if [[ "${out}" != *"SEEDED "* ]]; then
        echo "ERROR: Frappe Activity Type seed failed on ${site}:" >&2
        echo "${out}" >&2
        return 1
    fi
    echo "  seeded ${out#*SEEDED } Frappe Activity Type record(s) on ${site}"
}
seed_frappe_activity_types "${FRAPPE_DEPLOY}" "${FRAPPE_SITE}" "${FRAPPE_API_KEY}" "${FRAPPE_API_SECRET}"

# --- 3b. Frappe HR (hrms) app + payroll master data ------------------------
# The internal-bll payroll integration targets ERPNext HR DocTypes (Salary
# Slip, Payroll Entry, Employee, Salary Structure Assignment). The stock
# frappe/erpnext image does not bundle the vendor hrms app, so install it
# idempotently and seed the payroll master records once. The seed runs
# in-process (bench env python) so Company.insert() executes the full
# on_update hooks (chart of accounts, cost centers, departments).
# The gunicorn serving Frappe runs as container PID 1 with --preload; its
# long-lived workers keep whatever module state they imported at request
# time. After an in-place hrms install (or a container restart followed by
# bootstrap), workers can hold a missing or partial 'hrms' module
# (e.g. an empty namespace package left by a failed import), which surfaces
# later as AttributeError: module 'hrms' has no attribute 'refetch_resource'
# on Employee saves. Recycle the workers (the master, PID 1, respawns them
# and the fresh processes import hrms cleanly via the site-packages
# symlink). Never touch PID 1 itself: restarting it would wipe the
# container-layer state (sites, apps, patches) that bootstrap relies on.
recycle_frappe_workers() {
    local deploy="$1"
    local out
    local rc=0
    # shellcheck disable=SC2016 # $vars expand in the remote sh, not locally
    out="$(kubectl exec -n oci-internal "deployment/${deploy}" -- sh -c '
killed=0
for p in /proc/[0-9]*/; do
    pid=${p#/proc/}; pid=${pid%/}
    [ "$pid" = "1" ] && continue
    cmd=$(tr "\0" " " < "$p/cmdline" 2>/dev/null) || continue
    case "$cmd" in
        *gunicorn*)
            ppid=$(awk "{print \$4}" "$p/stat" 2>/dev/null)
            if [ "$ppid" = "1" ]; then kill "$pid" 2>/dev/null && killed=$((killed+1)); fi
            ;;
    esac
done
echo "recycled ${killed} gunicorn worker(s)"
' 2>&1)" || rc=$?
    if [[ "${rc}" -ne 0 ]]; then
        echo "WARN: gunicorn worker recycle failed on ${deploy}: ${out}" >&2
        return 0
    fi
    echo "  ${out} on ${deploy}"
}

install_frappe_hrms() {
    local deploy="$1" site="$2"
    local has_hrms
    # shellcheck disable=SC2016  # python source; SITE comes via env, not shell expansion
    # The DB alone is not proof: a pod recreation can drop the writable
    # layer (apps/hrms, patched frappe core) while the DB still has the
    # installed DocTypes. Require the on-disk app and the PostgreSQL
    # patch marker too, so a lost layer triggers a reinstall.
    has_hrms="$(kubectl exec -n oci-internal "deployment/${deploy}" -- \
        env SITE="${site}" sh -c '
test -d /home/frappe/frappe-bench/apps/hrms || { echo no; exit 0; }
grep -q "isinstance(link_filters_value, str)" /home/frappe/frappe-bench/apps/frappe/frappe/core/doctype/doctype/doctype.py 2>/dev/null || { echo no; exit 0; }
cd /home/frappe/frappe-bench/sites
/home/frappe/frappe-bench/env/bin/python -c "
import frappe, os
frappe.init(site=os.environ[\"SITE\"])
frappe.connect()
print(\"yes\" if frappe.db.exists(\"DocType\", \"Salary Slip\") else \"no\")
" 2>/dev/null || echo no')"
    if [[ "${has_hrms}" == "yes" ]]; then
        echo "  hrms app already installed on ${site}"
        recycle_frappe_workers "${deploy}"
        return 0
    fi

    echo "  installing frappe/hrms (version-15) on ${deploy}..."
    local out
    local rc=0
    # shellcheck disable=SC2016  # $SITE expands in the pod's sh
    out="$(kubectl exec -i -n oci-internal "deployment/${deploy}" -- \
        env SITE="${site}" sh -c '
set -e
cd /home/frappe/frappe-bench
if [ ! -d apps/hrms ]; then
    bench get-app https://github.com/frappe/hrms --branch version-15 --skip-assets >/tmp/hrms-get.log 2>&1 || { tail -15 /tmp/hrms-get.log; exit 1; }
    chown -R frappe:root apps/hrms
fi
cat > /tmp/hrms-pg-patch.py
/home/frappe/frappe-bench/env/bin/python /tmp/hrms-pg-patch.py
bench --site "$SITE" install-app hrms --force >/tmp/hrms-install.log 2>&1 || { tail -15 /tmp/hrms-install.log; exit 1; }
# The long-running gunicorn (container PID 1, --preload) has a frozen
# sys.path: .pth files written by get-app only take effect at interpreter
# startup. Expose the hrms package inside site-packages (live-picked-up
# by the running workers) and drop the module-map cache so the workers
# rebuild it with hrms.
ln -sfn /home/frappe/frappe-bench/apps/hrms/hrms /home/frappe/frappe-bench/env/lib/python3.11/site-packages/hrms
cd /home/frappe/frappe-bench/sites
/home/frappe/frappe-bench/env/bin/python -c "
import frappe
frappe.init(site=\"$SITE\")
frappe.connect()
cache = frappe.cache()
cache.delete_value(\"app_modules\")
cache.delete_value(\"installed_app_modules\")
"
cd /home/frappe/frappe-bench
chown -R frappe:root /home/frappe/frappe-bench/sites
echo "HRMS_INSTALLED"
' 2>&1 < "${SCRIPT_DIR}/frappe-hrms-postgres-patch.py")" || rc=$?
    if [[ "${out}" != *"HRMS_INSTALLED"* ]]; then
        echo "ERROR: hrms install failed on ${deploy}:" >&2
        echo "${out}" >&2
        return 1
    fi
    echo "  hrms app installed"
    recycle_frappe_workers "${deploy}"
}
install_frappe_hrms "${FRAPPE_DEPLOY}" "${FRAPPE_SITE}"

seed_frappe_payroll_master() {
    local deploy="$1" site="$2"
    local pyfile out rc
    pyfile="$(mktemp)"
    cat > "${pyfile}" <<'PYEOF'
import os

import frappe

frappe.init(site=os.environ["SITE"], sites_path="/home/frappe/frappe-bench/sites")
frappe.connect()

COMPANY = "Orange Cat Investments LLC"
COMPONENTS = [
    ("Base Salary", "Earning", 5000),
    ("Federal Tax", "Deduction", 800),
    ("Social Security", "Deduction", 400),
]
STRUCTURE = "OCI Standard Monthly"

created = []

if not frappe.db.exists("Warehouse Type", "Transit"):
    # The setup wizard normally seeds this; Company.on_update's default
    # warehouse "Goods In Transit" links to it, so create it first.
    frappe.get_doc({"doctype": "Warehouse Type", "name": "Transit"}).insert(ignore_permissions=True)
    created.append("Warehouse Type Transit")

for gname in ["Female", "Male", "Other", "Transgender", "Non-Conforming"]:
    # The setup wizard normally seeds Gender records; Employee.gender is a
    # Link to this doctype, so payroll employee creation fails without them.
    if not frappe.db.exists("Gender", gname):
        frappe.get_doc({"doctype": "Gender", "gender": gname}).insert(ignore_permissions=True)
        created.append("Gender " + gname)

if not frappe.db.exists("Custom Field", {"dt": "Employee", "fieldname": "oci_employee_id"}):
    # The Employee doctype has no built-in field to store the OCI employee
    # ID; the payroll bridge keys EnsurePayrollEmployee lookups on this.
    frappe.get_doc({
        "doctype": "Custom Field",
        "dt": "Employee",
        "fieldname": "oci_employee_id",
        "fieldtype": "Data",
        "label": "OCI Employee ID",
        "insert_after": "employee_name",
        "read_only": 1,
    }).insert(ignore_permissions=True)
    created.append("Custom Field Employee.oci_employee_id")

if not frappe.db.exists("Company", COMPANY):
    frappe.get_doc({
        "doctype": "Company",
        "company_name": COMPANY,
        "company_abbr": "OCI",
        "country": "United States",
        "default_currency": "USD",
        "chart_of_accounts": "Standard",
        "disabled": 0,
    }).insert(ignore_permissions=True)
    created.append("Company " + COMPANY)

for comp, ctype, _amount in COMPONENTS:
    if not frappe.db.exists("Salary Component", comp):
        frappe.get_doc({
            "doctype": "Salary Component",
            "salary_component": comp,
            "type": ctype,
            "disabled": 0,
        }).insert(ignore_permissions=True)
        created.append("Salary Component " + comp)

def build_structure():
    return {
        "doctype": "Salary Structure",
        "company": COMPANY,
        "payroll_frequency": "Monthly",
        "salary_slip_based_on_timesheet": 0,
        "is_active": "Yes",
        "earnings": [
            {"salary_component": "Base Salary", "amount": 5000},
        ],
        "deductions": [
            {"salary_component": "Federal Tax", "amount": 800},
            {"salary_component": "Social Security", "amount": 400},
        ],
    }

if not frappe.db.exists("Salary Structure", STRUCTURE):
    # Salary Structure autoname is "prompt": the document name must be
    # set explicitly.
    structure = frappe.get_doc(build_structure())
    structure.name = STRUCTURE
    structure.insert(ignore_permissions=True)
    structure.submit()
    created.append("Salary Structure " + structure.name)
elif frappe.db.get_value("Salary Structure", STRUCTURE, "docstatus") != 1:
    # HRMS only accepts submitted structures for salary slips; submit a
    # draft left by an earlier run instead of leaving it unusable.
    structure = frappe.get_doc("Salary Structure", STRUCTURE)
    structure.flags.ignore_permissions = True
    structure.submit()
    created.append("Salary Structure " + STRUCTURE + " submitted")

if not frappe.db.count("Account", filters={"company": COMPANY}):
    # Company.on_update normally creates the chart of accounts on insert;
    # re-run it once if the first pass was skipped for any reason.
    company = frappe.get_doc("Company", COMPANY)
    company.flags.ignore_permissions = True
    company.run_method("on_update")
    created.append("Company " + COMPANY + " accounts")

frappe.db.commit()
print("SEEDED " + str(len(created)))
for item in created:
    print("  - " + item)
PYEOF
    rc=0
    out="$(kubectl exec -i -n oci-internal "deployment/${deploy}" -- \
        env SITE="${site}" sh -c 'mkdir -p /home/frappe/logs && cd /home/frappe/frappe-bench/sites && exec /home/frappe/frappe-bench/env/bin/python -' < "${pyfile}" 2>&1)" || rc=$?
    rm -f "${pyfile}"
    if [[ ${rc} -ne 0 || "${out}" != *"SEEDED "* ]]; then
        echo "ERROR: Frappe payroll master seed failed on ${site}:" >&2
        echo "${out}" >&2
        return 1
    fi
    echo "  seeded Frappe payroll master data: ${out#*SEEDED } record(s)"
}
seed_frappe_payroll_master "${FRAPPE_DEPLOY}" "${FRAPPE_SITE}"

# --- 4. Snipe-IT users, token, deploy-pool asset ----------------------------
echo "[4/5] Provisioning Snipe-IT machine user, token, and deploy-pool asset..."
# Reuse the published admin password on reruns: the admin account is only
# created on the first run, so a freshly generated value would never be
# applied to the live account while the KV sync would overwrite the working
# credential with an unusable one. (The machine account, by contrast, is
# reachable only through its Passport token, so its password IS rotated and
# force-applied on every run.)
SNIPER_ADMIN_PW="$(kv_field "secret/oci-internal/config" "SNIPEIT_ADMIN_PASSWORD")"
if [[ -z "${SNIPER_ADMIN_PW}" ]]; then
    SNIPER_ADMIN_PW="$(python3 -c 'import secrets; print(secrets.token_urlsafe(18))')"
fi
SNIPER_MACHINE_PW="$(python3 -c 'import secrets; print(secrets.token_urlsafe(18))')"
SNIPE_PROBE="$(kubectl get pod -n oci-internal -l app=snipe-it -o jsonpath='{.items[0].metadata.name}')"
# Passport personal access tokens need an RSA keypair; the stock image ships
# dangling symlinks and only the web installer would generate them.
if ! kubectl exec -n oci-internal "${SNIPE_PROBE}" -- sh -c 'test -s /var/lib/snipeit/keys/oauth-private.key' 2>/dev/null; then
    echo "  generating Snipe-IT Passport keys..."
    kubectl exec -n oci-internal "${SNIPE_PROBE}" -- php artisan passport:keys >/dev/null 2>&1 || true
fi
# Apache workers run as the unprivileged 'docker' user (uid 10000); keys
# generated by a root exec are 0600 root-owned and unreadable, which makes
# every API route 500 with "oauth-public.key does not exist or is not
# readable". Re-own them to the apache runtime user.
kubectl exec -n oci-internal "${SNIPE_PROBE}" -- sh -c \
    'chown 10000:50 /var/lib/snipeit/keys/*.key 2>/dev/null; chmod 640 /var/lib/snipeit/keys/*.key 2>/dev/null; true'
# createToken() requires a personal access client bound to the 'users'
# provider; the stock image only creates one through the web installer.
SNIPE_PERSONAL_CLIENTS="$(kubectl exec -n oci-internal "${SNIPE_PROBE}" -- \
    php artisan tinker --execute='echo \Laravel\Passport\Client::where("personal_access_client", true)->count();' 2>/dev/null | grep -oE '^[0-9]+$' | tail -1 || true)"
if [[ "${SNIPE_PERSONAL_CLIENTS:-0}" == "0" ]]; then
    echo "  creating Snipe-IT Passport personal access client..."
    kubectl exec -n oci-internal "${SNIPE_PROBE}" -- \
        php artisan passport:client --personal --no-interaction >/dev/null 2>&1 || true
fi
# The web installer never runs in-cluster, and CheckForSetup redirects every
# route to /setup until the settings table has a row. Seed it idempotently
# (query builder: Eloquent saves silently no-op in CLI tinker context).
# shellcheck disable=SC2016  # PHP code; $vars expand in PHP, not here
SNIPE_SETTINGS="$(kubectl exec -n oci-internal "${SNIPE_PROBE}" -- php artisan tinker --execute='
$db = \Illuminate\Support\Facades\DB::table("settings");
if ($db->count() === 0) {
    $db->insert([
        "site_name" => "Orange Cat Investments",
        "alert_email" => "admin@oci.local",
        "alerts_enabled" => 1,
        "pwd_secure_min" => 10,
        "brand" => 1,
        "locale" => "en-US",
        "default_currency" => "USD",
        "created_by" => 1,
        "next_auto_tag_base" => 1,
        "zerofill_count" => 0,
        "link_light_color" => "#296282",
        "link_dark_color" => "#296282",
        "nav_link_color" => "#FFFFFF",
        "created_at" => now(),
        "updated_at" => now(),
    ]);
    echo "SEEDED\n";
} else {
    echo "EXISTS\n";
}
' 2>&1)"
if [[ "${SNIPE_SETTINGS}" != *"SEEDED"* && "${SNIPE_SETTINGS}" != *"EXISTS"* ]]; then
    echo "ERROR: Snipe-IT settings seed failed:" >&2
    echo "${SNIPE_SETTINGS}" >&2
    exit 1
fi
if [[ "${SNIPE_SETTINGS}" == *"SEEDED"* ]]; then
    echo "  seeded Snipe-IT settings row"
else
    echo "  Snipe-IT settings row already present"
fi
# The SNIPER_* variables must be set inside the pod (env after the "--"
# separator); a prefix on the kubectl client would not reach the container.
# shellcheck disable=SC2016  # PHP code; $vars expand in PHP, not here
SNIPE_SETUP="$(kubectl exec -i -n oci-internal "${SNIPE_PROBE}" -- \
    env SNIPER_MACHINE_USER="${SNIPER_MACHINE_USER}" SNIPER_ADMIN_USER="admin" \
    SNIPER_ADMIN_PW="${SNIPER_ADMIN_PW}" SNIPER_MACHINE_PW="${SNIPER_MACHINE_PW}" \
    SNIPER_ASSET_TAG="${SNIPER_ASSET_TAG}" \
    SNIPER_MODEL_NAME="${SNIPER_MODEL_NAME}" php artisan tinker --execute='
$machineUser = env("SNIPER_MACHINE_USER");
$adminUser = env("SNIPER_ADMIN_USER");
$assetTag = env("SNIPER_ASSET_TAG");
$modelName = env("SNIPER_MODEL_NAME");
// Superuser/admin rights live in the users.permissions JSON column.
$perms = json_encode(["superuser" => "1", "admin" => "1"]);

$admin = \App\Models\User::where("username", $adminUser)->first();
if (!$admin) {
    $admin = \App\Models\User::create([
        "username" => $adminUser,
        "first_name" => "OCI",
        "last_name" => "Admin",
        "email" => $adminUser . "@oci.local",
        "password" => \Illuminate\Support\Facades\Hash::make(env("SNIPER_ADMIN_PW")),
        "permissions" => $perms,
        "activated" => 1,
        "activated_at" => now(),
    ]);
    echo "created admin user\n";
}

$machine = \App\Models\User::where("username", $machineUser)->first();
if (!$machine) {
    $machine = \App\Models\User::create([
        "username" => $machineUser,
        "first_name" => "OCI",
        "last_name" => "BLL",
        "email" => $machineUser . "@oci.local",
        // Machine user authenticates exclusively via the Passport token;
        // the password is a fresh random value rotated on every run so a
        // previously provisioned (fixed-placeholder) password stops working.
        "password" => \Illuminate\Support\Facades\Hash::make(env("SNIPER_MACHINE_PW")),
        "permissions" => $perms,
        "activated" => 1,
        "activated_at" => now(),
    ]);
    echo "created machine user\n";
}

$machine->tokens()->where("name", "oci-cots")->delete();
$token = $machine->createToken("oci-cots")->accessToken;
// Eloquent mass-assignment can drop the permissions column in CLI context,
// so force superuser rights through the query builder for both users.
\Illuminate\Support\Facades\DB::table("users")
    ->whereIn("username", [$adminUser, $machineUser])
    ->update(["permissions" => $perms]);
// Rotate the machine account password hash on every run; the account is
// reachable only through the Passport token issued below, so no interactive
// credential ever works against it.
\Illuminate\Support\Facades\DB::table("users")
    ->where("username", $machineUser)
    ->update(["password" => \Illuminate\Support\Facades\Hash::make(env("SNIPER_MACHINE_PW"))]);
// AssetModel/Asset Eloquent saves are intercepted by the app validation
// listeners and silently no-op in CLI context, so seed via the query builder.
$db = \Illuminate\Support\Facades\DB::table("models");
$modelId = $db->where("name", $modelName)->value("id");
if (!$modelId) {
    $modelId = $db->insertGetId(["name" => $modelName, "model_number" => "MBP16-M3", "created_at" => now(), "updated_at" => now()]);
}
$readyStatus = \App\Models\Statuslabel::where("name", "Ready to Deploy")->value("id") ?: 2;
$assets = \Illuminate\Support\Facades\DB::table("assets");
$assetId = $assets->where("asset_tag", $assetTag)->value("id");
if (!$assetId) {
    $assetId = $assets->insertGetId([
        "asset_tag" => $assetTag,
        "name" => "Deploy Pool Laptop",
        "model_id" => $modelId,
        "status_id" => $readyStatus,
        "created_at" => now(),
        "updated_at" => now(),
    ]);
}
echo "TOKEN:" . $token . "\n";
echo "ASSET_ID:" . $assetId . "\n";
' 2>&1)"
if [[ "${SNIPE_SETUP}" != *"TOKEN:"* || "${SNIPE_SETUP}" != *"ASSET_ID:"* ]]; then
    echo "ERROR: Snipe-IT provisioning failed:" >&2
    echo "${SNIPE_SETUP}" >&2
    exit 1
fi
SNIPEIT_API_TOKEN="$(printf '%s' "${SNIPE_SETUP}" | sed -n 's/^TOKEN://p' | tail -1)"
SNIPEIT_DEPLOY_ASSET_ID="$(printf '%s' "${SNIPE_SETUP}" | sed -n 's/^ASSET_ID://p' | tail -1)"
if [[ -z "${SNIPEIT_API_TOKEN}" || -z "${SNIPEIT_DEPLOY_ASSET_ID}" ]]; then
    echo "ERROR: Snipe-IT provisioning produced empty token/asset id:" >&2
    echo "${SNIPE_SETUP}" >&2
    exit 1
fi
echo "  minted Snipe-IT API token for '${SNIPER_MACHINE_USER}'; deploy-pool asset id=${SNIPEIT_DEPLOY_ASSET_ID}"

# --- 5. OpenBao sync + ESO refresh ------------------------------------------
echo "[5/5] Syncing credentials into OpenBao and triggering ESO refresh..."
kv_merge_put secret/oci-internal/config \
    "FRAPPE_ADMIN_PASSWORD=${FRAPPE_ADMIN_PW}" \
    "SNIPEIT_ADMIN_PASSWORD=${SNIPER_ADMIN_PW}"
# Sync every consumer environment: the Forgejo and Snipe-IT tokens are
# shared credentials that this run just rotated (previous tokens revoked),
# so writing only to the --env target would strand the other environment
# with revoked credentials and break its COTS integrations.
for ns in oci-core oci-dev; do
    kv_merge_put "secret/${ns}/config" \
        "FRAPPE_API_KEY=${FRAPPE_API_KEY}" \
        "FRAPPE_API_SECRET=${FRAPPE_API_SECRET}" \
        "FORGEJO_API_TOKEN=${FORGEJO_API_TOKEN}" \
        "SNIPEIT_API_TOKEN=${SNIPEIT_API_TOKEN}" \
        "SNIPEIT_DEPLOY_ASSET_ID=${SNIPEIT_DEPLOY_ASSET_ID}"
done

# The external-sim SecretStore role is scoped to secret/external-sim/* only,
# so mirror the five mock-credential keys into the dedicated KV paths (the
# BLLs keep reading the per-env config through the core/dev reader roles).
sync_sim_kv() {
    local src="$1" dst="$2"
    local rmq apca_id apca_secret plaid_id plaid_secret
    rmq="$(kv_field "${src}" RABBITMQ_URL)"
    apca_id="$(kv_field "${src}" APCA_API_KEY_ID)"
    apca_secret="$(kv_field "${src}" APCA_API_SECRET_KEY)"
    plaid_id="$(kv_field "${src}" PLAID_CLIENT_ID)"
    plaid_secret="$(kv_field "${src}" PLAID_SECRET)"
    if [[ -z "${rmq}" || -z "${apca_id}" || -z "${plaid_id}" ]]; then
        echo "WARNING: ${src} lacks mock credentials; skipping ${dst}" >&2
        return 0
    fi
    kv_merge_put "${dst}" \
        "RABBITMQ_URL=${rmq}" \
        "APCA_API_KEY_ID=${apca_id}" \
        "APCA_API_SECRET_KEY=${apca_secret}" \
        "PLAID_CLIENT_ID=${plaid_id}" \
        "PLAID_SECRET=${plaid_secret}"
}
sync_sim_kv secret/oci-core/config secret/external-sim/core
sync_sim_kv secret/oci-dev/config secret/external-sim/dev

# Monitoring secrets: preserve the currently deployed Grafana admin password
# (avoids locking operators out); the meili metrics key must equal the
# oci-core MEILI_MASTER_KEY used by the prometheus exporter.
if [[ -z "${GRAFANA_ADMIN_PW}" ]]; then
    GRAFANA_ADMIN_PW="$(kubectl get deployment grafana -n monitoring -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="GF_SECURITY_ADMIN_PASSWORD")].value}' 2>/dev/null || true)"
fi
if [[ -z "${GRAFANA_ADMIN_PW}" ]]; then
    GRAFANA_ADMIN_PW="$(python3 -c 'import secrets; print(secrets.token_urlsafe(12))')"
fi
MEILI_KEY="$(kv_field secret/oci-core/config MEILI_MASTER_KEY)"
if [[ -z "${MEILI_KEY}" ]]; then
    MEILI_KEY="$(kubectl get secret meili-metrics-secret -n monitoring -o jsonpath='{.data.MEILI_METRICS_KEY}' 2>/dev/null | base64 -d 2>/dev/null || true)"
fi
if [[ -z "${MEILI_KEY}" ]]; then
    MEILI_KEY="$(python3 -c 'import secrets; print(secrets.token_urlsafe(16))')"
fi
kv_merge_put secret/monitoring/config \
    "GF_SECURITY_ADMIN_PASSWORD=${GRAFANA_ADMIN_PW}" \
    "MEILI_METRICS_KEY=${MEILI_KEY}"

for ref in "oci-core/oci-core-secrets" "oci-dev/oci-dev-secrets" "oci-internal/app-secrets" \
           "monitoring/grafana-secrets" "monitoring/meili-metrics-secret" \
           "external-sim/external-sim-core-config" "external-sim/external-sim-dev-config"; do
    ns="${ref%%/*}"
    name="${ref#*/}"
    if kubectl get externalsecret "${name}" -n "${ns}" >/dev/null 2>&1; then
        kubectl annotate externalsecret "${name}" -n "${ns}" force-sync="$(date +%s)" --overwrite >/dev/null
        echo "  triggered ESO refresh for ${ref}"
    fi
done

echo ""
echo "Done. Restart the consuming workloads to pick up the new credentials:"
echo "  kubectl rollout restart deployment/internal-bll -n oci-core"
echo "  kubectl rollout restart deployment/internal-bll -n oci-dev"
echo "  kubectl rollout restart deployment/customer-bll -n oci-core"
echo "  kubectl rollout restart deployment/customer-bll -n oci-dev"
echo "  kubectl rollout restart deployment/oci-worker -n oci-core"
echo "  kubectl rollout restart deployment/oci-worker -n oci-dev"
echo "  kubectl rollout restart deployment/mock-hardware -n external-sim"
echo "  kubectl rollout restart deployment/mock-hardware-dev -n external-sim"
echo "  kubectl rollout restart deployment/grafana -n monitoring"
echo ""
echo "Verify with: kubectl logs -n oci-core deployment/internal-bll | grep 'COTS client'"
