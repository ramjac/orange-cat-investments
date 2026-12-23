#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

failed=0

# 1. Verify every localhost:32000 image referenced under k8s/ (excluding negative test fixtures) has a matching docker build target in ci.yaml
IMAGES=$(grep -r --exclude-dir=fixtures "image: localhost:32000/" k8s/ | grep -o "localhost:32000/[^:]*" | sort | uniq)

echo "Verifying docker build targets for k8s deployment images..."
for img in $IMAGES; do
    if ! grep -q "docker build -t ${img}:" .forgejo/workflows/ci.yaml; then
        echo "ERROR: Missing docker build target in .forgejo/workflows/ci.yaml for $img"
        failed=1
    fi
done

# 2. Check every Go Dockerfile to ensure GO_VERSION matches go.mod major.minor
GOMOD_VERSION=$(grep -m1 "^go " go.mod | awk '{print $2}' | cut -d. -f1,2)

echo "Expected GO_VERSION: ${GOMOD_VERSION}"
for dockerfile in cmd/*/Dockerfile web/marketing/Dockerfile; do
  if [ -f "$dockerfile" ]; then
    DOCKERFILE_VERSION=$(grep -m1 "^ARG GO_VERSION" "$dockerfile" | cut -d= -f2 | tr -d '\r\n')
    if [ "$DOCKERFILE_VERSION" != "$GOMOD_VERSION" ]; then
      echo "Error: $dockerfile has ARG GO_VERSION=$DOCKERFILE_VERSION, expected $GOMOD_VERSION"
      failed=1
    fi
  fi
done

# 3. Extract go run ./simulation/cmd/simulator commands from ci.yaml and run them with -validate-flags
echo "Testing simulation commands in ci.yaml with -validate-flags..."
if grep -q "go run ./simulation/cmd/simulator" .forgejo/workflows/ci.yaml; then
  grep -o "go run ./simulation/cmd/simulator[^\|]*" .forgejo/workflows/ci.yaml | while read -r cmd; do
    cmd="${cmd//\\/}"

    EVAL_CMD="${cmd} -validate-flags"
    echo "Running: STAGING_URL=http://test $EVAL_CMD"

    if ! STAGING_URL=http://test eval "$EVAL_CMD"; then
      echo "Error: Command failed to validate flags: $EVAL_CMD"
      exit 1
    fi
  done
fi


# 4. Verify mock environment wiring (7.6)
echo "Verifying mock environment wiring..."
if grep -qrE "mock-(bank|broker|hardware)-service" k8s/oci-dev/; then
  echo "ERROR: k8s/oci-dev/ references unsuffixed mock services"
  failed=1
fi

if grep -qrE "mock-(bank|broker|hardware)-dev-service" k8s/oci-core/; then
  echo "ERROR: k8s/oci-core/ references -dev mock services"
  failed=1
fi

if grep -q "\.oci-core\." k8s/external-sim/mock-*-dev.yaml; then
  echo "ERROR: mock-*-dev.yaml references .oci-core. hosts"
  failed=1
fi

if grep -q "\.oci-dev\." k8s/external-sim/mock-bank.yaml k8s/external-sim/mock-broker.yaml k8s/external-sim/mock-hardware.yaml; then
  echo "ERROR: unsuffixed mock manifests reference .oci-dev. hosts"
  failed=1
fi

# 5. Verify scripts/verify-deployed-images.sh tag matching with a stub kubectl
echo "Testing scripts/verify-deployed-images.sh with a stub kubectl..."
STUB_DIR=$(mktemp -d)
cat > "$STUB_DIR/kubectl" <<'STUB'
#!/usr/bin/env bash
case "$*" in
  *"-o jsonpath={..image}"*) echo "${STUB_IMAGES:-}" ;;
  *) echo "" ;;
esac
STUB
chmod +x "$STUB_DIR/kubectl"

# Matching tag (plus an external image that must be ignored) must pass.
if ! STUB_IMAGES="registry.k8s.io/pause:3.9 localhost:32000/app-one:sha-abc123" PATH="$STUB_DIR:$PATH" ./scripts/verify-deployed-images.sh test-ns sha-abc123 app-one >/dev/null 2>&1; then
  echo "ERROR: verify-deployed-images.sh rejected a matching :sha-abc123 tag"
  failed=1
fi

# A :latest image must fail.
if STUB_IMAGES="localhost:32000/app-one:latest" PATH="$STUB_DIR:$PATH" ./scripts/verify-deployed-images.sh test-ns sha-abc123 app-one >/dev/null 2>&1; then
  echo "ERROR: verify-deployed-images.sh accepted a :latest image"
  failed=1
fi

# A different SHA must fail.
if STUB_IMAGES="localhost:32000/app-one:sha-000000" PATH="$STUB_DIR:$PATH" ./scripts/verify-deployed-images.sh test-ns sha-abc123 app-one >/dev/null 2>&1; then
  echo "ERROR: verify-deployed-images.sh accepted a different SHA tag"
  failed=1
fi

rm -rf "$STUB_DIR"

# 6. Verify Prometheus stateful store alert rules (7.14)
echo "Verifying Prometheus stateful store alert rules in k8s/monitoring/prometheus.yaml..."
if ! python3 - <<'PY'
import sys
import yaml

with open("k8s/monitoring/prometheus.yaml", "r", encoding="utf-8") as f:
    docs = list(yaml.safe_load_all(f))

cm = next((d for d in docs if isinstance(d, dict) and d.get("kind") == "ConfigMap"), None)
if not cm:
    print("ERROR: ConfigMap not found in k8s/monitoring/prometheus.yaml")
    sys.exit(1)

alert_rules_raw = cm.get("data", {}).get("alert_rules.yml")
if not alert_rules_raw:
    print("ERROR: data.alert_rules.yml not found in prometheus ConfigMap")
    sys.exit(1)

rules_doc = yaml.safe_load(alert_rules_raw)
groups = {g["name"]: g.get("rules", []) for g in rules_doc.get("groups", [])}

expected = {
    "valkey_alerts": {"ValkeyMemorySaturation", "ValkeyKeyEvictions"},
    "postgresql_alerts": {
        "PostgresConnectionSaturation",
        "PostgresDeadTupleBloat",
        "PostgresXIDWraparoundRisk",
        "PostgresLowCacheHitRatio",
        "PostgresWALArchiveFailing",
    },
    "meilisearch_alerts": {"MeilisearchDown", "MeilisearchDiskUsageHigh"},
}

errors = []
for group_name, rules in groups.items():
    for rule in rules:
        labels = rule.get("labels", {})
        if not labels.get("severity") or not labels.get("tier"):
            errors.append(f"Rule {rule.get('alert')} in {group_name} missing severity or tier label")

for group_name, expected_alerts in expected.items():
    if group_name not in groups:
        errors.append(f"Missing alert group: {group_name}")
        continue
    found = {r.get("alert") for r in groups[group_name]}
    missing = expected_alerts - found
    if missing:
        errors.append(f"Group {group_name} missing alerts: {sorted(missing)}")

if errors:
    for err in errors:
        print(f"ERROR: {err}")
    sys.exit(1)

print("All stateful store alert rules verified.")
PY
then
  failed=1
fi

# 7. Enforce Grafana Beyla removal (7.15)
echo "Checking that Grafana Beyla is absent from k8s/, cmd/, internal/, pkg/, scripts/, docs/..."
beyla_hits="$(grep -rni "beyla" k8s/ cmd/ internal/ pkg/ scripts/ docs/ 2>/dev/null | grep -v "^scripts/verify-ci-contracts.sh:" || true)"
if [ -n "$beyla_hits" ]; then
  echo "ERROR: Found prohibited 'beyla' references:"
  echo "$beyla_hits"
  failed=1
fi

# 8. Enforce every telemetry Record* helper has at least one non-test caller (7.15)
echo "Checking that every Record* helper in pkg/telemetry/metrics.go has a non-test caller..."
while IFS= read -r fn; do
  caller_hits="$(grep -rn "telemetry\.$fn(" cmd/ internal/ pkg/ --exclude='*_test.go' || true)"
  if [ -z "$caller_hits" ]; then
    echo "ERROR: Telemetry helper $fn has no non-test caller"
    failed=1
  fi
done < <(grep -oE '^func (Record[A-Za-z0-9_]+)' pkg/telemetry/metrics.go | awk '{print $2}')

# 9. Verify ENABLE_FAULT_INJECTION is restricted to -dev mock manifests (7.17)
echo "Verifying ENABLE_FAULT_INJECTION is restricted to -dev mock manifests..."
if grep -q "ENABLE_FAULT_INJECTION" k8s/external-sim/mock-bank.yaml k8s/external-sim/mock-broker.yaml k8s/external-sim/mock-hardware.yaml; then
  echo "ERROR: ENABLE_FAULT_INJECTION must never appear in unsuffixed mock manifests"
  failed=1
fi
if grep -rq "ENABLE_FAULT_INJECTION" k8s/oci-core/; then
  echo "ERROR: ENABLE_FAULT_INJECTION must never appear in k8s/oci-core/"
  failed=1
fi
if ! grep -q "ENABLE_FAULT_INJECTION" k8s/external-sim/mock-bank-dev.yaml || ! grep -q "ENABLE_FAULT_INJECTION" k8s/external-sim/mock-broker-dev.yaml; then
  echo "ERROR: mock-bank-dev.yaml and mock-broker-dev.yaml must configure ENABLE_FAULT_INJECTION"
  failed=1
fi

# 10. Verify Prometheus resource sizing and TSDB retention flags (7.21)
echo "Verifying Prometheus resource sizing and TSDB retention in k8s/monitoring/prometheus.yaml..."
if ! python3 - <<'PY'
import sys
import yaml

with open("k8s/monitoring/prometheus.yaml", "r", encoding="utf-8") as f:
    docs = list(yaml.safe_load_all(f))

dep = next(
    (d for d in docs if isinstance(d, dict) and d.get("kind") == "Deployment" and d.get("metadata", {}).get("name") == "prometheus"),
    None,
)
if not dep:
    print("ERROR: prometheus Deployment not found in k8s/monitoring/prometheus.yaml")
    sys.exit(1)

containers = dep.get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])
prom = next((c for c in containers if c.get("name") == "prometheus"), None)
if not prom:
    print("ERROR: prometheus container not found")
    sys.exit(1)

args = prom.get("args", [])
if not any(a.startswith("--storage.tsdb.retention.time=") for a in args):
    print("ERROR: missing --storage.tsdb.retention.time flag on prometheus")
    sys.exit(1)
if not any(a.startswith("--storage.tsdb.retention.size=") for a in args):
    print("ERROR: missing --storage.tsdb.retention.size flag on prometheus")
    sys.exit(1)

res = prom.get("resources", {})
req_mem = res.get("requests", {}).get("memory")
lim_mem = res.get("limits", {}).get("memory")
if req_mem != "512Mi" or lim_mem != "2Gi":
    print(f"ERROR: expected prometheus memory requests=512Mi limits=2Gi, got requests={req_mem} limits={lim_mem}")
    sys.exit(1)

print("Prometheus resource sizing and TSDB retention verified.")
PY
then
  failed=1
fi

# 11. Verify BFF rate-limiting policy isolation (7.22)
echo "Verifying BFF rate-limit configuration contracts..."
if grep -rqE "RATE_LIMIT_ENABLED|RATE_LIMIT_MULTIPLIER" k8s/oci-core/; then
  echo "ERROR: k8s/oci-core/ must never override or disable strict BFF rate limiting"
  failed=1
fi
if ! grep -qE "RATE_LIMIT_ENABLED|RATE_LIMIT_MULTIPLIER" k8s/oci-dev/oci-customer-bff.yaml; then
  echo "ERROR: k8s/oci-dev/oci-customer-bff.yaml must configure staging rate-limit policy"
  failed=1
fi
if grep -q "ratelimit:\*" scripts/run-load-test.sh; then
  echo "ERROR: scripts/run-load-test.sh must not contain kubectl exec ratelimit:* pruning workaround"
  failed=1
fi

# 12. Verify Nextcloud COTS secretKeyRef credentials on internal-bll (7.23)
echo "Verifying Nextcloud credentials wiring in internal-bll manifests..."
for bll_manifest in k8s/oci-core/bll-services.yaml k8s/oci-dev/bll-services.yaml; do
  if ! grep -q "NEXTCLOUD_ADMIN_USER" "$bll_manifest" || ! grep -q "NEXTCLOUD_ADMIN_PASS" "$bll_manifest"; then
    echo "ERROR: $bll_manifest missing NEXTCLOUD_ADMIN_USER or NEXTCLOUD_ADMIN_PASS on internal-bll"
    failed=1
  fi
done

# 13. Verify oci-dev database retention script & CronJob (7.24)
echo "Verifying oci-dev database retention script and CronJob..."
if ! ./scripts/prune-dev-db.sh --dry-run >/dev/null; then
  echo "ERROR: scripts/prune-dev-db.sh --dry-run failed"
  failed=1
fi
if ./scripts/prune-dev-db.sh --namespace oci-core --dry-run >/dev/null 2>&1; then
  echo "ERROR: scripts/prune-dev-db.sh failed to block --namespace oci-core"
  failed=1
fi
if [ ! -f k8s/oci-dev/dev-db-retention-cronjob.yaml ] || ! grep -q "namespace: oci-dev" k8s/oci-dev/dev-db-retention-cronjob.yaml; then
  echo "ERROR: k8s/oci-dev/dev-db-retention-cronjob.yaml missing or not targeting namespace oci-dev"
  failed=1
fi

# 14. Verify Promtail Kubernetes pod log scraping and CRI parsing (7.25)
echo "Verifying Promtail Kubernetes pod log scraping in k8s/logging/promtail.yaml..."
for pat in "kind: ServiceAccount" "kind: ClusterRole" "/var/log/pods" "kubernetes_sd_configs" "cri:" "target_label: namespace" "target_label: pod" "target_label: container" "target_label: app"; do
  if ! grep -q "$pat" k8s/logging/promtail.yaml; then
    echo "ERROR: k8s/logging/promtail.yaml missing required pod-logging setting: $pat"
    failed=1
  fi
done

# 15. Verify Prometheus availability/error/upstream alerts and oci-dev RabbitMQ/ZITADEL scraping (7.26)
echo "Verifying Phase 7.26 Prometheus alert rules and oci-dev RabbitMQ metrics..."
if ! grep -q "15692" k8s/oci-dev/rabbitmq.yaml || ! grep -q "rabbitmq_prometheus" k8s/oci-dev/rabbitmq.yaml; then
  echo "ERROR: k8s/oci-dev/rabbitmq.yaml must enable rabbitmq_prometheus plugin and expose port 15692"
  failed=1
fi
for pat in "rabbitmq-service.oci-dev.svc.cluster.local:15692" "zitadel-service.oci-dev.svc.cluster.local:8080" "DeploymentZeroAvailableReplicas" "StatefulSetReplicasUnavailable" "ScrapeTargetDown" "HighHTTP5xxErrorRate" "UpstreamBankOrBrokerErrorSpike" "UpstreamBankOrBrokerTimeoutSpike"; do
  if ! grep -q "$pat" k8s/monitoring/prometheus.yaml; then
    echo "ERROR: k8s/monitoring/prometheus.yaml missing required Phase 7.26 config/alert: $pat"
    failed=1
  fi
done

# 16. Verify Gatus baseline probes use in-cluster URLs and TCP checks for mTLS gRPC & Frappe (7.27)
echo "Verifying Gatus probes in k8s/monitoring/gatus.yaml..."
if grep -qE "url: \"https://[a-z.]*oci\.local" k8s/monitoring/gatus.yaml; then
  echo "ERROR: k8s/monitoring/gatus.yaml must not probe external https://*.oci.local hostnames"
  failed=1
fi
for pat in "tcp://customer-bll-service.oci-core.svc.cluster.local:8085" "tcp://internal-bll-service.oci-core.svc.cluster.local:8086" "tcp://workforce-api-service.oci-core.svc.cluster.local:50051" "tcp://facilities-api-service.oci-core.svc.cluster.local:50052" "tcp://core-invest-api-service.oci-core.svc.cluster.local:50053" "tcp://ops-api-service.oci-core.svc.cluster.local:50054" "tcp://erpnext-service.oci-internal.svc.cluster.local:8000" "tcp://frappe-hr-service.oci-internal.svc.cluster.local:8000"; do
  if ! grep -q "$pat" k8s/monitoring/gatus.yaml; then
    echo "ERROR: k8s/monitoring/gatus.yaml missing required TCP probe: $pat"
    failed=1
  fi
done

# 17. Enforce ephemeral SPIFFE CSI SVIDs across custom mTLS microservices (7.20b)
echo "Verifying ephemeral SPIFFE CSI SVID mounts across custom workloads..."
spiffe_tls_manifests=(
  k8s/oci-core/domain-apis.yaml
  k8s/oci-core/bll-services.yaml
  k8s/oci-core/oci-customer-bff.yaml
  k8s/oci-core/oci-employee-bff.yaml
  k8s/oci-core/oci-pebble-proxy.yaml
  k8s/oci-core/oci-worker.yaml
  k8s/oci-core/batch-jobs.yaml
  k8s/oci-dev/domain-apis.yaml
  k8s/oci-dev/bll-services.yaml
  k8s/oci-dev/oci-customer-bff.yaml
  k8s/oci-dev/oci-employee-bff.yaml
  k8s/oci-dev/oci-pebble-proxy.yaml
  k8s/oci-dev/oci-worker.yaml
  k8s/oci-dev/batch-jobs.yaml
  k8s/external-sim/mock-hardware.yaml
  k8s/external-sim/mock-hardware-dev.yaml
)
for manifest in "${spiffe_tls_manifests[@]}"; do
  if ! grep -q "driver: spiffe.csi.cert-manager.io" "$manifest"; then
    echo "ERROR: $manifest must mount ephemeral SPIFFE SVIDs via driver: spiffe.csi.cert-manager.io"
    failed=1
  fi
  if ! grep -q "spiffe.csi.cert-manager.io/fs-group" "$manifest"; then
    echo "ERROR: $manifest must set spiffe.csi.cert-manager.io/fs-group on SPIFFE CSI volumes"
    failed=1
  fi
  if grep -qE "secretName: .*-tls-certs" "$manifest"; then
    echo "ERROR: $manifest still references static TLS secret (*-tls-certs)"
    failed=1
  fi
  if grep -q "^kind: Certificate$" "$manifest"; then
    echo "ERROR: $manifest must not define standalone kind: Certificate resources"
    failed=1
  fi
done

# 18. Enforce ExternalSecret usage and block raw static kind: Secret manifests (7.20d)
echo "Verifying elimination of static kind: Secret manifests in k8s/oci-core, oci-dev, oci-internal..."
if grep -rnE "^kind: Secret$" k8s/oci-core/*.yaml k8s/oci-dev/*.yaml k8s/oci-internal/*.yaml 2>/dev/null; then
  echo "ERROR: Static kind: Secret manifests are prohibited in k8s/oci-core/, k8s/oci-dev/, and k8s/oci-internal/"
  failed=1
fi
for es_manifest in k8s/oci-core/oci-secrets.yaml k8s/oci-dev/oci-secrets.yaml k8s/oci-internal/internal-secrets.yaml; do
  if ! grep -q "^kind: ExternalSecret$" "$es_manifest"; then
    echo "ERROR: $es_manifest must define ExternalSecret resources"
    failed=1
  fi
done

# 19. Verify Architectural Invariant SAST, govulncheck, gosec & gitleaks gates (7.30)
echo "Verifying Phase 8 (7.30) SAST, linter, vulnerability, and secret gates..."
for cfg_file in .semgrep.yml .golangci.yml .gitleaks.toml; do
  if [ ! -f "$cfg_file" ]; then
    echo "ERROR: missing required Phase 8 config file: $cfg_file"
    failed=1
  fi
done
for ci_cmd in "semgrep --config .semgrep.yml --error" "govulncheck ./..." "golangci-lint run" "gitleaks detect"; do
  if ! grep -q "$ci_cmd" .forgejo/workflows/ci.yaml; then
    echo "ERROR: .forgejo/workflows/ci.yaml missing required Phase 8 scanner command: $ci_cmd"
    failed=1
  fi
done
if command -v semgrep &>/dev/null; then
  if ! semgrep --config .semgrep.yml --error; then
    echo "ERROR: semgrep --config .semgrep.yml --error reported violations"
    failed=1
  fi
fi
if command -v govulncheck &>/dev/null; then
  if ! govulncheck ./...; then
    echo "ERROR: govulncheck ./... reported vulnerabilities"
    failed=1
  fi
fi
if command -v golangci-lint &>/dev/null; then
  if ! golangci-lint run; then
    echo "ERROR: golangci-lint run failed"
    failed=1
  fi
fi
if command -v gitleaks &>/dev/null; then
  gitleaks_tmp="$(mktemp -d)"
  git ls-files -z | xargs -0 tar -cf - | tar -xf - -C "$gitleaks_tmp"
  if ! gitleaks detect --no-git --source "$gitleaks_tmp" --config .gitleaks.toml; then
    echo "ERROR: gitleaks detect reported secrets"
    failed=1
  fi
  rm -rf "$gitleaks_tmp"
fi
if ! python3 - <<'PY'
import fnmatch, os, re, sys, yaml

cfg = yaml.safe_load(open(".semgrep.yml", "r", encoding="utf-8"))
rules = cfg.get("rules", [])
expected_ids = {
    "oci-bff-no-direct-db-or-domain-import",
    "oci-workforce-api-no-cross-domain-import",
    "oci-facilities-api-no-cross-domain-import",
    "oci-core-invest-api-no-cross-domain-import",
    "oci-ops-api-no-cross-domain-import",
    "oci-no-vendor-identifiers-outside-drivers",
    "oci-no-hardcoded-persona-ids",
}
found_ids = {r.get("id") for r in rules}
if not expected_ids.issubset(found_ids):
    print(f"ERROR: .semgrep.yml missing rules: {sorted(expected_ids - found_ids)}")
    sys.exit(1)

gcfg = yaml.safe_load(open(".golangci.yml", "r", encoding="utf-8"))
if "gosec" not in gcfg.get("linters", {}).get("enable", []):
    print("ERROR: .golangci.yml must enable gosec")
    sys.exit(1)

def match_globs(path, globs):
    for g in globs:
        if g == "**/*_test.go" and path.endswith("_test.go"):
            return True
        if g == "**/mock*.go" and os.path.basename(path).startswith("mock"):
            return True
        if g.endswith("/**") and path.startswith(g[:-2]):
            return True
        if fnmatch.fnmatch(path, g):
            return True
    return False

