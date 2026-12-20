#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# Orange Cat Investments (OCI) - Demo Workstation Bootstrap & Health Probe (7.61)
# ==============================================================================
# Prepares a developer or presenter laptop/workstation for live demos against
# Envoy Gateway HTTPS routes (`*.oci.local` or `dev.*.oci.local`):
#   1. Validates k8s/ha/lan/tls/oci-lan-root-ca.crt and displays certificate metadata.
#   2. Checks/installs the LAN Root CA in OS trust store & Chromium/Chrome NSS DB.
#   3. Checks/updates /etc/hosts entries delimited by OCI DEMO HOSTS markers.
#   4. Executes read-only HTTPS health probes against Envoy Gateway (--resolve).
#
# Usage:
#   ./scripts/setup-demo-workstation.sh --check-only --skip-cluster
#   ./scripts/setup-demo-workstation.sh --check-only --ip 192.168.1.246 --port 32061
#   ./scripts/setup-demo-workstation.sh --ip 192.168.1.246 --port 443 --env core

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

CHECK_ONLY=false
SKIP_CLUSTER=false
GATEWAY_IP="192.168.1.246"
GATEWAY_PORT="443"
TARGET_ENV="core"
CA_FILE="${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.crt"

CORE_HOSTS=(
  "oci.local"
  "www.oci.local"
  "customer.oci.local"
  "customer-bff.oci.local"
  "employee.oci.local"
  "employee-bff.oci.local"
  "api.oci.local"
  "auth.oci.local"
  "pebble-proxy.oci.local"
  "s3.oci.local"
  "grafana.oci.local"
  "status.oci.local"
  "mail.oci.local"
  "forgejo.oci.local"
  "nextcloud.oci.local"
  "erpnext.oci.local"
  "hr.oci.local"
  "snipeit.oci.local"
)

DEV_HOSTS=(
  "dev.oci.local"
  "dev.customer.oci.local"
  "dev.customer-bff.oci.local"
  "dev.employee.oci.local"
  "dev.employee-bff.oci.local"
  "dev.api.oci.local"
  "dev.auth.oci.local"
  "dev.pebble-proxy.oci.local"
  "dev.s3.oci.local"
  "dev.mail.oci.local"
  "broker-api-dev.sim.oci.local"
  "bank-api-dev.sim.oci.local"
)

print_usage() {
  cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Options:
  --check-only        Inspect CA trust, /etc/hosts, and cluster endpoints without mutating host config
  --skip-cluster      Skip live HTTPS probes against the cluster gateway
  --ip IP             Envoy Gateway IP address (default: 192.168.1.246)
  --port PORT         Envoy Gateway HTTPS port (default: 443; e.g. 32061 for NodePort)
  --env core|dev      Target host set to configure and probe (default: core)
  --ca-file PATH      Path to OCI LAN Root CA certificate (default: k8s/ha/lan/tls/oci-lan-root-ca.crt)
  -h, --help          Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --check-only)
      CHECK_ONLY=true
      shift
      ;;
    --skip-cluster)
      SKIP_CLUSTER=true
      shift
      ;;
    --ip)
      GATEWAY_IP="$2"
      shift 2
      ;;
    --port)
      GATEWAY_PORT="$2"
      shift 2
      ;;
    --env)
      TARGET_ENV="$2"
      shift 2
      ;;
    --ca-file)
      CA_FILE="$2"
      shift 2
      ;;
    -h|--help)
      print_usage
      exit 0
      ;;
    *)
      echo "ERROR: Unknown option: $1" >&2
      print_usage >&2
      exit 2
      ;;
  esac
done

case "${TARGET_ENV}" in
  core)
    TARGET_HOSTS=("${CORE_HOSTS[@]}")
    ;;
  dev)
    TARGET_HOSTS=("${DEV_HOSTS[@]}")
    ;;
  *)
    echo "ERROR: --env must be 'core' or 'dev' (got '${TARGET_ENV}')" >&2
    exit 2
    ;;
esac

# Environment-specific managed-block markers so --env core and --env dev
# blocks coexist instead of each run deleting the other's host mappings.
HOSTS_BEGIN="# BEGIN OCI DEMO HOSTS ${TARGET_ENV}"
HOSTS_END="# END OCI DEMO HOSTS ${TARGET_ENV}"

if [[ ! -f "${CA_FILE}" ]]; then
  echo "ERROR: OCI LAN Root CA file not found at: ${CA_FILE}" >&2
  exit 1
fi

echo "=== 1. Verifying OCI LAN Root CA Certificate ==="
if command -v openssl >/dev/null 2>&1; then
  CA_SUBJECT="$(openssl x509 -in "${CA_FILE}" -noout -subject)"
  CA_DATES="$(openssl x509 -in "${CA_FILE}" -noout -dates | tr '\n' ' ')"
  CA_FINGERPRINT="$(openssl x509 -in "${CA_FILE}" -noout -fingerprint -sha256)"
  echo "  CA File:     ${CA_FILE}"
  echo "  ${CA_SUBJECT}"
  echo "  Dates:       ${CA_DATES}"
  echo "  ${CA_FINGERPRINT}"
