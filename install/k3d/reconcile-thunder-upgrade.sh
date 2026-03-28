#!/usr/bin/env bash

set -euo pipefail

usage() {
    cat <<'EOF'
Usage: reconcile-thunder-upgrade.sh [--release <name>] [--namespace <ns>] [--kube-context <context>] [--timeout <seconds>]

Refreshes Thunder's setup hook resources after a Helm upgrade by:
1. Re-applying the current hook ConfigMaps and ServiceAccount from the live Helm release
2. Seeding missing or zero-byte SQLite databases from the upgraded image
3. Re-running the setup job with the upgraded configuration

Options:
  --release <name>     Helm release name (default: thunder)
  --namespace <ns>     Kubernetes namespace (default: thunder)
  --kube-context <ctx> Kubernetes context for helm/kubectl (default: current context)
  --timeout <seconds>  Timeout for pod/job waits (default: 600)
  -h, --help           Show this help text
EOF
}

log_info() {
    printf '[INFO] %s\n' "$1"
}

log_success() {
    printf '[SUCCESS] %s\n' "$1"
}

log_warning() {
    printf '[WARNING] %s\n' "$1"
}

log_error() {
    printf '[ERROR] %s\n' "$1" >&2
}

require_command() {
    if ! command -v "$1" >/dev/null 2>&1; then
        log_error "Required command not found: $1"
        exit 1
    fi
}

RELEASE_NAME="thunder"
NAMESPACE="thunder"
KUBE_CONTEXT=""
TIMEOUT_SECONDS="600"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --release)
            RELEASE_NAME="$2"
            shift 2
            ;;
        --namespace)
            NAMESPACE="$2"
            shift 2
            ;;
        --kube-context)
            KUBE_CONTEXT="$2"
            shift 2
            ;;
        --timeout)
            TIMEOUT_SECONDS="$2"
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            log_error "Unknown argument: $1"
            usage
            exit 1
            ;;
    esac
done

require_command helm
require_command kubectl
require_command awk
require_command grep
require_command mktemp

HELM_CMD=(helm)
KUBECTL_CMD=(kubectl)

if [[ -n "$KUBE_CONTEXT" ]]; then
    HELM_CMD+=(--kube-context "$KUBE_CONTEXT")
    KUBECTL_CMD+=(--context "$KUBE_CONTEXT")
fi

TMP_DIR="$(mktemp -d)"
HOOKS_FILE="$TMP_DIR/hooks.yaml"
HOOKS_DIR="$TMP_DIR/hooks"

cleanup() {
    rm -rf "$TMP_DIR"
}

trap cleanup EXIT

split_hook_manifests() {
    local source_file="$1"
    local output_dir="$2"

    mkdir -p "$output_dir"

    awk -v output_dir="$output_dir" '
        BEGIN {
            document_index = 0
            current_file = ""
        }
        /^---[[:space:]]*$/ {
            if (current_file != "") {
                close(current_file)
                current_file = ""
            }
            next
        }
        {
            if (current_file == "") {
                document_index++
                current_file = sprintf("%s/doc-%03d.yaml", output_dir, document_index)
            }
            print >> current_file
        }
        END {
            if (current_file != "") {
                close(current_file)
            }
        }
    ' "$source_file"
}

