#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# OpenBao Bootstrap & Dynamic PostgreSQL Database Engine Initializer (7.20c)
# ==============================================================================
# Idempotently initializes/unseals OpenBao in oci-core, enables Kubernetes auth,
# seeds KV-v2 platform secrets (preserving any existing live cluster values),
# and configures least-privilege schema-isolated PostgreSQL dynamic roles.
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi

DB_ONLY=false
if [[ "${1:-}" == "--db-only" ]]; then
    DB_ONLY=true
fi

bao_exec() {
    kubectl exec -i -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" "$@"
}

bao_authed() {
    kubectl exec -i -n oci-core openbao-0 -- env BAO_ADDR="http://127.0.0.1:8200" BAO_TOKEN="${ROOT_TOKEN}" "$@"
}

# read_secret_key <namespace> <secret> <key>: print the existing cluster
# Secret value, or empty when absent. Fail-closed: there are no default
# credential fallbacks. Callers must generate a cryptographically random
# value when the lookup comes up empty (see gen_secret).
read_secret_key() {
    local ns="$1" secret="$2" key="$3" out="" errf="" rc=0
    errf="$(mktemp)"
    out="$(kubectl get secret "${secret}" -n "${ns}" -o "jsonpath={.data.${key}}" 2>"${errf}")" || rc=$?
    if (( rc != 0 )); then
        if grep -qi "not found" "${errf}"; then
            rm -f "${errf}"
            return 0
        fi
        cat "${errf}" >&2
        rm -f "${errf}"
        return "${rc}"
    fi
    rm -f "${errf}"
    printf '%s' "${out}" | base64 -d 2>/dev/null || true
}

# gen_secret <nbytes> [prefix]: print a cryptographically random hex value.
# Capture and check the entropy pipeline before printing: a bare printf
# around a command substitution would mask a failing pipeline and emit an
# empty or prefix-only credential. Reject short reads as well.
gen_secret() {
    local nbytes="$1" prefix="${2:-}" hex="" rc=0
    hex="$(head -c "${nbytes}" /dev/urandom | od -An -tx1 | tr -d ' \n')" || rc=$?
    if (( rc != 0 )) || [[ "${#hex}" -ne $(( nbytes * 2 )) ]]; then
        echo "ERROR: gen_secret failed to read ${nbytes} random bytes" >&2
        return 1
    fi
    printf '%s%s' "${prefix}" "${hex}"
}

# Phase 17 (7.68): the PgBackRest repository cipher passphrase is the long-term
# encryption key for the S3 stanza archive.info. It must NEVER be regenerated:
# a fresh passphrase makes the existing stanza unreadable (ERROR: [029] "unable
# to load info file") and silently stalls WAL archiving until the local WAL
# staging backlog exhausts the node root filesystem. OpenBao KV is the
# persistent source of truth; the cluster Secret is a transient ESO projection
# that can be deleted and recreated (see the legacy-secret cleanup loop below),
# so it is consulted only as a fallback.
read_bao_kv_field() {
    local path="$1" key="$2" out="" errf="" rc=0
    # Under `set -euo pipefail` a bare `bao kv get` pipeline would abort the
    # whole bootstrap when the KV path or field was never written, skipping
    # the callers' Secret fallback and initial key generation. Capture the
    # status explicitly: only an expected KV not-found is tolerated (the
    # function returns empty and callers fall back); auth, connectivity,
    # seal, and any other failure stays fatal so a live cipher pass is never
    # silently replaced by a freshly generated one.
    errf="$(mktemp)"
    out="$(bao_authed bao kv get -field="${key}" "${path}" 2>"${errf}")" || rc=$?
    if (( rc == 0 )); then
        printf '%s' "${out}" | tail -n 1
        rm -f "${errf}"
        return 0
    fi
    if grep -qiE "permission denied|invalid token|connection refused|dial tcp|i/o timeout|no such host|sealed|error from server|unavailable|EOF" "${errf}"; then
        cat "${errf}" >&2
        rm -f "${errf}"
        return "${rc}"
    fi
    if grep -qiE "no value found|not found|no such key|not present in secret" "${errf}"; then
        rm -f "${errf}"
        return 0
    fi
    cat "${errf}" >&2
    rm -f "${errf}"
    return "${rc}"
}

# read_existing_secret <kv_path> <kv_key> <namespace> <secret> <key>: recover
# the authoritative OpenBao KV value first, falling back to the ESO-projected
# cluster Secret only when KV confirms absence. Unexpected lookup errors in
# either store are fatal (read_bao_kv_field / read_secret_key return nonzero),
# so a live credential is never silently replaced by a generated one.
read_existing_secret() {
    local kv_path="$1" kv_key="$2" ns="$3" secret="$4" key="$5" val=""
    val="$(read_bao_kv_field "${kv_path}" "${kv_key}")"
    if [[ -n "${val}" ]]; then
        printf '%s' "${val}"
        return 0
    fi
    read_secret_key "${ns}" "${secret}" "${key}"
}

# kv_merge_put <path> <KEY=VAL>...: read-merge-write for KV-v2 paths.
# `bao kv put` with named keys REPLACES the entire entry, so a plain put
# here would wipe sibling keys written by other provisioning scripts
# (e.g. the COTS tokens from scripts/bootstrap-cots-tokens.sh) on every
# deploy. Merging preserves them.
kv_merge_put() {
    local path="$1"; shift
    local current
    current="$(bao_authed bao kv get -format=json "${path}" 2>/dev/null)" || current='{}'
    printf '%s\n' "$@" | CURRENT="${current}" python3 -c '
import json, os, sys
try:
    doc = json.loads(os.environ["CURRENT"])
except Exception:
    doc = {}
data = doc.get("data", {})
if isinstance(data.get("data"), dict):
    data = data["data"]
else:
    data = {}
for line in sys.stdin:
    line = line.rstrip("\n")
    if not line:
        continue
    key, _, val = line.partition("=")
    data[key] = val
print(json.dumps(data))
' | bao_authed bao kv put "${path}" - >/dev/null
}

echo "Waiting for OpenBao pod (oci-core/openbao-0) to start..."
kubectl rollout status statefulset/openbao -n oci-core --timeout=120s 2>/dev/null || \
    kubectl wait --for=jsonpath='{.status.phase}'=Running pod/openbao-0 -n oci-core --timeout=120s

