# Runbook: Cluster Load Testing & High-Concurrency Performance Verification

This runbook documents the procedures, execution guidelines, and host system tuning required to execute high-concurrency load tests against an Orange Cat Investments (OCI) Kubernetes deployment.

---

## 1. Architectural Principles & Rules

1. **Strictly External Execution:**
   * In accordance with [AGENTS.md](../../AGENTS.md) Section 3, the simulation driver ([`simulation/cmd/simulator`](../../simulation/cmd/simulator)) must **NEVER be run directly on the test server host** (`thinker`).
   * Running the load generator on the target server consumes host CPU, RAM, and scheduler capacity, invalidating cluster telemetry.
   * Tests must be dispatched from an external client workstation across the local network, generating authentic ingress network traffic into the cluster.

2. **Zero-Configuration Dynamic Ingress Dialing (`OCI_INGRESS_IP`):**
   * The Go simulation client implements a custom `net.Dialer` in [`simulation/client.go`](../../simulation/client.go) that intercepts requests to `*.oci.local` and routes them directly to the Envoy Gateway standard listener `OCI_INGRESS_IP:443` (`oci-edge-gateway`), preserving SNI/Host so TLS routing matches production (the NGINX / MicroK8s Ingress path was retired in `7.48`).
   * **Do not edit `/etc/hosts` or configure local DNS resolvers.** Passing `OCI_INGRESS_IP` automatically handles ingress routing.