find_hook_manifest() {
    local search_dir="$1"
    local expected_kind="$2"
    local expected_name="$3"
    local manifest_file

    for manifest_file in "$search_dir"/*.yaml; do
        [[ -s "$manifest_file" ]] || continue

        local manifest_kind
        local manifest_name

        manifest_kind="$(awk '/^kind:/ { print $2; exit }' "$manifest_file")"
        manifest_name="$(grep -m1 '^  name:' "$manifest_file" | awk '{ print $2 }')"

        if [[ "$manifest_kind" == "$expected_kind" && "$manifest_name" == "$expected_name" ]]; then
            printf '%s\n' "$manifest_file"
            return 0
        fi
    done

    return 1
}

apply_hook_resource_if_present() {
    local kind="$1"
    local name="$2"
    local manifest_file

    if manifest_file="$(find_hook_manifest "$HOOKS_DIR" "$kind" "$name")"; then
        "${KUBECTL_CMD[@]}" apply -f "$manifest_file" >/dev/null
        log_info "Applied $kind/$name"
    fi
}

seed_sqlite_databases_if_needed() {
    local pvc_name="${RELEASE_NAME}-database-pvc"
    local deployment_name="${RELEASE_NAME}-deployment"
    local reconcile_pod_name="${RELEASE_NAME}-sqlite-upgrade-reconcile"
    local pod_manifest="$TMP_DIR/sqlite-reconcile-pod.yaml"
    local thunder_image

    if ! "${KUBECTL_CMD[@]}" get pvc "$pvc_name" -n "$NAMESPACE" >/dev/null 2>&1; then
        log_info "No Thunder SQLite PVC found in namespace '$NAMESPACE'; skipping SQLite reconciliation"
        return 0
    fi

    thunder_image="$("${KUBECTL_CMD[@]}" get deployment "$deployment_name" -n "$NAMESPACE" -o jsonpath='{.spec.template.spec.containers[0].image}')"
    if [[ -z "$thunder_image" ]]; then
        log_error "Unable to determine Thunder image from deployment/$deployment_name"
        return 1
    fi

    cat > "$pod_manifest" <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${reconcile_pod_name}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/name: thunder
    app.kubernetes.io/component: upgrade-reconcile
spec:
  restartPolicy: Never
  containers:
    - name: sqlite-reconcile
      image: ${thunder_image}
      imagePullPolicy: IfNotPresent
      command:
        - sh
        - -c
        - |
          set -eu
          copied_any=0
          for db in configdb userdb runtimedb; do
            src="/opt/thunder/repository/database/\${db}.db"
            dst="/db/\${db}.db"

            if [ ! -f "\$src" ]; then
              echo "Skipping \${db}.db: image does not provide it"
              continue
            fi

            if [ ! -s "\$dst" ]; then
              echo "Seeding \${db}.db from upgraded image"
              cp "\$src" "\$dst"
              copied_any=1
            else
              echo "Keeping existing \${db}.db"
            fi
          done

          if [ ! -f /db/.initialized ]; then
            touch /db/.initialized
            echo "Created /db/.initialized marker"
          fi

          if [ "\$copied_any" -eq 0 ]; then
            echo "No SQLite databases required seeding"
          fi
      volumeMounts:
        - name: database-storage
          mountPath: /db
  volumes:
    - name: database-storage
      persistentVolumeClaim:
        claimName: ${pvc_name}
EOF

    "${KUBECTL_CMD[@]}" delete pod "$reconcile_pod_name" -n "$NAMESPACE" --ignore-not-found >/dev/null 2>&1 || true
    "${KUBECTL_CMD[@]}" wait --for=delete "pod/${reconcile_pod_name}" -n "$NAMESPACE" --timeout=120s >/dev/null 2>&1 || true

    "${KUBECTL_CMD[@]}" apply -f "$pod_manifest" >/dev/null

    if ! "${KUBECTL_CMD[@]}" wait --for=jsonpath='{.status.phase}'=Succeeded "pod/${reconcile_pod_name}" -n "$NAMESPACE" --timeout="${TIMEOUT_SECONDS}s" >/dev/null; then
        log_error "SQLite reconcile pod did not complete successfully"
        "${KUBECTL_CMD[@]}" logs "pod/${reconcile_pod_name}" -n "$NAMESPACE" || true
        return 1
    fi

    "${KUBECTL_CMD[@]}" logs "pod/${reconcile_pod_name}" -n "$NAMESPACE" || true
    "${KUBECTL_CMD[@]}" delete pod "$reconcile_pod_name" -n "$NAMESPACE" --ignore-not-found >/dev/null
}

rerun_setup_job() {
    local job_name="${RELEASE_NAME}-setup"
    local job_manifest
    local delete_on_success="false"

    if ! job_manifest="$(find_hook_manifest "$HOOKS_DIR" "Job" "$job_name")"; then
        log_error "Unable to locate the rendered setup job for release '$RELEASE_NAME'"
        return 1
    fi

    if grep -Eq 'hook-delete-policy.*hook-succeeded|hook-succeeded.*hook-delete-policy' "$job_manifest"; then
        delete_on_success="true"
    fi

    "${KUBECTL_CMD[@]}" delete job "$job_name" -n "$NAMESPACE" --ignore-not-found >/dev/null 2>&1 || true
    "${KUBECTL_CMD[@]}" wait --for=delete "job/${job_name}" -n "$NAMESPACE" --timeout=120s >/dev/null 2>&1 || true

    "${KUBECTL_CMD[@]}" create -f "$job_manifest" >/dev/null
    log_info "Created Job/$job_name"

    if ! "${KUBECTL_CMD[@]}" wait --for=condition=complete "job/${job_name}" -n "$NAMESPACE" --timeout="${TIMEOUT_SECONDS}s" >/dev/null; then
        log_error "Thunder setup job did not complete successfully"
        "${KUBECTL_CMD[@]}" logs "job/${job_name}" -n "$NAMESPACE" --all-containers=true || true
        return 1
    fi

    log_success "Thunder setup job completed successfully"

    if [[ "$delete_on_success" == "true" ]]; then
        "${KUBECTL_CMD[@]}" delete job "$job_name" -n "$NAMESPACE" --ignore-not-found >/dev/null
    fi
}

log_info "Loading rendered hook manifests for Helm release '$RELEASE_NAME' in namespace '$NAMESPACE'"
"${HELM_CMD[@]}" get hooks "$RELEASE_NAME" -n "$NAMESPACE" > "$HOOKS_FILE"

if [[ ! -s "$HOOKS_FILE" ]]; then
    log_error "Helm release '$RELEASE_NAME' has no recorded hook manifests"
    exit 1
fi

split_hook_manifests "$HOOKS_FILE" "$HOOKS_DIR"

SETUP_SERVICE_ACCOUNT="$("${KUBECTL_CMD[@]}" get deployment "${RELEASE_NAME}-deployment" -n "$NAMESPACE" -o jsonpath='{.spec.template.spec.serviceAccountName}')"
if [[ -z "$SETUP_SERVICE_ACCOUNT" ]]; then
    SETUP_SERVICE_ACCOUNT="$RELEASE_NAME"
fi

apply_hook_resource_if_present "ServiceAccount" "$SETUP_SERVICE_ACCOUNT"
apply_hook_resource_if_present "ConfigMap" "${RELEASE_NAME}-bootstrap"
apply_hook_resource_if_present "ConfigMap" "${RELEASE_NAME}-setup-config-map"

seed_sqlite_databases_if_needed
rerun_setup_job

log_success "Thunder upgrade reconciliation finished"