for _ in $(seq 1 30); do
    if kubectl exec -n oci-core openbao-0 -- sh -c 'BAO_ADDR=http://127.0.0.1:8200 bao status >/dev/null 2>&1 || [ $? -eq 2 ]'; then
        break
    fi
    sleep 2
done

STATUS_JSON=$(kubectl exec -n oci-core openbao-0 -- sh -c 'BAO_ADDR=http://127.0.0.1:8200 bao status -format=json || true')
INITIALIZED=$(python3 -c 'import json,sys; print(str(json.loads(sys.argv[1]).get("initialized", False)).lower())' "${STATUS_JSON}")

if [[ "${INITIALIZED}" != "true" ]]; then
    echo "Initializing OpenBao operator (single sandbox unseal share)..."
    INIT_JSON=$(bao_exec bao operator init -key-shares=1 -key-threshold=1 -format=json)
    UNSEAL_KEY=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["unseal_keys_b64"][0])' "${INIT_JSON}")
    ROOT_TOKEN=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["root_token"])' "${INIT_JSON}")

    kubectl create secret generic openbao-unseal-keys \
        --namespace oci-core \
        --from-literal=unseal_key="${UNSEAL_KEY}" \
        --from-literal=root_token="${ROOT_TOKEN}" \
        --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    echo "Stored OpenBao unseal key and root token in cluster secret oci-core/openbao-unseal-keys."
else
    UNSEAL_KEY=$(read_secret_key "oci-core" "openbao-unseal-keys" "unseal_key")
    ROOT_TOKEN=$(read_secret_key "oci-core" "openbao-unseal-keys" "root_token")
    if [[ -z "${UNSEAL_KEY}" || -z "${ROOT_TOKEN}" ]]; then
        echo "ERROR: OpenBao is already initialized, but oci-core/openbao-unseal-keys is missing." >&2
        exit 1
    fi
fi

SEALED=$(python3 -c 'import json,sys; print(str(json.loads(sys.argv[1]).get("sealed", True)).lower())' "${STATUS_JSON}")
if [[ "${SEALED}" == "true" ]]; then
    echo "Unsealing OpenBao..."
    bao_exec bao operator unseal "${UNSEAL_KEY}" >/dev/null
fi

kubectl rollout status statefulset/openbao -n oci-core --timeout=90s

if [[ "${DB_ONLY}" != true ]]; then
    echo "Configuring OpenBao Kubernetes Auth & ESO policies..."
    bao_authed bao auth enable kubernetes 2>/dev/null || true
    bao_authed sh -c 'BAO_ADDR=http://127.0.0.1:8200 BAO_TOKEN="'"${ROOT_TOKEN}"'" bao write auth/kubernetes/config \
        kubernetes_host="https://kubernetes.default.svc"' >/dev/null

    bao_authed bao policy write eso-core-reader - <<'HCL' >/dev/null
path "secret/data/oci-core/*" {
  capabilities = ["read"]
}
path "secret/metadata/oci-core/*" {
  capabilities = ["read", "list"]
}
path "database/creds/workforce-core" {
  capabilities = ["read"]
}
path "database/creds/facilities-core" {
  capabilities = ["read"]
}
path "database/creds/core-invest-core" {
  capabilities = ["read"]
}
path "database/creds/ops-core" {
  capabilities = ["read"]
}
HCL

    bao_authed bao policy write eso-dev-reader - <<'HCL' >/dev/null
path "secret/data/oci-dev/*" {
  capabilities = ["read"]
}
path "secret/metadata/oci-dev/*" {
  capabilities = ["read", "list"]
}
path "database/creds/workforce-dev" {
  capabilities = ["read"]
}
path "database/creds/facilities-dev" {
  capabilities = ["read"]
}
path "database/creds/core-invest-dev" {
  capabilities = ["read"]
}
path "database/creds/ops-dev" {
  capabilities = ["read"]
}
HCL

    bao_authed bao policy write eso-internal-reader - <<'HCL' >/dev/null
path "secret/data/oci-internal/*" {
  capabilities = ["read"]
}
path "secret/metadata/oci-internal/*" {
  capabilities = ["read", "list"]
}
HCL

    bao_authed bao policy write eso-monitoring-reader - <<'HCL' >/dev/null
path "secret/data/monitoring/*" {
  capabilities = ["read"]
}
path "secret/metadata/monitoring/*" {
  capabilities = ["read", "list"]
}
HCL

    # external-sim mock broker/bank consume the simulated broker/bank
    # credentials from a dedicated KV namespace (7.55); the role is scoped
    # to secret/external-sim/* so the mocks can never read the rest of the
    # core/dev config (DB passwords, OAuth secrets, Cosign material).
    bao_authed bao policy write eso-sim-reader - <<'HCL' >/dev/null