def eval_rule(spec, text):
    if "pattern-regex" in spec:
        return [m.group(0) for m in re.finditer(spec["pattern-regex"], text, re.MULTILINE)]
    if "pattern-either" in spec:
        res = []
        for sub in spec["pattern-either"]:
            res.extend(eval_rule(sub, text))
        return res
    if "patterns" in spec:
        pos = []
        negs = []
        for sub in spec["patterns"]:
            if "pattern-not-regex" in sub:
                negs.append(sub["pattern-not-regex"])
            elif "pattern-regex" in sub:
                for m in re.finditer(sub["pattern-regex"], text, re.MULTILINE):
                    pos.append(m.group(0))
            elif "pattern-either" in sub:
                for sub2 in sub["pattern-either"]:
                    for m in re.finditer(sub2["pattern-regex"], text, re.MULTILINE):
                        pos.append(m.group(0))
        return [m for m in pos if not any(re.search(n, m) for n in negs)]
    return []

# 1) Verify zero hits on the live monorepo
go_files = []
for root in ["cmd", "internal", "pkg"]:
    for dp, _, fns in os.walk(root):
        for fn in fns:
            if fn.endswith(".go"):
                go_files.append(os.path.join(dp, fn))

for rule in rules:
    inc = rule.get("paths", {}).get("include", [])
    exc = rule.get("paths", {}).get("exclude", [])
    for p in go_files:
        if inc and not match_globs(p, inc):
            continue
        if exc and match_globs(p, exc):
            continue
        txt = open(p, "r", encoding="utf-8").read()
        hits = eval_rule(rule, txt)
        if hits:
            print(f"ERROR: .semgrep.yml rule {rule['id']} triggered on {p}: {hits}")
            sys.exit(1)

# 2) Verify negative fixtures trigger every architectural invariant rule
neg_fixtures = [
    ("oci-bff-no-direct-db-or-domain-import", "internal/app/customerbff/bad.go", 'import "github.com/jackc/pgx/v5/pgxpool"'),
    ("oci-bff-no-direct-db-or-domain-import", "cmd/employee-bff/bad.go", 'c := workforcev1.NewWorkforceServiceClient(conn)'),
    ("oci-workforce-api-no-cross-domain-import", "cmd/workforce-api/bad.go", 'import "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"'),
    ("oci-no-vendor-identifiers-outside-drivers", "internal/handler/bad.go", 'var alpacaClient = "bad"'),
    ("oci-no-hardcoded-persona-ids", "internal/app/customerbll/bad.go", 'const id = "emp-feline-garfield"'),
]
rule_map = {r["id"]: r for r in rules}
for rid, vpath, snippet in neg_fixtures:
    r = rule_map[rid]
    inc = r.get("paths", {}).get("include", [])
    exc = r.get("paths", {}).get("exclude", [])
    assert match_globs(vpath, inc) and not match_globs(vpath, exc), f"Fixture path {vpath} not matched by {rid}"
    if not eval_rule(r, snippet):
        print(f"ERROR: Negative fixture failed to trigger {rid} for snippet: {snippet}")
        sys.exit(1)

print("All .semgrep.yml rules and negative fixture checks verified.")
PY
then
  failed=1
fi

