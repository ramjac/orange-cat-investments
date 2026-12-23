#!/usr/bin/env bash
set -euo pipefail

FAILED_ROLLOUTS=()
wait_rollout() {
    local cmd=("$@")
    echo "Running: ${cmd[*]}"
    if ! "${cmd[@]}"; then
        echo "WARNING: Rollout failed for: ${cmd[*]}"
        FAILED_ROLLOUTS+=("${cmd[*]}")
    fi
}


# Direct Kubernetes Deployment Script for Orange Cat Investments (OCI)
# Targets any existing Kubernetes cluster (MicroK8s, Minikube, kind, or cloud K8s)
# using standard kubectl without requiring host SSH or Ansible.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

echo "=============================================================="
echo "  Orange Cat Investments (OCI) - Kubernetes Platform Deploy  "
echo "=============================================================="
echo "Working directory: ${REPO_ROOT}"

PROFILE="all"
if [[ "${1:-}" == "--profile" ]]; then
    PROFILE="${2:-all}"
fi

case "${PROFILE}" in
    all)
        echo "Deployment profile: ${PROFILE} (Default: Full platform suite, internal COTS, monitoring/logging, and staging)"
        ;;
    business-only)
        echo "Deployment profile: ${PROFILE} (Internal business COTS applications only - oci-internal without demo data or OCI custom apps)"
        ;;
    dev|staging)
        echo "Deployment profile: ${PROFILE} (Development & simulation staging suite - oci-dev & external-sim)"
        ;;
    *)
        echo "ERROR: Unknown deployment profile '${PROFILE}'. Valid profiles are 'all', 'business-only', and 'dev'." >&2
        exit 1
        ;;
esac

# 1. Verify kubectl availability
if [[ -z "${KUBECONFIG:-}" && -f "${REPO_ROOT}/thinker-kube.config" ]]; then
    export KUBECONFIG="${REPO_ROOT}/thinker-kube.config"
fi

if ! command -v kubectl &>/dev/null; then
    echo "ERROR: 'kubectl' command not found. Please ensure kubectl is installed and in your PATH."
    exit 1
fi

echo ""
echo "Checking container registry pre-flight..."
REGISTRY_HOST="${REGISTRY_HOST:-localhost}"
if [[ "${REGISTRY_HOST}" == "localhost" ]] && ! curl -s --connect-timeout 1 "http://localhost:32000/v2/" &>/dev/null; then
    CLUSTER_HOST=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null | sed -E 's|https?://([^:/]+).*|\1|')
    if [[ -n "${CLUSTER_HOST}" ]] && curl -s --connect-timeout 2 "http://${CLUSTER_HOST}:32000/v2/" &>/dev/null; then
        REGISTRY_HOST="${CLUSTER_HOST}"
    fi
fi
MANIFEST_DIRS=()
if [[ "$PROFILE" == "dev" || "$PROFILE" == "staging" ]]; then
    MANIFEST_DIRS=("k8s/oci-dev" "k8s/external-sim")
elif [[ "$PROFILE" == "business-only" ]]; then
    MANIFEST_DIRS=("k8s/oci-internal")
else
    MANIFEST_DIRS=("k8s/oci-core" "k8s/oci-internal" "k8s/external-sim" "k8s/monitoring" "k8s/logging" "k8s/oci-dev")
fi

MISSING_IMAGES=()
IMAGE_CATALOG="$(mktemp)"
for dir in "${MANIFEST_DIRS[@]}"; do
    if [ ! -d "${REPO_ROOT}/${dir}" ]; then continue; fi
    IMAGES=$(grep -rhoE "localhost:32000/[^\"[:space:]]+" "${REPO_ROOT}/${dir}" | sort -u || true)
    printf '%s\n' "${IMAGES}" >> "${IMAGE_CATALOG}"
    for image in $IMAGES; do
        temp="${image#localhost:32000/}"; REPO="${temp%:*}"
        TAG="${image##*:}"
        HTTP_CODE=$(curl -s -o /tmp/registry_resp -w "%{http_code}" "http://${REGISTRY_HOST}:32000/v2/${REPO}/tags/list")
        if [ "$HTTP_CODE" -ne 200 ]; then
            MISSING_IMAGES+=("$image")
            continue
        fi
        if ! grep -q "\"${TAG}\"" /tmp/registry_resp; then
            MISSING_IMAGES+=("$image")
        fi
    done
done