else
  echo "  CA File present (${CA_FILE}); openssl not installed for metadata display."
fi

echo ""
echo "=== 2. Checking / Installing OS & Browser CA Trust ==="
OS_TYPE="$(uname -s)"
if [[ "${OS_TYPE}" == "Linux" ]]; then
  if [[ -d /usr/local/share/ca-certificates ]]; then
    DEST_CA="/usr/local/share/ca-certificates/oci-lan-root-ca.crt"
    if [[ -f "${DEST_CA}" ]] && cmp -s "${CA_FILE}" "${DEST_CA}"; then
      echo "  [OK] Linux system CA store already trusts ${DEST_CA}"
    elif [[ "${CHECK_ONLY}" == true ]]; then
      echo "  [INFO] Linux system CA not yet installed at ${DEST_CA} (--check-only: skipping install; pass --cacert or run without --check-only to install)"
    else
      if [[ "$(id -u)" -eq 0 ]]; then
        cp "${CA_FILE}" "${DEST_CA}"
        update-ca-certificates
      elif command -v sudo >/dev/null 2>&1; then
        sudo cp "${CA_FILE}" "${DEST_CA}"
        sudo update-ca-certificates
      else
        echo "ERROR: Root privileges or sudo required to install ${DEST_CA}" >&2
        exit 1
      fi
      echo "  [OK] Installed ${DEST_CA} and refreshed OS CA bundle."
    fi
  elif [[ -d /etc/pki/ca-trust/source/anchors ]]; then
    DEST_CA="/etc/pki/ca-trust/source/anchors/oci-lan-root-ca.crt"
    if [[ -f "${DEST_CA}" ]] && cmp -s "${CA_FILE}" "${DEST_CA}"; then
      echo "  [OK] RHEL/Fedora system CA store already trusts ${DEST_CA}"
    elif [[ "${CHECK_ONLY}" == true ]]; then
      echo "  [INFO] System CA not yet installed at ${DEST_CA} (--check-only: skipping install)"
    else
      if [[ "$(id -u)" -eq 0 ]]; then
        cp "${CA_FILE}" "${DEST_CA}"
        update-ca-trust extract
      elif command -v sudo >/dev/null 2>&1; then
        sudo cp "${CA_FILE}" "${DEST_CA}"
        sudo update-ca-trust extract
      else
        echo "ERROR: Root privileges or sudo required to install ${DEST_CA}" >&2
        exit 1
      fi
      echo "  [OK] Installed ${DEST_CA} and refreshed OS CA bundle."
    fi
  else
    echo "  [INFO] Unsupported Linux CA trust directory; use --cacert ${CA_FILE} or Chrome/Firefox manual import."
  fi

  NSS_DB="${HOME}/.pki/nssdb"
  if command -v certutil >/dev/null 2>&1; then
    if [[ -d "${NSS_DB}" ]] && certutil -L -d "sql:${NSS_DB}" -n "oci-lan-root-ca" >/dev/null 2>&1; then
      echo "  [OK] Chromium/Chrome NSS DB (${NSS_DB}) already trusts oci-lan-root-ca"
    elif [[ "${CHECK_ONLY}" == true ]]; then
      echo "  [INFO] Chromium/Chrome NSS DB (${NSS_DB}) does not yet have oci-lan-root-ca (--check-only: skipping install)"
    else
      mkdir -p "${NSS_DB}"
      if [[ ! -f "${NSS_DB}/cert9.db" ]]; then
        certutil -N --empty-password -d "sql:${NSS_DB}"
      fi
      certutil -A -d "sql:${NSS_DB}" -t "C,," -n "oci-lan-root-ca" -i "${CA_FILE}"
      echo "  [OK] Imported oci-lan-root-ca into Chromium/Chrome NSS DB (${NSS_DB})."
    fi
  else
    echo "  [INFO] certutil (libnss3-tools) not found; skipping Chromium NSS DB check."
  fi
elif [[ "${OS_TYPE}" == "Darwin" ]]; then
  if [[ "${CHECK_ONLY}" == true ]]; then
    echo "  [INFO] macOS (--check-only): run without --check-only to add ${CA_FILE} to System keychain, or double-click in Keychain Access."
  else
    sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain "${CA_FILE}"
    echo "  [OK] Installed ${CA_FILE} into macOS System keychain."
  fi
else
  echo "  [INFO] OS '${OS_TYPE}' detected; install ${CA_FILE} manually if running a desktop browser."
fi

echo ""
echo "=== 3. Checking / Updating /etc/hosts (${TARGET_ENV} routes -> ${GATEWAY_IP}) ==="
MISSING_HOSTS=()
for host in "${TARGET_HOSTS[@]}"; do
  if ! grep -Eq "^[[:space:]]*${GATEWAY_IP//./\\.}[[:space:]].*(^|[[:space:]])${host//./\\.}([[:space:]]|$)" /etc/hosts 2>/dev/null; then
    MISSING_HOSTS+=("${host}")
  fi