# 20. Verify Distroless Go base images & Restricted Pod Security Standards (7.31)
echo "Verifying Phase 8 (7.31) Distroless Dockerfiles and K8s securityContext..."
for df in cmd/*/Dockerfile web/marketing/Dockerfile; do
  if [ -f "$df" ]; then
    if ! grep -q "^FROM gcr.io/distroless/static-debian12:nonroot" "$df"; then
      echo "ERROR: $df must use FROM gcr.io/distroless/static-debian12:nonroot in runtime stage"
      failed=1
    fi
    if ! grep -q "^USER nonroot:nonroot" "$df"; then
      echo "ERROR: $df must set USER nonroot:nonroot"
      failed=1
    fi
    if [ "$(grep -c "^FROM " "$df")" -gt 1 ] && grep -A 50 "^FROM gcr.io/distroless" "$df" | grep -q "alpine"; then
      echo "ERROR: $df runtime stage must not reference alpine"
      failed=1
    fi
  fi
done
if ! grep -q "containerPort: 8080" k8s/oci-core/marketing.yaml || ! grep -q "containerPort: 8080" k8s/oci-dev/marketing.yaml; then
  echo "ERROR: oci-marketing manifests must bind unprivileged containerPort 8080 for distroless nonroot execution"
  failed=1
fi
if ! python3 - <<'PY'
import glob, sys, yaml

go_manifests = [
    "k8s/oci-core/domain-apis.yaml",
    "k8s/oci-core/bll-services.yaml",
    "k8s/oci-core/oci-customer-bff.yaml",
    "k8s/oci-core/oci-employee-bff.yaml",
    "k8s/oci-core/oci-pebble-proxy.yaml",
    "k8s/oci-core/oci-worker.yaml",
    "k8s/oci-core/batch-jobs.yaml",
    "k8s/oci-core/db-migrate-job.yaml",
    "k8s/oci-core/marketing.yaml",
    "k8s/oci-dev/domain-apis.yaml",
    "k8s/oci-dev/bll-services.yaml",
    "k8s/oci-dev/oci-customer-bff.yaml",
    "k8s/oci-dev/oci-employee-bff.yaml",
    "k8s/oci-dev/oci-pebble-proxy.yaml",
    "k8s/oci-dev/oci-worker.yaml",
    "k8s/oci-dev/batch-jobs.yaml",
    "k8s/oci-dev/db-migrate-job.yaml",
    "k8s/oci-dev/marketing.yaml",
    "k8s/external-sim/mock-bank.yaml",
    "k8s/external-sim/mock-bank-dev.yaml",
    "k8s/external-sim/mock-broker.yaml",
    "k8s/external-sim/mock-broker-dev.yaml",
    "k8s/external-sim/mock-hardware.yaml",
    "k8s/external-sim/mock-hardware-dev.yaml",
]
errors = []
for path in go_manifests:
    with open(path, "r", encoding="utf-8") as f:
        for doc in yaml.safe_load_all(f):
            if not isinstance(doc, dict):
                continue
            kind = doc.get("kind")
            if kind in ("Deployment", "Job"):
                containers = doc.get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])
            elif kind == "CronJob":
                containers = doc.get("spec", {}).get("jobTemplate", {}).get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])
            else:
                continue
            for c in containers:
                sc = c.get("securityContext", {})
                if sc.get("runAsNonRoot") is not True or sc.get("runAsUser") != 65532 or sc.get("readOnlyRootFilesystem") is not True or sc.get("allowPrivilegeEscalation") is not False or "ALL" not in sc.get("capabilities", {}).get("drop", []):
                    errors.append(f"{path} ({doc.get('metadata', {}).get('name')}/{c.get('name')}) missing restricted securityContext")
if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("All Go Dockerfiles and Kubernetes securityContexts verified.")
PY
then
  failed=1
fi

# 21. Verify Forgejo Package Registry configuration and firmware publisher (7.32)
echo "Verifying Phase 8 (7.32) Forgejo Package Registry..."
if ! grep -q "FORGEJO__packages__ENABLED" k8s/oci-internal/forgejo.yaml; then
  echo "ERROR: k8s/oci-internal/forgejo.yaml must enable FORGEJO__packages__ENABLED"
  failed=1
fi
if [ ! -x scripts/publish-firmware-package.sh ] || ! bash -n scripts/publish-firmware-package.sh; then
  echo "ERROR: scripts/publish-firmware-package.sh must exist, be executable, and pass bash syntax validation"
  failed=1
fi

# 22. Verify Harbor Enterprise Container Registry & Trivy gate (7.33)
echo "Verifying Phase 8 (7.33) Harbor Registry & Trivy scan gate..."
if [ -f k8s/registry/registry.yaml ] || [ -f k8s/registry/registry-gc-cronjob.yaml ]; then
  echo "ERROR: Deprecated barebones registry:2 manifests must be removed in favor of k8s/registry/harbor.yaml"
  failed=1
fi
if [ ! -f k8s/registry/harbor.yaml ]; then
  echo "ERROR: Missing k8s/registry/harbor.yaml"
  failed=1
fi
for pat in "harbor-core" "harbor-portal" "harbor-registry" "harbor-jobservice" "harbor-trivy" "nodePort: 32000" "registry.oci.local" "oidc_auth" "proxy-dockerhub" "proxy-ghcr" "proxy-gcr"; do
  if ! grep -q "$pat" k8s/registry/harbor.yaml; then
    echo "ERROR: k8s/registry/harbor.yaml missing required Harbor component/config: $pat"
    failed=1
  fi
done
if ! grep -q "trivy image --exit-code 1 --severity CRITICAL,HIGH" .forgejo/workflows/ci.yaml; then
  echo "ERROR: .forgejo/workflows/ci.yaml missing Trivy CRITICAL,HIGH vulnerability scan gate"
  failed=1
fi

# 23. Verify CycloneDX SBOM, Cosign signing & 3-copy SQL sync (7.34)
echo "Verifying Phase 8 (7.34) CycloneDX SBOMs, Cosign signing, and SQL 3-copy sync..."
for sql_file in scripts/init.sql k8s/oci-core/postgres-core-configmap.yaml k8s/oci-dev/postgres-dev-configmap.yaml scripts/migrations/002-firmware-cosign-signature.sql; do
  if ! grep -q "cosign_signature" "$sql_file"; then
    echo "ERROR: $sql_file missing cosign_signature column on facilities.firmware_releases"
    failed=1
  fi
done
for cm in k8s/oci-core/cosign-pub-configmap.yaml k8s/oci-dev/cosign-pub-configmap.yaml k8s/external-sim/cosign-pub-configmap.yaml k8s/external-sim/cosign-pub-dev-configmap.yaml; do
  if [ ! -f "$cm" ] || ! grep -q "BEGIN PUBLIC KEY" "$cm"; then
    echo "ERROR: $cm missing valid oci-cosign-pub ConfigMap"
    failed=1
  fi
done
# mock-hardware-dev must trust the dedicated dev ConfigMap so --sync-dev never
# replaces the non-dev mock-hardware trust anchor shared via oci-cosign-pub.
if ! grep -q "name: oci-cosign-pub-dev" k8s/external-sim/mock-hardware-dev.yaml; then
  echo "ERROR: k8s/external-sim/mock-hardware-dev.yaml must mount oci-cosign-pub-dev"
  failed=1
fi
if grep -q "oci-cosign-pub-dev" k8s/external-sim/mock-hardware.yaml; then
  echo "ERROR: non-dev mock-hardware must keep the shared oci-cosign-pub, not oci-cosign-pub-dev"
  failed=1
fi
for ci_pat in "syft" "cyclonedx" "cosign sign" "cosign attest" "k8s/external-sim/cosign-pub-dev-configmap.yaml"; do
  if ! grep -q "$ci_pat" .forgejo/workflows/ci.yaml; then
    echo "ERROR: .forgejo/workflows/ci.yaml missing SBOM/signing/cosign-dev command: $ci_pat"
    failed=1
  fi
done

# 24. Verify Kyverno Admission Control Policies & Negative Fixtures (7.35)
echo "Verifying Phase 8 (7.35) Kyverno Admission Policies..."
for pol in "verify-oci-image-signatures" "disallow-latest-tag" "enforce-restricted-pss" "forbid-tls-subpath-mounts"; do
  if ! grep -q "name: ${pol}" k8s/security/kyverno-policies.yaml; then
    echo "ERROR: k8s/security/kyverno-policies.yaml missing ClusterPolicy: ${pol}"
    failed=1
  fi
done
if command -v kyverno &>/dev/null; then
  if ! kyverno apply k8s/security/kyverno-policies.yaml --resource k8s/oci-core/ >/dev/null 2>&1; then
    echo "ERROR: kyverno apply failed on k8s/oci-core/"
    failed=1
  fi
  if kyverno apply k8s/security/kyverno-policies.yaml --resource k8s/security/fixtures/invalid-manifests.yaml >/dev/null 2>&1; then
    echo "ERROR: kyverno apply failed to reject k8s/security/fixtures/invalid-manifests.yaml"
    failed=1
  fi
fi
if ! python3 - <<'PY'
import glob, re, sys, yaml

policies = list(yaml.safe_load_all(open("k8s/security/kyverno-policies.yaml", "r", encoding="utf-8")))
pol_names = {p.get("metadata", {}).get("name"): p for p in policies if isinstance(p, dict)}
for req in ("verify-oci-image-signatures", "disallow-latest-tag", "enforce-restricted-pss", "forbid-tls-subpath-mounts"):
    if req not in pol_names or pol_names[req].get("spec", {}).get("validationFailureAction") != "Enforce":
        print(f"ERROR: Policy {req} missing or validationFailureAction != Enforce")
        sys.exit(1)

pss_excluded = set(
    pol_names["enforce-restricted-pss"]["spec"]["rules"][0]["exclude"]["any"][0]["resources"]["selector"]["matchExpressions"][0]["values"]
)

def evaluate_pod_policies(ns, labels, spec):
    violations = []
    containers = spec.get("containers", [])
    app_label = labels.get("app", "")
    # 1. disallow-latest-tag (oci-core)
    if ns == "oci-core":
        for c in containers:
            img = c.get("image", "")
            if img.endswith(":latest") or img.endswith(":dev-latest"):
                violations.append(("disallow-latest-tag", img))
            if img.startswith("localhost:32000/") and "unsigned" in img:
                violations.append(("verify-oci-image-signatures", img))
    # 2. enforce-restricted-pss (oci-core, oci-dev excluding COTS/stateful allowlist)
    if ns in ("oci-core", "oci-dev") and app_label not in pss_excluded:
        for c in containers:
            sc = c.get("securityContext", {})
            if sc.get("runAsNonRoot") is not True or sc.get("readOnlyRootFilesystem") is not True or sc.get("allowPrivilegeEscalation") is not False or "ALL" not in sc.get("capabilities", {}).get("drop", []):
                violations.append(("enforce-restricted-pss", c.get("name")))
    # 3. forbid-tls-subpath-mounts (oci-core, oci-dev)
    if ns in ("oci-core", "oci-dev"):
        for c in containers:
            for vm in c.get("volumeMounts", []):
                if vm.get("subPath") and (re.search(r"(tls|cert|ca)", vm.get("mountPath", ""), re.I) or re.search(r"(tls|cert|ca)", vm.get("name", ""), re.I)):
                    violations.append(("forbid-tls-subpath-mounts", vm.get("mountPath")))
    return violations

# Verify 100% of k8s/oci-core/ and k8s/oci-dev/ pass
for path in sorted(glob.glob("k8s/oci-core/*.yaml") + glob.glob("k8s/oci-dev/*.yaml")):
    for doc in yaml.safe_load_all(open(path, "r", encoding="utf-8")):
        if not isinstance(doc, dict):
            continue
        kind = doc.get("kind")
        ns = doc.get("metadata", {}).get("namespace", "")
        if kind == "Deployment":
            tpl = doc["spec"]["template"]
        elif kind == "StatefulSet":
            tpl = doc["spec"]["template"]
        elif kind == "CronJob":
            tpl = doc["spec"]["jobTemplate"]["spec"]["template"]
        else:
            continue
        v = evaluate_pod_policies(ns, tpl.get("metadata", {}).get("labels", {}), tpl.get("spec", {}))
        if v:
            print(f"ERROR: Valid manifest {path} ({doc.get('metadata', {}).get('name')}) failed Kyverno policy check: {v}")
            sys.exit(1)

# Verify all 4 negative fixtures are rejected by their expected policy
fixtures = [d for d in yaml.safe_load_all(open("k8s/security/fixtures/invalid-manifests.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
seen_policies = set()
for pod in fixtures:
    ns = pod["metadata"]["namespace"]
    v = evaluate_pod_policies(ns, pod["metadata"].get("labels", {}), pod["spec"])
    if not v:
        print(f"ERROR: Negative fixture {pod['metadata']['name']} unexpectedly passed policies!")
        sys.exit(1)
    for pol_id, _ in v:
        seen_policies.add(pol_id)

expected_neg = {"disallow-latest-tag", "forbid-tls-subpath-mounts", "verify-oci-image-signatures", "enforce-restricted-pss"}
if not expected_neg.issubset(seen_policies):
    print(f"ERROR: Negative fixtures did not trigger all policies: missing {sorted(expected_neg - seen_policies)}")
    sys.exit(1)

print("All Kyverno policies and negative fixture evaluations verified.")
PY
then
  failed=1
fi

# 25. Verify Zero-Trust Default-Deny NetworkPolicy Microsegmentation Matrix (7.36)
echo "Verifying Phase 9 (7.36) Zero-Trust NetworkPolicy microsegmentation..."
if ! python3 - <<'PY'
import sys, yaml

manifests = {
    "oci-core": "k8s/oci-core/network-policies.yaml",
    "oci-dev": "k8s/oci-dev/network-policies.yaml",
    "oci-internal": "k8s/oci-internal/network-policies.yaml",
    "external-sim": "k8s/external-sim/network-policies.yaml",
    "monitoring": "k8s/monitoring/network-policies.yaml",
}

def extract_ports(rule_list):
    ports = []
    for r in rule_list or []:
        for p in r.get("ports", []) or []:
            if "port" in p:
                ports.append(int(p["port"]))
    return ports

errors = []
for ns, path in manifests.items():
    docs = [d for d in yaml.safe_load_all(open(path, "r", encoding="utf-8")) if isinstance(d, dict) and d.get("kind") == "NetworkPolicy"]
    default_deny = next((d for d in docs if d.get("metadata", {}).get("name") == "default-deny-all"), None)
    if not default_deny:
        errors.append(f"{path} missing default-deny-all NetworkPolicy")
    else:
        ptypes = set(default_deny.get("spec", {}).get("policyTypes", []))
        sel = default_deny.get("spec", {}).get("podSelector", None)
        if ptypes != {"Ingress", "Egress"} or sel != {}:
            errors.append(f"{path} default-deny-all must select empty podSelector {{}} with policyTypes [Ingress, Egress]")

    for d in docs:
        name = d.get("metadata", {}).get("name", "")
        spec = d.get("spec", {})
        sel_labels = spec.get("podSelector", {}).get("matchLabels", {})
        egress_rules = spec.get("egress", []) or []
        egress_ports = extract_ports(egress_rules)

        # BFFs must NEVER have egress to Postgres :5432 or Domain APIs :50051-50054
        if sel_labels.get("tier") == "bff":
            if "Egress" not in spec.get("policyTypes", []):
                errors.append(f"{path}/{name} BFF policy must restrict Egress")
            forbidden = [p for p in egress_ports if p == 5432 or 50051 <= p <= 50054]
            if forbidden:
                errors.append(f"{path}/{name} BFF policy allows forbidden egress ports: {forbidden}")
            for rule in egress_rules:
                for peer in rule.get("to", []) or []:
                    pl = peer.get("podSelector", {}).get("matchLabels", {})
                    if pl.get("tier") == "domain-api" or str(pl.get("app", "")).startswith("postgres-"):
                        errors.append(f"{path}/{name} BFF policy has forbidden egress peer: {pl}")

        # Domain APIs must ONLY egress to Postgres :5432 (zero east-west domain-api egress)
        if sel_labels.get("tier") == "domain-api":
            if "Egress" not in spec.get("policyTypes", []):
                errors.append(f"{path}/{name} Domain API policy must restrict Egress")
            for p in egress_ports:
                if p != 5432:
                    errors.append(f"{path}/{name} Domain API allows non-5432 egress port: {p}")
            for rule in egress_rules:
                for peer in rule.get("to", []) or []:
                    pl = peer.get("podSelector", {}).get("matchLabels", {})
                    if pl.get("tier") == "domain-api":
                        errors.append(f"{path}/{name} Domain API allows east-west domain-api egress")

        # external-sim mocks must NEVER egress to any PostgreSQL database (:5432)
        if ns == "external-sim":
            if 5432 in egress_ports:
                errors.append(f"{path}/{name} external-sim allows forbidden :5432 egress")
            for rule in egress_rules:
                for peer in rule.get("to", []) or []:
                    pl = peer.get("podSelector", {}).get("matchLabels", {})
                    if "postgres" in str(pl.get("app", "")):
                        errors.append(f"{path}/{name} external-sim allows postgres peer egress: {pl}")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("All Phase 9 (7.36) Zero-Trust NetworkPolicy invariants verified.")
PY
then
  failed=1
fi

# 26. Verify Kubernetes Gateway API Migration & Absence of Legacy Ingress (7.37)
echo "Verifying Phase 9 (7.37) Kubernetes Gateway API migration..."
legacy_ingress="$(grep -rn "^kind: Ingress$" k8s/ || true)"
if [ -n "$legacy_ingress" ]; then
  echo "ERROR: Legacy kind: Ingress resources remain in k8s/:"
  echo "$legacy_ingress"
  failed=1
fi
if [ ! -f k8s/ha/lan/tls/gateway.yaml ]; then
  echo "ERROR: Missing k8s/ha/lan/tls/gateway.yaml"
  failed=1
fi
if ! python3 - <<'PY'
import sys, yaml

gw_docs = [d for d in yaml.safe_load_all(open("k8s/ha/lan/tls/gateway.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
gc = next((d for d in gw_docs if d.get("kind") == "GatewayClass" and d.get("metadata", {}).get("name") == "oci-gateway-class"), None)
gw = next((d for d in gw_docs if d.get("kind") == "Gateway" and d.get("metadata", {}).get("name") == "oci-edge-gateway"), None)
if not gc or not gw:
    print("ERROR: k8s/ha/lan/tls/gateway.yaml must define GatewayClass oci-gateway-class and Gateway oci-edge-gateway")
    sys.exit(1)

gw_listeners = gw.get("spec", {}).get("listeners", [])
if any(l.get("hostname") == "*.dev.oci.local" for l in gw_listeners):
    print("ERROR: Gateway oci-edge-gateway must not use unused *.dev.oci.local listener; use explicit dev.*.oci.local listeners")
    sys.exit(1)
dev_https_hosts = {
    l.get("hostname")
    for l in gw_listeners
    if l.get("protocol") == "HTTPS" and l.get("port") == 443
}
required_dev_hosts = {
    "dev.api.oci.local",
    "dev.customer.oci.local",
    "dev.customer-bff.oci.local",
    "dev.employee.oci.local",
    "dev.employee-bff.oci.local",
    "dev.pebble-proxy.oci.local",
    "dev.auth.oci.local",
    "dev.s3.oci.local",
    "dev.mail.oci.local",
}
missing_dev_hosts = sorted(required_dev_hosts - dev_https_hosts)
if missing_dev_hosts:
    print(f"ERROR: Gateway oci-edge-gateway missing explicit HTTPS :443 listeners for oci-dev hostnames: {missing_dev_hosts}")
    sys.exit(1)
if not any(
    l.get("name") == "grpc-dev-tls"
    and l.get("port") == 8443
    and l.get("hostname") == "dev.auth.oci.local"
    for l in gw_listeners
):
    print("ERROR: Gateway oci-edge-gateway missing grpc-dev-tls :8443 listener for dev.auth.oci.local")
    sys.exit(1)

route_files = [
    "k8s/oci-core/http-routes.yaml",
    "k8s/oci-dev/http-routes.yaml",
    "k8s/oci-internal/http-routes.yaml",
    "k8s/external-sim/http-routes.yaml",
    "k8s/monitoring/grafana.yaml",
    "k8s/monitoring/gatus.yaml",
]
for rf in route_files:
    docs = [d for d in yaml.safe_load_all(open(rf, "r", encoding="utf-8")) if isinstance(d, dict)]
    http_routes = [d for d in docs if d.get("kind") in ("HTTPRoute", "GRPCRoute")]
    if not http_routes:
        print(f"ERROR: {rf} must define HTTPRoute/GRPCRoute resources")
        sys.exit(1)
    for rt in http_routes:
        if rt.get("apiVersion") != "gateway.networking.k8s.io/v1":
            print(f"ERROR: {rf}/{rt.get('metadata', {}).get('name')} must use apiVersion gateway.networking.k8s.io/v1")
            sys.exit(1)
        prefs = rt.get("spec", {}).get("parentRefs", [])
        if not any(p.get("name") == "oci-edge-gateway" for p in prefs):
            print(f"ERROR: {rf}/{rt.get('metadata', {}).get('name')} missing parentRef oci-edge-gateway")
            sys.exit(1)

print("All Gateway API GatewayClass, Gateway, HTTPRoute, and GRPCRoute manifests verified.")
PY
then
  failed=1
fi
if command -v kubectl &>/dev/null && kubectl cluster-info >/dev/null 2>&1; then
  for rf in k8s/oci-core/http-routes.yaml k8s/oci-dev/http-routes.yaml k8s/oci-internal/http-routes.yaml k8s/external-sim/http-routes.yaml; do
    if ! kubectl apply --dry-run=client -f "$rf" >/dev/null 2>&1; then
      echo "ERROR: kubectl apply --dry-run=client failed for $rf"
      failed=1
    fi
  done
  # Phase 12 (7.48): gateway.yaml carries EnvoyProxy/BackendTrafficPolicy CRs
  # whose kinds only resolve once the Envoy Gateway control plane (installed by
  # scripts/deploy-k8s.sh) registers its CRDs. On clusters without those CRDs,
  # dry-run the core documents and skip the Envoy Gateway CRD documents.
  eg_crds_present=0
  if kubectl get crd envoyproxies.gateway.envoyproxy.io &>/dev/null; then
    eg_crds_present=1
  fi
  gw_core="$(mktemp)"
  gw_eg="$(mktemp)"
  python3 - "$gw_core" "$gw_eg" <<'PY'
import sys, yaml

core_path, eg_path = sys.argv[1], sys.argv[2]
core_docs, eg_docs = [], []
for d in yaml.safe_load_all(open("k8s/ha/lan/tls/gateway.yaml", "r", encoding="utf-8")):
    if not isinstance(d, dict):
        continue
    if str(d.get("apiVersion", "")).startswith("gateway.envoyproxy.io/"):
        eg_docs.append(d)
    else:
        core_docs.append(d)
for path, docs in ((core_path, core_docs), (eg_path, eg_docs)):
    with open(path, "w", encoding="utf-8") as f:
        yaml.safe_dump_all(docs, f)
PY
  if ! kubectl apply --dry-run=client -f "$gw_core" >/dev/null 2>&1; then
    echo "ERROR: kubectl apply --dry-run=client failed for k8s/ha/lan/tls/gateway.yaml"
    failed=1
  fi
  if [ "$eg_crds_present" -eq 1 ]; then
    if ! kubectl apply --dry-run=client -f "$gw_eg" >/dev/null 2>&1; then
      echo "ERROR: kubectl apply --dry-run=client failed for EnvoyProxy/BackendTrafficPolicy resources in k8s/ha/lan/tls/gateway.yaml"
      failed=1
    fi
  else
    echo "NOTE: skipping EnvoyProxy/BackendTrafficPolicy dry-run (gateway.envoyproxy.io CRDs not installed on this cluster)"
  fi
  rm -f "$gw_core" "$gw_eg"
fi

# 27. Verify Coraza OWASP CRS WAF Middleware & Telemetry Wiring (7.38)
echo "Verifying Phase 9 (7.38) Coraza WAF middleware and telemetry..."
for pat_file in \
  "pkg/waf/coraza.go:RecordWAFBlockedRequest" \
  "internal/app/customerbff/router.go:waf.Middleware" \
  "internal/app/employeebff/router.go:waf.Middleware"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 9 (7.38) WAF symbol: $fpat"
    failed=1
  fi
done

# 28. Verify In-Cluster coturn STUN/TURN & ICE Server Discovery (7.39)
echo "Verifying Phase 9 (7.39) coturn relay and /api/v1/customer/webrtc/ice-servers..."
for coturn_manifest in k8s/oci-core/coturn.yaml k8s/oci-dev/coturn.yaml; do
  if [ ! -f "$coturn_manifest" ] || ! grep -q "use-auth-secret" "$coturn_manifest" || ! grep -q "3478" "$coturn_manifest"; then
    echo "ERROR: $coturn_manifest missing coturn deployment or --use-auth-secret config"
    failed=1
  fi
done
if ! grep -q "/api/v1/customer/webrtc/ice-servers" internal/app/customerbff/router.go || \
   ! grep -q "/api/v1/customer/webrtc/ice-servers" api/openapi.yaml || \
   ! grep -q "/api/v1/customer/webrtc/ice-servers" web/customer-portal/src/App.vue; then
  echo "ERROR: /api/v1/customer/webrtc/ice-servers must be wired across customerbff, openapi.yaml, and customer-portal"
  failed=1
fi

# 29. Verify Phase 10 (7.40) Transactional SQL Outbox & Valkey Idempotency Middleware
echo "Verifying Phase 10 (7.40) transactional SQL outbox and Valkey idempotency..."
for sql_file in scripts/init.sql k8s/oci-core/postgres-core-configmap.yaml k8s/oci-dev/postgres-dev-configmap.yaml scripts/migrations/003-transactional-outbox.sql; do
  for schema_tbl in workforce.outbox_events facilities.outbox_events core_invest.outbox_events ops.outbox_events; do
    if [ ! -f "$sql_file" ] || ! grep -q "$schema_tbl" "$sql_file"; then
      echo "ERROR: $sql_file missing Phase 10 (7.40) outbox table: $schema_tbl"
      failed=1
    fi
  done
done
for pat_file in \
  "pkg/outbox/outbox.go:FOR UPDATE SKIP LOCKED" \
  "pkg/cache/valkey/idempotency.go:IdempotencyMiddleware" \
  "internal/app/customerbff/router.go:IdempotencyMiddleware" \
  "cmd/worker/main.go:StartOutboxForwarder"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 10 (7.40) symbol: $fpat"
    failed=1
  fi
done

# 30. Verify Phase 10 (7.41) Tamper-Evident Hash-Chain Audit Log
echo "Verifying Phase 10 (7.41) tamper-evident hash-chain audit log (ops.audit_logs)..."
for sql_file in scripts/init.sql k8s/oci-core/postgres-core-configmap.yaml k8s/oci-dev/postgres-dev-configmap.yaml scripts/migrations/004-tamper-evident-audit-log.sql; do
  if [ ! -f "$sql_file" ] || ! grep -q "ops.audit_logs" "$sql_file" || ! grep -q "prevent_audit_log_mutation" "$sql_file" || ! grep -q "compute_audit_log_hash" "$sql_file"; then
    echo "ERROR: $sql_file missing Phase 10 (7.41) ops.audit_logs table or immutability/hash triggers"
    failed=1
  fi
  # Chain-lock fix: the audit id must be drawn from an explicit sequence
  # inside the hash trigger AFTER the advisory lock (never via a column
  # default), or concurrent appends can build a chain that ascending-id
  # verification rejects.
  if [ -f "$sql_file" ] && { ! grep -q "ops.audit_logs_id_seq" "$sql_file" || ! grep -q "nextval('ops.audit_logs_id_seq')" "$sql_file"; }; then
    echo "ERROR: $sql_file missing serialized audit id allocation (ops.audit_logs_id_seq + in-trigger nextval)"
    failed=1
  fi
done
for pat_file in \
  "internal/repository/ops/audit.go:VerifyAuditChain" \
  "internal/handler/ops/audit.go:VerifyAuditChain" \
  "internal/app/employeebff/ops_routes.go:/api/v1/ops/audit-logs/verify" \
  "api/openapi.yaml:/ops/audit-logs/verify"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 10 (7.41) symbol: $fpat"
    failed=1
  fi
done

# 31. Verify Phase 10 (7.42) Embedded OPA Policy-as-Code Engine in BLL Tier
echo "Verifying Phase 10 (7.42) embedded OPA Rego policy engine..."
for pat_file in \
  "pkg/authz/policy/engine.go://go:embed policies/\*.rego" \
  "pkg/authz/policy/policies/workforce.rego:package oci.authz.workforce" \
  "pkg/authz/policy/policies/trading.rego:package oci.authz.trading" \
  "internal/app/internalbll/authz.go:EvaluateWorkforce" \
  "internal/app/customerbll/orders.go:EvaluateTrading"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 10 (7.42) symbol: $fpat"
    failed=1
  fi
done

# 32. Verify Phase 11 (7.43) S3-Compatible Object Storage (Garage) & Pre-Signed Blobs
echo "Verifying Phase 11 (7.43) Garage object storage & S3 blobStore integration..."
for pat_file in \
  "pkg/blobstore/s3/client.go:EnsureBuckets" \
  "pkg/blobstore/s3/client.go:PresignGetURL" \
  "pkg/blobstore/s3/client.go:AWS4-HMAC-SHA256" \
  "k8s/oci-core/garage.yaml:dxflrs/garage:v1.0.1" \
  "k8s/oci-core/garage.yaml:oci-statements" \
  "k8s/oci-core/garage.yaml:oci-firmware" \
  "k8s/oci-core/garage.yaml:oci-backups" \
  "k8s/oci-dev/garage.yaml:dxflrs/garage:v1.0.1" \
  "k8s/oci-dev/garage.yaml:oci-statements" \
  "k8s/oci-dev/garage.yaml:oci-firmware" \
  "k8s/oci-dev/garage.yaml:oci-backups" \
  "k8s/oci-core/bll-services.yaml:BLOBSTORE_ENDPOINT" \
  "k8s/oci-dev/bll-services.yaml:BLOBSTORE_ENDPOINT" \
  "scripts/init-openbao.sh:BLOBSTORE_ACCESS_KEY" \
  "internal/app/customerbll/lifecycle_statements.go:oci-statements" \
  "internal/app/customerbll/lifecycle_statements.go:PresignGetURL" \
  "internal/app/customerbff/portfolio_handlers.go:X-PreSigned-Download-URL" \
  "internal/app/internalbll/facilities.go:oci-firmware"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 11 (7.43) symbol: $fpat"
    failed=1
  fi
done

# 33. Verify Phase 11 (7.44) Continuous PostgreSQL WAL Archiving & PITR (PgBackRest)
echo "Verifying Phase 11 (7.44) PgBackRest WAL archiving & PITR drill..."
for pg_file in k8s/oci-core/postgres-core.yaml k8s/oci-dev/postgres-dev.yaml k8s/oci-internal/postgres-internal.yaml; do
  for pat in "wal_level=replica" "archive_mode=on" "pgbackrest" "repo1-s3-bucket=oci-backups"; do
    if ! grep -q "$pat" "$pg_file"; then
      echo "ERROR: $pg_file missing Phase 11 (7.44) WAL/PITR setting: $pat"
      failed=1
    fi
  done
done
if ! grep -q "PostgresWALArchiveFailing" docs/runbooks/stateful-store-alerts.md; then
  echo "ERROR: docs/runbooks/stateful-store-alerts.md missing PostgresWALArchiveFailing runbook"
  failed=1
fi
if [ ! -x scripts/verify-pitr-restore.sh ] || ! ./scripts/verify-pitr-restore.sh --dry-run >/dev/null; then
  echo "ERROR: scripts/verify-pitr-restore.sh must be executable and pass --dry-run"
  failed=1
fi
if ./scripts/verify-pitr-restore.sh --namespace oci-core >/dev/null 2>&1; then
  echo "ERROR: scripts/verify-pitr-restore.sh must refuse --namespace oci-core"
  failed=1
fi

# 34. Verify Phase 11 (7.45) In-Cluster Mailpit SMTP Sandbox & Notifications
echo "Verifying Phase 11 (7.45) Mailpit SMTP sandbox & simulator mail checks..."
for pat_file in \
  "k8s/oci-internal/mailpit.yaml:axllent/mailpit" \
  "k8s/oci-internal/mailpit.yaml:mailpit-service" \
  "k8s/oci-internal/http-routes.yaml:mail.oci.local" \
  "k8s/oci-core/oci-worker.yaml:mailpit-service.oci-internal.svc.cluster.local:1025" \
  "k8s/oci-dev/oci-worker.yaml:mailpit-service.oci-internal.svc.cluster.local:1025" \
  "k8s/oci-internal/forgejo.yaml:mailpit-service.oci-internal.svc.cluster.local:1025" \
  "k8s/oci-internal/nextcloud.yaml:mailpit-service.oci-internal.svc.cluster.local" \
  "k8s/oci-core/zitadel.yaml:mailpit-service.oci-internal.svc.cluster.local" \
  "k8s/oci-dev/zitadel.yaml:mailpit-service.oci-internal.svc.cluster.local" \
  "internal/app/worker/router.go:TopicEmployeeOnboarded" \
  "internal/app/worker/smtp_notifier.go:HandleEmployeeOnboarded" \
  "simulation/actions.go:rick.newhire@oci.local" \
  "simulation/actions.go:chloe@oci.local"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 11 (7.45) symbol: $fpat"
    failed=1
  fi
done

# 35. Verify Phase 11 (7.46) Database Migration Runner, 3-Copy SQL Sync & PgBouncer
echo "Verifying Phase 11 (7.46) db-migrate pipeline, 3-copy SQL sync & PgBouncer..."
for pat_file in \
  "cmd/db-migrate/main.go:goose_db_version" \
  "cmd/db-migrate/main.go:parseGooseUpStatements" \
  "cmd/db-migrate/Dockerfile:gcr.io/distroless/static-debian12:nonroot" \
  "k8s/oci-core/db-migrate-job.yaml:localhost:32000/db-migrate:" \
  "k8s/oci-dev/db-migrate-job.yaml:localhost:32000/db-migrate:" \
  "k8s/oci-core/pgbouncer.yaml:POOL_MODE" \
  "k8s/oci-core/pgbouncer.yaml:postgres-core-backend" \
  "k8s/oci-dev/pgbouncer.yaml:postgres-dev-backend" \
  "k8s/oci-internal/pgbouncer.yaml:postgres-internal-backend"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 11 (7.46) symbol: $fpat"
    failed=1
  fi
done
for pgb in k8s/oci-core/pgbouncer.yaml k8s/oci-dev/pgbouncer.yaml k8s/oci-internal/pgbouncer.yaml; do
  if ! grep -q 'value: transaction' "$pgb" || ! grep -q 'value: "500"' "$pgb" || ! grep -q 'value: "25"' "$pgb"; then
    echo "ERROR: $pgb must enforce transaction pool mode, MAX_CLIENT_CONN=500, DEFAULT_POOL_SIZE=25"
    failed=1
  fi
done
if ! python3 - <<'PY'
import glob, re, sys

bootstrap_files = [
    "scripts/init.sql",
    "k8s/oci-core/postgres-core-configmap.yaml",
    "k8s/oci-dev/postgres-dev-configmap.yaml",
]
boot_contents = {p: open(p, "r", encoding="utf-8").read() for p in bootstrap_files}

mig_files = sorted(glob.glob("scripts/migrations/*.sql"))
if not mig_files:
    print("ERROR: no migration files found in scripts/migrations/")
    sys.exit(1)

errors = []
for mf in mig_files:
    txt = open(mf, "r", encoding="utf-8").read()
    if "-- +goose Up" not in txt:
        errors.append(f"{mf} missing '-- +goose Up' directive")
    # Skip role-only migrations covered differently; check tables, indexes, functions, and added columns
    for tbl in re.findall(r"CREATE TABLE IF NOT EXISTS\s+([a-zA-Z0-9_.]+)", txt, flags=re.I):
        for bp, bc in boot_contents.items():
            if tbl not in bc:
                errors.append(f"3-copy SQL drift: table {tbl} from {mf} missing in {bp}")
    for fn in re.findall(r"CREATE OR REPLACE FUNCTION\s+([a-zA-Z0-9_.]+)", txt, flags=re.I):
        for bp, bc in boot_contents.items():
            if fn not in bc:
                errors.append(f"3-copy SQL drift: function {fn} from {mf} missing in {bp}")
    for idx in re.findall(r"CREATE (?:UNIQUE )?INDEX IF NOT EXISTS\s+([a-zA-Z0-9_]+)", txt, flags=re.I):
        for bp, bc in boot_contents.items():
            if idx not in bc:
                errors.append(f"3-copy SQL drift: index {idx} from {mf} missing in {bp}")
    for col in re.findall(r"ADD COLUMN IF NOT EXISTS\s+([a-zA-Z0-9_]+)", txt, flags=re.I):
        for bp, bc in boot_contents.items():
            if col not in bc:
                errors.append(f"3-copy SQL drift: column {col} from {mf} missing in {bp}")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print(f"Verified {len(mig_files)} migrations across all 3 SQL bootstrap copies.")
PY
then
  failed=1
fi

# 36. Verify Phase 11 (7.47) Protobuf (buf) & OpenAPI (oasdiff) Contract Gate + Negative Tests
echo "Verifying Phase 11 (7.47) buf/oasdiff config & negative breaking-change checks..."
for pat_file in \
  "buf.yaml:version: v2" \
  "buf.yaml:STANDARD" \
  "buf.yaml:WIRE_JSON" \
  "buf.gen.yaml:pkg/gen/go" \
  ".forgejo/workflows/ci.yaml:buf lint" \
  ".forgejo/workflows/ci.yaml:buf breaking" \
  ".forgejo/workflows/ci.yaml:oasdiff breaking"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 11 (7.47) symbol: $fpat"
    failed=1
  fi
done
if ! python3 - <<'PY'
import copy, glob, re, subprocess, sys, yaml

def parse_proto_messages(text):
    msgs = {}
    current = None
    depth = 0
    for raw_line in text.splitlines():
        line = raw_line.split("//", 1)[0].strip()
        if not line:
            continue
        m = re.match(r"message\s+([A-Za-z0-9_]+)\s*\{", line)
        if m and depth == 0:
            current = m.group(1)
            msgs[current] = {}
            depth = 1
            continue
        if current:
            if "{" in line:
                depth += line.count("{")
            if "}" in line:
                depth -= line.count("}")
                if depth <= 0:
                    current = None
                    depth = 0
                continue
            f = re.match(r"(?:repeated\s+|optional\s+)?([A-Za-z0-9_.<>]+)\s+([A-Za-z0-9_]+)\s*=\s*(\d+)\s*;", line)
            if f:
                msgs[current][int(f.group(3))] = (f.group(1), f.group(2))
    return msgs

def detect_proto_breaking(old_text, new_text):
    old_msgs = parse_proto_messages(old_text)
    new_msgs = parse_proto_messages(new_text)
    errs = []
    for msg, old_fields in old_msgs.items():
        if msg not in new_msgs:
            errs.append(f"deleted message {msg}")
            continue
        for num, (ftype, fname) in old_fields.items():
            if num not in new_msgs[msg]:
                errs.append(f"removed field {msg}.{fname}={num}")
            elif new_msgs[msg][num] != (ftype, fname):
                errs.append(f"changed field {msg} #{num}: {ftype} {fname} -> {new_msgs[msg][num]}")
    return errs

def detect_openapi_breaking(old_spec, new_spec):
    errs = []
    old_paths = old_spec.get("paths", {}) or {}
    new_paths = new_spec.get("paths", {}) or {}
    for p, pitem in old_paths.items():
        if p not in new_paths:
            errs.append(f"deleted path {p}")
            continue
        for method in ("get", "post", "put", "patch", "delete"):
            if method in (pitem or {}) and method not in (new_paths[p] or {}):
                errs.append(f"deleted operation {method.upper()} {p}")
    old_schemas = (old_spec.get("components", {}) or {}).get("schemas", {}) or {}
    new_schemas = (new_spec.get("components", {}) or {}).get("schemas", {}) or {}
    for sname, sdef in old_schemas.items():
        if sname not in new_schemas:
            continue
        old_req = set(sdef.get("required", []) or [])
        old_props = set((sdef.get("properties", {}) or {}).keys())
        new_props = set((new_schemas[sname].get("properties", {}) or {}).keys())
        for req_prop in old_req:
            if req_prop in old_props and req_prop not in new_props:
                errs.append(f"removed required schema property {sname}.{req_prop}")
    return errs

# 1. Verify current branch vs main (if main exists locally)
has_main = subprocess.run(["git", "rev-parse", "--verify", "main"], capture_output=True).returncode == 0
if has_main:
    for pfile in sorted(glob.glob("proto/oci/**/*.proto", recursive=True)):
        res = subprocess.run(["git", "show", f"main:{pfile}"], capture_output=True, text=True)
        if res.returncode == 0:
            cur = open(pfile, "r", encoding="utf-8").read()
            b = detect_proto_breaking(res.stdout, cur)
            if b:
                print(f"ERROR: breaking proto change in {pfile}: {b}")
                sys.exit(1)
    oas_res = subprocess.run(["git", "show", "main:api/openapi.yaml"], capture_output=True, text=True)
    if oas_res.returncode == 0:
        old_oas = yaml.safe_load(oas_res.stdout)
        cur_oas = yaml.safe_load(open("api/openapi.yaml", "r", encoding="utf-8"))
        b = detect_openapi_breaking(old_oas, cur_oas)
        if b:
            print(f"ERROR: breaking OpenAPI change vs main: {b}")
            sys.exit(1)

