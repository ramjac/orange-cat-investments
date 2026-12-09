#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# OCI Sandbox Chaos Suite (oci-dev only) - Phase 12 (7.48) rewrite
# ==============================================================================
# Kubernetes NetworkPolicy semantics are additive (union of allow rules).
# Applying a fresh "deny" policy next to the Phase 9 zero-trust baseline
# (k8s/oci-dev/network-policies.yaml) blocks nothing: a pod matched by ANY
# existing allow policy stays reachable, and the legacy `NotIn` selectors
# actually widened access. This suite therefore patches the existing
# zero-trust policy objects in place (JSON patch with a `test` precondition
# so structural drift fails loudly) and restores the baseline manifest from
# disk on exit.
#
# Long-lived gRPC HTTP/2 streams and keep-alive HTTP connections survive
# NetworkPolicy edits because Calico/conntrack keeps tracking ESTABLISHED
# flows. After every partition patch the client-side Deployments are
# restarted so new connections are forced through the patched policies.

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

NAMESPACE="oci-dev"
BASELINE_POLICIES="k8s/oci-dev/network-policies.yaml"

# Simulator routing: external workstation -> Envoy Gateway :443 with SNI/Host
# preserved via OCI_INGRESS_IP (same convention as scripts/run-load-test.sh).
OCI_INGRESS_IP="${OCI_INGRESS_IP:-192.168.1.246}"
export OCI_INGRESS_IP
FORGEJO_URL="${FORGEJO_URL:-https://forgejo.oci.local}"
BROKER_URL="${BROKER_URL:-https://broker-api-dev.sim.oci.local}"
BANK_URL="${BANK_URL:-https://bank-api-dev.sim.oci.local}"
BFF_URL="${BFF_URL:-https://dev.api.oci.local}"
CUST_BFF_URL="${CUST_BFF_URL:-https://dev.api.oci.local}"
MAILPIT_URL="${MAILPIT_URL:-https://dev.mail.oci.local}"
export MAILPIT_URL