path "secret/data/external-sim/*" {
  capabilities = ["read"]
}
path "secret/metadata/external-sim/*" {
  capabilities = ["read", "list"]
}
HCL

    bao_authed bao write auth/kubernetes/role/eso-core-reader \
        bound_service_account_names="eso-store-sa,workforce-api,facilities-api,core-invest-api,ops-api" \
        bound_service_account_namespaces="oci-core" \
        policies="eso-core-reader" \
        ttl=1h >/dev/null

    bao_authed bao write auth/kubernetes/role/eso-dev-reader \
        bound_service_account_names="eso-store-sa,workforce-api,facilities-api,core-invest-api,ops-api" \
        bound_service_account_namespaces="oci-dev" \
        policies="eso-dev-reader" \
        ttl=1h >/dev/null

    bao_authed bao write auth/kubernetes/role/eso-internal-reader \
        bound_service_account_names="eso-store-sa" \
        bound_service_account_namespaces="oci-internal" \
        policies="eso-internal-reader" \
        ttl=1h >/dev/null

    bao_authed bao write auth/kubernetes/role/eso-monitoring-reader \
        bound_service_account_names="eso-store-sa" \
        bound_service_account_namespaces="monitoring" \
        policies="eso-monitoring-reader" \
        ttl=1h >/dev/null

    bao_authed bao write auth/kubernetes/role/eso-sim-reader \
        bound_service_account_names="eso-store-sa" \
        bound_service_account_namespaces="external-sim" \
        policies="eso-sim-reader" \
        ttl=1h >/dev/null

    echo "Enabling and seeding OpenBao KV-v2 engine (secret/)..."
    bao_authed bao secrets enable -path=secret kv-v2 2>/dev/null || true

    # Preserve existing live credentials when migrating existing clusters so running DBs/COTS remain aligned.
    CORE_PG_USER=$(read_existing_secret "secret/oci-core/config" "POSTGRES_USER" "oci-core" "oci-core-secrets" "POSTGRES_USER")
    if [[ -z "${CORE_PG_USER}" ]]; then
        CORE_PG_USER="oci_admin"
    fi
    CORE_PG_PASS=$(read_existing_secret "secret/oci-core/config" "POSTGRES_PASSWORD" "oci-core" "oci-core-secrets" "POSTGRES_PASSWORD")
    if [[ -z "${CORE_PG_PASS}" ]]; then
        CORE_PG_PASS=$(gen_secret 32)
    fi
    CORE_PG_DB=$(read_existing_secret "secret/oci-core/config" "POSTGRES_DB" "oci-core" "oci-core-secrets" "POSTGRES_DB")
    if [[ -z "${CORE_PG_DB}" ]]; then
        CORE_PG_DB="oci"
    fi
    CORE_RMQ_USER=$(read_existing_secret "secret/oci-core/config" "RABBITMQ_DEFAULT_USER" "oci-core" "oci-core-secrets" "RABBITMQ_DEFAULT_USER")
    if [[ -z "${CORE_RMQ_USER}" ]]; then
        CORE_RMQ_USER="oci_rabbit"
    fi
    CORE_RMQ_PASS=$(read_existing_secret "secret/oci-core/config" "RABBITMQ_DEFAULT_PASS" "oci-core" "oci-core-secrets" "RABBITMQ_DEFAULT_PASS")
    if [[ -z "${CORE_RMQ_PASS}" ]]; then
        CORE_RMQ_PASS=$(gen_secret 32)
    fi
    CORE_MEILI_KEY=$(read_existing_secret "secret/oci-core/config" "MEILI_MASTER_KEY" "oci-core" "oci-core-secrets" "MEILI_MASTER_KEY")
    if [[ -z "${CORE_MEILI_KEY}" ]]; then
        CORE_MEILI_KEY=$(gen_secret 32)
    fi
    CORE_ZITADEL_KEY=$(read_existing_secret "secret/oci-core/config" "ZITADEL_MASTERKEY" "oci-core" "oci-core-secrets" "ZITADEL_MASTERKEY")
    if [[ -z "${CORE_ZITADEL_KEY}" ]]; then
        # Zitadel requires a masterkey of exactly 32 bytes; gen_secret 16
        # yields 32 hex characters.
        CORE_ZITADEL_KEY=$(gen_secret 16)
    fi
    CORE_APCA_ID=$(read_existing_secret "secret/oci-core/config" "APCA_API_KEY_ID" "oci-core" "oci-core-secrets" "APCA_API_KEY_ID")
    if [[ -z "${CORE_APCA_ID}" ]]; then
        CORE_APCA_ID=$(gen_secret 24 "CK_")
    fi
    CORE_APCA_SECRET=$(read_existing_secret "secret/oci-core/config" "APCA_API_SECRET_KEY" "oci-core" "oci-core-secrets" "APCA_API_SECRET_KEY")
    if [[ -z "${CORE_APCA_SECRET}" ]]; then
        CORE_APCA_SECRET=$(gen_secret 32 "SK_")
    fi
    CORE_PLAID_ID=$(read_existing_secret "secret/oci-core/config" "PLAID_CLIENT_ID" "oci-core" "oci-core-secrets" "PLAID_CLIENT_ID")
    if [[ -z "${CORE_PLAID_ID}" ]]; then
        CORE_PLAID_ID=$(gen_secret 24)
    fi
    CORE_PLAID_SECRET=$(read_existing_secret "secret/oci-core/config" "PLAID_SECRET" "oci-core" "oci-core-secrets" "PLAID_SECRET")
    if [[ -z "${CORE_PLAID_SECRET}" ]]; then
        CORE_PLAID_SECRET=$(gen_secret 32)
    fi
    CORE_TURN_SECRET=$(read_existing_secret "secret/oci-core/config" "TURN_AUTH_SECRET" "oci-core" "oci-core-secrets" "TURN_AUTH_SECRET")
    if [[ -z "${CORE_TURN_SECRET}" ]]; then
        CORE_TURN_SECRET=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    INT_NC_USER=$(read_existing_secret "secret/oci-internal/config" "NEXTCLOUD_ADMIN_USER" "oci-internal" "app-secrets" "NEXTCLOUD_ADMIN_USER")
    if [[ -z "${INT_NC_USER}" ]]; then
        INT_NC_USER="admin"
    fi
    INT_NC_PASS=$(read_existing_secret "secret/oci-internal/config" "NEXTCLOUD_ADMIN_PASSWORD" "oci-internal" "app-secrets" "NEXTCLOUD_ADMIN_PASSWORD")
    if [[ -z "${INT_NC_PASS}" ]]; then
        INT_NC_PASS=$(gen_secret 32)
    fi
    CORE_BLOB_KEY=$(read_existing_secret "secret/oci-core/config" "BLOBSTORE_ACCESS_KEY" "oci-core" "oci-core-secrets" "BLOBSTORE_ACCESS_KEY")
    if [[ -z "${CORE_BLOB_KEY}" ]]; then
        CORE_BLOB_KEY="GK$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    CORE_BLOB_SECRET=$(read_existing_secret "secret/oci-core/config" "BLOBSTORE_SECRET_KEY" "oci-core" "oci-core-secrets" "BLOBSTORE_SECRET_KEY")
    if [[ -z "${CORE_BLOB_SECRET}" ]]; then
        CORE_BLOB_SECRET=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    CORE_GARAGE_TOKEN=$(read_existing_secret "secret/oci-core/config" "GARAGE_ADMIN_TOKEN" "oci-core" "oci-core-secrets" "GARAGE_ADMIN_TOKEN")
    if [[ -z "${CORE_GARAGE_TOKEN}" ]]; then
        CORE_GARAGE_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    CORE_GARAGE_RPC=$(read_existing_secret "secret/oci-core/config" "GARAGE_RPC_SECRET" "oci-core" "oci-core-secrets" "GARAGE_RPC_SECRET")
    if [[ -z "${CORE_GARAGE_RPC}" ]]; then
        CORE_GARAGE_RPC=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    CORE_INTERNAL_SVC_KEY="$(read_bao_kv_field "secret/oci-core/config" "INTERNAL_SERVICE_KEY")"
    if [[ -z "${CORE_INTERNAL_SVC_KEY}" ]]; then
        CORE_INTERNAL_SVC_KEY=$(read_existing_secret "secret/oci-core/config" "INTERNAL_SERVICE_KEY" "oci-core" "oci-core-secrets" "INTERNAL_SERVICE_KEY")
    fi
    if [[ -z "${CORE_INTERNAL_SVC_KEY}" ]]; then
        CORE_INTERNAL_SVC_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    CORE_PEBBLE_GW_TOKEN="$(read_bao_kv_field "secret/oci-core/config" "PEBBLE_GATEWAY_TOKEN")"
    if [[ -z "${CORE_PEBBLE_GW_TOKEN}" ]]; then
        CORE_PEBBLE_GW_TOKEN=$(read_existing_secret "secret/oci-core/config" "PEBBLE_GATEWAY_TOKEN" "oci-core" "oci-core-secrets" "PEBBLE_GATEWAY_TOKEN")
    fi
    if [[ -z "${CORE_PEBBLE_GW_TOKEN}" ]]; then
        CORE_PEBBLE_GW_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    CORE_PGBR_CIPHER="$(read_bao_kv_field "secret/oci-core/config" "PGBACKREST_REPO1_CIPHER_PASS")"
    if [[ -z "${CORE_PGBR_CIPHER}" ]]; then
        CORE_PGBR_CIPHER=$(read_existing_secret "secret/oci-core/config" "PGBACKREST_REPO1_CIPHER_PASS" "oci-core" "oci-core-secrets" "PGBACKREST_REPO1_CIPHER_PASS")
    fi
    if [[ -z "${CORE_PGBR_CIPHER}" ]]; then
        echo "WARNING: no existing PgBackRest cipher pass for oci-core; generating a NEW repository cipher. Any existing stanza encrypted with a previous pass will fail to load (ERROR [029])."
        CORE_PGBR_CIPHER=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi

    INT_BACKUP_S3_KEY=$(read_existing_secret "secret/oci-internal/config" "BACKUP_S3_ACCESS_KEY" "oci-internal" "app-secrets" "BACKUP_S3_ACCESS_KEY")
    if [[ -z "${INT_BACKUP_S3_KEY}" ]]; then
        INT_BACKUP_S3_KEY="GK$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    INT_BACKUP_S3_SECRET=$(read_existing_secret "secret/oci-internal/config" "BACKUP_S3_SECRET_KEY" "oci-internal" "app-secrets" "BACKUP_S3_SECRET_KEY")
    if [[ -z "${INT_BACKUP_S3_SECRET}" ]]; then
        INT_BACKUP_S3_SECRET=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    INT_PGBR_CIPHER="$(read_bao_kv_field "secret/oci-internal/config" "PGBACKREST_REPO1_CIPHER_PASS")"
    if [[ -z "${INT_PGBR_CIPHER}" ]]; then
        INT_PGBR_CIPHER=$(read_existing_secret "secret/oci-internal/config" "PGBACKREST_REPO1_CIPHER_PASS" "oci-internal" "app-secrets" "PGBACKREST_REPO1_CIPHER_PASS")
    fi
    if [[ -z "${INT_PGBR_CIPHER}" ]]; then
        echo "WARNING: no existing PgBackRest cipher pass for oci-internal; generating a NEW repository cipher. Any existing stanza encrypted with a previous pass will fail to load (ERROR [029])."
        INT_PGBR_CIPHER=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    kv_merge_put secret/oci-core/config \
        DATABASE_URL="postgres://${CORE_PG_USER}:${CORE_PG_PASS}@postgres-core-service.oci-core.svc.cluster.local:5432/${CORE_PG_DB}?sslmode=disable" \
        POSTGRES_USER="${CORE_PG_USER}" \
        POSTGRES_PASSWORD="${CORE_PG_PASS}" \
        POSTGRES_DB="${CORE_PG_DB}" \
        RABBITMQ_URL="amqp://${CORE_RMQ_USER}:${CORE_RMQ_PASS}@rabbitmq-service.oci-core.svc.cluster.local:5672/" \
        VALKEY_ADDR="valkey-service.oci-core.svc.cluster.local:6379" \
        RABBITMQ_DEFAULT_USER="${CORE_RMQ_USER}" \
        RABBITMQ_DEFAULT_PASS="${CORE_RMQ_PASS}" \
        MEILI_MASTER_KEY="${CORE_MEILI_KEY}" \
        ZITADEL_MASTERKEY="${CORE_ZITADEL_KEY}" \
        APCA_API_KEY_ID="${CORE_APCA_ID}" \
        APCA_API_SECRET_KEY="${CORE_APCA_SECRET}" \
        PLAID_CLIENT_ID="${CORE_PLAID_ID}" \
        PLAID_SECRET="${CORE_PLAID_SECRET}" \
        TURN_AUTH_SECRET="${CORE_TURN_SECRET}" \
        BLOBSTORE_ACCESS_KEY="${CORE_BLOB_KEY}" \
        BLOBSTORE_SECRET_KEY="${CORE_BLOB_SECRET}" \
        GARAGE_ADMIN_TOKEN="${CORE_GARAGE_TOKEN}" \
        GARAGE_RPC_SECRET="${CORE_GARAGE_RPC}" \
        PGBACKREST_REPO1_CIPHER_PASS="${CORE_PGBR_CIPHER}" \
        BACKUP_S3_ACCESS_KEY="${INT_BACKUP_S3_KEY}" \
        BACKUP_S3_SECRET_KEY="${INT_BACKUP_S3_SECRET}" \
        NEXTCLOUD_ADMIN_USER="${INT_NC_USER}" \
        NEXTCLOUD_ADMIN_PASS="${INT_NC_PASS}" \
        INTERNAL_SERVICE_KEY="${CORE_INTERNAL_SVC_KEY}" \
        PEBBLE_GATEWAY_TOKEN="${CORE_PEBBLE_GW_TOKEN}"

    # Dedicated narrow KV for the external-sim mock credentials: the
    # eso-sim-reader role is scoped to secret/external-sim/* only, so the
    # mocks can only ever see these five keys.
    kv_merge_put secret/external-sim/core \
        RABBITMQ_URL="amqp://${CORE_RMQ_USER}:${CORE_RMQ_PASS}@rabbitmq-service.oci-core.svc.cluster.local:5672/" \
        APCA_API_KEY_ID="${CORE_APCA_ID}" \
        APCA_API_SECRET_KEY="${CORE_APCA_SECRET}" \
        PLAID_CLIENT_ID="${CORE_PLAID_ID}" \
        PLAID_SECRET="${CORE_PLAID_SECRET}"

    DEV_PG_USER=$(read_existing_secret "secret/oci-dev/config" "POSTGRES_USER" "oci-dev" "oci-dev-secrets" "POSTGRES_USER")
    if [[ -z "${DEV_PG_USER}" ]]; then
        DEV_PG_USER="oci_admin"
    fi
    DEV_PG_PASS=$(read_existing_secret "secret/oci-dev/config" "POSTGRES_PASSWORD" "oci-dev" "oci-dev-secrets" "POSTGRES_PASSWORD")
    if [[ -z "${DEV_PG_PASS}" ]]; then
        DEV_PG_PASS=$(gen_secret 32)
    fi
    DEV_PG_DB=$(read_existing_secret "secret/oci-dev/config" "POSTGRES_DB" "oci-dev" "oci-dev-secrets" "POSTGRES_DB")
    if [[ -z "${DEV_PG_DB}" ]]; then
        DEV_PG_DB="oci_dev"
    fi
    DEV_RMQ_USER=$(read_existing_secret "secret/oci-dev/config" "RABBITMQ_DEFAULT_USER" "oci-dev" "oci-dev-secrets" "RABBITMQ_DEFAULT_USER")
    if [[ -z "${DEV_RMQ_USER}" ]]; then
        DEV_RMQ_USER="oci_rabbit"
    fi
    DEV_RMQ_PASS=$(read_existing_secret "secret/oci-dev/config" "RABBITMQ_DEFAULT_PASS" "oci-dev" "oci-dev-secrets" "RABBITMQ_DEFAULT_PASS")
    if [[ -z "${DEV_RMQ_PASS}" ]]; then
        DEV_RMQ_PASS=$(gen_secret 32)
    fi
    DEV_MEILI_KEY=$(read_existing_secret "secret/oci-dev/config" "MEILI_MASTER_KEY" "oci-dev" "oci-dev-secrets" "MEILI_MASTER_KEY")
    if [[ -z "${DEV_MEILI_KEY}" ]]; then
        DEV_MEILI_KEY=$(gen_secret 32)
    fi
    DEV_ZITADEL_KEY=$(read_existing_secret "secret/oci-dev/config" "ZITADEL_MASTERKEY" "oci-dev" "oci-dev-secrets" "ZITADEL_MASTERKEY")
    if [[ -z "${DEV_ZITADEL_KEY}" ]]; then
        # Zitadel requires a masterkey of exactly 32 bytes; gen_secret 16
        # yields 32 hex characters.
        DEV_ZITADEL_KEY=$(gen_secret 16)
    fi
    DEV_TURN_SECRET=$(read_existing_secret "secret/oci-dev/config" "TURN_AUTH_SECRET" "oci-dev" "oci-dev-secrets" "TURN_AUTH_SECRET")
    if [[ -z "${DEV_TURN_SECRET}" ]]; then
        DEV_TURN_SECRET=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    DEV_BLOB_KEY=$(read_existing_secret "secret/oci-dev/config" "BLOBSTORE_ACCESS_KEY" "oci-dev" "oci-dev-secrets" "BLOBSTORE_ACCESS_KEY")
    if [[ -z "${DEV_BLOB_KEY}" ]]; then
        DEV_BLOB_KEY="GK$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    DEV_BLOB_SECRET=$(read_existing_secret "secret/oci-dev/config" "BLOBSTORE_SECRET_KEY" "oci-dev" "oci-dev-secrets" "BLOBSTORE_SECRET_KEY")
    if [[ -z "${DEV_BLOB_SECRET}" ]]; then
        DEV_BLOB_SECRET=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    DEV_GARAGE_TOKEN=$(read_existing_secret "secret/oci-dev/config" "GARAGE_ADMIN_TOKEN" "oci-dev" "oci-dev-secrets" "GARAGE_ADMIN_TOKEN")
    if [[ -z "${DEV_GARAGE_TOKEN}" ]]; then
        DEV_GARAGE_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    DEV_GARAGE_RPC=$(read_existing_secret "secret/oci-dev/config" "GARAGE_RPC_SECRET" "oci-dev" "oci-dev-secrets" "GARAGE_RPC_SECRET")
    if [[ -z "${DEV_GARAGE_RPC}" ]]; then
        DEV_GARAGE_RPC=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    DEV_PGBR_CIPHER="$(read_bao_kv_field "secret/oci-dev/config" "PGBACKREST_REPO1_CIPHER_PASS")"
    if [[ -z "${DEV_PGBR_CIPHER}" ]]; then
        DEV_PGBR_CIPHER=$(read_existing_secret "secret/oci-dev/config" "PGBACKREST_REPO1_CIPHER_PASS" "oci-dev" "oci-dev-secrets" "PGBACKREST_REPO1_CIPHER_PASS")
    fi
    if [[ -z "${DEV_PGBR_CIPHER}" ]]; then
        echo "WARNING: no existing PgBackRest cipher pass for oci-dev; generating a NEW repository cipher. Any existing stanza encrypted with a previous pass will fail to load (ERROR [029])."
        DEV_PGBR_CIPHER=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    # oci-dev gets its OWN internal service key: reusing the oci-core key would
    # let anyone holding the development secret authenticate production
    # incident broadcasts through the employee portal /api/ route. Preserve an
    # independently provisioned dev key; only monitoring's production webhook
    # credentials need to match oci-core.
    DEV_INTERNAL_SVC_KEY="$(read_bao_kv_field "secret/oci-dev/config" "INTERNAL_SERVICE_KEY")"
    if [[ -z "${DEV_INTERNAL_SVC_KEY}" ]]; then
        DEV_INTERNAL_SVC_KEY=$(read_existing_secret "secret/oci-dev/config" "INTERNAL_SERVICE_KEY" "oci-dev" "oci-dev-secrets" "INTERNAL_SERVICE_KEY")
    fi
    if [[ -z "${DEV_INTERNAL_SVC_KEY}" || "${DEV_INTERNAL_SVC_KEY}" == "${CORE_INTERNAL_SVC_KEY}" ]]; then
        echo "Provisioning a dedicated oci-dev INTERNAL_SERVICE_KEY (separate from oci-core)."
        DEV_INTERNAL_SVC_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi
    DEV_PEBBLE_GW_TOKEN="$(read_bao_kv_field "secret/oci-dev/config" "PEBBLE_GATEWAY_TOKEN")"
    if [[ -z "${DEV_PEBBLE_GW_TOKEN}" ]]; then
        DEV_PEBBLE_GW_TOKEN=$(read_existing_secret "secret/oci-dev/config" "PEBBLE_GATEWAY_TOKEN" "oci-dev" "oci-dev-secrets" "PEBBLE_GATEWAY_TOKEN")
    fi
    if [[ -z "${DEV_PEBBLE_GW_TOKEN}" || "${DEV_PEBBLE_GW_TOKEN}" == "${CORE_PEBBLE_GW_TOKEN}" ]]; then
        echo "Provisioning a dedicated oci-dev PEBBLE_GATEWAY_TOKEN (separate from oci-core)."
        DEV_PEBBLE_GW_TOKEN=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    fi

    kv_merge_put secret/oci-dev/config \
        DATABASE_URL="postgres://${DEV_PG_USER}:${DEV_PG_PASS}@postgres-dev-service.oci-dev.svc.cluster.local:5432/${DEV_PG_DB}?sslmode=disable" \
        POSTGRES_USER="${DEV_PG_USER}" \
        POSTGRES_PASSWORD="${DEV_PG_PASS}" \
        POSTGRES_DB="${DEV_PG_DB}" \
        RABBITMQ_URL="amqp://${DEV_RMQ_USER}:${DEV_RMQ_PASS}@rabbitmq-service.oci-dev.svc.cluster.local:5672/" \
        VALKEY_ADDR="valkey-service.oci-dev.svc.cluster.local:6379" \
        RABBITMQ_DEFAULT_USER="${DEV_RMQ_USER}" \
        RABBITMQ_DEFAULT_PASS="${DEV_RMQ_PASS}" \
        MEILI_MASTER_KEY="${DEV_MEILI_KEY}" \
        ZITADEL_MASTERKEY="${DEV_ZITADEL_KEY}" \
        APCA_API_KEY_ID="DEV_KEY_01" \
        APCA_API_SECRET_KEY="DEV_SECRET_01" \
        PLAID_CLIENT_ID="mock-dev-client" \
        PLAID_SECRET="mock-dev-secret" \
        TURN_AUTH_SECRET="${DEV_TURN_SECRET}" \
        BLOBSTORE_ACCESS_KEY="${DEV_BLOB_KEY}" \
        BLOBSTORE_SECRET_KEY="${DEV_BLOB_SECRET}" \
        GARAGE_ADMIN_TOKEN="${DEV_GARAGE_TOKEN}" \
        GARAGE_RPC_SECRET="${DEV_GARAGE_RPC}" \
        PGBACKREST_REPO1_CIPHER_PASS="${DEV_PGBR_CIPHER}" \
        NEXTCLOUD_ADMIN_USER="${INT_NC_USER}" \
        NEXTCLOUD_ADMIN_PASS="${INT_NC_PASS}" \
        INTERNAL_SERVICE_KEY="${DEV_INTERNAL_SVC_KEY}" \
        PEBBLE_GATEWAY_TOKEN="${DEV_PEBBLE_GW_TOKEN}"

    kv_merge_put secret/external-sim/dev \
        RABBITMQ_URL="amqp://${DEV_RMQ_USER}:${DEV_RMQ_PASS}@rabbitmq-service.oci-dev.svc.cluster.local:5672/" \
        APCA_API_KEY_ID="DEV_KEY_01" \
        APCA_API_SECRET_KEY="DEV_SECRET_01" \
        PLAID_CLIENT_ID="mock-dev-client" \
        PLAID_SECRET="mock-dev-secret"

    INT_PG_USER=$(read_existing_secret "secret/oci-internal/config" "POSTGRES_USER" "oci-internal" "app-secrets" "POSTGRES_USER")
    if [[ -z "${INT_PG_USER}" ]]; then
        INT_PG_USER="oci_admin"
    fi
    INT_PG_PASS=$(read_existing_secret "secret/oci-internal/config" "POSTGRES_PASSWORD" "oci-internal" "app-secrets" "POSTGRES_PASSWORD")
    if [[ -z "${INT_PG_PASS}" ]]; then
        INT_PG_PASS=$(gen_secret 32)
    fi
    INT_PG_DB=$(read_existing_secret "secret/oci-internal/config" "POSTGRES_DB" "oci-internal" "app-secrets" "POSTGRES_DB")
    if [[ -z "${INT_PG_DB}" ]]; then
        INT_PG_DB="oci_internal"
    fi
    INT_FG_PASS=$(read_existing_secret "secret/oci-internal/config" "FORGEJO_DB_PASSWD" "oci-internal" "app-secrets" "FORGEJO_DB_PASSWD")
    if [[ -z "${INT_FG_PASS}" ]]; then
        INT_FG_PASS="${INT_PG_PASS}"
    fi
    INT_SNIPE_KEY=$(read_existing_secret "secret/oci-internal/config" "SNIPEIT_APP_KEY" "oci-internal" "app-secrets" "SNIPEIT_APP_KEY")
    if [[ -z "${INT_SNIPE_KEY}" ]]; then
        INT_SNIPE_KEY="base64:$(head -c 32 /dev/urandom | base64)"
    fi
    INT_HARBOR_PASS=$(read_existing_secret "secret/oci-internal/config" "HARBOR_ADMIN_PASSWORD" "oci-internal" "app-secrets" "HARBOR_ADMIN_PASSWORD")
    if [[ -z "${INT_HARBOR_PASS}" ]]; then
        INT_HARBOR_PASS=$(gen_secret 24)
    fi
    INT_HARBOR_CORE_SECRET=$(read_existing_secret "secret/oci-internal/config" "HARBOR_CORE_SECRET" "oci-internal" "app-secrets" "HARBOR_CORE_SECRET")
    if [[ -z "${INT_HARBOR_CORE_SECRET}" ]]; then
        INT_HARBOR_CORE_SECRET=$(gen_secret 32)
    fi

    kv_merge_put secret/oci-internal/config \
        POSTGRES_USER="${INT_PG_USER}" \
        POSTGRES_PASSWORD="${INT_PG_PASS}" \
        POSTGRES_DB="${INT_PG_DB}" \
        NEXTCLOUD_ADMIN_USER="${INT_NC_USER}" \
        NEXTCLOUD_ADMIN_PASSWORD="${INT_NC_PASS}" \
        FORGEJO_DB_PASSWD="${INT_FG_PASS}" \
        SNIPEIT_APP_KEY="${INT_SNIPE_KEY}" \
        HARBOR_ADMIN_PASSWORD="${INT_HARBOR_PASS}" \
        HARBOR_CORE_SECRET="${INT_HARBOR_CORE_SECRET}" \
        BACKUP_S3_ACCESS_KEY="${INT_BACKUP_S3_KEY}" \
        BACKUP_S3_SECRET_KEY="${INT_BACKUP_S3_SECRET}" \
        PGBACKREST_REPO1_CIPHER_PASS="${INT_PGBR_CIPHER}"

    # Seed monitoring-plane secrets (7.55): Grafana admin password and the
    # Meilisearch metrics exporter key, read-merge-written so sibling keys
    # (e.g. COTS tokens from scripts/bootstrap-cots-tokens.sh) survive.
    MON_GRAFANA_PW="$(read_bao_kv_field "secret/monitoring/config" "GF_SECURITY_ADMIN_PASSWORD")"
    if [[ -z "${MON_GRAFANA_PW}" ]]; then
        MON_GRAFANA_PW="$(kubectl get deployment grafana -n monitoring -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="GF_SECURITY_ADMIN_PASSWORD")].value}' 2>/dev/null || true)"
    fi
    if [[ -z "${MON_GRAFANA_PW}" ]]; then
        MON_GRAFANA_PW="$(read_existing_secret "secret/monitoring/config" "GF_SECURITY_ADMIN_PASSWORD" "monitoring" "grafana-secrets" "GF_SECURITY_ADMIN_PASSWORD")"
    fi
    if [[ -z "${MON_GRAFANA_PW}" ]]; then
        MON_GRAFANA_PW="$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    MON_MEILI_KEY="$(read_bao_kv_field "secret/monitoring/config" "MEILI_METRICS_KEY")"
    if [[ -z "${MON_MEILI_KEY}" ]]; then
        MON_MEILI_KEY="$(read_existing_secret "secret/monitoring/config" "MEILI_METRICS_KEY" "monitoring" "meili-metrics-secret" "MEILI_METRICS_KEY")"
    fi
    if [[ -z "${MON_MEILI_KEY}" ]]; then
        MON_MEILI_KEY="${CORE_MEILI_KEY}"
    fi
    MON_INTERNAL_SVC_KEY="$(read_bao_kv_field "secret/monitoring/config" "INTERNAL_SERVICE_KEY")"
    if [[ -z "${MON_INTERNAL_SVC_KEY}" ]]; then
        MON_INTERNAL_SVC_KEY="${CORE_INTERNAL_SVC_KEY}"
    fi
    # On a fresh install secret/monitoring/config does not exist yet and
    # `bao kv get` exits 2 ("No value found"); treat that expected not-found
    # as an empty document, but reject any other read failure so a broken
    # vault connection cannot silently clobber the monitoring config.
    MON_ERRF="$(mktemp)"
    MON_CURRENT="$(bao_authed bao kv get -format=json secret/monitoring/config 2>"${MON_ERRF}")" && MON_RC=0 || MON_RC=$?
    if [[ ${MON_RC} -ne 0 && ${MON_RC} -ne 2 ]]; then
        echo "ERROR: failed to read secret/monitoring/config (exit ${MON_RC}):" >&2
        cat "${MON_ERRF}" >&2
        rm -f "${MON_ERRF}"
        exit 1
    fi
    rm -f "${MON_ERRF}"
    MON_MERGED="$(printf '%s' "${MON_CURRENT}" | \
        MON_GRAFANA_PW="${MON_GRAFANA_PW}" MON_MEILI_KEY="${MON_MEILI_KEY}" MON_INTERNAL_SVC_KEY="${MON_INTERNAL_SVC_KEY}" python3 -c '