# 2. Negative self-tests (mutated proto field number & removed OpenAPI required response property MUST fail)
sample_proto = "message SampleResp {\n  string id = 1;\n}\n"
mutated_proto = "message SampleResp {\n  string id = 2;\n}\n"
if not detect_proto_breaking(sample_proto, mutated_proto):
    print("ERROR: proto negative breaking-change test unexpectedly passed")
    sys.exit(1)

cur_oas = yaml.safe_load(open("api/openapi.yaml", "r", encoding="utf-8"))
mutated_oas = copy.deepcopy(cur_oas)
target_schema = None
for sname, sdef in (mutated_oas.get("components", {}) or {}).get("schemas", {}).items():
    req = sdef.get("required", []) or []
    props = sdef.get("properties", {}) or {}
    if req and req[0] in props:
        del props[req[0]]
        target_schema = sname
        break
if not target_schema or not detect_openapi_breaking(cur_oas, mutated_oas):
    print("ERROR: OpenAPI negative breaking-change test unexpectedly passed")
    sys.exit(1)

print("Verified proto/OpenAPI compatibility and negative breaking-change assertions.")
PY
then
  failed=1
fi

# 37. Verify Phase 12 (7.48) Envoy :80/:443 cutover, 503 upstream mapping & chaos policy patching
echo "Verifying Phase 12 (7.48) Envoy Gateway cutover & 503 upstream mapping..."
if ! python3 - <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open("k8s/ha/lan/tls/gateway.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
ep = next((d for d in docs if d.get("kind") == "EnvoyProxy" and d.get("metadata", {}).get("name") == "oci-edge-envoy-proxy"), None)
if not ep:
    print("ERROR: gateway.yaml must define EnvoyProxy oci-edge-envoy-proxy")
    sys.exit(1)
ep_res = ep.get("spec", {}).get("provider", {}).get("kubernetes", {}).get("envoyDeployment", {}).get("container", {}).get("resources", {})
if not ((ep_res.get("limits") or {}).get("memory")):
    print("ERROR: EnvoyProxy oci-edge-envoy-proxy must bound envoy container memory")
    sys.exit(1)
patch_val = ep["spec"]["provider"]["kubernetes"]["envoyDeployment"]["patch"]["value"]
patch = yaml.safe_load(patch_val) if isinstance(patch_val, str) else patch_val
containers = {c.get("name"): c for c in patch.get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])}
host_ports = {p.get("hostPort"): p.get("containerPort") for p in (containers.get("envoy", {}).get("ports") or [])}
if host_ports.get(80) != 10080 or host_ports.get(443) != 10443:
    print(f"ERROR: EnvoyProxy patch must map hostPort 80->10080 and 443->10443, got {host_ports}")
    sys.exit(1)