# Define a safe kubectl wrapper
safe_kubectl() {
  local args=("$@")
  local ns=""
  local resource=""
  local skip_next=false

  # Extract namespace and resource
  for (( i=0; i<${#args[@]}; i++ )); do
    if $skip_next; then
        skip_next=false
        continue
    fi
    if [[ "${args[i]}" == "-n" || "${args[i]}" == "--namespace" ]]; then
      ns="${args[$((i+1))]}"
      skip_next=true
      continue
    fi
    if [[ "${args[i]}" == "-f" ]]; then
        resource="${args[$((i+1))]}"
        skip_next=true
        continue
    fi
    if [[ "${args[i]}" != "-"* && "${args[i]}" != "apply" && "${args[i]}" != "delete" && "${args[i]}" != "scale" && "${args[i]}" != "patch" && "${args[i]}" != "rollout" && "${args[i]}" != "get" && "${args[i]}" != "networkpolicy" && "${args[i]}" != "deployment" && "${args[i]}" != "statefulset" ]]; then
        if [[ "$resource" == "" ]]; then
            resource="${args[i]}"
        else
            resource="$resource ${args[i]}"
        fi
    fi
  done

  if [[ "${args[0]}" == "apply" || "${args[0]}" == "delete" || "${args[0]}" == "scale" || "${args[0]}" == "patch" || "${args[0]}" == "rollout" ]]; then
      if [[ "$ns" != "oci-dev" ]]; then
        if [[ "$ns" == "external-sim" ]]; then
           if [[ "$resource" != *"-dev"* ]]; then
             echo "Error: Refusing to mutate external-sim resource without -dev suffix: $resource"
             return 1
           fi
        else
            echo "Error: Refusing to mutate namespace $ns"
            return 1
        fi
      fi
  fi

  kubectl "${args[@]}"
}

restore_baseline_policies() {
  echo "Restoring baseline zero-trust NetworkPolicies from ${BASELINE_POLICIES}..."
  safe_kubectl apply -f "${BASELINE_POLICIES}" -n "${NAMESPACE}" || true
}

# Restart client Deployments so established conntrack-tracked flows (gRPC
# HTTP/2 streams, HTTP keep-alive pools) are torn down and re-dialled through
# the currently patched NetworkPolicies. Captures pre-restart pods, triggers a
# rollout restart, and waits for the old pods to terminate while the partition
# is still active so a slow or unready replacement cannot let the original pod
# bypass the partition.
restart_deployments() {
  local deploy selector
  local -a old_pods
  for deploy in "$@"; do
    selector="$(safe_kubectl get deployment "${deploy}" -n "${NAMESPACE}" -o json | python3 -c '
import json, sys
labels = (json.load(sys.stdin).get("spec") or {}).get("selector", {}).get("matchLabels") or {}
if not labels:
    sys.exit(1)
print(",".join(f"{k}={v}" for k, v in sorted(labels.items())))
')"
    mapfile -t old_pods < <(safe_kubectl get pods -n "${NAMESPACE}" -l "${selector}" -o name)
    safe_kubectl rollout restart "deployment/${deploy}" -n "${NAMESPACE}"
    if [[ "${#old_pods[@]}" -gt 0 ]]; then
      safe_kubectl delete "${old_pods[@]}" -n "${NAMESPACE}" --ignore-not-found --wait=true --timeout=60s
    fi
  done
}

wait_rollouts() {
  local deploy
  for deploy in "$@"; do
    if ! safe_kubectl rollout status "deployment/${deploy}" -n "${NAMESPACE}" --timeout=180s; then
      echo "WARNING: deployment/${deploy} did not roll out within 180s" >&2
    fi
  done
}

cleanup() {
  echo "Cleaning up chaos policies and restoring replica counts..."
  restore_baseline_policies
  safe_kubectl scale statefulset postgres-dev --replicas=1 -n "${NAMESPACE}" || true
  # Reset mock faults
  curl -s -X DELETE http://mock-bank-dev-service.external-sim.svc.cluster.local:8088/sim/faults || true
  curl -s -X DELETE http://mock-broker-dev-service.external-sim.svc.cluster.local:8089/sim/faults || true
}
trap cleanup EXIT INT ERR

# 1. COTS outage: strip the oci-internal egress allow rule from the shared
#    bll-services zero-trust policy (NetworkPolicy union semantics make a
#    standalone deny policy a no-op), then restart the BLL clients.
echo "Scenario: COTS outage"
cots_rule_idx="$(kubectl get networkpolicy bll-services-network-policy -n "${NAMESPACE}" -o json | python3 -c '
import json, sys
pol = json.load(sys.stdin)
for i, rule in enumerate(pol.get("spec", {}).get("egress", []) or []):
    for to in rule.get("to", []) or []:
        labels = (to.get("namespaceSelector") or {}).get("matchLabels") or {}
        if labels.get("kubernetes.io/metadata.name") == "oci-internal":
            print(i)
            sys.exit(0)
sys.exit(1)
')"
safe_kubectl patch networkpolicy bll-services-network-policy -n "${NAMESPACE}" --type=json \
  -p "[{\"op\": \"remove\", \"path\": \"/spec/egress/${cots_rule_idx}\"}]"
restart_deployments customer-bll internal-bll
sleep 15
restore_baseline_policies
wait_rollouts customer-bll internal-bll

# 2a. Tier partition BFF -> BLL: remove the tier=bff ingress peer from the
#     bll-services policy (test precondition fails loudly on structural drift).
echo "Scenario: Tier partition BFF -> BLL"
safe_kubectl patch networkpolicy bll-services-network-policy -n "${NAMESPACE}" --type=json \
  -p '[{"op": "test", "path": "/spec/ingress/0/from/0/podSelector/matchLabels/tier", "value": "bff"}, {"op": "remove", "path": "/spec/ingress/0/from/0"}]'
restart_deployments oci-customer-bff-dev oci-employee-bff-dev
sleep 15
restore_baseline_policies
wait_rollouts oci-customer-bff-dev oci-employee-bff-dev

# 2b. Tier partition BLL -> Domain API: replace the tier=bll ingress peer with
#     a label no pod carries. Removing the peer outright would leave an empty
#     `from` list, which NetworkPolicy semantics treat as allow-all.
#     BLL clients are restarted because gRPC HTTP/2 streams persist through
#     conntrack on established flows.
echo "Scenario: Tier partition BLL -> Domain API"
safe_kubectl patch networkpolicy domain-apis-network-policy -n "${NAMESPACE}" --type=json \
  -p '[{"op": "test", "path": "/spec/ingress/0/from/0/podSelector/matchLabels/tier", "value": "bll"}, {"op": "replace", "path": "/spec/ingress/0/from/0", "value": {"podSelector": {"matchLabels": {"oci.local/chaos-partition": "denied"}}}}]'
restart_deployments customer-bll internal-bll
sleep 15
restore_baseline_policies
wait_rollouts customer-bll internal-bll

# 3. Database restart
echo "Scenario: Database restart"
safe_kubectl scale statefulset postgres-dev --replicas=0 -n "${NAMESPACE}"
sleep 5
safe_kubectl scale statefulset postgres-dev --replicas=1 -n "${NAMESPACE}"
if ! safe_kubectl rollout status statefulset/postgres-dev -n "${NAMESPACE}" --timeout=300s; then
  echo "WARNING: postgres-dev did not become Ready within 300s" >&2
fi

# 4. Pod kills
echo "Scenario: Pod kills"
safe_kubectl get pod -l tier=domain-api --field-selector=status.phase=Running -n "${NAMESPACE}" --no-headers | head -n 1 | awk '{print $1}' | xargs -I {} safe_kubectl delete pod {} -n "${NAMESPACE}" || true
safe_kubectl get pod -l tier=bll --field-selector=status.phase=Running -n "${NAMESPACE}" --no-headers | head -n 1 | awk '{print $1}' | xargs -I {} safe_kubectl delete pod {} -n "${NAMESPACE}" || true
safe_kubectl get pod -l tier=bff --field-selector=status.phase=Running -n "${NAMESPACE}" --no-headers | head -n 1 | awk '{print $1}' | xargs -I {} safe_kubectl delete pod {} -n "${NAMESPACE}" || true
sleep 15

# 5. External outage
echo "Scenario: External outage"
# Only execute if simulator handles faults
go run ./simulation/cmd/simulator -fault-scenarios -bff-url "${BFF_URL}" -cust-bff-url "${CUST_BFF_URL}" -forgejo-url "${FORGEJO_URL}" -broker-url "${BROKER_URL}" -bank-url "${BANK_URL}" -mailpit-url "${MAILPIT_URL}" || true

# Simulator flag gate
echo "Running simulator flag validation"
go run ./simulation/cmd/simulator -validate-flags