import json, os, sys
try:
    doc = json.load(sys.stdin)
except Exception:
    doc = {}
data = doc.get("data", {})
if isinstance(data.get("data"), dict):
    data = data["data"]
else:
    data = {}
data["GF_SECURITY_ADMIN_PASSWORD"] = os.environ["MON_GRAFANA_PW"]
data["MEILI_METRICS_KEY"] = os.environ["MON_MEILI_KEY"]
data["INTERNAL_SERVICE_KEY"] = os.environ["MON_INTERNAL_SVC_KEY"]
print(json.dumps(data))
')"
    printf '%s' "${MON_MERGED}" | bao_authed bao kv put secret/monitoring/config - >/dev/null

    # Seed Cosign signing keypair in OpenBao (preserving existing key if present) and sync ConfigMap/oci-cosign-pub
    EXISTING_COSIGN_PUB=$(bao_authed bao kv get -field=COSIGN_PUB secret/oci-core/cosign 2>/dev/null || true)
    if [[ -z "${EXISTING_COSIGN_PUB}" ]] && command -v openssl &>/dev/null; then
        COSIGN_TMP=$(mktemp -d)
        openssl ecparam -name prime256v1 -genkey -noout -out "${COSIGN_TMP}/ec.key" 2>/dev/null
        openssl pkcs8 -topk8 -nocrypt -in "${COSIGN_TMP}/ec.key" -out "${COSIGN_TMP}/cosign.key" 2>/dev/null
        openssl ec -in "${COSIGN_TMP}/ec.key" -pubout -out "${COSIGN_TMP}/cosign.pub" 2>/dev/null
        COSIGN_PRIV_VAL=$(cat "${COSIGN_TMP}/cosign.key")
        COSIGN_PUB_VAL=$(cat "${COSIGN_TMP}/cosign.pub")
        rm -rf "${COSIGN_TMP}"
        bao_authed bao kv put secret/oci-core/cosign \
            COSIGN_KEY="${COSIGN_PRIV_VAL}" \
            COSIGN_PUB="${COSIGN_PUB_VAL}" >/dev/null
        EXISTING_COSIGN_PUB="${COSIGN_PUB_VAL}"
    fi
    if [[ -n "${EXISTING_COSIGN_PUB}" ]]; then
        for cosign_ns in oci-core oci-dev external-sim; do
            kubectl create configmap oci-cosign-pub \
                --namespace "${cosign_ns}" \
                --from-literal=cosign.pub="${EXISTING_COSIGN_PUB}" \
                --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1 || true
        done
        # mock-hardware-dev trusts the dedicated dev ConfigMap; seed it with the
        # official key so generate-cosign-sim-key.sh --sync-dev can later repoint
        # it at a workstation key without touching the non-dev trust anchor.
        kubectl create configmap oci-cosign-pub-dev \
            --namespace external-sim \
            --from-literal=cosign.pub="${EXISTING_COSIGN_PUB}" \
            --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1 || true
    fi
    echo "OpenBao KV-v2 paths seeded."