sm_res = containers.get("shutdown-manager", {}).get("resources") or {}
if not ((sm_res.get("limits") or {}).get("memory")):
    print("ERROR: EnvoyProxy patch must bound shutdown-manager memory")
    sys.exit(1)
gw = next((d for d in docs if d.get("kind") == "Gateway" and d.get("metadata", {}).get("name") == "oci-edge-gateway"), None)
pref = (gw or {}).get("spec", {}).get("infrastructure", {}).get("parametersRef", {})
if pref.get("kind") != "EnvoyProxy" or pref.get("name") != "oci-edge-envoy-proxy":
    print("ERROR: Gateway oci-edge-gateway must reference EnvoyProxy oci-edge-envoy-proxy via infrastructure.parametersRef")
    sys.exit(1)
eg_deploy = next((d for d in docs if d.get("kind") == "Deployment" and d.get("metadata", {}).get("name") == "envoy-gateway"), None)
eg_images = [c.get("image", "") for c in (eg_deploy or {}).get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])]
if not any(":v1.9.4" in img for img in eg_images):
    print(f"ERROR: envoy-gateway Deployment must pin v1.9.4 for native zero-endpoint 503 responses, got {eg_images}")
    sys.exit(1)
for d in docs:
    if d.get("kind") != "BackendTrafficPolicy":
        continue
    ref = (d.get("spec") or {}).get("targetRef") or {}
    if ref.get("kind") == "Gateway" and ref.get("name") == "oci-edge-gateway":
        for o in (d.get("spec") or {}).get("responseOverride") or []:
            matched_500 = any(sc.get("value") == 500 for sc in ((o.get("match") or {}).get("statusCodes") or []))
            if matched_500 and (o.get("response") or {}).get("statusCode") == 503:
                print("ERROR: gateway.yaml must not apply a Gateway-wide 500->503 responseOverride (v1.9.4 natively returns 503 for 0-endpoint backends)")
                sys.exit(1)
print("Phase 12 (7.48) EnvoyProxy hostPort cutover and native v1.9.4 zero-endpoint 503 behavior verified.")
PY
then
  failed=1
fi
if ! grep -q "microk8s disable ingress" scripts/deploy-k8s.sh; then
  echo "ERROR: scripts/deploy-k8s.sh must instruct retiring the MicroK8s nginx-ingress addon (7.48)"
  failed=1
fi
if ! grep -q "patch networkpolicy" scripts/run-chaos-suite.sh; then
  echo "ERROR: scripts/run-chaos-suite.sh must patch existing zero-trust NetworkPolicies in place (7.48)"
  failed=1
fi
if ! grep -q "rollout restart" scripts/run-chaos-suite.sh; then
  echo "ERROR: scripts/run-chaos-suite.sh must restart client deployments to flush conntrack-tracked gRPC streams (7.48)"
  failed=1
fi

# 38. Verify Phase 12 (7.49) PgBackRest metrics exporter & WAL queue backlog alerting
echo "Verifying Phase 12 (7.49) PgBackRest exporter & WAL backlog alerting..."
for pg_file in k8s/oci-core/postgres-core.yaml k8s/oci-dev/postgres-dev.yaml k8s/oci-internal/postgres-internal.yaml; do
  if grep -q "nc -l -p 9854" "$pg_file"; then
    echo "ERROR: $pg_file still uses the broken 'nc -l -p 9854' metrics loop (7.49)"
    failed=1
  fi
  for pat in "pgbackrest-metrics-server" "busybox httpd -f -p 9854" "pgbackrest_wal_archive_status 0" "pgbackrest_wal_ready_files"; do
    if ! grep -q "$pat" "$pg_file"; then
      echo "ERROR: $pg_file missing Phase 12 (7.49) metrics pattern: $pat"
      failed=1
    fi
  done
done
if ! python3 - <<'PY'
import sys, yaml

cm = None
for d in yaml.safe_load_all(open("k8s/monitoring/prometheus.yaml", "r", encoding="utf-8")):
    if isinstance(d, dict) and d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "prometheus-config":
        cm = d
        break
if cm is None:
    print("ERROR: k8s/monitoring/prometheus.yaml missing prometheus-config ConfigMap")
    sys.exit(1)
rules_doc = yaml.safe_load(cm["data"]["alert_rules.yml"])
alerts = {}
for g in rules_doc.get("groups", []) or []:
    for r in g.get("rules", []) or []:
        if r.get("alert"):
            alerts[r["alert"]] = r
if "PostgresWALQueueBacklog" not in alerts:
    print("ERROR: k8s/monitoring/prometheus.yaml missing PostgresWALQueueBacklog alert rule (7.49)")
    sys.exit(1)
if "pgbackrest_wal_ready_files" not in alerts["PostgresWALQueueBacklog"].get("expr", ""):
    print("ERROR: PostgresWALQueueBacklog must alert on pgbackrest_wal_ready_files backlog (7.49)")
    sys.exit(1)
print("PostgresWALQueueBacklog alert rule verified.")
PY
then
  failed=1
fi
if ! grep -q "PostgresWALQueueBacklog" docs/runbooks/stateful-store-alerts.md; then
  echo "ERROR: docs/runbooks/stateful-store-alerts.md missing PostgresWALQueueBacklog runbook (7.49)"
  failed=1
fi

# 39. Verify Phase 12 (7.50) node-critical priority classes & bounded container memory
echo "Verifying Phase 12 (7.50) DaemonSet eviction protection & memory bounds..."
for ds_file in k8s/ha/lan/tls/csi-driver-spiffe.yaml k8s/logging/promtail.yaml k8s/monitoring/alloy.yaml; do
  if ! grep -q "priorityClassName: system-node-critical" "$ds_file"; then
    echo "ERROR: $ds_file missing priorityClassName: system-node-critical (7.50)"
    failed=1
  fi
done
if ! python3 - <<'PY'
import glob, sys, yaml

missing = []
for f in sorted(glob.glob("k8s/monitoring/*.yaml") + glob.glob("k8s/logging/*.yaml")):
    docs = [d for d in yaml.safe_load_all(open(f, "r", encoding="utf-8")) if isinstance(d, dict)]
    for d in docs:
        kind = d.get("kind")
        pods = []
        if kind in ("Deployment", "StatefulSet", "DaemonSet", "Job"):
            pods = [d.get("spec", {}).get("template", {}).get("spec", {})]
        elif kind == "CronJob":
            pods = [d.get("spec", {}).get("jobTemplate", {}).get("spec", {}).get("jobTemplate", {}).get("spec", {}).get("template", {}).get("spec", {})]
        for ps in pods:
            for c in (ps.get("containers") or []) + (ps.get("initContainers") or []):
                if not ((c.get("resources") or {}).get("limits") or {}).get("memory"):
                    missing.append(f"{f} {kind}/{c.get('name')}")
if missing:
    print("ERROR: containers missing resources.limits.memory (7.50):")
    for m in missing:
        print("  ", m)
    sys.exit(1)
print("All monitoring/logging containers have bounded memory limits.")
PY
then
  failed=1
fi
if ! grep -q "prune-test-node" docs/runbooks/test-node-disk-maintenance.md; then
  echo "ERROR: docs/runbooks/test-node-disk-maintenance.md missing prune-test-node.sh maintenance schedule (7.50)"
  failed=1
fi

# 40. Verify Phase 18 (7.69-7.71) sustained-concurrency hardening contracts
if ! python3 - <<'PY'
import sys, re
errors = []
def read(p):
    return open(p, "r", encoding="utf-8").read()

btp = read("k8s/oci-internal/backend-traffic-policies.yaml")
for name in ("oci-internal-forgejo-route", "oci-internal-nextcloud-route"):
    if name not in btp:
        errors.append(f"backend-traffic-policies.yaml missing targetRef {name}")
if "maxEjectionPercent: 0" not in btp or "consecutive5XxErrors" not in btp:
    errors.append("BackendTrafficPolicy must use passive health check with maxEjectionPercent: 0")
if any(line.strip() in ("- reset", "- retriable-status-codes", "- 5xx") for line in btp.splitlines()):
    errors.append("BackendTrafficPolicy retry must not include reset/retriable-status-codes/5xx triggers: they replay non-idempotent POSTs the upstream may have already committed")
if "postgres-internal-backend:5432" not in read("k8s/oci-internal/forgejo.yaml"):
    errors.append("forgejo.yaml must connect directly to postgres-internal-backend (not PgBouncer)")
if "MaxRequestWorkers        16" not in read("k8s/oci-internal/nextcloud.yaml"):
    errors.append("nextcloud.yaml mpm_prefork MaxRequestWorkers must be 16")
for p in ("scripts/deploy-k8s.sh", ".forgejo/workflows/ci.yaml"):
    if "oci-edge-unavailable-503" not in read(p):
        errors.append(f"{p} must delete orphaned BackendTrafficPolicy/oci-edge-unavailable-503")
for p in ("k8s/oci-dev/oci-employee-bff.yaml", "k8s/oci-core/oci-employee-bff.yaml"):
    if "cpu: 250m\n              memory: 256Mi" in read(p):
        errors.append(f"{p} limits.cpu must be raised above 250m")
for p in ("scripts/init.sql", "scripts/migrations/006-linked-bank-accounts-and-ops-indexes.sql"):
    if "core_invest.linked_bank_accounts" not in read(p):
        errors.append(f"{p} missing core_invest.linked_bank_accounts")
for p in ("scripts/prune-dev-db.sh", "k8s/oci-dev/dev-db-retention-cronjob.yaml"):
    if "018f3a9a-d001-7000-8000-000000000001" not in read(p):
        errors.append(f"{p} must protect seeded recurring deposit row")
if "cust-ephemeral" not in read("simulation/client.go"):
    errors.append("simulation client must isolate self-registration cookies (DoCustomerEphemeral)")
gi = read(".gitignore")
if ".cosign-sim.key" not in gi:
    errors.append(".gitignore must exclude .cosign-sim.key")
import os
if not os.access("scripts/generate-cosign-sim-key.sh", os.X_OK):
    errors.append("scripts/generate-cosign-sim-key.sh must be executable")
rb = read("docs/runbooks/cluster-load-testing.md")
if "OCI_INGRESS_IP:80" in rb or "metrics-server" not in rb or "generate-cosign-sim-key" not in rb:
    errors.append("cluster-load-testing runbook must document Envoy :443, metrics-server and Cosign key bootstrap")
if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 18 hardening contracts verified.")
PY
then
  failed=1
fi

# 41. Verify Phase 17 (7.68) test-node storage durability contracts
echo "Verifying Phase 17 (7.68) nodefs alerting, registry retention, and host disk recovery..."
if ! python3 - <<'PY'
import os, sys, yaml

errors = []
def read(p):
    return open(p, "r", encoding="utf-8").read()

# 1. Node filesystem saturation alerting (runbook fix 2).
prom = read("k8s/monitoring/prometheus.yaml")
docs = list(yaml.safe_load_all(prom))
groups = []
for d in docs:
    if isinstance(d, dict) and d.get("kind") == "ConfigMap":
        rules = (d.get("data") or {}).get("alert_rules.yml")
        if rules:
            parsed = yaml.safe_load(rules)
            if isinstance(parsed, dict):
                parsed = parsed.get("groups", [])
            groups = [g.get("name") for g in parsed if isinstance(g, dict)]
if "node_filesystem_saturation_alerts" not in groups:
    errors.append("prometheus.yaml alert_rules.yml missing node_filesystem_saturation_alerts group (7.68)")
for alert in ("NodeFilesystemAlmostFree", "NodeFilesystemCritical"):
    if alert not in prom:
        errors.append(f"prometheus.yaml missing {alert} nodefs saturation alert (7.68)")

# 2. Recurring :32000 registry GC/retention CronJob (runbook fix 3).
cronjob_path = "k8s/registry/registry-retention-cronjob.yaml"
if not os.path.isfile(cronjob_path):
    errors.append(f"{cronjob_path} missing (7.68 registry retention)")
else:
    cj_docs = [d for d in yaml.safe_load_all(read(cronjob_path)) if isinstance(d, dict)]
    cj = next((d for d in cj_docs if d.get("kind") == "CronJob"), None)
    if cj is None:
        errors.append(f"{cronjob_path} has no CronJob document")
    else:
        meta = cj.get("metadata", {})
        if meta.get("namespace") != "container-registry":
            errors.append("registry retention CronJob must live in container-registry namespace")
        pod_spec = cj.get("spec", {}).get("jobTemplate", {}).get("spec", {}).get("template", {}).get("spec", {})
        gc = next((c for c in (pod_spec.get("containers") or []) if c.get("name") == "registry-gc"), None)
        if gc is None or "garbage-collect" not in " ".join(gc.get("command", [])):
            errors.append("registry retention CronJob missing registry-gc container running /bin/registry garbage-collect")
        if "registry-claim" not in yaml.safe_dump(pod_spec.get("volumes", [])):
            errors.append("registry retention CronJob must mount the registry-claim PVC")
        init_names = {c.get("name") for c in (pod_spec.get("initContainers") or [])}
        if not {"quiesce-ci-writer", "restore-ci-writer"} <= init_names:
            errors.append("registry retention CronJob must quiesce and restore the CI writer around GC")
if "registry-retention-cronjob.yaml" not in read("scripts/deploy-k8s.sh"):
    errors.append("scripts/deploy-k8s.sh must apply the registry retention CronJob")

# 3. PgBackRest cipher stability + sidecar self-heal (runbook fix 4).
bao = read("scripts/init-openbao.sh")
if "read_bao_kv_field" not in bao or "secret/oci-dev/config" not in bao:
    errors.append("init-openbao.sh must read PGBACKREST_REPO1_CIPHER_PASS from OpenBao KV first (7.68 cipher stability)")
for pg in ("k8s/oci-core/postgres-core.yaml", "k8s/oci-dev/postgres-dev.yaml", "k8s/oci-internal/postgres-internal.yaml"):
    body = read(pg)
    if "repair_stanza" not in body:
        errors.append(f"{pg} pgbackrest sidecar missing automatic stanza-repair (7.68)")
    if "PGBACKREST_STANZA_REPAIR" not in body:
        errors.append(f"{pg} stanza-repair must be gated behind explicit PGBACKREST_STANZA_REPAIR authorization (7.68)")
    if "-quarantine-" not in body:
        errors.append(f"{pg} stanza-repair must quarantine repository objects before deleting them (7.68)")
    if "ephemeral-storage" not in body:
        errors.append(f"{pg} missing ephemeral-storage requests/limits (7.68)")