if [ ${#MISSING_IMAGES[@]} -gt 0 ]; then
    echo "ERROR: The following images are missing from the local registry (${REGISTRY_HOST}:32000):"
    for img in "${MISSING_IMAGES[@]}"; do
        echo "  - $img"
    done
    echo "Hint: Build and push the missing images, then re-run this script:"
    echo "  ./scripts/build-oci-images.sh   # Go apps (buildah, pushes to the registry)"
    echo "  # Web images are not covered by build-oci-images.sh; build/push"
    echo "  # oci-customer-portal, oci-employee-portal, oci-marketing (latest + prod-stable)"
    echo "  # with podman/docker from their Dockerfiles, or push existing local images."
    exit 1
fi

# Phase 18 (7.72): image staleness audit. Deployments run :latest/:prod-stable
# with IfNotPresent, so the registry happily serves images built from an old
# commit. Read the VCS revision embedded in each Go image's binary layer and
# warn when it no longer matches HEAD. Best-effort only: skipped with
# OCI_SKIP_STALE_IMAGE_CHECK=1 or when python3/git are unavailable.
if [[ "${OCI_SKIP_STALE_IMAGE_CHECK:-0}" != "1" ]] && command -v python3 >/dev/null 2>&1 && [[ -d "${REPO_ROOT}/.git" ]]; then
    STALE_REPORT="$(python3 - "${REGISTRY_HOST}" "${REPO_ROOT}" "${IMAGE_CATALOG}" 2>/dev/null <<'PYEOF' || true
import http.client, io, json, re, subprocess, sys, tarfile

registry, repo, catalog_path = sys.argv[1], sys.argv[2], sys.argv[3]

def git(*args):
    return subprocess.run(["git", "-C", repo] + list(args), capture_output=True, text=True)

head = git("rev-parse", "HEAD").stdout.strip()

with open(catalog_path) as fp:
    images = {line.strip() for line in fp if line.strip()}

layer_cache = {}
stale = []
for img in sorted(images):
    name, _, tag = img.rpartition(":")
    if not tag:
        name, tag = img, "latest"
    try:
        conn = http.client.HTTPConnection(registry, 32000, timeout=10)
        conn.request("GET", f"/v2/{name}/manifests/{tag}", headers={"Accept":
            "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"})
        resp = conn.getresponse()
        if resp.status != 200:
            continue
        manifest = json.loads(resp.read())
    except Exception:
        continue
    layer_digest = max(manifest["layers"], key=lambda l: l["size"])["digest"]
    if layer_digest not in layer_cache:
        try:
            conn = http.client.HTTPConnection(registry, 32000, timeout=60)
            conn.request("GET", f"/v2/{name}/blobs/{layer_digest}")
            resp = conn.getresponse()
            layer_cache[layer_digest] = resp.read() if resp.status == 200 else None
        except Exception:
            layer_cache[layer_digest] = None
    if layer_cache[layer_digest] is None:
        continue
    revision = None
    try:
        with tarfile.open(fileobj=io.BytesIO(layer_cache[layer_digest])) as tf:
            for member in tf.getmembers():
                if member.isfile() and member.size > 500_000:
                    text = tf.extractfile(member).read().decode("latin-1")
                    idx = text.find("vcs.revision")
                    if idx >= 0:
                        candidate = text[idx + 13:idx + 53].strip()
                        if git("cat-file", "-t", candidate).stdout.strip() == "commit":
                            revision = candidate
                            break
    except Exception:
        pass
    if revision is None or revision == head:
        continue  # not a Go binary image, or already current
    if git("merge-base", "--is-ancestor", revision, "HEAD").returncode == 0:
        behind = git("rev-list", "--count", f"{revision}..HEAD").stdout.strip()
        stale.append(f"{img}: built from {revision[:12]} ({behind} commits behind HEAD)")
    else:
        stale.append(f"{img}: built from {revision[:12]} (not an ancestor of HEAD)")

for line in stale:
    print(line)
PYEOF
)"
    if [[ -n "${STALE_REPORT}" ]]; then
        echo "WARNING: The following registry images appear STALE (built from an older commit):"
        while IFS= read -r line; do
            echo "  - ${line}"
        done <<< "${STALE_REPORT}"
        echo "Hint: run scripts/build-oci-images.sh <app> to rebuild from the current checkout, then evict the superseded node images and rollout restart the affected deployments."
        echo ""
    fi
fi
rm -f "${IMAGE_CATALOG}"
echo "Pre-flight checks passed."
echo ""
echo "1. Checking Kubernetes cluster connectivity..."
kubectl cluster-info
echo "Connected context: $(kubectl config current-context)"

echo ""
echo "2. Applying Namespaces..."
kubectl apply -f "${REPO_ROOT}/k8s/namespaces/"

echo ""
echo "Checking starter platform administrator bootstrap credentials..."
"${REPO_ROOT}/scripts/generate-starter-admin.sh"

echo ""
echo "Checking cert-manager & PKI prerequisites..."
if kubectl get crd certificates.cert-manager.io &>/dev/null; then
    if [[ -f "${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.crt" && -f "${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.key" ]]; then
        kubectl create namespace cert-manager --dry-run=client -o yaml | kubectl apply -f -
        kubectl create secret tls oci-lan-root-ca-key-pair \
            --namespace cert-manager \
            --cert="${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.crt" \
            --key="${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.key" \
            --dry-run=client -o yaml | kubectl apply -f -
        kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/intranet-cluster-issuer.yaml"
        echo "PKI ClusterIssuer 'oci-lan-issuer' verified."

        # Ensure fallback oci-ca-bundle ConfigMap exists in core application namespaces
        for ns in oci-core oci-internal oci-dev external-sim default; do
            kubectl create configmap oci-ca-bundle \
                --namespace "${ns}" \
                --from-file=ca.crt="${REPO_ROOT}/k8s/ha/lan/tls/oci-lan-root-ca.crt" \
                --dry-run=client -o yaml | kubectl apply -f - &>/dev/null || true
        done
        if kubectl get crd bundles.trust.cert-manager.io &>/dev/null; then
            kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/oci-ca-bundle.yaml"
        fi
    fi

    echo "Deploying cert-manager-csi-driver-spiffe (ephemeral in-memory SPIFFE SVIDs)..."
    kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/csi-driver-spiffe.yaml"
    wait_rollout kubectl rollout status deployment/cert-manager-csi-driver-spiffe-approver -n cert-manager --timeout=120s
    wait_rollout kubectl rollout status daemonset/cert-manager-csi-driver-spiffe-driver -n cert-manager --timeout=120s
else
    echo "WARNING: cert-manager CRDs not detected. Please install cert-manager (e.g., 'kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.17.1/cert-manager.yaml' or 'microk8s enable cert-manager')."
fi

echo ""
echo "Checking External Secrets Operator (ESO) & OpenBao prerequisites..."
if ! kubectl get crd externalsecrets.external-secrets.io &>/dev/null; then
    if command -v helm &>/dev/null; then
        helm repo add external-secrets https://charts.external-secrets.io >/dev/null 2>&1 || true
        helm repo update external-secrets >/dev/null 2>&1 || true
        helm upgrade --install external-secrets external-secrets/external-secrets \
            --namespace external-secrets --create-namespace --set installCRDs=true --wait
    else
        echo "WARNING: External Secrets Operator CRDs not installed and local helm CLI unavailable."
        echo "Install ESO via Helm before running ExternalSecret sync."
    fi
fi

echo "Deploying OpenBao & bootstrapping KV-v2 secrets..."
kubectl apply -f "${REPO_ROOT}/k8s/oci-core/openbao.yaml"
"${REPO_ROOT}/scripts/init-openbao.sh"
if kubectl get crd secretstores.external-secrets.io &>/dev/null; then
    kubectl apply -f "${REPO_ROOT}/k8s/oci-core/external-secrets-stores.yaml"
    if [[ "${PROFILE}" == "business-only" ]]; then
        kubectl apply -f "${REPO_ROOT}/k8s/oci-internal/internal-secrets.yaml"
        kubectl wait --for=condition=Ready externalsecret/app-secrets -n oci-internal --timeout=120s || true
    elif [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
        kubectl apply -f "${REPO_ROOT}/k8s/oci-dev/oci-secrets.yaml"
        kubectl wait --for=condition=Ready externalsecret/oci-dev-secrets -n oci-dev --timeout=120s || true
    else
        kubectl apply -f "${REPO_ROOT}/k8s/oci-core/oci-secrets.yaml"
        kubectl apply -f "${REPO_ROOT}/k8s/oci-internal/internal-secrets.yaml"
        kubectl apply -f "${REPO_ROOT}/k8s/oci-dev/oci-secrets.yaml"
        kubectl wait --for=condition=Ready externalsecret/oci-core-secrets -n oci-core --timeout=120s || true
        kubectl wait --for=condition=Ready externalsecret/app-secrets -n oci-internal --timeout=120s || true
        kubectl wait --for=condition=Ready externalsecret/oci-dev-secrets -n oci-dev --timeout=120s || true
    fi
fi

echo ""
echo "Deploying Kyverno Admission Controller & Supply Chain ClusterPolicies..."
if kubectl get crd clusterpolicies.kyverno.io &>/dev/null; then
    kubectl apply -f "${REPO_ROOT}/k8s/security/kyverno.yaml"
    kubectl apply -f "${REPO_ROOT}/k8s/security/kyverno-policies.yaml"
else
    echo "Kyverno CRDs (clusterpolicies.kyverno.io) not installed; skipping in-cluster Kyverno deployment."
fi

echo ""
if ! kubectl get svc -n container-registry registry >/dev/null 2>&1; then
    echo "Deploying Harbor Enterprise Container Registry (:32000 / registry.oci.local)..."
    kubectl apply -f "${REPO_ROOT}/k8s/registry/harbor.yaml" || true
else
    echo "MicroK8s container-registry already active on :32000; skipping duplicate Harbor deployment."
    # Phase 17 (7.68): recurring in-cluster registry GC + bounded resources on the
    # addon registry so :32000 blob growth is bounded between manual prunes.
    # Note: pod ephemeral-storage accounting includes the 20Gi registry-claim PVC,
    # so the limit must stay above it or the registry would evict itself.
    # Strategic merge (not JSON merge) so the containers list is patched by
    # name and the addon registry's image, ports, env, and volumeMounts
    # survive this resources-only update.
    echo "Deploying :32000 registry retention CronJob (Phase 17 / 7.68)..."
    kubectl apply -f "${REPO_ROOT}/k8s/registry/registry-retention-cronjob.yaml"
    kubectl -n container-registry patch deployment registry --type strategic \
        -p '{"spec":{"template":{"spec":{"containers":[{"name":"registry","resources":{"requests":{"cpu":"50m","memory":"128Mi","ephemeral-storage":"2Gi"},"limits":{"cpu":"500m","memory":"512Mi","ephemeral-storage":"25Gi"}}}]}}}}' >/dev/null
fi

echo ""
echo "Deploying Kubernetes Gateway API v1 CRDs, Envoy Gateway Controller & Edge Gateway (oci-edge-gateway)..."
# Phase 12 (7.48): the Envoy data plane binds standard :80/:443 via hostPort
# (EnvoyProxy oci-edge-envoy-proxy). The MicroK8s nginx-ingress addon holds
# those same node ports, so the cutover requires disabling it first. The
# addon runs as a DaemonSet in the 'ingress' namespace on MicroK8s (older
# layouts may carry a kube-system Deployment), so check both locations.
if kubectl get daemonset nginx-ingress-microk8s-controller -n ingress &>/dev/null ||
   kubectl get deployment nginx-ingress-microk8s-controller -n kube-system &>/dev/null; then
    echo "WARNING: MicroK8s nginx-ingress addon is still enabled and holds node ports 80/443."
    echo "         Envoy Gateway :80/:443 cutover (Phase 12 / 7.48) requires: microk8s disable ingress"
    echo "         Envoy pods will stay in Pending/ContainerCreating (host port already allocated) until then."
fi
# Phase 12 (7.48): Envoy Gateway v1.9.4 natively emits HTTP 503 direct_response
# when a backend Service has 0 ready endpoints (avoiding the older v1.2.x 500
# behavior without needing a Gateway-wide 500->503 responseOverride that would
# mask genuine application 500 errors). Pin the control plane to v1.9.4; the
# image references in k8s/ha/lan/tls/gateway.yaml (certgen Job, controller
# Deployment, shutdownManager) stay in sync.
EG_HELM_VERSION="v1.9.4"
# Install/upgrade the matching Gateway API and Envoy Gateway CRDs BEFORE
# upgrading the controller or applying EnvoyProxy custom resources: Helm 3's
# `helm upgrade` leaves chart CRDs unchanged, and the manifest-only path does
# not bundle gateway.envoyproxy.io CRDs.
echo "  Ensuring Envoy Gateway ${EG_HELM_VERSION} CRDs are installed/up to date..."
eg_crds_applied=0
if command -v helm &>/dev/null; then
    if helm template eg-crds oci://docker.io/envoyproxy/gateway-crds-helm \
        --version "${EG_HELM_VERSION}" \
        --set crds.gatewayAPI.enabled=true \
        --set crds.envoyGateway.enabled=true \
        | kubectl apply --force-conflicts --server-side -f -; then
        eg_crds_applied=1
    fi
fi
if [[ "${eg_crds_applied}" -eq 0 ]]; then
    kubectl apply --force-conflicts --server-side \
        -f "https://github.com/envoyproxy/gateway/releases/download/${EG_HELM_VERSION}/envoy-gateway-crds.yaml"
fi
kubectl wait --for=condition=Established crd/envoyproxies.gateway.envoyproxy.io --timeout=60s

if ! kubectl get deployment envoy-gateway -n envoy-gateway-system &>/dev/null; then
    if command -v helm &>/dev/null; then
        helm upgrade --install eg oci://docker.io/envoyproxy/gateway-helm --version "${EG_HELM_VERSION}" \
            -n envoy-gateway-system --create-namespace --wait || true
    fi
else
    # Upgrade an existing Helm-managed control plane in place when its image
    # predates the pinned version.
    running_eg_image="$(kubectl get deployment envoy-gateway -n envoy-gateway-system \
        -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)"
    if [[ "${running_eg_image}" != *"${EG_HELM_VERSION}"* ]] && command -v helm &>/dev/null; then
        existing_eg_release="$(kubectl get deployment envoy-gateway -n envoy-gateway-system \
            -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)"
        if [[ -n "${existing_eg_release}" ]]; then
            echo "  Upgrading Helm-managed envoy-gateway (${running_eg_image:-<unknown image>}) -> ${EG_HELM_VERSION}..."
            helm upgrade "${existing_eg_release}" oci://docker.io/envoyproxy/gateway-helm --version "${EG_HELM_VERSION}" \
                -n envoy-gateway-system --wait || true
        else
            echo "WARNING: envoy-gateway runs ${running_eg_image:-<unknown image>} but is not Helm-managed;"
            echo "         the manifest bundle below rolls the control plane forward to ${EG_HELM_VERSION}."
        fi
    fi
fi
if kubectl get deployment envoy-gateway -n envoy-gateway-system &>/dev/null; then
    helm_release="$(kubectl get deployment envoy-gateway -n envoy-gateway-system \
        -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)"
    if [[ -n "${helm_release}" ]]; then
        # Helm release owns the controller Deployment, certgen Job and ConfigMap:
        # apply only the repo-owned routing resources so Helm-managed bootstrap
        # is not diverged from this manifest bundle.
        echo "  envoy-gateway is Helm-managed (release ${helm_release}); applying only CRD/GatewayClass/Gateway resources..."
        python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if isinstance(d, dict) and (d.get("kind") in ("CustomResourceDefinition", "GatewayClass", "Gateway", "EnvoyProxy", "BackendTrafficPolicy") or (d.get("kind") == "Service" and d.get("metadata", {}).get("name") == "oci-edge-gateway-proxy"))]
print(yaml.safe_dump_all(docs, sort_keys=False))
' "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml" | kubectl apply -f - || true
    else
        # Manifest install: a broken pre-existing install is missing the certgen
        # Job, EnvoyGateway ConfigMap and config/certificate volume mounts -
        # re-apply the full bootstrap bundle so those repairs reach the normal
        # upgrade path, not just fresh installs.
        echo "  envoy-gateway is a manifest install; applying full bootstrap bundle (certgen Job, ConfigMap, config/cert mounts)..."
        # The certgen Job's pod template is immutable, so an upgraded image or
        # resource bound cannot be applied over an existing Job. Apply the bundle
        # with one transient retry; if it still fails, recreate the one-shot
        # bootstrap Job and apply once more. The other resources are idempotent,
        # so recreating the Job and re-applying is safe.
        if ! kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml"; then
            sleep 2
            if ! kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml"; then
                echo "  bundle apply failed after retry; recreating immutable certgen bootstrap Job..."
                kubectl delete job envoy-gateway-certgen -n envoy-gateway-system --ignore-not-found
                kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml"
            fi
        fi
    fi
else
    kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml" || (sleep 2 && kubectl apply -f "${REPO_ROOT}/k8s/ha/lan/tls/gateway.yaml")
fi
wait_rollout kubectl rollout status deployment/envoy-gateway -n envoy-gateway-system --timeout=120s
# Phase 18 (7.69): Remove orphaned temporary Gateway-wide 503 rewrite policy if
# present from earlier deployments (kubectl apply does not prune removed objects).
kubectl delete backendtrafficpolicy/oci-edge-unavailable-503 -n oci-core --ignore-not-found=true >/dev/null 2>&1 || true
wait_rollout kubectl wait --for=condition=Accepted gateway/oci-edge-gateway -n oci-core --timeout=120s
# The Programmed condition cannot be satisfied while the Envoy Gateway
# LoadBalancer external IP is still <pending> (MicroK8s has no external
# load balancer) or while the MicroK8s `ingress` addon (nginx) holds
# node ports 80/443. Suppressing that failure is only safe once we have
# verified the data plane is actually serving: this repo defines only
# HTTPRoutes (no kind: Ingress manifests), so the nginx addon cannot act
# as a fallback for the deployed routes. If the Envoy data plane cannot
# become Ready, record the failure instead of reporting a successful
# deployment while external traffic is down.
if ! kubectl wait --for=condition=Programmed gateway/oci-edge-gateway -n oci-core --timeout=30s >/dev/null 2>&1; then
    envoy_dp_name=$(kubectl get deploy -n envoy-gateway-system \
        -l "gateway.envoyproxy.io/owning-gateway-name=oci-edge-gateway" \
        -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    if [ -z "${envoy_dp_name}" ]; then
        echo "ERROR: gateway/oci-edge-gateway is not Programmed and no Envoy data plane deployment exists in envoy-gateway-system."
        FAILED_ROLLOUTS+=("kubectl wait --for=condition=Programmed gateway/oci-edge-gateway -n oci-core")
    elif kubectl rollout status "deployment/${envoy_dp_name}" -n envoy-gateway-system --timeout=120s; then
        echo "WARNING: gateway/oci-edge-gateway is not Programmed (external LB IP pending) but the Envoy data plane is Ready and serving via its NodePorts. Continuing."
    else
        echo "ERROR: gateway/oci-edge-gateway is not Programmed and its Envoy data plane deployment ${envoy_dp_name} is not Ready; the deployed HTTPRoutes cannot be served."
        FAILED_ROLLOUTS+=("kubectl rollout status deployment/${envoy_dp_name} -n envoy-gateway-system")
    fi
fi

echo ""
if [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
    echo ""
    echo "3. Deploying Development & Simulation Staging Suite (oci-dev & external-sim)..."
    kubectl delete job -n oci-dev garage-bootstrap db-migrate --ignore-not-found=true >/dev/null 2>&1 || true
    kubectl wait --for=delete job/garage-bootstrap -n oci-dev --timeout=60s >/dev/null 2>&1 || true
    kubectl wait --for=delete job/db-migrate -n oci-dev --timeout=60s >/dev/null 2>&1 || true
    kubectl apply -f "${REPO_ROOT}/k8s/oci-dev/"
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/network-policies.yaml"
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/http-routes.yaml"
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/cosign-pub-configmap.yaml"
    # The mock-dev deployments reference external-sim-dev-config, created by
    # this ExternalSecret from OpenBao (secret/oci-dev/config). A staging-only
    # deploy must apply and wait for it, or the mocks stay stuck in
    # CreateContainerConfigError until a full-platform deploy runs.
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/external-secrets.yaml"
    wait_rollout kubectl wait --for=condition=Ready externalsecret/external-sim-dev-config -n external-sim --timeout=120s
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/mock-bank-dev.yaml"
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/mock-broker-dev.yaml"
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/mock-hardware-dev.yaml"
    wait_rollout kubectl rollout status deployment/mock-hardware-dev -n external-sim --timeout=120s
    echo "Staging environment deployed. Production (oci-core) and internal COTS left untouched."
elif [[ "${PROFILE}" == "business-only" ]]; then
    echo ""
    echo "3. Deploying Internal Business Applications & COTS (oci-internal)..."
    kubectl apply -f "${REPO_ROOT}/k8s/oci-internal/"
    echo "Deployed internal COTS suite (Nextcloud, Snipe-IT, ERPNext, Frappe HR, Forgejo). OCI demo apps and simulation seeds skipped."
else
    echo ""
    echo "3. Deploying Core Applications & Infrastructure (oci-core)..."
    # One-shot bootstrap/migration Jobs carry immutable spec.template; a
    # manifest change makes kubectl apply fail with "field is immutable".
    # Recreate them on every deploy (their workloads are idempotent).
    kubectl delete job -n oci-core garage-bootstrap db-migrate --ignore-not-found=true >/dev/null 2>&1 || true
    kubectl delete job -n oci-dev garage-bootstrap db-migrate --ignore-not-found=true >/dev/null 2>&1 || true
    # kubectl delete is asynchronous: block until the Job objects are actually
    # gone, so the apply below creates them instead of failing with
    # "spec.template: field is immutable".
    for job_ns in oci-core oci-dev; do
        kubectl wait --for=delete job/garage-bootstrap -n "${job_ns}" --timeout=60s >/dev/null 2>&1 || true
        kubectl wait --for=delete job/db-migrate -n "${job_ns}" --timeout=60s >/dev/null 2>&1 || true
    done
    kubectl apply -f "${REPO_ROOT}/k8s/oci-core/"

    echo ""
    echo "4. Deploying Internal Business Applications (oci-internal)..."
    kubectl apply -f "${REPO_ROOT}/k8s/oci-internal/"

    echo ""
    echo "5. Deploying External Simulation Mocks (external-sim)..."
    kubectl apply -f "${REPO_ROOT}/k8s/external-sim/"
    wait_rollout kubectl rollout status deployment/mock-hardware -n external-sim --timeout=120s

    echo ""
    echo "6. Deploying Monitoring & Logging Stacks (Prometheus, Grafana, Alertmanager, Loki, Promtail)..."
    kubectl apply -f "${REPO_ROOT}/k8s/monitoring/"
    if kubectl get crd externalsecrets.external-secrets.io &>/dev/null; then
        wait_rollout kubectl wait --for=condition=Ready externalsecret/alertmanager-secrets -n monitoring --timeout=120s
    fi
    kubectl apply -f "${REPO_ROOT}/k8s/logging/"

    echo ""
    echo "7. Deploying Development & Simulation Staging (oci-dev)..."
    kubectl apply -f "${REPO_ROOT}/k8s/oci-dev/"
fi

echo ""
echo "Verifying Gateway API HTTPRoute acceptance..."
ROUTE_NAMESPACES=("oci-core" "oci-internal" "external-sim" "monitoring" "oci-dev")
if [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
    ROUTE_NAMESPACES=("oci-dev" "external-sim")
elif [[ "${PROFILE}" == "business-only" ]]; then
    ROUTE_NAMESPACES=("oci-internal")
fi
for r_ns in "${ROUTE_NAMESPACES[@]}"; do
    read -r -a route_names <<< "$(kubectl get httproute -n "${r_ns}" -o jsonpath='{.items[*].metadata.name}' 2>/dev/null || true)"
    for route_name in "${route_names[@]}"; do
        [[ -n "${route_name}" ]] || continue
        wait_rollout kubectl wait --for=jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}'=True "httproute/${route_name}" -n "${r_ns}" --timeout=60s
    done
done

echo ""
echo "8. Waiting for database and messaging workloads to become ready..."
if [[ "${PROFILE}" == "business-only" ]]; then
    echo "Waiting for Internal PostgreSQL (postgres-internal)..."
    wait_rollout kubectl rollout status statefulset/postgres-internal -n oci-internal --timeout=120s
elif [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
    echo "Waiting for Dev PostgreSQL..."
    wait_rollout kubectl rollout status statefulset/postgres-dev -n oci-dev --timeout=120s
    echo "Waiting for Dev Valkey..."
    wait_rollout kubectl rollout status deployment/valkey -n oci-dev --timeout=120s
    echo "Waiting for Dev RabbitMQ..."
    wait_rollout kubectl rollout status deployment/rabbitmq -n oci-dev --timeout=120s
    echo "Waiting for Dev Garage S3 & bootstrap/migration jobs..."
    wait_rollout kubectl rollout status statefulset/garage -n oci-dev --timeout=120s
    wait_rollout kubectl wait --for=condition=Complete job/garage-bootstrap -n oci-dev --timeout=180s
    wait_rollout kubectl wait --for=condition=Complete job/db-migrate -n oci-dev --timeout=180s
else
    echo "Waiting for OCI Core PostgreSQL..."
    wait_rollout kubectl rollout status statefulset/postgres-core -n oci-core --timeout=120s
    echo "Waiting for Internal PostgreSQL..."
    wait_rollout kubectl rollout status statefulset/postgres-internal -n oci-internal --timeout=120s
    echo "Waiting for Valkey..."
    wait_rollout kubectl rollout status deployment/valkey -n oci-core --timeout=120s
    echo "Waiting for RabbitMQ..."
    wait_rollout kubectl rollout status deployment/rabbitmq -n oci-core --timeout=120s
    echo "Waiting for OCI Core Garage S3 & bootstrap/migration jobs..."
    wait_rollout kubectl rollout status statefulset/garage -n oci-core --timeout=120s
    wait_rollout kubectl wait --for=condition=Complete job/garage-bootstrap -n oci-core --timeout=180s
    wait_rollout kubectl wait --for=condition=Complete job/db-migrate -n oci-core --timeout=180s
    echo "Waiting for Dev PostgreSQL, Valkey, RabbitMQ, and Garage S3..."
    wait_rollout kubectl rollout status statefulset/postgres-dev -n oci-dev --timeout=120s
    wait_rollout kubectl rollout status deployment/valkey -n oci-dev --timeout=120s
    wait_rollout kubectl rollout status deployment/rabbitmq -n oci-dev --timeout=120s
    wait_rollout kubectl rollout status statefulset/garage -n oci-dev --timeout=120s
    wait_rollout kubectl wait --for=condition=Complete job/garage-bootstrap -n oci-dev --timeout=180s
    wait_rollout kubectl wait --for=condition=Complete job/db-migrate -n oci-dev --timeout=180s
fi

echo ""
echo "Configuring OpenBao Dynamic PostgreSQL Database Roles & reconciling ExternalSecrets..."
"${REPO_ROOT}/scripts/init-openbao.sh" --db-only
ES_NAMESPACES=()
if [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
    ES_NAMESPACES=("oci-dev")
elif [[ "${PROFILE}" != "business-only" ]]; then
    ES_NAMESPACES=("oci-core" "oci-dev")
fi
for es_ns in "${ES_NAMESPACES[@]}"; do
    if kubectl get externalsecret workforce-db-secret -n "${es_ns}" &>/dev/null; then
        kubectl annotate externalsecret --all -n "${es_ns}" "force-sync=$(date +%s)" --overwrite >/dev/null 2>&1 || true
        for sec in workforce-db-secret facilities-db-secret core-invest-db-secret ops-db-secret; do
            wait_rollout kubectl wait --for=condition=Ready "externalsecret/${sec}" -n "${es_ns}" --timeout=120s
        done
        kubectl rollout restart deployment/workforce-api deployment/facilities-api deployment/core-invest-api deployment/ops-api -n "${es_ns}" >/dev/null 2>&1 || true
        for dep in workforce-api facilities-api core-invest-api ops-api; do
            wait_rollout kubectl rollout status "deployment/${dep}" -n "${es_ns}" --timeout=120s
        done
    fi
done

# Provision starter platform administrator in Forgejo IdP if deployed
if kubectl get namespace oci-internal &>/dev/null && kubectl get secret starter-admin-credentials -n oci-internal &>/dev/null; then
    echo ""
    echo "9. Provisioning starter platform administrator account in Forgejo IdP..."
    if wait_rollout kubectl rollout status deployment/forgejo -n oci-internal --timeout=90s 2>/dev/null; then
        ADMIN_PWD=$(kubectl get secret starter-admin-credentials -n oci-internal -o jsonpath='{.data.ADMIN_PASSWORD}' | base64 -d 2>/dev/null || true)
        if [[ -n "${ADMIN_PWD}" ]]; then
            kubectl exec -n oci-internal deployment/forgejo -- \
                forgejo admin user create --admin --username "oci-admin" --password "${ADMIN_PWD}" --email "admin@oci.local" 2>/dev/null || true
            echo "Starter admin account 'admin' provisioned in Forgejo."
        fi

        # Auto-provision Forgejo Actions runner registration token if needed
        if ! kubectl get secret forgejo-runner-secret -n oci-internal &>/dev/null; then
            RUNNER_TOKEN=$(kubectl exec -n oci-internal deployment/forgejo -- forgejo actions generate-runner-token 2>/dev/null | tr -d '\r\n' || true)
            if [[ -n "${RUNNER_TOKEN}" ]]; then
                kubectl create secret generic forgejo-runner-secret \
                    --namespace oci-internal \
                    --from-literal=RUNNER_TOKEN="${RUNNER_TOKEN}" \
                    --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1 || true
                echo "Forgejo runner registration token secret provisioned."
                kubectl rollout restart deployment/forgejo-runner -n oci-internal 2>/dev/null || true
            fi
        fi

        # Provision simulation access tokens for developer personas (Elise/Marcus)
        echo ""
        echo "Provisioning Forgejo simulation tokens for developer personas..."
        "${REPO_ROOT}/scripts/provision-forgejo-sim-tokens.sh" || \
            echo "WARNING: Forgejo simulation token provisioning failed; run ./scripts/provision-forgejo-sim-tokens.sh manually before the simulation."

        echo ""
        echo "10. Synchronizing repository and seeding CI/CD pipelines in Forgejo..."
        "${REPO_ROOT}/scripts/sync-repo-to-forgejo.sh" 2>/dev/null || true
    fi
fi

echo ""
echo "=============================================================="
echo "  Platform Workloads Successfully Deployed!                   "
echo "=============================================================="
echo ""
if [[ "${PROFILE}" == "business-only" ]]; then
    echo "Cluster Status (oci-internal):"
    kubectl get pods -n oci-internal
    echo ""
    echo "Quickstart: Access Internal Business Applications:"
    echo "  # Forgejo Git & Identity (port 3000):"
    echo "  kubectl port-forward -n oci-internal svc/forgejo-service 3000:3000 &"
    echo "  # Nextcloud Workspace (port 80):"
    echo "  kubectl port-forward -n oci-internal svc/nextcloud-service 8080:80 &"
    echo "  # Snipe-IT Asset Management (port 80):"
    echo "  kubectl port-forward -n oci-internal svc/snipe-it-service 8088:80 &"
    echo "  # ERPNext / Frappe (port 8000):"
    echo "  kubectl port-forward -n oci-internal svc/erpnext-service 8000:8000 &"
    echo "  # Initial bootstrap admin credentials: starter-admin-credentials.txt"
elif [[ "${PROFILE}" == "dev" || "${PROFILE}" == "staging" ]]; then
    echo "Cluster Status (oci-dev & external-sim):"
    kubectl get pods -n oci-dev
    kubectl get pods -n external-sim
    echo ""
    echo "Seed staging database fixtures:"
    echo "  ./scripts/seed-dev.sh"
else
    echo "Cluster Status:"
    kubectl get pods -A -l 'app in (postgres-core, postgres-internal, valkey, rabbitmq, forgejo, zitadel, snipe-it, meilisearch, nextcloud, loki, prometheus, grafana, workforce-api, facilities-api, core-invest-api, ops-api, customer-bll, internal-bll, oci-worker)' || kubectl get pods -A
    echo ""
    echo "Quickstart: Connect from local machine using port-forwarding:"
    echo "  # Employee BFF & Web Portal:"
    echo "  kubectl port-forward -n oci-core svc/oci-employee-bff-service 8081:8081 &"
    echo "  # Customer BFF & Web Portal:"
    echo "  kubectl port-forward -n oci-core svc/oci-customer-bff-service 8083:8083 &"
    echo "  # Forgejo Git & Identity:"
    echo "  kubectl port-forward -n oci-internal svc/forgejo-service 3000:3000 &"
fi
echo "=============================================================="
if [ ${#FAILED_ROLLOUTS[@]} -gt 0 ]; then
    echo ""
    echo "=============================================================="
    echo "  Deployment completed with ERRORS!                           "
    echo "=============================================================="
    echo "The following rollouts failed:"
    for f in "${FAILED_ROLLOUTS[@]}"; do
        echo "  - $f"
    done
    exit 1
fi
