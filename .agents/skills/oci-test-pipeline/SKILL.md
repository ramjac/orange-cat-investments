---
name: oci-test-pipeline
description: >-
  Verifies and tests the current state of Orange Cat Investments (OCI) code:
  runs the full test suite with `go test -v -race ./...`, fixes any issues without
  getting sidetracked, deploys to the test Kubernetes cluster if available, and
  executes the platform simulator. Use when asked to test OCI code, verify platform
  health, or validate changes end-to-end.
---

# OCI Code Verification & Test Pipeline

Use this skill to verify the current state of the OCI codebase. Follow these sequential steps strictly and **do not get sidetracked**.

---

## Guiding Rules (Stay Focused)

1. **Do not get sidetracked:** Focus exclusively on the testing, deployment, and simulation sequence. Do not refactor unrelated components, reformat clean files, or pursue tangential ideas. Do not look whether deployment is needed or not. Do not try to figure out what the currently running versions are before running this deployment. Doing has repeatedly caused you to become sidetracked and fail before. Only engage in such analysis if deployment fails.
2. **Always use the exact test command:** Always run the complete test suite with `go test -v -race ./...`. Do not switch to testing individual sub-packages or running ad-hoc command variants with custom flags.
3. **No rabbit holes on cluster outages:** If the test Kubernetes cluster is offline or unreachable, record the status and report that you can't proceed.

---

## Step 1: Run Full Go Test Suite with Race Detection

Run the complete test suite across the monorepo:

```bash
go test -v -race ./...
```

### If Any Failures Occur:
1. Examine the failure output (logical failure, panic, compilation error, or `DATA RACE`).
2. Apply a targeted, minimal fix directly to the affected code.
3. Re-run `go test -v -race ./...` to verify the fix and ensure no regressions were introduced.
4. Do not proceed to Step 2 until `go test -v -race ./...` passes cleanly.

---

## Step 2: Deploy to Test Kubernetes (If Available)

Check whether the test Kubernetes environment (such as `thinker`) is accessible before deploying.

### 1. Check Cluster Connectivity
```bash
if [ -f "thinker-kube.config" ]; then
  export KUBECONFIG="$(pwd)/thinker-kube.config"
fi
kubectl cluster-info --request-timeout=3s
```

### 2. Deployment Action:
* **If cluster is reachable:**
  Deploy the platform workloads:
  ```bash
  ./scripts/deploy-k8s.sh
  ```
  Check that core pods are running:
  ```bash
  kubectl get pods -n oci-core
  ```
* **If cluster is unreachable or kubectl is not found:**
  Note that the test cluster is unavailable and proceed directly to Step 3. Do not spend time attempting cluster repairs or debugging remote networking.

---

## Step 3: Run the Simulator

Validate persona interactions and multi-tier platform flows with the simulator driver against the running OCI stack. Run the simulator from the developer workstation (external to the test server host), never on the test server itself.

* **If Kubernetes was deployed and reachable:**
  Run against the staging (oci-dev) ingress. The simulator has no `-url` flag; each service is targeted individually. `OCI_INGRESS_IP` makes the simulator dial the `*.oci.local` hostnames directly at the gateway NodePort (TLS skip-verify is built in). `-mailpit-url` is REQUIRED (the derived default fails). The gateway IP and NodePort are environment-specific and deliberately not documented here; get the IP from `local-server-notes.md` (gitignored, repository root) per AGENTS.md section 5. The gateway NodePort is dynamically assigned by the cluster and shifts whenever the edge gateway LoadBalancer service is recreated — never hardcode it; discover the current 443 mapping first:
  ```bash
  GW_PORT=$(kubectl get svc -n envoy-gateway-system --field-selector spec.type=LoadBalancer \
    -o jsonpath='{.items[*].spec.ports[?(@.port==443)].nodePort}' | awk '{print $1}')
  OCI_INGRESS_IP=<GATEWAY_IP> go run ./simulation/cmd/simulator \
    -mode live \
    -bff-url "https://dev.api.oci.local:${GW_PORT}" \
    -cust-bff-url "https://dev.api.oci.local:${GW_PORT}" \
    -forgejo-url "https://forgejo.oci.local:${GW_PORT}" \
    -broker-url "https://broker-api-dev.sim.oci.local:${GW_PORT}" \
    -bank-url "https://bank-api-dev.sim.oci.local:${GW_PORT}" \
    -mailpit-url "https://dev.mail.oci.local:${GW_PORT}" \
    -tokens-file forgejo-sim-tokens.json \
    -verbose=true
  ```
  If `GW_PORT` comes back empty the cluster discovery failed — check `kubectl get svc -n envoy-gateway-system` before retrying. The firmware rollout persona action also requires a Cosign signing key: run `./scripts/generate-cosign-sim-key.sh --sync-dev` once, then export `COSIGN_KEY_FILE` pointing at the workstation key before invoking the simulator. If `forgejo-sim-tokens.json` does not exist yet, provision it first with `./scripts/provision-forgejo-sim-tokens.sh forgejo-sim-tokens.json`. The canonical invocation pattern lives in `scripts/run-chaos-audit.sh` (`run_simulator_once`, which auto-discovers the NodePort) and `.forgejo/workflows/ci.yaml`.
* **If cluster is unavailable:**
  Note that cluster/stack is unreachable and simulation execution is skipped. In-process mock simulation has been removed so that the simulator acts exclusively as a true integration test against running services.

### Verify Results
Confirm that all 12 corporate, caretaker, investor, and developer personas execute their scheduled actions cleanly without runtime panics or unexpected errors.

---

## Final Report

Provide a brief, structured summary:
- **Go Race Test Status:** Pass/Fail (and details on any fixes made).
- **Kubernetes Deployment:** Deployed successfully or skipped (cluster unreachable).
- **Simulator Status:** Pass/Fail across personas.