done

if [[ "${#MISSING_HOSTS[@]}" -eq 0 ]]; then
  echo "  [OK] All ${#TARGET_HOSTS[@]} '${TARGET_ENV}' hostnames already map to ${GATEWAY_IP} in /etc/hosts."
elif [[ "${CHECK_ONLY}" == true ]]; then
  echo "  [INFO] /etc/hosts missing ${#MISSING_HOSTS[@]} '${TARGET_ENV}' mapping(s) to ${GATEWAY_IP} (--check-only: not modifying /etc/hosts):"
  echo "         ${MISSING_HOSTS[*]}"
  echo "         Run without --check-only to write the managed '${HOSTS_BEGIN}' block, or use curl --resolve."
else
  TMP_HOSTS="$(mktemp)"
  trap 'rm -f "${TMP_HOSTS}"' EXIT
  python3 - /etc/hosts "${TMP_HOSTS}" "${HOSTS_BEGIN}" "${HOSTS_END}" "${GATEWAY_IP}" "${TARGET_HOSTS[@]}" <<'PY'
import sys

hosts_path, out_path, begin_marker, end_marker, ip = sys.argv[1:6]
hosts = sys.argv[6:]

with open(hosts_path, "r", encoding="utf-8") as fh:
    lines = fh.readlines()

cleaned = []
skip = False
for line in lines:
    stripped = line.strip()
    if stripped == begin_marker:
        skip = True
        continue
    if stripped == end_marker:
        skip = False
        continue
    if not skip:
        cleaned.append(line)

if cleaned and not cleaned[-1].endswith("\n"):
    cleaned[-1] += "\n"

block = [f"{begin_marker}\n", f"{ip} {' '.join(hosts)}\n", f"{end_marker}\n"]

with open(out_path, "w", encoding="utf-8") as fh:
    fh.writelines(cleaned)
    fh.writelines(block)
PY
  if [[ "$(id -u)" -eq 0 ]]; then
    cp "${TMP_HOSTS}" /etc/hosts
  elif command -v sudo >/dev/null 2>&1; then
    sudo cp "${TMP_HOSTS}" /etc/hosts
  else
    echo "ERROR: Root privileges or sudo required to update /etc/hosts" >&2
    exit 1
  fi
  echo "  [OK] Updated /etc/hosts managed block for ${#TARGET_HOSTS[@]} '${TARGET_ENV}' hostnames -> ${GATEWAY_IP}."
fi

echo ""
echo "=== 4. Read-Only Envoy Gateway HTTPS Probes ==="
if [[ "${SKIP_CLUSTER}" == true ]]; then
  echo "  [SKIP] --skip-cluster specified; skipping live HTTPS endpoint probes."
  exit 0
fi

if [[ "${TARGET_ENV}" == "core" ]]; then
  PROBE_SPECS=(
    "oci.local|/"
    "customer.oci.local|/"
    "employee.oci.local|/"
    "api.oci.local|/healthz"
    "customer-bff.oci.local|/healthz"
    "employee-bff.oci.local|/healthz"
    "pebble-proxy.oci.local|/healthz"
    "auth.oci.local|/.well-known/openid-configuration"
  )
else
  PROBE_SPECS=(
    "dev.oci.local|/"
    "dev.customer.oci.local|/"
    "dev.employee.oci.local|/"
    "dev.api.oci.local|/healthz"
    "dev.customer-bff.oci.local|/healthz"
    "dev.employee-bff.oci.local|/healthz"
    "dev.pebble-proxy.oci.local|/healthz"
    "dev.auth.oci.local|/.well-known/openid-configuration"
  )
fi

probe_failed=0
for spec in "${PROBE_SPECS[@]}"; do
  host="${spec%%|*}"
  path="${spec#*|}"
  url="https://${host}:${GATEWAY_PORT}${path}"
  code="$(curl -sS -o /dev/null -w "%{http_code}" --max-time 10 \
    --cacert "${CA_FILE}" \
    --resolve "${host}:${GATEWAY_PORT}:${GATEWAY_IP}" \
    "${url}" || echo "000")"
  if [[ "${code}" == "200" ]]; then
    echo "  [PASS] ${url} (resolved -> ${GATEWAY_IP}:${GATEWAY_PORT}) -> HTTP ${code}"
  else
    echo "  [FAIL] ${url} (resolved -> ${GATEWAY_IP}:${GATEWAY_PORT}) -> HTTP ${code}" >&2
    probe_failed=1
  fi
done

if [[ "${probe_failed}" -ne 0 ]]; then
  echo "ERROR: One or more Envoy Gateway HTTPS probes failed." >&2
  exit 1
fi

echo ""
echo "Demo workstation verification completed cleanly (${#PROBE_SPECS[@]}/${#PROBE_SPECS[@]} HTTPS probes passed)."