3. **External Mock Service Resolution:**
   * Mock bank and broker services running in the `external-sim` namespace are reached via `-broker-url` and `-bank-url` or dynamically resolved through [`simulation/config.go`](file:///home/ramjac/orange-cat-investments/simulation/config.go) (`broker-api.sim.oci.local`, `plaid-api.sim.oci.local`).

---

## 2. Host Operating System Tuning (Ubuntu Server & MicroK8s)

During high-concurrency testing (e.g. 32+ workers sending ~500 req/sec), thousands of ephemeral TCP connections are established. Default Linux kernel network parameters can quickly saturate connection tracking tables (`nf_conntrack`), leading to dropped packets and ARP resolution failures ("no route to host").

To ensure resilience, configure the following kernel sysctl settings on the Ubuntu Server host:

### 2.1 Sysctl Network Tuning (`/etc/sysctl.d/99-microk8s-loadtest.conf`)

Create `/etc/sysctl.d/99-microk8s-loadtest.conf` on the host:

```ini
# Prevent connection tracking table exhaustion
net.netfilter.nf_conntrack_max = 262144
net.nf_conntrack_max = 262144

# Expand ephemeral port range & enable rapid socket recycling
net.ipv4.ip_local_port_range = 10240 65535
net.ipv4.tcp_tw_reuse = 1
net.ipv4.tcp_fin_timeout = 15

# Increase connection backlog queues
net.core.somaxconn = 32768
net.core.netdev_max_backlog = 16384
net.ipv4.tcp_max_syn_backlog = 16384

# Expand open file descriptors and inotify limits
fs.file-max = 2097152
fs.inotify.max_user_watches = 524288
fs.inotify.max_user_instances = 8192
```

Apply immediately:
```bash
sudo sysctl --system
```

### 2.3 `metrics-server` & Pre-Flight Telemetry Check (Phase 18 / 7.71)
`kubectl top` (used in §4 and §6) requires the MicroK8s `metrics-server` addon:
```bash
ssh ramjac@thinker 'microk8s enable metrics-server'
kubectl top nodes   # must respond before dispatching workers; run-load-test.sh warns when it does not
```

### 2.4 Cosign Simulation Signing Key (Phase 18 / 7.71)
`bob_publish_and_rollout_firmware` signs releases with an ECDSA key and fails fast without one. Provision a git-ignored workstation key and publish its public half to `oci-dev/oci-cosign-pub` and `external-sim/oci-cosign-pub-dev` (the trust anchor mounted only by `mock-hardware-dev`). The shared `external-sim/oci-cosign-pub` (non-dev `mock-hardware`) and `oci-core` are never overwritten:
```bash
./scripts/generate-cosign-sim-key.sh --sync-dev   # creates .cosign-sim.key / .cosign-sim.pub
export COSIGN_KEY_FILE="$PWD/.cosign-sim.key"      # run-load-test.sh also auto-detects this path
```
`kubectl apply -f k8s/oci-dev/ k8s/external-sim/` re-applies the static placeholder public keys, so re-run `--sync-dev` after every deploy.

### 2.5 Edge Resilience Settings Under Sustained Concurrency (Phase 18 / 7.69)
* `k8s/oci-internal/backend-traffic-policies.yaml` attaches Envoy `BackendTrafficPolicy` resources (circuit-breaker ceilings, active/passive health checks with `maxEjectionPercent: 0`, bounded retries) to the Forgejo and Nextcloud routes.
* Forgejo connects straight to `postgres-internal-backend:5432` (PgBouncer transaction pooling breaks `lib/pq` prepared statements).
* The Nextcloud/Forgejo clients use pooled transports with a 3.5-4s per-hop budget and one bounded retry, well inside the simulator's 10s client deadline.
* Make sure no legacy `BackendTrafficPolicy/oci-edge-unavailable-503` remains: `kubectl get backendtrafficpolicy -A` (the deploy scripts delete it).

---

### 2.2 MicroK8s Service Persistence
Ensure MicroK8s snap services are enabled and running across reboots on Ubuntu Server:
```bash
sudo systemctl enable --now snap.microk8s.daemon-containerd
```

---

## 3. Executing a Load Test

The repository includes an automated concurrency runner: [`scripts/run-load-test.sh`](../../scripts/run-load-test.sh).

### 3.1 Syntax
```bash
./scripts/run-load-test.sh [TARGET_HOST] [CONCURRENCY] [DURATION_SECONDS]
```

* `TARGET_HOST`: IP or hostname of the Ingress controller (default: `192.168.1.246`).
* `CONCURRENCY`: Number of parallel simulator worker instances (default: `32`).
* `DURATION_SECONDS`: Total test execution time in seconds (default: `600`, 10 minutes).

### 3.2 Quick Baseline Run (5 Minutes, 16 Workers)
```bash
./scripts/run-load-test.sh 192.168.1.246 16 300
```

### 3.3 Heavy Stress Run (10 Minutes, 32 Workers)
```bash
./scripts/run-load-test.sh 192.168.1.246 32 600
```

---

## 4. Monitoring & Telemetry During Execution

While the load test runs in the background, monitor both the client workstation and the target server:

### 4.1 On Target Server (`thinker`)
Ensure the MicroK8s `metrics-server` addon is enabled so `kubectl top` commands function:
```bash
microk8s enable metrics-server
```

Monitor cluster resources:
```bash
# Monitor CPU & thread distribution
htop

# Monitor active network connections and socket states
ss -s

# Monitor MicroK8s pod health and resource usage
microk8s kubectl top nodes
microk8s kubectl top pods -A
kubectl top nodes
kubectl top pods -A

# Query container memory working set via Prometheus / cAdvisor
# (Execute against Prometheus port 9090 or via PromQL in Grafana)
# sum(container_memory_working_set_bytes{namespace=~"oci-.*"}) by (pod, container)
```

### 4.2 On Client Workstation
```bash
# Watch total log volume generated
tail -f /tmp/oci_load_test/worker_1.log
```

---

## 5. Post-Test Analysis & Latency Metrics

Once the test completes, worker logs reside in `/tmp/oci_load_test/worker_*.log`.

Run the automated Python analysis script to calculate percentile latencies (P50, P90, P95, P99), throughput rates, and endpoint breakdowns:

```bash
python3 -c "
import glob, json, datetime
from collections import defaultdict, Counter

files = sorted(glob.glob('/tmp/oci_load_test/worker_*.log'))
action_latencies = defaultdict(list)
domain_latencies = defaultdict(list)

domain_map = {
    'arthur': 'Customer BFF (Passive Retail Invest)',
    'chloe': 'Customer BFF (Active Day Trading)',
    'alice': 'Employee BFF (HR & Sagas)',
    'bob': 'Facilities API (IoT & Devices)',
    'carol': 'Core Invest API (Execution)',
    'david': 'Core Invest API (Market Data)',
    'elena': 'Workforce API (Veterinary Care)',
    'frank': 'Ops API & Wearables',
    'garfield': 'Facilities API (Habitats)',
    'barneby': 'Pebble Proxy (Alerts)',
    'rick': 'Employee BFF (Onboarding)',
}

total = 0
explicit = 0
legacy = 0
parsed = []
for f in files:
    with open(f) as fp:
        for line in fp:
            if not line.startswith('{'): continue
            try: data = json.loads(line)
            except: continue
            if data.get('action') is not None and data.get('time'):
                parsed.append(data)

# Modern simulator runs emit one 'action result' line per action carrying an
# explicit client-side latency_ms (success AND failure paths). Prefer it.
# Older logs only carry per-action timestamps for failures, so fall back to
# the consecutive-line delta heuristic for those.
for data in parsed:
    action = data['action']
    p = action.split('_')[0].lower()
    latency = data.get('latency_ms')
    if latency is not None:
        if 0 <= float(latency) < 5000:
            action_latencies[action].append(float(latency))
            domain_latencies[domain_map.get(p, 'Other')].append(float(latency))
            total += 1
            explicit += 1
    elif 'time' in data:
        prev_time = None
        dt = datetime.datetime.fromisoformat(data['time'])
        # Delta heuristic needs ordering, so run it in a separate pass below
        # only when no explicit latency_ms was found at all.
        legacy += 1

if explicit == 0 and legacy > 0:
    for f in files:
        prev_time = None
        with open(f) as fp:
            for line in fp:
                if not line.startswith('{'): continue
                try: data = json.loads(line)
                except: continue
                t_str = data.get('time')
                if not t_str: continue
                dt = datetime.datetime.fromisoformat(t_str)
                action = data.get('action')
                if action and prev_time is not None:
                    delta_ms = (dt - prev_time).total_seconds() * 1000.0 - 20.0
                    if 0 <= delta_ms < 5000:
                        action_latencies[action].append(delta_ms)
                        total += 1
                        p = action.split('_')[0].lower()
                        domain_latencies[domain_map.get(p, 'Other')].append(delta_ms)
                prev_time = dt

def stats(vals):
    s = sorted(vals); n = len(s)
    return f'P50: {s[n//2]:5.2f}ms | Avg: {sum(s)/n:5.2f}ms | P95: {s[int(n*0.95)]:5.2f}ms | P99: {s[int(n*0.99)]:5.2f}ms'

print(f'Total Dispatched Actions: {total:,}\n')
for dom in sorted(domain_latencies.keys()):
    print(f'{dom:35s}: {stats(domain_latencies[dom])}')
"
```

---

## 6. Post-Load Test In-Cluster Resource Verification

After each sustained load test, run mandatory resource verification checks against the target cluster:

### 6.1 Container Memory Peaks vs. Limits
Query Prometheus or kubelet metrics to verify container memory utilization remained safely within limits:
```bash
# Verify top memory consumers across namespaces
kubectl top pods -A --sort-by=memory

# PromQL query to evaluate peak working set vs memory limits:
# (container_memory_working_set_bytes{namespace=~"oci-.*"} / container_spec_memory_limit_bytes{namespace=~"oci-.*"}) * 100
```
Verify that the four Domain APIs (`workforce-api`, `facilities-api`, `core-invest-api`, `ops-api`) peak well below their 512Mi limit.

### 6.2 OOMKill Termination Audit
Audit Kubernetes events and container status for any Out-Of-Memory terminations:
```bash
# Check container termination reasons for OOMKills
kubectl get pods -A -o jsonpath='{range .items[*]}{range .status.containerStatuses[*]}{.name}{"\t"}{.lastState.terminated.reason}{"\n"}{end}{end}' | grep -i "OOMKilled" || echo "Zero OOMKilled containers found."

# Query Prometheus for OOMKilled alerts
# kube_pod_container_status_last_terminated_reason{reason="OOMKilled"} == 1
```

### 6.3 Pod Restart Audit
Check for unexpected container crashes or restarts across all platform workloads:
```bash
kubectl get pods -A --sort-by='.status.containerStatuses[0].restartCount'
```

### 6.4 Prometheus TSDB Memory Sizing & WAL Recovery
During sustained multi-worker load tests, high scrape churn expands Prometheus active head chunks and Write-Ahead Log (WAL) replay memory. `k8s/monitoring/prometheus.yaml` enforces:
* `resources.requests.memory: 512Mi` and `resources.limits.memory: 2Gi`
* `--storage.tsdb.retention.time=3d` and `--storage.tsdb.retention.size=2GB`

If Prometheus enters `OOMKilled` / `CrashLoopBackOff` during WAL replay:
```bash
# 1. Confirm OOMKilled status and inspect WAL replay logs
kubectl describe pod -n monitoring -l app=prometheus
kubectl logs -n monitoring -l app=prometheus --previous --tail=50

# 2. Recover cleanly (emptyDir storage resets WAL on pod replacement)
kubectl rollout restart deployment/prometheus -n monitoring
kubectl rollout status deployment/prometheus -n monitoring --timeout=120s

# 3. Verify 1/1 Running with zero subsequent OOMKills
kubectl get pods -n monitoring -l app=prometheus
```
If Prometheus is later migrated to a PersistentVolumeClaim and encounters a corrupted WAL segment, scale the deployment to `0`, mount the PVC in a temporary maintenance pod, remove the corrupted segment under `/prometheus/wal/` (or `rm -rf /prometheus/wal/*` to start a clean head block while preserving compacted TSDB blocks), and scale back to `1`.

### 6.5 Staging Database Hygiene & Retention (`oci-dev`)
Sustained load tests append tens of thousands of synthetic rows to `postgres-dev` (`ops.it_tickets`, `workforce.onboarding_checklists`, `facilities.hardware_assets`, `core_invest.brokerage_orders`).

* **Automated Daily Retention:** `k8s/oci-dev/dev-db-retention-cronjob.yaml` runs daily at `03:30 UTC` inside `oci-dev`, retaining all baseline seed rows plus the latest `500` non-seed rows per high-churn table, re-applying baseline seed fixtures, and running `VACUUM ANALYZE`.
* **Pre-/Post-Load-Test Manual Hygiene:** Run `scripts/prune-dev-db.sh` before or after a sustained load test campaign to bound table sizes and eliminate dead tuple bloat while preserving all seed personas from `scripts/seed-dev.sql`:
```bash
# Preview retention SQL and validate seed ID preservation offline
./scripts/prune-dev-db.sh --dry-run

# Prune postgres-dev (keeping baseline seeds + latest 500 rows per table) and VACUUM ANALYZE
./scripts/prune-dev-db.sh --namespace oci-dev --keep-rows 500
```
> [!IMPORTANT]
> `scripts/prune-dev-db.sh` and `dev-db-retention` are strictly restricted to `oci-dev`. Targeting `oci-core` or database `oci` is blocked by built-in safety guards.

---

## 7. Understanding Response Codes & Concurrency Behavior

* **200 / 201 OK:** Expected response for valid, authenticated read and write operations.
* **401 Unauthorized:** Occurs on endpoints requiring authentication when simulation threads test unauthenticated or expired session behavior.
* **409 Conflict / Constraint Violation:** Expected during multi-worker concurrent runs when multiple parallel threads attempt to submit identical timesheets for the same persona on the same date. This verifies that PostgreSQL row-level locks and unique constraints are functioning correctly.
* **404 Not Found:** Occurs for endpoints deliberately targeting mocked external third-party systems or non-API static paths.

## 7.1 Reference Baseline: 2026-12-08 (32 workers / 600s) and `-verbose=false` Caveat

The 2026-12-08 run completed 414 runs / 32,706 actions at 90.1% success. Known contributors (addressed by Phase 18): 973 Envoy `503 no healthy upstream` (a temporary Gateway-wide rewrite policy), Forgejo `500`s via PgBouncer, Nextcloud 10s client timeouts, poisoned Arthur session (`422 no linked bank accounts`), and a missing Cosign key.

With `-verbose=false` the per-action latency script attributes `frank_publish_security_doc` (Nextcloud) to "Ops API & Wearables". Break latency out per action when diagnosing:
```bash
grep -h "action=" /tmp/oci_load_test/worker_*.log | awk '{print $0}' | sort | uniq -c | sort -rn | head -30
```

## 8. Runner Eviction Recovery

If a runner eviction occurs, you can perform the following recovery procedures:
1. **Empty-commit re-trigger**: Create an empty commit to re-trigger the workflows (`git commit --allow-empty -m "Trigger runner eviction recovery"` and push).
2. **Inspecting action_task.runner_id**: Inspect the database table or Forgejo UI to check `action_task.runner_id` if tasks are stuck in pending or orphaned states.
3. **Reading logs from /var/lib/gitea/actions_log/**: Check the logs in `/var/lib/gitea/actions_log/` inside the `forgejo` container to identify why the eviction or failure occurred.
