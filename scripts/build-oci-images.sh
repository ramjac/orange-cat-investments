#!/usr/bin/env bash
# Phase 18 (7.72): build and push OCI Go application images from the current
# checkout to the in-cluster container registry.
#
# scripts/deploy-k8s.sh verifies that manifest-referenced images EXIST in the
# registry; it does not detect images built from an older commit. Run this
# script after code changes (or when deploy-k8s.sh prints a staleness warning)
# so every deployment starts from the code currently in the working tree:
#
#   scripts/build-oci-images.sh                          # all apps
#   scripts/build-oci-images.sh mock-bank oci-worker     # a subset of apps
#
# Images are assembled as a static linux/amd64 binary on
# gcr.io/distroless/static-debian12:nonroot, matching the per-app Dockerfiles.
# The multi-stage golang builder stage is not run inside buildah: rootless
# buildah cannot chown the WORKDIR to uid 65532, so the binary is built with
# the workstation Go toolchain instead (same CGO_ENABLED=0 -ldflags="-w -s"
# flags the Dockerfiles use).
#
# Requires: go, buildah, git, and an image store containing
# gcr.io/distroless/static-debian12:nonroot (pulled once:
#   buildah from gcr.io/distroless/static-debian12:nonroot >/dev/null).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
REGISTRY="${OCI_IMAGE_REGISTRY:-192.168.1.246:32000}"
BASE_IMAGE="${OCI_IMAGE_BASE:-gcr.io/distroless/static-debian12:nonroot}"
BUILD_DIR="$(mktemp -d /tmp/oci-imgbuild.XXXXXX)"
trap 'rm -rf "${BUILD_DIR}"' EXIT

command -v go >/dev/null 2>&1 || { echo "ERROR: go is required" >&2; exit 1; }
command -v buildah >/dev/null 2>&1 || { echo "ERROR: buildah is required" >&2; exit 1; }

# image name | cmd directory | extra copy (src:dst, optional) | port (optional) | tags
APP_DEFS=(
    "mock-bank|cmd/mock-bank|||latest"
    "mock-broker|cmd/mock-broker|||latest"
    "mock-hardware|cmd/mock-hardware|||latest"
    "db-migrate|cmd/db-migrate|||dev-latest prod-stable"
    "oci-worker|cmd/worker|||latest prod-stable"
    "oci-customer-bff|cmd/customer-bff|config:/app/config|8083|latest prod-stable"
    "oci-employee-bff|cmd/employee-bff|config:/app/config|8081|latest prod-stable"
    "oci-pebble-proxy|cmd/pebble-proxy||8082|latest prod-stable"
    "customer-bll|cmd/customer-bll||8085|latest prod-stable"
    "internal-bll|cmd/internal-bll||8086|latest prod-stable"
    "workforce-api|cmd/workforce-api||50051|latest prod-stable"
    "facilities-api|cmd/facilities-api||50052|latest prod-stable"
    "core-invest-api|cmd/core-invest-api||50053|latest prod-stable"
    "ops-api|cmd/ops-api||50054|latest prod-stable"
)

base_repo="${BASE_IMAGE%%:*}"
if ! buildah images --format '{{.Name}}' 2>/dev/null | grep -qx "${base_repo}"; then
    echo "Pulling base image ${BASE_IMAGE} ..."
    buildah from "${BASE_IMAGE}" >/dev/null 2>&1 || true
    if ! buildah images --format '{{.Name}}' 2>/dev/null | grep -qx "${base_repo}"; then
        echo "ERROR: base image ${BASE_IMAGE} is not available in the local buildah store and could not be pulled." >&2
        exit 1
    fi
fi

requested=("$@")
if [ ${#requested[@]} -eq 0 ]; then
    requested=("${APP_DEFS[@]%%|*}")
fi

build_one() {
    local def="$1"
    local name dir extra port tags
    IFS='|' read -r name dir extra port tags <<< "${def}"

    echo "==> ${name}: building ${dir} -> ${REGISTRY}/${name}"
    local bin="${BUILD_DIR}/${name}"
    (cd "${REPO_ROOT}" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-w -s" -o "${bin}" "./${dir}")

    local ctr
    ctr="$(buildah from "${BASE_IMAGE}" 2>/dev/null)"
    buildah copy "${ctr}" "${bin}" "/usr/local/bin/${name}"
    if [[ -n "${extra}" ]]; then
        local src dst
        IFS=':' read -r src dst <<< "${extra}"
        [[ -e "${REPO_ROOT}/${src}" ]] || { echo "ERROR: ${name}: extra source ${src} not found" >&2; buildah rm "${ctr}" >/dev/null 2>&1; return 1; }
        buildah copy "${ctr}" "${REPO_ROOT}/${src}" "${dst}"
    fi

    # db-migrate ships its SQL migrations alongside the binary, matching the
    # per-app Dockerfile (which COPYs scripts/migrations into the image).
    if [[ "${name}" == "db-migrate" ]]; then
        [[ -d "${REPO_ROOT}/scripts/migrations" ]] || { echo "ERROR: db-migrate: scripts/migrations not found" >&2; buildah rm "${ctr}" >/dev/null 2>&1; return 1; }
        buildah copy "${ctr}" "${REPO_ROOT}/scripts/migrations" "/app/scripts/migrations"
    fi

    local config_args=(
        --user nonroot:nonroot
        --workingdir /app
        --entrypoint "[\"/usr/local/bin/${name}\"]"
        --env "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
        --env "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
        --label "org.opencontainers.image.revision=$(git -C "${REPO_ROOT}" rev-parse HEAD)"
        --label "org.opencontainers.image.source=${dir}"
    )
    [[ -n "${port}" ]] && config_args+=(--port "${port}")
    [[ "${name}" == "db-migrate" ]] && config_args+=(--env "MIGRATIONS_DIR=/app/scripts/migrations")
    buildah config "${config_args[@]}" "${ctr}"

    local tag local_ref
    for tag in ${tags}; do
        local_ref="oci-imgbuild-${name}-${tag//\//-}"
        buildah commit "${ctr}" "${local_ref}"
        buildah push --quiet "${local_ref}" "docker://${REGISTRY}/${name}:${tag}"
        buildah rmi "${local_ref}" >/dev/null 2>&1 || true
        echo "    pushed ${REGISTRY}/${name}:${tag}"
    done
    buildah rm "${ctr}" >/dev/null 2>&1 || true
}

for app in "${requested[@]}"; do
    matched=0
    for def in "${APP_DEFS[@]}"; do
        if [[ "${def%%|*}" == "${app}" ]]; then
            build_one "${def}"
            matched=1
            break
        fi
    done
    if [[ ${matched} -eq 0 ]]; then
        echo "ERROR: unknown app '${app}'. Valid apps: $(printf '%s ' "${APP_DEFS[@]%%|*}")" >&2
        exit 1
    fi
done

echo ""
echo "All requested images built and pushed to ${REGISTRY}."
echo "Next steps:"
echo "  1. Evict the superseded node images (see docs/runbooks/cluster-load-testing.md) so IfNotPresent pulls re-resolve :latest tags."
echo "  2. kubectl rollout restart the affected deployments (per namespace)."
echo "  3. Re-run ./scripts/generate-cosign-sim-key.sh --sync-dev if any k8s manifests were re-applied."