fi

configure_pg_engine_for_env() {
    local ns="$1" sts="$2" svc="$3" db="$4" suffix="$5" kv_path="$6"
    if ! kubectl get pod "${sts}-0" -n "${ns}" >/dev/null 2>&1; then
        return 0
    fi
    local ready
    ready=$(kubectl get pod "${sts}-0" -n "${ns}" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || echo "False")
    if [[ "${ready}" != "True" ]]; then
        echo "Skipping OpenBao DB role setup for ${ns}/${sts} (not yet Ready)."
        return 0
    fi

    echo "Configuring OpenBao Database Secrets Engine for ${ns}/${sts} (${db})..."
    local pg_user pg_pass conn_name="postgres-${suffix}"
    pg_user=$(bao_authed bao kv get -field=POSTGRES_USER "${kv_path}")
    pg_pass=$(bao_authed bao kv get -field=POSTGRES_PASSWORD "${kv_path}")

    bao_authed bao secrets enable database 2>/dev/null || true
    bao_authed bao write "database/config/${conn_name}" \
        plugin_name=postgresql-database-plugin \
        allowed_roles="workforce-${suffix},facilities-${suffix},core-invest-${suffix},ops-${suffix}" \
        connection_url="postgresql://{{username}}:{{password}}@${svc}.${ns}.svc.cluster.local:5432/${db}?sslmode=disable" \
        username="${pg_user}" \
        password="${pg_pass}" >/dev/null

    local domains=("workforce:workforce" "facilities:facilities" "core-invest:core_invest" "ops:ops")
    for entry in "${domains[@]}"; do
        local role_prefix="${entry%%:*}"
        local schema="${entry##*:}"
        local revoke_stmts=""
        for other_schema in workforce facilities core_invest ops; do
            if [[ "${other_schema}" != "${schema}" ]]; then
                revoke_stmts+="REVOKE ALL PRIVILEGES ON SCHEMA ${other_schema} FROM \"{{name}}\";"
            fi
        done
        local creation_sql="CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'; ${revoke_stmts} GRANT USAGE ON SCHEMA ${schema} TO \"{{name}}\"; GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ${schema} TO \"{{name}}\"; GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ${schema} TO \"{{name}}\"; ALTER DEFAULT PRIVILEGES IN SCHEMA ${schema} GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO \"{{name}}\"; ALTER DEFAULT PRIVILEGES IN SCHEMA ${schema} GRANT USAGE, SELECT ON SEQUENCES TO \"{{name}}\";"
        local revocation_sql="SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '{{name}}'; DROP ROLE IF EXISTS \"{{name}}\";"

        bao_authed bao write "database/roles/${role_prefix}-${suffix}" \
            db_name="${conn_name}" \
            creation_statements="${creation_sql}" \
            revocation_statements="${revocation_sql}" \
            default_ttl="24h" \
            max_ttl="48h" >/dev/null
    done
}

configure_pg_engine_for_env "oci-core" "postgres-core" "postgres-core-backend" "oci" "core" "secret/oci-core/config"
configure_pg_engine_for_env "oci-dev" "postgres-dev" "postgres-dev-backend" "oci_dev" "dev" "secret/oci-dev/config"

# Remove legacy unmanaged static Secrets so ExternalSecret (creationPolicy: Owner) adopts them cleanly.
for pair in "oci-core:oci-core-secrets" "oci-dev:oci-dev-secrets" "oci-internal:app-secrets"; do
    ns="${pair%%:*}"
    sec="${pair##*:}"
    if kubectl get secret "${sec}" -n "${ns}" >/dev/null 2>&1; then
        owner_kind=$(kubectl get secret "${sec}" -n "${ns}" -o jsonpath='{.metadata.ownerReferences[0].kind}' 2>/dev/null || true)
        if [[ "${owner_kind}" != "ExternalSecret" ]]; then
            echo "Removing legacy static Secret ${ns}/${sec} so ESO ExternalSecret manages it..."
            kubectl delete secret "${sec}" -n "${ns}" --ignore-not-found >/dev/null 2>&1 || true
        fi
    fi
done

echo "OpenBao initialization and secret configuration complete."
