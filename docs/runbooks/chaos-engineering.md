# Chaos Engineering Runbook

This document details the chaos engineering suite used in the `oci-dev` environment to simulate faults and verify system resilience.

## Chaos Targeting Guards
Fault injection and chaos testing are strictly isolated to `oci-dev` and the external mock instances targeting `oci-dev` in `external-sim` (i.e., components suffixed with `-dev`). Mutating or causing outages in `oci-core` or `oci-internal` environments is forbidden.

The suite runs via `scripts/run-chaos-suite.sh`, which wraps `kubectl` to ensure:
- Only the `oci-dev` namespace is targeted.
- `external-sim` resources are only targeted if they explicitly include the `-dev` suffix.

A robust `trap` ensures that on `EXIT`, `INT`, or `ERR`, the baseline zero-trust policies are restored (`kubectl apply -f k8s/oci-dev/network-policies.yaml`) and original configurations (like replica counts) are restored.

## NetworkPolicy Partitioning Method (Phase 12 / 7.48)

Kubernetes `NetworkPolicy` is **additive (union of allow rules)**. A standalone "deny" policy applied next to the Phase 9 zero-trust baseline blocks nothing: a pod matched by *any* existing allow policy stays reachable, and `NotIn` selectors actually widen access. The suite therefore **patches the existing zero-trust policy objects in place** instead of creating new deny policies:

- Every patch is a JSON patch prefixed with a `test` precondition, so structural drift in `k8s/oci-dev/network-policies.yaml` fails loudly instead of silently mis-partitioning.
- The BLL → Domain API partition *replaces* the `tier: bll` ingress peer with a label no pod carries; removing the peer outright would leave an empty `from` list, which NetworkPolicy semantics treat as allow-all.
- Long-lived gRPC HTTP/2 streams and keep-alive HTTP pools survive policy edits because Calico/conntrack keeps tracking `ESTABLISHED` flows. After each patch the suite **restarts the client-side Deployments** (`oci-customer-bff-dev`, `oci-employee-bff-dev`, `customer-bll`, `internal-bll`) so new connections are forced through the patched policies, then waits for the rollout to recover after the baseline is restored.

## Scenarios
The chaos suite encompasses the following test cases:

1. **COTS outage**
   - Patches `bll-services-network-policy` to remove the `oci-internal` namespace egress allow rule, cutting `customer-bll`/`internal-bll` egress to `oci-internal` systems (e.g., Nextcloud, ERPNext), then restarts the BLL deployments.
   - **Verification:** Employee-portal COTS integrations degrade with clean errors.

2. **Tier partitions**
   - Patches the existing zero-trust policies in `oci-dev` (`bll-services-network-policy` ingress, `domain-apis-network-policy` ingress) to block communication paths between layers (BFF → BLL and BLL → Domain API), restarting client Deployments to break conntrack-pinned streams.
   - **Verification:** Ensures bounded gRPC errors and verifies graceful system recovery upon policy restoration.

3. **Database restart**
   - Briefly scales `statefulset/postgres-dev` down to `0` and then back to `1`.
   - **Verification:** Domain APIs reconnect seamlessly without crash loops upon database recovery.

4. **Pod kills**
   - Deletes one pod per running component group (Domain API, BLL, and BFF) in `oci-dev`.
   - **Verification:** The pods are replaced by the Deployment/StatefulSet controller and become `Ready`.

5. **External outage**
   - Applies external faults to the `-dev` mock services in `external-sim`.
   - **Verification:** The overarching simulator runs and asserts proper system functionality under these external faults.

## Expected Alerts
During chaos execution, standard Prometheus alerts tied to application errors, external mock failures, database connectivity, and degraded stateful services will trigger as expected. See the stateful store alerts runbook for specific expected thresholds.