# 4. Ephemeral-storage bounds on the forgejo-runner growth source (runbook fix 5).
runner = read("k8s/oci-internal/forgejo-runner.yaml")
if runner.count("ephemeral-storage") < 4:
    errors.append("forgejo-runner.yaml must bound ephemeral-storage on runner and daemon containers (7.68)")

# 5. Host-level recovery path (runbook fix 6 + README scope item 4).
rec = "scripts/recover-node-disk.sh"
if not os.path.isfile(rec):
    errors.append(f"{rec} missing (7.68 host-level disk recovery)")
elif not os.access(rec, os.X_OK):
    errors.append(f"{rec} must be executable")
rb = read("docs/runbooks/test-node-disk-maintenance.md")
if "recover-node-disk" not in rb:
    errors.append("test-node-disk-maintenance runbook must document scripts/recover-node-disk.sh")
if "## 5. Host-Level" not in rb:
    errors.append("test-node-disk-maintenance runbook missing section 5 host-level recovery path")
if "lvextend -l +100%FREE" not in rb:
    errors.append("test-node-disk-maintenance runbook section 3.2 must document the one-time lvextend -l +100%FREE expansion")
if "not** yet implemented" in rb:
    errors.append("runbook still claims the remediation items are not implemented")

# 6. Loki retention + promtail positions persistence (2026-12-13 disk-regrowth fix).
loki_body = read("k8s/logging/loki.yaml")
if "retention_enabled: true" not in loki_body:
    errors.append("loki.yaml compactor must enable retention (retention_enabled: true)")
if "retention_period:" not in loki_body:
    errors.append("loki.yaml must configure retention_period (under limits_config for Loki 2.9; the compactor rejects it there)")
pt_body = read("k8s/logging/promtail.yaml")
if "filename: /tmp/positions.yaml" in pt_body:
    errors.append("promtail positions must not live in container /tmp — every OOM restart loses them and re-ingests all logs")
if "positions-volume" not in pt_body:
    errors.append("promtail.yaml must persist positions on a mounted volume")

# 7. PgBackRest sidecar repair-path correctness + Garage bootstrap idempotency
#    (2026-12-13 postgres-internal-0 crashloop fix: the backup-scoped Garage
#    key had no oci-backups permission, stanza-create errors were swallowed,
#    the repair S3 client never sent its Authorization header, and the repair
#    trigger fired on healthy transient info statuses).
for pg in ("k8s/oci-core/postgres-core.yaml", "k8s/oci-dev/postgres-dev.yaml", "k8s/oci-internal/postgres-internal.yaml"):
    body = read(pg)
    if '$send{"authorization"} = $auth;' not in body:
        errors.append(f"{pg} stanza-repair S3 client must send the computed SigV4 authorization header (anonymous requests get 403)")
    if "stanza_repo_corrupt" not in body:
        errors.append(f"{pg} repair triggers must gate on stanza_repo_corrupt (explicit repo errors only), not any non-zero info status")
    if "stanza-create error detail" not in body:
        errors.append(f"{pg} stanza-create retry loop must surface the underlying error output (a 403 was hidden for 44h by silent retries)")
for gr in ("k8s/oci-core/garage.yaml", "k8s/oci-dev/garage.yaml"):
    gbody = read(gr)
    if "existing[bucket] = bid" not in gbody:
        errors.append(f"{gr} bootstrap must track newly created bucket ids (a stale map skips the backup-key allow)")
    if 'sys.exit(f"Backup key import failed' not in gbody:
        errors.append(f"{gr} bootstrap must fail loudly on backup-key import errors other than 409 and still grant the bucket allow on 409")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 17 storage durability contracts verified.")
PY
then
  failed=1
fi

# 42. Verify Phase 13 (7.53) ZITADEL OIDC Authorization Code + PKCE customer login contracts
echo "Verifying Phase 13 (7.53) ZITADEL OIDC customer login contracts..."
for pat_file in \
  "internal/app/customerbff/oidc.go:oauth/v2/authorize" \
  "internal/app/customerbff/oidc.go:oauth/v2/token" \
  "internal/app/customerbff/oidc.go:oidc/v1/userinfo" \
  "internal/app/customerbff/oidc.go:oidc/v1/end_session" \
  "internal/app/customerbff/oidc.go:code_challenge_method" \
  "internal/app/customerbff/oidc.go:/api/v1/customer/auth/oidc/login" \
  "internal/app/customerbff/oidc.go:/api/v1/customer/auth/oidc/callback" \
  "internal/app/customerbff/oidc_handlers.go:__Host-customer-session" \
  "internal/app/customerbff/auth_handlers.go:self-asserted login is disabled in production" \
  "internal/app/customerbff/router.go:oidcLoginPath" \
  "internal/app/customerbff/router.go:oidcCallbackPath" \
  "internal/app/customerbff/router.go:With(csrfMiddleware).Post(" \
  "k8s/oci-core/oci-customer-bff.yaml:ZITADEL_ISSUER" \
  "k8s/oci-core/oci-customer-bff.yaml:https://auth.oci.local" \
  "k8s/oci-core/oci-customer-bff.yaml:ZITADEL_CLIENT_ID" \
  "k8s/oci-core/oci-customer-bff.yaml:ZITADEL_CLIENT_SECRET" \
  "k8s/oci-dev/oci-customer-bff.yaml:ZITADEL_ISSUER" \
  "k8s/oci-dev/oci-customer-bff.yaml:https://dev.auth.oci.local" \
  "k8s/oci-dev/oci-customer-bff.yaml:ZITADEL_CLIENT_ID" \
  "k8s/oci-dev/oci-customer-bff.yaml:ZITADEL_CLIENT_SECRET" \
  "scripts/bootstrap-zitadel-oidc.sh:arthur@oci.local" \
  "scripts/bootstrap-zitadel-oidc.sh:chloe@oci.local" \
  "scripts/bootstrap-zitadel-oidc.sh:018e0000-0000-7000-8000-000000000099" \
  "scripts/bootstrap-zitadel-oidc.sh:018e0000-0000-7000-8000-000000000098" \
  "scripts/bootstrap-zitadel-oidc.sh:ZITADEL_CLIENT_ID" \
  "scripts/bootstrap-zitadel-oidc.sh:ZITADEL_CLIENT_SECRET" \
  "scripts/bootstrap-zitadel-oidc.sh:oci-core/config" \
  "scripts/bootstrap-zitadel-oidc.sh:oci-dev/config" \
  "web/customer-portal/src/App.vue:startOidcLogin" \
  "web/customer-portal/src/App.vue:full_name" \
  "web/customer-portal/src/App.vue:bank_public_token" \
  "web/customer-portal/src/App.vue:/api/v1/customer/auth/oidc/login"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 13 (7.53) symbol: $fpat"
    failed=1
  fi
done
# The 1-click persona bypass must be gone: no "Switch Persona" button and no
# direct self-asserted login call from the customer portal.
if grep -q "Switch Persona" web/customer-portal/src/App.vue; then
  echo "ERROR: web/customer-portal/src/App.vue still renders the 1-click Switch Persona bypass"
  failed=1
fi
if grep -q "auth/login" web/customer-portal/src/App.vue; then
  echo "ERROR: web/customer-portal/src/App.vue still calls the self-asserted /auth/login endpoint"
  failed=1
fi
if ! python3 - <<'PY'
import os, re, sys

errors = []

def read(path):
    if not os.path.isfile(path):
        errors.append(f"{path} missing")
        return ""
    with open(path) as f:
        return f.read()

rec = "scripts/bootstrap-zitadel-oidc.sh"
if not os.path.isfile(rec):
    errors.append(f"{rec} missing (7.53 ZITADEL OIDC bootstrap)")
elif not os.access(rec, os.X_OK):
    errors.append(f"{rec} must be executable")

# __Host-customer-session must be Secure: true wherever the OIDC/login path
# writes it (RFC 6265bis; browsers drop non-Secure __Host cookies).
oh = read("internal/app/customerbff/oidc_handlers.go")
m = re.search(r"func \(b \*CustomerBFF\) setCustomerSessionCookies\(.*?\n}", oh, re.S)
if not m:
    errors.append("oidc_handlers.go missing setCustomerSessionCookies")
elif "Secure:   true" not in m.group(0) or "__Host-customer-session" not in m.group(0):
    errors.append("setCustomerSessionCookies must set Secure: true on __Host-customer-session")

# The shared double-submit CSRF cookie must be Secure as well.
mw = read("pkg/session/middleware.go")
m = re.search(r"func SetCSRFCookie\(.*?\n}", mw, re.S)
if not m or "Secure:   true" not in m.group(0):
    errors.append("pkg/session SetCSRFCookie must mark the CSRF cookie Secure")

# Offline verification gate: the customerbff unit tests must cover state/PKCE
# exchange, single-use state, production login rejection, and Valkey-backed
# token storage with zero JWT exposure to the browser.
ot = read("internal/app/customerbff/oidc_test.go")
for fn in ("TestOIDCLoginRedirectsToZitadelWithStateAndPKCE",
           "TestOIDCCallbackFullPKCEFlow",
           "TestOIDCCallbackStateIsSingleUse",
           "TestSelfAssertedLoginRejectedInProduction",
           "TestRegisterSetsSecureHostCookie",
           "TestOIDCLogoutRequiresCSRFAndClearsTokens"):
    if f"func {fn}(" not in ot:
        errors.append(f"oidc_test.go missing {fn} (7.53 verification gate)")
vt = read("internal/app/customerbff/oidc_valkey_store_test.go")
for fn in ("TestValkeyOIDCStoreStateAndTokensWithMockValkey",
           "TestOIDCCallbackWithValkeyStoresExposesNoTokens"):
    if f"func {fn}(" not in vt:
        errors.append(f"oidc_valkey_store_test.go missing {fn} (7.53 Valkey token storage gate)")

# Client credentials are optional secretKeyRefs so the BFF fails safe (OIDC
# disabled, self-asserted login still blocked) until the bootstrap runs.
for ns in ("oci-core", "oci-dev"):
    bff = read(f"k8s/{ns}/oci-customer-bff.yaml")
    for key in ("ZITADEL_CLIENT_ID", "ZITADEL_CLIENT_SECRET"):
        km = re.search(rf"- name: {key}\n(?:.*\n)*? +optional: (\w+)", bff)
        if not km:
            errors.append(f"k8s/{ns}/oci-customer-bff.yaml missing optional secretKeyRef for {key}")
        elif km.group(1) != "true":
            errors.append(f"k8s/{ns}/oci-customer-bff.yaml {key} secretKeyRef must be optional: true (fail-safe)")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 13 (7.53) ZITADEL OIDC customer login contracts verified.")
PY
then
  failed=1
fi

# 43. Verify Phase 13 (7.54) Employee Portal Forgejo OAuth2 / Double-Submit CSRF / Live Backtesting contracts
echo "Verifying Phase 13 (7.54) Employee Portal auth/CSRF/backtest contracts..."
for pat_file in \
  "internal/app/employeebff/forgejo_oauth.go:/login/oauth/authorize" \
  "internal/app/employeebff/forgejo_oauth.go:/login/oauth/access_token" \
  "internal/app/employeebff/forgejo_oauth.go:/api/v1/employee/auth/forgejo/oidc/login" \
  "internal/app/employeebff/forgejo_oauth.go:/api/v1/employee/auth/forgejo/oidc/callback" \
  "internal/app/employeebff/auth_handlers.go:HandleForgejoOAuthLogin" \
  "internal/app/employeebff/auth_handlers.go:HandleForgejoOAuthCallback" \
  "internal/app/employeebff/auth_handlers.go:SetForgejoOAuth" \
  "cmd/employee-bff/main.go:FORGEJO_OAUTH_CLIENT_ID" \
  "cmd/employee-bff/main.go:FORGEJO_OAUTH_CLIENT_SECRET" \
  "cmd/employee-bff/main.go:EMPLOYEE_PORTAL_URL" \
  "k8s/oci-core/oci-employee-bff.yaml:FORGEJO_OAUTH_CLIENT_ID" \
  "k8s/oci-core/oci-employee-bff.yaml:FORGEJO_OAUTH_CLIENT_SECRET" \
  "k8s/oci-dev/oci-employee-bff.yaml:FORGEJO_OAUTH_CLIENT_ID" \
  "k8s/oci-dev/oci-employee-bff.yaml:FORGEJO_OAUTH_CLIENT_SECRET" \
  "scripts/provision-forgejo-oauth-app.sh:FORGEJO_OAUTH_CLIENT_ID" \
  "web/employee-portal/src/App.vue:apiFetch" \
  "web/employee-portal/src/App.vue:/api/v1/employee/auth/forgejo/oidc/login" \
  "web/employee-portal/src/App.vue:/api/v1/core-invest/backtesting/runs"; do
  fpath="${pat_file%%:*}"
  fpat="${pat_file#*:}"
  if [ ! -f "$fpath" ] || ! grep -q "$fpat" "$fpath"; then
    echo "ERROR: $fpath missing expected Phase 13 (7.54) symbol: $fpat"
    failed=1
  fi
done
if [ ! -x scripts/provision-forgejo-oauth-app.sh ]; then
  echo "ERROR: scripts/provision-forgejo-oauth-app.sh must exist and be executable"
  failed=1
fi
if ! python3 - <<'PY'
import os, re, sys

errors = []

def read(path):
    if not os.path.isfile(path):
        errors.append(f"{path} missing")
        return ""
    with open(path) as f:
        return f.read()

app = read("web/employee-portal/src/App.vue")

# Shared double-submit CSRF boundary: every mutating portal call routes through
# apiFetch, which attaches same-origin credentials and the X-CSRF-Token header.
af = re.search(r"async function apiFetch\(.*?\n}", app, re.S)
if not af:
    errors.append("App.vue missing the apiFetch shared fetch wrapper (7.54)")
else:
    body = af.group(0)
    if "X-CSRF-Token" not in body:
        errors.append("apiFetch must attach the X-CSRF-Token header (7.54)")
    if "credentials: 'same-origin'" not in body:
        errors.append("apiFetch must send same-origin credentials (7.54)")

# Offline gate: no raw fetch( may issue a mutating method outside apiFetch, so
# every POST/PUT/PATCH/DELETE carries the double-submit CSRF token.
MUT = re.compile(r"method:\s*['\"](?:POST|PUT|PATCH|DELETE)['\"]", re.I)
for m in re.finditer(r"(?<![A-Za-z])fetch\(", app):
    window = app[m.start():m.start() + 300]
    if MUT.search(window):
        errors.append("raw fetch( with a mutating method found; route mutations through apiFetch (7.54)")

# Offline gate: the backtest must hit the real BFF endpoint with no Math.random
# simulation mock remaining.
rb = re.search(r"async function runBacktest\(.*?\n}", app, re.S)
if not rb:
    errors.append("App.vue missing runBacktest (7.54)")
else:
    rbbody = rb.group(0)
    if "Math.random" in rbbody:
        errors.append("runBacktest still contains a Math.random backtest mock (7.54)")
    if "/api/v1/core-invest/backtesting/runs" not in rbbody:
        errors.append("runBacktest must call the real backtesting endpoint (7.54)")

# Offline gate: employeebff unit tests must cover the OAuth2 flow, one-time
# state, CSRF cookie seeding, and double-submit CSRF enforcement.
ot = read("internal/app/employeebff/forgejo_oauth_test.go")
for fn in ("TestForgejoOAuthConfigAuthorizeURL",
           "TestForgejoStateStoreRoundTripAndOneTimeUse",
           "TestHandleForgejoOAuthLoginRedirectsAndPersistsState",
           "TestHandleForgejoOAuthCallbackHappyPath",
           "TestHandleForgejoOAuthCallbackStateReplay",
           "TestEstablishForgejoSessionSeedsCSRFCookie",
           "TestCSRFProtectMiddlewareDoubleSubmit",
           "TestRegisterAuthRoutesIncludesOAuthEndpoints"):
    if f"func {fn}(" not in ot:
        errors.append(f"forgejo_oauth_test.go missing {fn} (7.54 verification gate)")

# OAuth client credentials are optional secretKeyRefs so the BFF fails safe
# (OAuth endpoints return 503) until scripts/provision-forgejo-oauth-app.sh runs.
for ns in ("oci-core", "oci-dev"):
    bff = read(f"k8s/{ns}/oci-employee-bff.yaml")
    for key in ("FORGEJO_OAUTH_CLIENT_ID", "FORGEJO_OAUTH_CLIENT_SECRET"):
        idx = bff.find(f"- name: {key}\n")
        if idx == -1:
            errors.append(f"k8s/{ns}/oci-employee-bff.yaml missing env {key}")
            continue
        om = re.search(r"optional:\s*(\w+)", bff[idx:idx + 300])
        if not om:
            errors.append(f"k8s/{ns}/oci-employee-bff.yaml missing optional secretKeyRef for {key}")
        elif om.group(1) != "true":
            errors.append(f"k8s/{ns}/oci-employee-bff.yaml {key} secretKeyRef must be optional: true (fail-safe)")

