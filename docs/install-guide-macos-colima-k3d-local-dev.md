# OpenChoreo Local Dev Deployment Guide (macOS + Colima + k3d, from source)

This guide documents how to deploy a full single-cluster OpenChoreo setup on macOS
using Colima and k3d, installing from **local source** (not from a released version).
It includes all the workarounds needed when the `latest-dev` container images are out
of sync with the local source code.

---

## Prerequisites

| Tool | Version tested | Notes |
|------|----------------|-------|
| macOS | 25.x arm64 | Apple Silicon |
| Colima | any | Docker runtime for macOS |
| Docker | 29.1.1 | via Colima |
| k3d | v5.8.3 | |
| kubectl | v1.32+ | |
| Helm | v3.12+ | |

> Go is **not** required locally. Binaries are built inside Docker containers using `golang:1.24`.

### Configure Colima resources

```bash
colima stop
colima start --cpu 4 --memory 8
```

Verify:
```bash
docker info | grep -E "CPUs|Total Memory"
# Expected: CPUs: 4, Total Memory: ~7.7GiB
```

---

## Step 1 — Create the k3d cluster

> **Important (Colima):** Always set `K3D_FIX_DNS=0` when creating k3d clusters on Colima,
> otherwise cluster DNS breaks. See [k3d-io/k3d#1449](https://github.com/k3d-io/k3d/issues/1449).

```bash
K3D_FIX_DNS=0 k3d cluster create --config install/k3d/single-cluster/config.yaml
```

Verify:
```bash
kubectl --context k3d-openchoreo get nodes
```

---

## Step 2 — Build local images

The `latest-dev` images published to `ghcr.io` are **incompatible** with the current
local source code in several ways (see [Bugs and root causes](#bugs-and-root-causes)).
You must build `cluster-gateway` and `cluster-agent` from source and import them into
the cluster before installing.

### 2a. Write build Dockerfiles

These use a Go 1.24 builder stage so no local Go toolchain is required.

```bash
# cluster-gateway
cat > /tmp/Dockerfile.cluster-gateway << 'EOF'
FROM golang:1.24 AS builder
WORKDIR /workspace
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildmode=exe -o cluster-gateway ./cmd/cluster-gateway

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /workspace/cluster-gateway /cluster-gateway
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/cluster-gateway"]
EOF

# cluster-agent
cat > /tmp/Dockerfile.cluster-agent << 'EOF'
FROM golang:1.24 AS builder
WORKDIR /workspace
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildmode=exe -o cluster-agent ./cmd/cluster-agent

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /workspace/cluster-agent /cluster-agent
USER 65532:65532
ENTRYPOINT ["/cluster-agent"]
EOF
```

> For `amd64` machines change `GOARCH=arm64` to `GOARCH=amd64` in both files.

### 2b. Build both images (can run in parallel)

```bash
docker build -f /tmp/Dockerfile.cluster-gateway \
  -t ghcr.io/openchoreo/cluster-gateway:local-dev . &

docker build -f /tmp/Dockerfile.cluster-agent \
  -t ghcr.io/openchoreo/cluster-agent:local-dev . &

wait
```

### 2c. Import both images into k3d

```bash
k3d image import \
  ghcr.io/openchoreo/cluster-gateway:local-dev \
  ghcr.io/openchoreo/cluster-agent:local-dev \
  --cluster openchoreo
```

---

## Step 3 — Install Control Plane

```bash
helm install openchoreo-control-plane install/helm/openchoreo-control-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-cp.yaml
```

This will **fail** with a post-install hook error. That is expected — apply the fixes below.

### Fix A — ComponentType webhook rejects templates

**Symptom:**
```
admission webhook "vcomponenttype-v1alpha1.kb.io" denied the request:
invalid CEL expression 'parameters.resources.limits.cpu':
type check error: ERROR: <input>:1:11: undefined field 'resources'
```

**Root cause:** The `latest-dev` controller webhook builds a typed CEL struct from only
the `parameters` schema. Fields in `envOverrides` (like `resources` and `schedule`) are
invisible to it, so templates referencing `parameters.resources.*` fail validation.

**Fix:** Create the three default ComponentType resources manually, with `resources` and
`schedule` moved from `envOverrides` into `parameters`.

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentType
metadata:
  name: scheduled-task
  namespace: default
spec:
  displayName: Scheduled Task
  description: A scheduled task component type
  schema:
    parameters:
      schedule: 'string | default="0 0 31 2 *"'
      resources: "ResourceRequirements | default={}"
      image: "string | default=\"\""
      command: "[]string | default=[]"
      args: "[]string | default=[]"
      env: "[]EnvVar | default=[]"
    envOverrides: {}
EOF

kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentType
metadata:
  name: service
  namespace: default
spec:
  displayName: Service
  description: A long-running service component type
  schema:
    parameters:
      resources: "ResourceRequirements | default={}"
      image: "string | default=\"\""
      command: "[]string | default=[]"
      args: "[]string | default=[]"
      env: "[]EnvVar | default=[]"
      port: "int | default=8080"
    envOverrides: {}
EOF

kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentType
metadata:
  name: web-application
  namespace: default
spec:
  displayName: Web Application
  description: A web application component type
  schema:
    parameters:
      resources: "ResourceRequirements | default={}"
      image: "string | default=\"\""
      command: "[]string | default=[]"
      args: "[]string | default=[]"
      env: "[]EnvVar | default=[]"
      port: "int | default=8080"
    envOverrides: {}
EOF
```

### Fix B — UI crash: missing database config

**Symptom:**
```
Missing required config value at 'backend.database.client' in 'app-config.yaml'
```

```bash
kubectl --context k3d-openchoreo set env deployment/openchoreo-ui \
  -n openchoreo-control-plane \
  APP_CONFIG_backend_database_client=better-sqlite3 \
  APP_CONFIG_backend_database_connection=:memory:
```

### Fix C — UI crash: Jenkins plugin not configured

**Symptom:**
```
Plugin 'jenkins' startup failed; caused by Error: Jenkins configuration is missing
```

```bash
kubectl --context k3d-openchoreo set env deployment/openchoreo-ui \
  -n openchoreo-control-plane \
  APP_CONFIG_jenkins_baseUrl=http://localhost:8080 \
  APP_CONFIG_jenkins_username=backstage \
  APP_CONFIG_jenkins_apiKey=dummy
```

### Fix D — Switch cluster-gateway to local-dev image

```bash
kubectl --context k3d-openchoreo set image deployment/cluster-gateway \
  cluster-gateway=ghcr.io/openchoreo/cluster-gateway:local-dev \
  -n openchoreo-control-plane
```

### Verify Control Plane

```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane
```

Expected: all pods `Running` or `Completed` (completed pods are one-off init jobs).

---

## Step 4 — Wait for cluster-gateway to be ready

```bash
kubectl --context k3d-openchoreo wait \
  --for=condition=available deployment/cluster-gateway \
  -n openchoreo-control-plane --timeout=120s
```

---

## Step 5 — Install Data Plane

```bash
helm install openchoreo-data-plane install/helm/openchoreo-data-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-data-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-dp.yaml
```

### Fix E — cluster-agent-dataplane: wrong flag name

**Symptom:**
```
flag provided but not defined: -plane-name
```

The Helm chart passes `--plane-name` but the `latest-dev` agent binary uses `--plane-id`.
Our `local-dev` image uses `--plane-name`, so we just need to switch to the local image.
This patch updates both the image and normalises the flag name:

```bash
kubectl --context k3d-openchoreo get deployment cluster-agent-dataplane \
  -n openchoreo-data-plane -o json | \
python3 -c "
import json, sys
d = json.load(sys.stdin)
c = d['spec']['template']['spec']['containers'][0]
c['image'] = 'ghcr.io/openchoreo/cluster-agent:local-dev'
c['args'] = [a.replace('--plane-id=', '--plane-name=') for a in c['args']]
print(json.dumps(d))
" | kubectl --context k3d-openchoreo apply -f -
```

### Verify Data Plane

```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane
```

---

## Step 6 — Register DataPlane resource

```bash
./install/add-data-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default
```

---

## Step 7 — Install Build Plane

```bash
helm install openchoreo-build-plane install/helm/openchoreo-build-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-build-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-bp.yaml
```

The install will time out waiting for the post-install hook (same flag issue). Apply
the fix below immediately — the pods will already be created.

### Fix F — cluster-agent-buildplane: wrong flag name

```bash
kubectl --context k3d-openchoreo get deployment cluster-agent-buildplane \
  -n openchoreo-build-plane -o json | \
python3 -c "
import json, sys
d = json.load(sys.stdin)
c = d['spec']['template']['spec']['containers'][0]
c['image'] = 'ghcr.io/openchoreo/cluster-agent:local-dev'
c['args'] = [a.replace('--plane-id=', '--plane-name=') for a in c['args']]
print(json.dumps(d))
" | kubectl --context k3d-openchoreo apply -f -
```

### Verify Build Plane

```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-build-plane
```

Expected: `argo-server`, `argo-workflow-controller`, `cluster-agent-buildplane`,
`registry` all `Running`.

---

## Step 8 — Register BuildPlane resource

```bash
./install/add-build-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default
```

---

## Step 9 — Verify all agents are connected

```bash
kubectl --context k3d-openchoreo logs \
  -n openchoreo-control-plane deployment/cluster-gateway \
  --tail=30 | grep -E "registered|connected|rejected"
```

Expected (two `agent registered` lines, one per plane):
```json
{"msg":"agent registered","planeIdentifier":"dataplane/default","connectionsForPlane":1}
{"msg":"agent connected successfully","planeType":"dataplane","planeName":"default"}
{"msg":"agent registered","planeIdentifier":"buildplane/default","connectionsForPlane":1}
{"msg":"agent connected successfully","planeType":"buildplane","planeName":"default"}
```

### Full status check

```bash
echo "=== Control Plane ===" && \
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane

echo "=== Data Plane ===" && \
kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane

echo "=== Build Plane ===" && \
kubectl --context k3d-openchoreo get pods -n openchoreo-build-plane

echo "=== Registered Planes ===" && \
kubectl --context k3d-openchoreo get dataplane,buildplane -A
```

---

## Access Points

| Service | URL |
|---------|-----|
| OpenChoreo UI | http://openchoreo.localhost:8080 |
| OpenChoreo API | http://api.openchoreo.localhost:8080 |
| Asgardeo Thunder | http://thunder.openchoreo.localhost:8080 |
| Argo Workflows UI | http://localhost:10081 |
| Container Registry | http://localhost:10082 |
| User Workloads (Envoy) | http://localhost:9080 |

Add to `/etc/hosts`:
```
127.0.0.1 openchoreo.localhost api.openchoreo.localhost thunder.openchoreo.localhost
```

---

## Cleanup

```bash
k3d cluster delete openchoreo
```

---

## Bugs and Root Causes

### Bug 1 — ComponentType webhook rejects `envOverrides` fields in CEL expressions

**Images affected:** `controller:latest-dev`
**Source files:** `install/helm/openchoreo-control-plane/templates/default-resources/component-types/*.yaml`

The `latest-dev` controller webhook validates CEL expressions in ComponentType templates
by constructing a **typed** struct from only the `parameters` schema section. Fields
defined under `envOverrides` (e.g. `resources`, `schedule`) are excluded. When templates
reference `parameters.resources.*` or `parameters.schedule`, the type checker reports
"undefined field" because those names are not in the struct.

The local source code correctly uses `cel.DynType` for `parameters`, which accepts any
field access without a schema constraint.

**Proper fix (source):** In all three files under
`install/helm/openchoreo-control-plane/templates/default-resources/component-types/`,
move `resources` and `schedule` from `envOverrides` into `parameters`.

---

### Bug 2 — UI requires database and Jenkins plugin configuration

**Images affected:** `openchoreo-ui:latest-dev`
**Source files:** `install/helm/openchoreo-control-plane/templates/backstage/deployment.yaml`

The `latest-dev` UI image requires `backend.database.client` to be explicitly configured
and expects a Jenkins Backstage plugin configuration. Neither is provided in the Helm
chart's default values for local dev. Fixed by injecting `APP_CONFIG_*` environment
variables post-install.

---

### Bug 3 — `cluster-gateway:latest-dev` uses stale cluster-scoped plane CRDs

**Images affected:** `cluster-gateway:latest-dev`
**Source files:** `internal/cluster-gateway/server.go`

The `latest-dev` cluster-gateway was compiled when `DataPlane`/`BuildPlane` were
cluster-scoped resources named `ClusterDataPlane`/`ClusterBuildPlane`. These were later
renamed to namespace-scoped `DataPlane`/`BuildPlane` (in the `default` namespace).

At runtime the gateway tries to look up `ClusterDataPlane`/`ClusterBuildPlane` to fetch
the mTLS client CA for each connecting agent. This lookup fails because those CRDs no
longer exist, so the gateway cannot verify agent certificates and rejects every WebSocket
connection with `websocket: bad handshake`.

The local source correctly uses namespace-scoped `DataPlane`/`BuildPlane` and supports
reading the CA from an inline `value:` field.

**Fix:** Build `cluster-gateway` from local source (Step 2).

---

### Bug 4 — `cluster-agent:latest-dev` uses `--plane-id` flag; local source uses `--plane-name`

**Images affected:** `cluster-agent:latest-dev`
**Source files:** `cmd/cluster-agent/main.go`, Helm chart agent deployment templates

The flag was renamed `--plane-name` → `--plane-id` in the `latest-dev` binary, but the
local source code still uses `--plane-name`. The Helm chart generates `--plane-name`,
which matches the local source but crashes the `latest-dev` binary.

The URL query parameter sent to the gateway also changed (`planeName` → `planeID`) in
the `latest-dev` binary, but the local cluster-gateway source expects `planeName`.

Using the `local-dev` cluster-agent image (built from source) keeps everything consistent:
`--plane-name` flag → `planeName` URL param → accepted by `local-dev` cluster-gateway.

---

## Image Reference

| Deployment | Image | Notes |
|-----------|-------|-------|
| `controller-manager` | `ghcr.io/openchoreo/controller:latest-dev` | Works as-is |
| `openchoreo-api` | `ghcr.io/openchoreo/openchoreo-api:latest-dev` | Works as-is |
| `openchoreo-ui` | `ghcr.io/openchoreo/openchoreo-ui:latest-dev` | Needs env patches (Fix B, C) |
| `openchoreo-asgardeo-thunder` | published image | Works as-is |
| **`cluster-gateway`** | **`ghcr.io/openchoreo/cluster-gateway:local-dev`** | Built from source (Bug 3) |
| **`cluster-agent-dataplane`** | **`ghcr.io/openchoreo/cluster-agent:local-dev`** | Built from source (Bug 4) |
| **`cluster-agent-buildplane`** | **`ghcr.io/openchoreo/cluster-agent:local-dev`** | Built from source (Bug 4) |