# Production employee-bff must set ENV: "production" so self-asserted login stays disabled.
prod_emp_bff = read("k8s/oci-core/oci-employee-bff.yaml")
if not re.search(r'-\s*name:\s*ENV\s*\n\s*value:\s*"?production"?', prod_emp_bff):
    errors.append('k8s/oci-core/oci-employee-bff.yaml must set ENV: "production" (7.54)')

# All 3 Backtesting Workbench strategies must be seeded in all 3 bootstrap SQL copies.
for sql_path in (
    "scripts/init.sql",
    "k8s/oci-core/postgres-core-configmap.yaml",
    "k8s/oci-dev/postgres-dev-configmap.yaml",
):
    sql_txt = read(sql_path)
    for strat in (
        "Garfield Zoomies Multiplier",
        "Nap-time Hedging Strategy",
        "Tail Flick Volatility Scalper",
    ):
        if strat not in sql_txt:
            errors.append(f"{sql_path} missing allocation strategy seed '{strat}' (7.54)")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 13 (7.54) Employee Portal auth/CSRF/backtest contracts verified.")
PY
then
  failed=1
fi

# 47. Verify Phase 13 (7.55) live COTS API provisioning & zero static secrets
echo "Verifying Phase 13 (7.55) COTS provisioning and zero-static-secret contracts..."
if [ ! -x scripts/bootstrap-cots-tokens.sh ]; then
  echo "ERROR: scripts/bootstrap-cots-tokens.sh must exist and be executable (7.55)"
  failed=1
fi
if ! grep -q "saga.NewSnipeITHardwareAdapter(snipeit.NewClient(" cmd/internal-bll/main.go; then
  echo "ERROR: cmd/internal-bll/main.go must wire a live SnipeITHardwareAdapter (no nil HardwareClient) (7.55)"
  failed=1
fi
if ! python3 - <<'PY'
import glob, os, re, sys

errors = []

def read(path):
    if not os.path.isfile(path):
        errors.append(f"{path} missing")
        return ""
    with open(path) as f:
        return f.read()

# Live COTS credentials must be projected as optional secretKeyRefs so the
# internal BLL fails safe (clients stay nil) until the bootstrap mints them.
COTS_KEYS = ("FRAPPE_API_KEY", "FRAPPE_API_SECRET", "FORGEJO_API_TOKEN",
             "SNIPEIT_API_TOKEN", "SNIPEIT_DEPLOY_ASSET_ID")
for ns in ("oci-core", "oci-dev"):
    bll = read(f"k8s/{ns}/bll-services.yaml")
    for key in COTS_KEYS:
        idx = bll.find(f"- name: {key}\n")
        if idx == -1:
            errors.append(f"k8s/{ns}/bll-services.yaml missing env {key} (7.55)")
            continue
        om = re.search(r"optional:\s*(\w+)", bll[idx:idx + 300])
        if not om:
            errors.append(f"k8s/{ns}/bll-services.yaml missing optional secretKeyRef for {key} (7.55)")
        elif om.group(1) != "true":
            errors.append(f"k8s/{ns}/bll-services.yaml {key} secretKeyRef must be optional: true (fail-safe, 7.55)")

# Zero static secrets: no inline plaintext credential values may remain in
# k8s/oci-core, k8s/oci-dev, k8s/monitoring, or k8s/external-sim. Everything
# flows from OpenBao KV-v2 through External Secrets Operator.
SECRET_ENV = re.compile(r"(PASSWORD|SECRET|TOKEN|API_KEY|API_SECRET|ACCESS_KEY|MASTER_KEY|MASTERKEY)$")
AMQP_CRED = re.compile(r'value:\s*"amqp://[^"\s]+:[^"\s]+@')
LITERALS = ("CK_OCI_TEST_KEY_01", "SK_OCI_TEST_SECRET_01", "client_oci_sim_01",
            "sec_oci_sim_test_8829", "oci_admin_pass", "oci_rabbit_pass",
            "oci_meilisearch_master_key_32bytes")
dirs = ("k8s/oci-core", "k8s/oci-dev", "k8s/monitoring", "k8s/external-sim")
for d in dirs:
    for path in sorted(glob.glob(f"{d}/*.yaml")):
        with open(path) as f:
            lines = f.readlines()
        for i, line in enumerate(lines):
            m = re.match(r'^\s*- name: ([A-Za-z_][A-Za-z0-9_]*)\s*$', line)
            if m and SECRET_ENV.search(m.group(1)):
                # the value must come from a secretKeyRef, never inline
                nxt = lines[i + 1] if i + 1 < len(lines) else ""
                if re.match(r"^\s*value:", nxt):
                    errors.append(f"{path}:{i + 1} inline plaintext value for {m.group(1)}; use secretKeyRef (7.55)")
            for lit in LITERALS:
                if lit in line:
                    errors.append(f"{path}:{i + 1} contains known plaintext secret literal (7.55)")
            if AMQP_CRED.search(line):
                errors.append(f"{path}:{i + 1} inline amqp credentials; source RABBITMQ_URL from OpenBao (7.55)")
        text = "".join(lines)
        if re.search(r"^kind: Secret$", text, re.M):
            errors.append(f"{path} still defines a static kind: Secret (7.55 zero-static-secrets)")

# The monitoring and external-sim planes need their own namespace-scoped
# SecretStores plus ExternalSecrets so no plaintext Secret manifests remain.
stores = read("k8s/oci-core/external-secrets-stores.yaml")
for ns in ("monitoring", "external-sim"):
    if f"namespace: {ns}" not in stores:
        errors.append(f"external-secrets-stores.yaml missing SecretStore/SA for namespace {ns} (7.55)")
mon_es = read("k8s/monitoring/monitoring-secrets.yaml")
for name in ("meili-metrics-secret", "grafana-secrets"):
    if f"name: {name}" not in mon_es or "kind: ExternalSecret" not in mon_es:
        errors.append(f"k8s/monitoring/monitoring-secrets.yaml missing ExternalSecret {name} (7.55)")
sim_es = read("k8s/external-sim/external-secrets.yaml")
for name in ("external-sim-core-config", "external-sim-dev-config"):
    if f"name: {name}" not in sim_es:
        errors.append(f"k8s/external-sim/external-secrets.yaml missing ExternalSecret {name} (7.55)")
# The external-sim SecretStore role must be scoped to the dedicated
# external-sim KV namespace: selecting individual ExternalSecret properties
# does not restrict OpenBao permissions, so the policy itself is the boundary.
for script in ("scripts/init-openbao.sh", "scripts/bootstrap-cots-tokens.sh"):
    body = read(script)
    m = re.search(r"eso-sim-reader[^\n]*<<'HCL'[^\n]*\n(.*?)\nHCL", body, re.S)
    policy = m.group(1) if m else ""
    if 'path "secret/data/external-sim/*"' not in policy:
        errors.append(f"{script} eso-sim-reader policy must grant secret/data/external-sim/* (7.55)")
    if "secret/data/oci-core" in policy or "secret/data/oci-dev" in policy:
        errors.append(f"{script} eso-sim-reader policy must not grant per-env config paths (7.55)")
for key in ("external-sim/core", "external-sim/dev"):
    if f"key: {key}" not in sim_es:
        errors.append(f"k8s/external-sim/external-secrets.yaml must source the dedicated {key} KV path (7.55)")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 13 (7.55) COTS provisioning and zero-static-secret contracts verified.")
PY
then
  failed=1
fi

# 48. Verify Phase 14 (7.56) Grafana HTTPS Route, Zero-Trust NetworkPolicy & 4 Provisioned Dashboards
echo "Verifying Phase 14 (7.56) Grafana dashboards, datasource UIDs, HTTPRoute & NetworkPolicy..."
if ! python3 - <<'PY'
import json, os, sys, yaml

errors = []

# 1. Verify Grafana HTTPRoute and dashboard provider in k8s/monitoring/grafana.yaml
gdocs = [d for d in yaml.safe_load_all(open("k8s/monitoring/grafana.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
ds_cm = next((d for d in gdocs if d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "grafana-datasources"), None)
prov_cm = next((d for d in gdocs if d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "grafana-dashboard-provider"), None)
route = next((d for d in gdocs if d.get("kind") == "HTTPRoute" and d.get("metadata", {}).get("name") == "grafana-http-route"), None)

if not ds_cm:
    errors.append("k8s/monitoring/grafana.yaml missing grafana-datasources ConfigMap")
if not prov_cm:
    errors.append("k8s/monitoring/grafana.yaml missing grafana-dashboard-provider ConfigMap (7.56)")
if not route:
    errors.append("k8s/monitoring/grafana.yaml missing HTTPRoute grafana-http-route (7.56)")
else:
    hosts = route.get("spec", {}).get("hostnames", [])
    if "grafana.oci.local" not in hosts:
        errors.append(f"grafana-http-route must expose grafana.oci.local, got {hosts}")

valid_ds_uids = {"-- Grafana --"}
if ds_cm:
    ds_cfg = yaml.safe_load(ds_cm.get("data", {}).get("datasources.yaml", "")) or {}
    for ds in ds_cfg.get("datasources", []) or []:
        if ds.get("uid"):
            valid_ds_uids.add(ds["uid"])

# 2. Verify zero-trust grafana-network-policy in k8s/monitoring/network-policies.yaml
np_path = "k8s/monitoring/network-policies.yaml"
if not os.path.isfile(np_path):
    errors.append(f"{np_path} missing (7.56)")
else:
    np_docs = [d for d in yaml.safe_load_all(open(np_path, "r", encoding="utf-8")) if isinstance(d, dict) and d.get("kind") == "NetworkPolicy"]
    if not any(d.get("metadata", {}).get("name") == "grafana-network-policy" for d in np_docs):
        errors.append(f"{np_path} missing grafana-network-policy (7.56)")

# 3. Validate JSON syntax, unique UIDs, panel count, and datasource UIDs across all 4 dashboards
expected_dashboards = {
    "k8s/monitoring/grafana-dashboard-red-latency.yaml": "oci-red-multi-tier",
    "k8s/monitoring/grafana-dashboard-zero-trust-waf.yaml": "oci-zero-trust-security",
    "k8s/monitoring/grafana-dashboard-quant-feline.yaml": "oci-quant-zoomie-habitat",
    "k8s/monitoring/grafana-dashboard-stateful-data.yaml": "oci-stateful-data-plane",
}

def check_ds_uids(node, path, ctx_label):
    if isinstance(node, dict):
        ds = node.get("datasource")
        if isinstance(ds, dict) and "uid" in ds:
            if ds["uid"] not in valid_ds_uids:
                errors.append(f"{path} ({ctx_label}) references unknown datasource uid {ds['uid']!r}; valid={sorted(valid_ds_uids)}")
        for k, v in node.items():
            check_ds_uids(v, path, f"{ctx_label}.{k}")
    elif isinstance(node, list):
        for idx, item in enumerate(node):
            check_ds_uids(item, path, f"{ctx_label}[{idx}]")

seen_uids = set()
for path, expected_uid in expected_dashboards.items():
    if not os.path.isfile(path):
        errors.append(f"Missing provisioned Grafana dashboard ConfigMap: {path}")
        continue
    docs = [d for d in yaml.safe_load_all(open(path, "r", encoding="utf-8")) if isinstance(d, dict) and d.get("kind") == "ConfigMap"]
    if not docs:
        errors.append(f"{path} must define a ConfigMap")
        continue
    data = docs[0].get("data", {}) or {}
    json_keys = [k for k in data if k.endswith(".json")]
    if not json_keys:
        errors.append(f"{path} ConfigMap missing .json dashboard payload")
        continue
    for jk in json_keys:
        try:
            dash = json.loads(data[jk])
        except Exception as exc:
            errors.append(f"{path}/{jk} invalid JSON: {exc}")
            continue
        uid = dash.get("uid", "")
        if uid != expected_uid:
            errors.append(f"{path}/{jk} expected uid {expected_uid!r}, got {uid!r}")
        if uid in seen_uids:
            errors.append(f"Duplicate dashboard uid {uid!r} in {path}")
        seen_uids.add(uid)
        panels = dash.get("panels", []) or []
        if len(panels) < 4:
            errors.append(f"{path}/{jk} expected at least 4 panels, found {len(panels)}")
        check_ds_uids(dash, path, jk)

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print(f"Phase 14 (7.56) Grafana route, NetworkPolicy & {len(expected_dashboards)} provisioned dashboards verified.")
PY
then
  failed=1
fi

# 49. Verify Phase 14 (7.57) Alertmanager Routing, Phase 8-11 Prometheus Coverage & Gatus Probes
echo "Verifying Phase 14 (7.57) Alertmanager routing, Prometheus scrapes/alerts & Gatus probes..."
if ! python3 - <<'PY'
import os, sys, yaml

errors = []

# 1. Verify Alertmanager manifest & routing config
am_path = "k8s/monitoring/alertmanager.yaml"
if not os.path.isfile(am_path):
    errors.append(f"Missing {am_path} (7.57)")
else:
    am_docs = [d for d in yaml.safe_load_all(open(am_path, "r", encoding="utf-8")) if isinstance(d, dict)]
    am_cm = next((d for d in am_docs if d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "alertmanager-config"), None)
    if not am_cm:
        errors.append(f"{am_path} missing alertmanager-config ConfigMap")
    else:
        am_cfg = yaml.safe_load(am_cm.get("data", {}).get("alertmanager.yml", "")) or {}
        if am_cfg.get("global", {}).get("smtp_smarthost") != "mailpit-service.oci-internal.svc.cluster.local:1025":
            errors.append("alertmanager.yml must route SMTP to mailpit-service.oci-internal.svc.cluster.local:1025")
        receivers = {r.get("name"): r for r in (am_cfg.get("receivers") or []) if isinstance(r, dict)}
        crit = receivers.get("critical-oncall")
        if not crit:
            errors.append("alertmanager.yml missing critical-oncall receiver")
        else:
            wh_urls = [w.get("url", "") for w in (crit.get("webhook_configs") or [])]
            if not any("oci-employee-bff-service.oci-core.svc.cluster.local:8081" in u for u in wh_urls):
                errors.append("alertmanager.yml critical-oncall missing Employee BFF webhook URL")
            if not any("oci-pebble-proxy-service.oci-core.svc.cluster.local:8082" in u for u in wh_urls):
                errors.append("alertmanager.yml critical-oncall missing Pebble Proxy webhook URL")
            for w in (crit.get("webhook_configs") or []):
                if not (w.get("http_config", {}).get("authorization", {}).get("credentials_file")):
                    errors.append(f"alertmanager.yml webhook {w.get('url')} must authenticate via credentials_file")

# 2. Verify Prometheus Alertmanager wiring, Phase 8-11 scrape jobs & alert rules
p_docs = [d for d in yaml.safe_load_all(open("k8s/monitoring/prometheus.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
p_cm = next((d for d in p_docs if d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "prometheus-config"), None)
if not p_cm:
    errors.append("prometheus.yaml missing prometheus-config ConfigMap")
else:
    p_cfg = yaml.safe_load(p_cm.get("data", {}).get("prometheus.yml", "")) or {}
    am_targets = []
    for am in (p_cfg.get("alerting", {}) or {}).get("alertmanagers", []) or []:
        for sc in am.get("static_configs", []) or []:
            am_targets.extend(sc.get("targets", []) or [])
    if "alertmanager-service.monitoring.svc.cluster.local:9093" not in am_targets:
        errors.append("prometheus.yml missing alertmanager-service.monitoring.svc.cluster.local:9093 target")

    jobs = {j.get("job_name") for j in (p_cfg.get("scrape_configs") or []) if isinstance(j, dict)}
    for req_job in ("alertmanager", "envoy-gateway-control-plane", "envoy-proxy", "pgbouncer", "garage", "openbao", "external-secrets"):
        if req_job not in jobs:
            errors.append(f"prometheus.yml missing Phase 14 scrape job: {req_job}")

    rules_doc = yaml.safe_load(p_cm.get("data", {}).get("alert_rules.yml", "")) or {}
    alert_names = set()
    for g in rules_doc.get("groups", []) or []:
        for r in g.get("rules", []) or []:
            if r.get("alert"):
                alert_names.add(r["alert"])
    for req_alert in (
        "EnvoyGatewayHigh5xxRate",
        "EnvoyXDSUpdateRejected",
        "PgBouncerClientWaitingQueue",
        "PgBouncerPoolSaturation",
        "GarageS3DownOrUnhealthy",
        "GarageS3APIErrorSpike",
        "OpenBaoSealedOrUnavailable",
        "ExternalSecretSyncFailure",
        "CorazaWAFAttackSpike",
        "OPAAuthzDenialSpike",
    ):
        if req_alert not in alert_names:
            errors.append(f"prometheus.yaml alert_rules.yml missing Phase 14 alert rule: {req_alert}")

# 3. Verify PgBouncer exporter sidecar & OpenBao Prometheus telemetry
for pgb in ("k8s/oci-core/pgbouncer.yaml", "k8s/oci-dev/pgbouncer.yaml", "k8s/oci-internal/pgbouncer.yaml"):
    txt = open(pgb, "r", encoding="utf-8").read()
    if "pgbouncer-exporter" not in txt or "containerPort: 9127" not in txt:
        errors.append(f"{pgb} missing pgbouncer-exporter sidecar on port 9127 (7.57)")
if "unauthenticated_metrics_access" not in open("k8s/oci-core/openbao.yaml", "r", encoding="utf-8").read():
    errors.append("k8s/oci-core/openbao.yaml missing Prometheus telemetry configuration (7.57)")

# 4. Verify all 6 new Gatus probes
g_docs = [d for d in yaml.safe_load_all(open("k8s/monitoring/gatus.yaml", "r", encoding="utf-8")) if isinstance(d, dict)]
g_cm = next((d for d in g_docs if d.get("kind") == "ConfigMap" and d.get("metadata", {}).get("name") == "gatus-config"), None)
if not g_cm:
    errors.append("k8s/monitoring/gatus.yaml missing gatus-config ConfigMap")
else:
    g_cfg = yaml.safe_load(g_cm.get("data", {}).get("config.yaml", "")) or {}
    ep_names = {e.get("name") for e in (g_cfg.get("endpoints") or []) if isinstance(e, dict)}
    for req_ep in (
        "mailpit-smtp-sandbox",
        "grafana-observability",
        "openbao-secrets-engine",
        "garage-object-storage",
        "pgbouncer-connection-pool",
        "oci-edge-gateway",
    ):
        if req_ep not in ep_names:
            errors.append(f"k8s/monitoring/gatus.yaml missing Phase 14 probe: {req_ep}")

if errors:
    for e in errors:
        print("ERROR:", e)
    sys.exit(1)
print("Phase 14 (7.57) Alertmanager, Prometheus Phase 8-11 coverage & Gatus probes verified.")
PY
then
  failed=1
fi

# 50. Verify Flutter & Pebble Defect Remediations & CI Test Gates
echo "Verifying Flutter & Pebble defect invariants and CI test gates..."
if grep -q "mobile-field-app-csrf" mobile/flutter_app/lib/services/api_service.dart; then
  echo "ERROR: mobile/flutter_app/lib/services/api_service.dart must not hardcode mobile-field-app-csrf"
  failed=1
fi
if grep -q "firmware/ota-jobs" mobile/flutter_app/lib/services/api_service.dart; then
  echo "ERROR: mobile/flutter_app/lib/services/api_service.dart must use /facilities/ota/jobs, not /facilities/firmware/ota-jobs"
  failed=1
fi
if grep -q "localhost:8082" embedded/pebble/src/pkjs/index.js; then
  echo "ERROR: embedded/pebble/src/pkjs/index.js must not hardcode localhost:8082"
  failed=1
fi
for ci_step_pat in "flutter analyze" "flutter test" "embedded/pebble && npm test"; do
  if ! grep -q "$ci_step_pat" .forgejo/workflows/ci.yaml; then
    echo "ERROR: .forgejo/workflows/ci.yaml missing required mobile/wearable test step: $ci_step_pat"
    failed=1
  fi
done
if ! (cd embedded/pebble && npm test >/dev/null 2>&1); then
  echo "ERROR: embedded/pebble unit tests (npm test) failed"
  failed=1
fi

# 51. Verify Phase 15 (7.58) Portal Vitest Suites, Dev E2E Provisioning & Playwright Suite
echo "Verifying Phase 15 (7.58) Vitest and Playwright E2E contracts..."
for req_file in \
  "web/customer-portal/src/lib/api.js" \
  "web/customer-portal/src/lib/api.test.js" \
  "web/customer-portal/src/App.test.js" \
  "web/employee-portal/src/lib/api.js" \
  "web/employee-portal/src/lib/api.test.js" \
  "web/employee-portal/src/App.test.js" \
  "scripts/provision-e2e-identities.sh" \
  "e2e/playwright.config.ts" \
  "e2e/global-setup.ts" \
  "e2e/tests/customer-auth.spec.ts" \
  "e2e/tests/employee-auth.spec.ts" \
  "e2e/tests/medical-hold-halt.spec.ts"; do
  if [ ! -f "$req_file" ]; then
    echo "ERROR: missing 7.58 E2E deliverable: $req_file"
    failed=1
  fi
done
if ! grep -q "vitest run" web/customer-portal/package.json || ! grep -q "vitest run" web/employee-portal/package.json; then
  echo "ERROR: both web portals must wire vitest run into package.json"
  failed=1
fi
if [ ! -x "scripts/provision-e2e-identities.sh" ] || ! grep -q -- "--auto" scripts/bootstrap-zitadel-oidc.sh; then
  echo "ERROR: scripts/provision-e2e-identities.sh must be executable and bootstrap-zitadel-oidc.sh must support --auto"
  failed=1
fi

# 52. Verify Phase 15 (7.59) Flutter Auth/CSRF/CA & Pebble Gateway Hardening
echo "Verifying Phase 15 (7.59) Mobile Auth/CA and Pebble Gateway Hardening..."
for req_file in \
  "mobile/flutter_app/lib/certs/oci_lan_root_ca.dart" \
  "mobile/flutter_app/lib/models/employee_session.dart" \
  "mobile/flutter_app/lib/services/cookie_jar.dart" \
  "mobile/flutter_app/lib/services/tls_client.dart" \
  "mobile/flutter_app/lib/views/login_screen.dart" \
  "mobile/flutter_app/lib/views/server_settings_screen.dart" \
  "cmd/pebble-proxy/auth.go" \
  "cmd/pebble-proxy/auth_test.go" \
  "e2e/tests/pebble-roundtrip.spec.ts"; do
  if [ ! -f "$req_file" ]; then
    echo "ERROR: missing 7.59 mobile/pebble deliverable: $req_file"
    failed=1
  fi
done
if ! grep -q "PEBBLE_GATEWAY_TOKEN" k8s/oci-core/oci-pebble-proxy.yaml || \
   ! grep -q "PEBBLE_GATEWAY_TOKEN" k8s/oci-dev/oci-pebble-proxy.yaml || \
   ! grep -q "PEBBLE_GATEWAY_TOKEN" scripts/init-openbao.sh; then
  echo "ERROR: PEBBLE_GATEWAY_TOKEN must be wired in manifests and scripts/init-openbao.sh"
  failed=1
fi
if ! grep -q '"lint"' embedded/pebble/package.json; then
  echo "ERROR: embedded/pebble/package.json missing lint script"
  failed=1
fi

# 53. Verify Phase 15 (7.60) Simulator Strict TLS & CI Playwright/HTTPS Gates
echo "Verifying Phase 15 (7.60) Simulator Strict TLS and CI Integration Gates..."
if ! grep -q "OCI_CA_CERT_FILE" simulation/client.go || ! grep -q '"ca-cert"' simulation/cmd/simulator/main.go; then
  echo "ERROR: simulator must support OCI_CA_CERT_FILE and -ca-cert for strict Envoy HTTPS verification"
  failed=1
fi
for ci_gate_pat in "npm run lint" "npx playwright test --list" "npx playwright test" "OCI_CA_CERT_FILE" "cosign-pub-dev-configmap.yaml"; do
  if ! grep -q "$ci_gate_pat" .forgejo/workflows/ci.yaml; then
    echo "ERROR: .forgejo/workflows/ci.yaml missing 7.60 gate requirement: $ci_gate_pat"
    failed=1
  fi
done

# 54. Verify Phase 15 (7.61) Demo Workstation Bootstrap, Hardware Walkthrough & Docs Sync
echo "Verifying Phase 15 (7.61) Demo Workstation Bootstrap, Walkthrough & Docs Sync..."
if [ ! -x "scripts/setup-demo-workstation.sh" ] || [ ! -x "scripts/check-markdown-links.sh" ]; then
  echo "ERROR: scripts/setup-demo-workstation.sh and scripts/check-markdown-links.sh must be executable"
  failed=1
fi
if [ ! -f "docs/DEMO_WALKTHROUGH.md" ]; then
  echo "ERROR: docs/DEMO_WALKTHROUGH.md is missing"
  failed=1
fi
if ! grep -q "DEMO_WALKTHROUGH.md" README.md || ! grep -q "DEMO_WALKTHROUGH.md" docs/README.md; then
  echo "ERROR: README.md and docs/README.md must link DEMO_WALKTHROUGH.md"
  failed=1
fi
if ! grep -q "^### 5\.34 " README.md; then
  echo "ERROR: README.md must promote Phase 15 into Section 5.34"
  failed=1
fi
if grep -q "^### Phase 15:" README.md; then
  echo "ERROR: README.md must remove completed Phase 15 section from Future Work (Section 7)"
  failed=1
fi
if ! ./scripts/check-markdown-links.sh; then
  echo "ERROR: scripts/check-markdown-links.sh reported broken markdown links"
  failed=1
fi

# 55. Verify Phase 16 (7.62-7.67) Edge AuthN/AuthZ, CSRF, Fail-Closed Secrets, Event Protocol & Hygiene
echo "Verifying Phase 16 (7.62-7.67) Edge AuthN/AuthZ, CSRF, Fail-Closed Secrets, Event Protocol & Hygiene..."
# No static kind: Secret manifests under k8s/ except *.template.yaml files.
while IFS= read -r secret_file; do
  echo "ERROR: static kind: Secret manifest must not be committed: $secret_file"
  failed=1
done < <(grep -rl "^kind: Secret$" k8s/ --include="*.yaml" 2>/dev/null | grep -v '\.template\.yaml$' || true)
# init-openbao.sh must not fall back to well-known default credentials.
for bad_literal in "oci_secure_pass" "MasterKeyForZitadel32BytesLong" "oci_rabbit_pass" "oci_nextcloud_admin_pass" "OciHarborAdmin123"; do
  if grep -q "$bad_literal" scripts/init-openbao.sh; then
    echo "ERROR: scripts/init-openbao.sh contains hardcoded default credential: $bad_literal"
    failed=1
  fi
done
if grep -q "chimiddleware.RealIP" --include="*.go" -r .; then
  echo "ERROR: chimiddleware.RealIP must not be used; use cachevalkey.ClientIP trusted-proxy logic"
  failed=1
fi
for pat in "handleProtected" "CSRFProtectMiddleware" "searchCategories" "NewCompliantEventEnvelope"; do
  if ! grep -rq "$pat" internal/app/employeebff/ pkg/envelope/; then
    echo "ERROR: Phase 16 remediation missing: $pat"
    failed=1
  fi
done
if grep -q "evt-onboard-\|evt-offboard-\|evt-ts-\|evt-rep-\|evt-ota-" internal/saga/ internal/service/ internal/app/internalbll/ --include="*.go" -r; then
  echo "ERROR: non-UUIDv7 event IDs remain in production emitters"
  failed=1
fi
if ! grep -q "^### 5\.35 " README.md; then
  echo "ERROR: README.md must promote Phase 16 into Section 5.35"
  failed=1
fi
if grep -q "^### Phase 16:" README.md; then
  echo "ERROR: README.md must remove completed Phase 16 section from Future Work (Section 7)"
  failed=1
fi

# 56. Verify Phase 17 (7.68) Developer Guide, Local Compose Stack & Security Exceptions
echo "Verifying Phase 17 (7.68) Developer Guide, Local Compose Stack & Security Exceptions..."
for req_file in docs/developer-guide.md docker-compose.dev.yaml; do
  if [ ! -f "${req_file}" ]; then
    echo "ERROR: Phase 17 requires ${req_file}"
    failed=1
  fi
done
for compose_pat in "postgres:16-alpine" "valkey/valkey:7.2-alpine" "rabbitmq:3.13-management-alpine" "POSTGRES_USER: oci" "POSTGRES_PASSWORD: catnip" "POSTGRES_DB: oci" '"5432:5432"' '"6379:6379"' '"5672:5672"' '"15672:15672"'; do
  if ! grep -qF "${compose_pat}" docker-compose.dev.yaml 2>/dev/null; then
    echo "ERROR: docker-compose.dev.yaml missing expected default: ${compose_pat}"
    failed=1
  fi
done
for guide_pat in "Tier 1" "Tier 2" "Tier 3" "docker-compose.dev.yaml" "scripts/run-local-dev.sh" "seed-dev.sh" "dev.employee-bff.oci.local" "Local Security Exceptions" "sslmode=disable" "golangci-lint" "govulncheck" "semgrep --config .semgrep.yml" "gitleaks detect --no-git --config .gitleaks.toml"; do
  if ! grep -qF "${guide_pat}" docs/developer-guide.md 2>/dev/null; then
    echo "ERROR: docs/developer-guide.md missing expected content: ${guide_pat}"
    failed=1
  fi
done
if ! grep -q "developer-guide.md" docs/README.md; then
  echo "ERROR: docs/README.md must link docs/developer-guide.md in the onboarding list"
  failed=1
fi
if ! grep -q "docker compose -f docker-compose.dev.yaml" README.md; then
  echo "ERROR: README.md section 6.3 must reference docker-compose.dev.yaml"
  failed=1
fi
if ! grep -q "^### 5\.36 " README.md; then
  echo "ERROR: README.md must promote Phase 17 into Section 5.36"
  failed=1
fi
if grep -q "^### Phase 17:" README.md; then
  echo "ERROR: README.md must remove completed Phase 17 section from Future Work (Section 7)"
  failed=1
fi

# 57. Verify Phase 18 (7.69) Fuzzing, Fail-Closed Scanners, IaC/JS Analysis, Dependabot & Pre-Commit
echo "Verifying Phase 18 (7.69) Fuzzing, Fail-Closed Scanners, IaC/JS Analysis, Dependabot & Pre-Commit..."
for req_file in .github/dependabot.yml .pre-commit-config.yaml scripts/run-fuzz.sh scripts/check-changed-go.sh; do
  if [ ! -f "${req_file}" ]; then
    echo "ERROR: Phase 18 requires ${req_file}"
    failed=1
  fi
done
for fuzz_target in FuzzEventEnvelopeJSON FuzzNewEngineDirectives FuzzVerifyBlobSignature FuzzClientIP FuzzEvaluateWorkforce FuzzEvaluateTrading FuzzHandleForgejoLogin FuzzTimestampUnmarshal FuzzAssetAssignmentUnmarshal FuzzLoadConfig FuzzResolveDSN FuzzBuildRoleCreationSQL; do
  if ! grep -rq "func ${fuzz_target}(" --include='*_test.go' pkg/ internal/; then
    echo "ERROR: Phase 18 fuzz target missing: ${fuzz_target}"
    failed=1
  fi
done
if ! grep -q "run-fuzz.sh" .forgejo/workflows/ci.yaml; then
  echo "ERROR: Forgejo CI must run scripts/run-fuzz.sh"
  failed=1
fi
if grep -q "pip3 install.*semgrep.*|| true" .forgejo/workflows/ci.yaml; then
  echo "ERROR: Forgejo CI semgrep install must be fail-closed (no '|| true')"
  failed=1
fi
if grep -q 'if command -v semgrep' .forgejo/workflows/ci.yaml; then
  echo "ERROR: Forgejo CI semgrep run must be unconditional (no 'if command -v semgrep' guard)"
  failed=1
fi
if ! grep -q "COSIGN_PRIVATE_KEY is not set" .forgejo/workflows/ci.yaml; then
  echo "ERROR: Forgejo CI deploy/promotion jobs must fail when COSIGN_PRIVATE_KEY is unset"
  failed=1
fi
if ! grep -q "trivy config" .forgejo/workflows/ci.yaml || ! grep -q "npm audit --audit-level=high" .forgejo/workflows/ci.yaml; then
  echo "ERROR: Forgejo CI must run trivy config over k8s/ and npm audit (high+) for both portals"
  failed=1
fi
if grep -Eq '^[[:space:]]*kubeconform.*-ignore-missing-schemas' .github/workflows/go.yml; then
  echo "ERROR: kubeconform must not use -ignore-missing-schemas (7.69)"
  failed=1
fi
if grep -A3 '^      excludes:' .golangci.yml | grep -q G304; then
  echo "ERROR: gosec G304 must not be excluded in .golangci.yml (7.69)"
  failed=1
fi
if ! grep -q "G304" .golangci.yml; then
  echo "ERROR: gosec G304 must be in the .golangci.yml includes (7.69)"
  failed=1
fi
if grep -q "common-false-positives" .golangci.yml; then
  echo "ERROR: common-false-positives preset suppresses gosec G304; use narrow per-line #nosec exceptions instead (7.69)"
  failed=1
fi
if ! grep -q "^### 5\.37 " README.md; then
  echo "ERROR: README.md must promote Phase 18 into Section 5.37"
  failed=1
fi
if grep -q "^### Phase 18:" README.md; then
  echo "ERROR: README.md must remove completed Phase 18 section from Future Work (Section 7)"
  failed=1
fi

if [ "$failed" -eq 1 ]; then
    echo "CI contracts verification failed."
    exit 1
fi

echo "CI contracts verification passed."
