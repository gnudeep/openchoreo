<!--
DOCUMENT METADATA — read this first
=====================================
Purpose   : Complete install runbook for OpenChoreo on macOS using Colima + k3d (single-cluster, HTTPS)
Audience  : Human operators AND AI agents (Claude CLI, automated installers)
Validated : 2026-02-27 against commit 01abb7bf, binary 0.16.0 (gitRevision 8efc4077)
OS        : macOS (Darwin 25.2.0, Apple Silicon arm64)
Outcome   : HTTPS access to UI/API/Thunder + greeter service deployed to dev/staging/production
Database  : PostgreSQL 16 (bundled StatefulSet) — Thunder and Casbin both use PostgreSQL

AGENT INSTRUCTIONS
==================
- Each step has PRECONDITIONS (check these before running), COMMANDS (run these), and VERIFY
  (run these after; output must match the expected pattern — if it does not, follow ON FAILURE).
- Commands are idempotent unless marked [NOT IDEMPOTENT].
- Do not skip steps. Do not reorder steps.
- If a VERIFY check fails, go to the linked troubleshooting entry before retrying.
- All commands use --context k3d-openchoreo explicitly. Do not rely on current context.
- Working directory for all commands: repo root (openchoreo/).

QUICK REFERENCE — endpoints after install
==========================================
UI      : https://openchoreo.localhost:8443        (admin@openchoreo.dev / Admin@123)
API     : https://api.openchoreo.localhost:8443/health
Thunder : https://thunder.openchoreo.localhost:8443/health/liveness
Workload: http://localhost:9080
Greeter : curl "http://localhost:9080/greeter-service/greeter/greet?name=World" -H "Host: development.openchoreoapis.localhost"
-->

# OpenChoreo Install Guide — macOS + Colima + k3d (Single-Cluster, HTTPS)

## Table of Contents

- [Architecture](#architecture)
- [Prerequisites](#prerequisites)
- [Step 1 — Start Colima](#step-1--start-colima)
- [Step 2 — Clone the Repository](#step-2--clone-the-repository)
- [Step 3 — Create the k3d Cluster](#step-3--create-the-k3d-cluster)
- [Step 4 — TLS Certificates](#step-4--tls-certificates)
- [Step 5 — Install Control Plane](#step-5--install-control-plane)
  - [5.1 — Verify values-cp.yaml](#51--verify-values-cpyaml)
  - [5.2 — Apply CRDs](#52--apply-crds-not-idempotent-on-first-run-safe-with---server-side)
  - [5.3 — Helm install](#53--helm-install-not-idempotent--use-helm-upgrade---install-on-re-runs)
  - [5.4 — Initialize Thunder PostgreSQL schemas](#54--initialize-thunder-postgresql-schemas-not-idempotent-on-first-run)
  - [5.5 — Re-run post-install hook](#55--re-run-post-install-hook-registers-oauth-app-in-thunder)
- [Step 6 — Install Data Plane](#step-6--install-data-plane)
- [Step 7 — Install Build Plane (optional)](#step-7--install-build-plane-optional)
- [Step 8 — Register Planes as Resources](#step-8--register-planes-as-resources)
- [Step 9 — Label Organization Namespaces](#step-9--label-organization-namespaces)
- [Step 10 — Final Verification](#step-10--final-verification)
- [Step 11 — Sample Deployment (new organization)](#step-11--sample-deployment-new-organization)
- [Step 12 — Deploy Greeter Service to All Environments](#step-12--deploy-greeter-service-to-all-environments)
- [Upgrade](#upgrade)
- [Teardown](#teardown)
- [Troubleshooting](#troubleshooting)

> **PostgreSQL-backed deployment:** This guide uses an embedded PostgreSQL 16 instance
> (deployed as a Kubernetes StatefulSet) to back both Asgardeo Thunder (identity provider)
> and Casbin (RBAC authorization). SQLite remains the default for non-k3d deployments;
> the k3d values file (`values-cp.yaml`) enables PostgreSQL automatically.

---

## Architecture

```
https://openchoreo.localhost:8443          → Backstage UI (Backstage)
https://api.openchoreo.localhost:8443      → OpenChoreo API
https://thunder.openchoreo.localhost:8443  → Asgardeo Thunder (Identity Provider)
http://localhost:9080                       → Workload traffic (Envoy Gateway)

Host ports  →  k3d loadbalancer  →  cluster
:8080  →  Traefik :80   (HTTP, auto-redirects to HTTPS)
:8443  →  Traefik :443  (TLS termination — all UI/API/Thunder traffic)
:9080  →  Envoy Gateway :9080  (data plane workloads)
:9443  →  Envoy Gateway :9443
:10081 →  Argo Workflows :2746  (build plane, optional)
:10082 →  Container registry :5000  (build plane, optional)

Single cluster: k3d-openchoreo
  Namespace openchoreo-control-plane : API, UI, Thunder, Controller Manager, Cluster Gateway, cert-manager, PostgreSQL
  Namespace openchoreo-data-plane    : Envoy Gateway, cluster agent, external-secrets
  Namespace openchoreo-build-plane   : Argo Workflows, container registry, cluster agent (optional)
  Namespace default                  : DataPlane CR, BuildPlane CR, organization namespaces

PostgreSQL databases (all in openchoreo-postgresql-0 StatefulSet):
  thunderdb  — Asgardeo Thunder identity data (OAuth apps, IDPs, certificates)
  runtimedb  — Asgardeo Thunder runtime/session data (auth codes, flow contexts)
  userdb     — Asgardeo Thunder user data (managed by Thunder, no pre-init needed)
  casbindb   — Casbin RBAC policies (table auto-created by Casbin GORM adapter)
```

TLS terminates at Traefik. Backend pods speak plain HTTP internally.

---

## Prerequisites

### Required tools

| Tool | Minimum version | Install |
|------|----------------|---------|
| Colima | 0.8.0 | `brew install colima` |
| k3d | v5.7.0 | `brew install k3d` |
| kubectl | v1.29 | `brew install kubectl` |
| Helm | v3.12 | `brew install helm` |
| mkcert | v1.4 | `brew install mkcert` |

**Validated with:** Colima 0.9.1, k3d v5.8.3, kubectl v1.33, Helm v3.19.3, mkcert v1.4.4

```bash
# VERIFY — all tools present
colima version && k3d version && kubectl version --client --output=yaml | grep gitVersion \
  && helm version --short && mkcert --version
```

Expected: all commands exit 0, no "command not found".

### Resource requirements

| Resource | Minimum | Used in this guide |
|----------|---------|--------------------|
| CPUs | 4 | 6 |
| RAM | 10 GB | 12 GB |
| Disk | 60 GB | 100 GB |

> PostgreSQL adds ~256 MB RAM. 12 GB recommended for a comfortable experience.

---

## Step 1 — Start Colima

**PRECONDITIONS:** Colima installed. No other Docker runtime active.

```bash
colima stop 2>/dev/null || true
colima start --cpu 6 --memory 12 --disk 100
```

**VERIFY:**
```bash
docker info | grep -E "CPUs|Total Memory"
```
Expected output (values ≥ minimum):
```
 CPUs: 6
 Total Memory: 11.08GiB
```

**ON FAILURE:** If `docker info` errors → Colima did not start. Run `colima status` and check logs with `colima logs`.

---

## Step 2 — Clone the Repository

**PRECONDITIONS:** git installed, internet access.
**IDEMPOTENT:** Skip if repo already cloned; just `cd openchoreo && git pull`.

```bash
git clone https://github.com/openchoreo/openchoreo.git
cd openchoreo
```

> All remaining commands in this guide run from the **repo root** (`openchoreo/`) unless stated otherwise.

To pin a release version instead of main:
```bash
git checkout v0.16.0   # replace with desired tag
```

---

## Step 3 — Create the k3d Cluster

**PRECONDITIONS:** Colima running (Step 1 done). No existing `k3d-openchoreo` cluster.

> **KNOWN ISSUE — Colima DNS:** k3d's default DNS fix (`K3D_FIX_DNS=1`) breaks pod DNS on Colima.
> `K3D_FIX_DNS=0` is required. Reference: https://github.com/k3d-io/k3d/issues/1449

```bash
K3D_FIX_DNS=0 k3d cluster create --config install/k3d/single-cluster/config.yaml
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get nodes --no-headers
```
Expected: one line, status `Ready`.
```
k3d-openchoreo-server-0   Ready   control-plane,master   ...
```

**ON FAILURE:** If cluster already exists → `k3d cluster delete openchoreo` then re-run create.

### Port mapping reference (from `install/k3d/single-cluster/config.yaml`)

| Host | Container | Purpose |
|------|-----------|---------|
| 6550 | K8s API 6443 | kubectl |
| 8080 | Traefik 80 | HTTP |
| **8443** | **Traefik 443** | **HTTPS (primary)** |
| 9080 | Envoy 9080 | Workloads HTTP |
| 9443 | Envoy 9443 | Workloads HTTPS |
| 10081 | Argo 2746 | Build UI |
| 10082 | Registry 5000 | Build registry |

---

## Step 4 — TLS Certificates

**PRECONDITIONS:** mkcert installed. k3d cluster running (Step 3 done).
**IDEMPOTENT:** Re-running regenerates certs and re-creates the secret (harmless).

### 4.1 — Generate certificate

```bash
mkcert -install   # installs root CA into macOS system trust store — required once per machine
cd /tmp
mkcert openchoreo.localhost thunder.openchoreo.localhost api.openchoreo.localhost
cd -
```

Output files:
- `/tmp/openchoreo.localhost+2.pem` — certificate (covers all 3 SANs)
- `/tmp/openchoreo.localhost+2-key.pem` — private key

**VERIFY:**
```bash
openssl x509 -in /tmp/openchoreo.localhost+2.pem -noout -text | grep -A1 "Subject Alternative"
```
Expected: output contains all three hostnames.

### 4.2 — Add /etc/hosts entries

```bash
# Check if entries already exist before adding (idempotency)
if ! grep -q "openchoreo.localhost" /etc/hosts; then
  echo "127.0.0.1 openchoreo.localhost api.openchoreo.localhost thunder.openchoreo.localhost" \
    | sudo tee -a /etc/hosts
fi
```

**VERIFY:**
```bash
grep openchoreo /etc/hosts
```
Expected: `127.0.0.1 openchoreo.localhost api.openchoreo.localhost thunder.openchoreo.localhost`

### 4.3 — Create Kubernetes TLS secret

```bash
kubectl --context k3d-openchoreo create namespace openchoreo-control-plane \
  --dry-run=client -o yaml | kubectl --context k3d-openchoreo apply -f -

kubectl --context k3d-openchoreo create secret tls openchoreo-tls-localhost \
  --cert=/tmp/openchoreo.localhost+2.pem \
  --key=/tmp/openchoreo.localhost+2-key.pem \
  -n openchoreo-control-plane \
  --dry-run=client -o yaml | kubectl --context k3d-openchoreo apply -f -
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get secret openchoreo-tls-localhost \
  -n openchoreo-control-plane --no-headers
```
Expected: one line, type `kubernetes.io/tls`.

---

## Step 5 — Install Control Plane

**PRECONDITIONS:** TLS secret exists (Step 4.3 done). Working directory is repo root.

### 5.1 — Verify values-cp.yaml

The file `install/k3d/single-cluster/values-cp.yaml` must have these exact settings.
Check it now:

```bash
cat install/k3d/single-cluster/values-cp.yaml
```

Expected content (the file already committed in the repo):
```yaml
global:
  baseDomain: openchoreo.localhost
  devMode: true
  tls:
    enabled: true
  ingressClassName: traefik

traefik:
  enabled: false

postgresql:
  enabled: true

clusterGateway:
  enabled: true

controllerManager:
  clusterGateway:
    enabled: true

backstage:
  ingress:
    tls:
      - secretName: openchoreo-tls-localhost
        hosts: [openchoreo.localhost]

asgardeoThunder:
  persistence:
    database:
      enabled: false       # SQLite PVC disabled — PostgreSQL is used instead
  config:
    database:
      identity:
        type: "postgres"
        name: "thunderdb"
        host: "openchoreo-postgresql"
        port: 5432
        username: "openchoreo"
        password: "openchoreo"
        sslmode: "disable"
      runtime:
        type: "postgres"
        name: "runtimedb"
        host: "openchoreo-postgresql"
        port: 5432
        username: "openchoreo"
        password: "openchoreo"
        sslmode: "disable"
      user:
        type: "postgres"
        name: "userdb"
        host: "openchoreo-postgresql"
        port: 5432
        username: "openchoreo"
        password: "openchoreo"
        sslmode: "disable"
  ingress:
    tls:
      - secretName: openchoreo-tls-localhost
        hosts: [thunder.openchoreo.localhost]

openchoreoApi:
  ingress:
    tls:
      - secretName: openchoreo-tls-localhost
        hosts: [api.openchoreo.localhost]

security:
  authz:
    databaseType: "postgres"
    databaseDSN: "host=openchoreo-postgresql port=5432 user=openchoreo password=openchoreo dbname=casbindb sslmode=disable"
```

If `global.tls.enabled` is not `true`, `postgresql.enabled` is not `true`, or `secretName` does not match — do not proceed; fix the file first.

### 5.2 — Apply CRDs [NOT IDEMPOTENT on first run, safe with --server-side]

> **KNOWN ISSUE — CRD schema drift:** The helm chart's default `Environment` resources use
> `dataPlaneRef: "default"` (string). API binaries ≥ 0.16.0 require an object:
> `dataPlaneRef: {kind: DataPlane, name: default}`. On install this mismatch causes the
> controller-manager informer cache to never sync, silently blocking all controllers.
>
> **Always apply CRDs with `--server-side` before helm install/upgrade** to register the latest
> schema. This also avoids helm's CRD ownership conflicts on upgrades.

```bash
kubectl --context k3d-openchoreo apply -f config/crd/bases/ --server-side
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get crd organizations.openchoreo.dev --no-headers
```
Expected: one line showing the CRD exists.

### 5.3 — Helm install [NOT IDEMPOTENT — use `helm upgrade --install` on re-runs]

```bash
helm install openchoreo-control-plane install/helm/openchoreo-control-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --create-namespace \
  --skip-crds \
  --values install/k3d/single-cluster/values-cp.yaml \
  --wait --timeout 10m
```

For subsequent runs (upgrade or re-install):
```bash
helm upgrade --install openchoreo-control-plane install/helm/openchoreo-control-plane \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --skip-crds \
  --values install/k3d/single-cluster/values-cp.yaml \
  --wait --timeout 10m
```

> **KNOWN ISSUE — Post-upgrade hook timeout:** On some systems (particularly when cert-manager
> restarts during the upgrade) Helm exits with:
> `UPGRADE FAILED: post-upgrade hooks failed: context deadline exceeded`
> All pods will be running correctly. Verify with the VERIFY block below and ignore the Helm
> error. If you need the release status to show `deployed`, run:
> ```bash
> helm upgrade openchoreo-control-plane install/helm/openchoreo-control-plane \
>   --kube-context k3d-openchoreo --namespace openchoreo-control-plane \
>   --skip-crds --values install/k3d/single-cluster/values-cp.yaml --no-hooks
> ```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  --field-selector=status.phase=Running --no-headers | awk '{print $1}' | sort
```
Expected — these deployments must be `Running` (Jobs in Succeeded state are fine to ignore):
```
cert-manager-...
cert-manager-cainjector-...
cert-manager-webhook-...
cluster-gateway-...
controller-manager-...
openchoreo-api-...
openchoreo-asgardeo-thunder-...
openchoreo-postgresql-...
openchoreo-ui-...
```

**VERIFY — ingresses have TLS:**
```bash
kubectl --context k3d-openchoreo get ingress -n openchoreo-control-plane \
  --no-headers -o custom-columns='NAME:.metadata.name,HOSTS:.spec.rules[0].host,PORTS:.spec.tls'
```
Expected: all three ingresses (`openchoreo-api`, `openchoreo-asgardeo-thunder`, `openchoreo-ui`) have non-empty TLS column.

**ON FAILURE — pods not running:** See [T2 — Controllers not reconciling](#t2--controllers-not-reconciling).
**ON FAILURE — Thunder CrashLoopBackOff:** See [T7 — Thunder cannot connect to PostgreSQL](#t7--thunder-cannot-connect-to-postgresql).

### 5.4 — Initialize Thunder PostgreSQL schemas [NOT IDEMPOTENT on first run]

> **REQUIRED for Asgardeo Thunder 0.11.0:** Thunder does **not** auto-create its PostgreSQL
> schema on first start. The `thunderdb` and `runtimedb` schemas must be applied manually
> after PostgreSQL is running. Skipping this step causes the post-install hook (which registers
> the Backstage OAuth app) to fail with `pq: relation "sp_app" does not exist`.

Wait for PostgreSQL to be ready:
```bash
kubectl --context k3d-openchoreo wait statefulset/openchoreo-postgresql \
  -n openchoreo-control-plane --for=condition=available --timeout=120s 2>/dev/null || \
kubectl --context k3d-openchoreo rollout status statefulset/openchoreo-postgresql \
  -n openchoreo-control-plane --timeout=120s
```

Get the PostgreSQL pod name:
```bash
PG_POD=$(kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  -l app.kubernetes.io/component=postgresql -o jsonpath='{.items[0].metadata.name}')
echo "PostgreSQL pod: $PG_POD"
```

Get the Thunder pod name:
```bash
THUNDER_POD=$(kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  -l app.kubernetes.io/component=asgardeo-thunder -o jsonpath='{.items[0].metadata.name}')
echo "Thunder pod: $THUNDER_POD"
```

Apply the `thunderdb` schema (identity — OAuth apps, IDPs, certificates, users):
```bash
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $THUNDER_POD \
  -- cat /opt/thunder/dbscripts/thunderdb/postgres.sql \
  | kubectl --context k3d-openchoreo exec -i -n openchoreo-control-plane $PG_POD \
    -- psql -U openchoreo -d thunderdb
```

Apply the `runtimedb` schema (session/flow data — auth codes, flow contexts):
```bash
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $THUNDER_POD \
  -- cat /opt/thunder/dbscripts/runtimedb/postgres.sql \
  | kubectl --context k3d-openchoreo exec -i -n openchoreo-control-plane $PG_POD \
    -- psql -U openchoreo -d runtimedb
```

> `userdb` and `casbindb` do not require pre-initialization:
> Thunder manages `userdb` schema internally; Casbin's GORM adapter auto-creates `casbindb`.

**VERIFY:**
```bash
PG_POD=$(kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  -l app.kubernetes.io/component=postgresql -o jsonpath='{.items[0].metadata.name}')
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -d thunderdb -c '\dt' | grep sp_app
```
Expected: line containing `sp_app`.

```bash
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -d runtimedb -c '\dt' | grep idn_oauth2
```
Expected: line containing `idn_oauth2_authz_code`.

### 5.5 — Re-run post-install hook (registers OAuth app in Thunder)

After schema initialization, trigger the post-install hook by running a no-op upgrade.
This re-creates the Backstage OAuth application and user schema in Thunder:

```bash
helm upgrade openchoreo-control-plane install/helm/openchoreo-control-plane \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --skip-crds \
  --values install/k3d/single-cluster/values-cp.yaml \
  --wait --timeout 10m
```

**VERIFY the hook succeeded:**
```bash
kubectl --context k3d-openchoreo get job -n openchoreo-control-plane \
  openchoreo-control-plane-asgardeo-thunder-post-install \
  -o jsonpath='{.status.conditions[?(@.type=="Complete")].status}' 2>/dev/null \
  && echo ""
```
Expected: `True` (or the job will have been cleaned up after success — that is also OK).

---

## Step 6 — Install Data Plane

**PRECONDITIONS:** Control plane running (Step 5 done).

```bash
helm upgrade --install openchoreo-data-plane install/helm/openchoreo-data-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-data-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-dp.yaml \
  --wait --timeout 5m
```

The key settings in `install/k3d/single-cluster/values-dp.yaml` (validated against repo):
```yaml
cert-manager:
  enabled: false    # cert-manager is already installed by the control plane chart
gateway:
  httpPort: 9080
  httpsPort: 9443
  envoy:
    mountTmpVolume: true  # REQUIRED on macOS/Colima — fixes Envoy /tmp crash
                          # ref: https://github.com/kgateway-dev/kgateway/issues/9800
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane \
  --field-selector=status.phase=Running --no-headers | wc -l
```
Expected: output ≥ 1 (at minimum the cluster-agent pod runs).

---

## Step 7 — Install Build Plane (optional)

**PRECONDITIONS:** Control plane running (Step 5 done).
**Skip this step** if you only need to deploy pre-built container images.

```bash
helm upgrade --install openchoreo-build-plane install/helm/openchoreo-build-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-build-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-bp.yaml \
  --wait --timeout 5m
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-build-plane \
  --field-selector=status.phase=Running --no-headers | wc -l
```
Expected: ≥ 1.

---

## Step 8 — Register Planes as Resources

**PRECONDITIONS:** Control plane running. Data plane running. cluster-gateway pod Running.

Helm installs the plane operators but the control plane also needs CRD resources (`DataPlane`,
`BuildPlane`) that tell it how to reach each plane.

### 8.1 — Wait for cluster-gateway

```bash
kubectl --context k3d-openchoreo wait deployment/cluster-gateway \
  --for=condition=available \
  -n openchoreo-control-plane --timeout=120s
```

Expected: `deployment.apps/cluster-gateway condition met`

### 8.2 — Register Data Plane

```bash
./install/add-data-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default
```

### 8.3 — Register Build Plane (only if Step 7 was done)

```bash
./install/add-build-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get dataplane default -n default \
  -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'
```
Expected: `True`

```bash
# Verify cluster agent is connected
kubectl --context k3d-openchoreo logs -n openchoreo-data-plane \
  -l app=cluster-agent --tail=5 2>&1 | grep -i "connected\|registered"
```
Expected: log line containing `connected` or `registered`.

**ON FAILURE:** If agent not connected → check cluster-gateway logs:
```bash
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l app=cluster-gateway --tail=20
```

### 8.4 — Patch default service ComponentType

> **KNOWN ISSUE — `dataplane.gateway` expression fails at runtime:**
> The `service` ComponentType installed by the helm chart in the `default` namespace uses
> `${metadata.environmentName}.${dataplane.gateway}` in its HTTPRoute hostname template.
> At runtime, the CEL engine evaluates this against a `map[string]any` context where the
> DataPlane data is serialized with JSON field name `publicVirtualHost` — not `gateway`.
> This causes every ReleaseBinding for any component using the `service` ComponentType to fail
> with: `CEL evaluation error: no such key: gateway`
>
> The fix patches the expression to `dataplane.publicVirtualHost`, which matches both the
> runtime JSON key and the v0.16.0 binary's webhook type-checker.

```bash
kubectl --context k3d-openchoreo get componenttype service -n default -o json \
  | python3 -c "
import json, sys
ct = json.load(sys.stdin)
for r in ct['spec']['resources']:
    if r['id'] == 'httproute':
        hostnames = r['template']['spec']['hostnames']
        r['template']['spec']['hostnames'] = [
            h.replace('dataplane.gateway', 'dataplane.publicVirtualHost')
            for h in hostnames
        ]
print(json.dumps(ct))
" | kubectl --context k3d-openchoreo apply -f -
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get componenttype service -n default \
  -o jsonpath='{.spec.resources[2].template.spec.hostnames}'
```
Expected: `["${metadata.environmentName}.${dataplane.publicVirtualHost}"]`

---

## Step 9 — Label Organization Namespaces

**PRECONDITIONS:** Control plane running. Organizations exist in the cluster.

> **KNOWN ISSUE — New namespace label required by API binary ≥ 0.16.0:**
>
> The `ListNamespaces` handler in `internal/openchoreo-api/services/namespace/service.go` filters
> Kubernetes namespaces with:
> ```go
> client.MatchingLabels{"openchoreo.dev/controlplane-namespace": "true"}
> ```
> The Organization controller (when present in the binary) sets this label automatically.
> In binaries where the Organization controller is absent, the label is never set.
> Without this label, the UI shows empty organizations, projects, and components.
>
> **Affected label (old — NOT used by the namespace query):**
> `openchoreo.dev/managed-by=openchoreo-control-plane`
>
> **Required label (new):**
> `openchoreo.dev/controlplane-namespace=true`

Apply to **all** organization namespaces (each Organization CRD creates a namespace with its own name):

```bash
# Apply to all existing organizations at once
for ORG in $(kubectl --context k3d-openchoreo get organizations \
    -o jsonpath='{.items[*].metadata.name}' 2>/dev/null); do
  kubectl --context k3d-openchoreo label namespace "$ORG" \
    "openchoreo.dev/controlplane-namespace=true" --overwrite
  echo "Labeled namespace: $ORG"
done
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get namespaces \
  -l 'openchoreo.dev/controlplane-namespace=true' --no-headers
```
Expected: one line per organization (e.g., `default`, `wso2-cloud`). Count must be ≥ 1.

**VERIFY — API returns organizations:**
```bash
kubectl --context k3d-openchoreo port-forward svc/openchoreo-api 9999:8080 \
  -n openchoreo-control-plane &>/tmp/pf-verify.log &
sleep 3
RESULT=$(curl -s http://localhost:9999/api/v1/namespaces)
kill %1 2>/dev/null
echo "$RESULT" | python3 -c "import json,sys; d=json.load(sys.stdin); \
  print('totalCount:', d['data']['totalCount']); \
  exit(0 if d['data']['totalCount'] > 0 else 1)"
```
Expected: `totalCount: 1` (or more). Exit code 0.

**ON FAILURE:** If totalCount is 0 after labeling → restart the API pod to clear its informer cache:
```bash
kubectl --context k3d-openchoreo rollout restart deployment/openchoreo-api \
  -n openchoreo-control-plane
kubectl --context k3d-openchoreo rollout status deployment/openchoreo-api \
  -n openchoreo-control-plane --timeout=60s
```
Then re-run the VERIFY block above.

> **Future status:** This step becomes unnecessary once the Organization controller is included in
> the release binary. Track: `internal/controller/organization/controller.go` — look for
> `labels.LabelKeyControlPlaneNamespace` being set on the namespace.

---

## Step 10 — Final Verification

**PRECONDITIONS:** All previous steps done.

```bash
# All three HTTPS endpoints must return 200
curl -sf https://openchoreo.localhost:8443/ -o /dev/null \
  && echo "UI: OK" || echo "UI: FAIL"

curl -sf https://thunder.openchoreo.localhost:8443/health/liveness \
  && echo "Thunder: OK" || echo "Thunder: FAIL"

curl -sf https://api.openchoreo.localhost:8443/health \
  && echo "API: OK" || echo "API: FAIL"
```

Expected:
```
UI: OK
Thunder: OK
API: OK
```

**ON FAILURE — any endpoint returns non-200:**
- Check ingress: `kubectl --context k3d-openchoreo get ingress -n openchoreo-control-plane`
- Check TLS secret exists: `kubectl --context k3d-openchoreo get secret openchoreo-tls-localhost -n openchoreo-control-plane`
- Check pod is running: `kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane`
- See [T5 — HTTPS endpoint not responding](#t5--https-endpoint-not-responding)

### UI access

URL: `https://openchoreo.localhost:8443`

| Credential | Value |
|-----------|-------|
| Username | `admin@openchoreo.dev` |
| Password | `Admin@123` |

> **KNOWN ISSUE — HSTS in browser:** If you previously visited the HTTP URL
> (`http://openchoreo.localhost:8080`), browsers permanently upgrade that hostname to HTTPS.
> This is the desired behavior — always use `https://openchoreo.localhost:8443`.
> To clear HSTS: Chrome → `chrome://net-internals/#hsts` → delete domain.

---

## Step 11 — Sample Deployment (new organization)

**PRECONDITIONS:** All previous steps done. `totalCount ≥ 1` from Step 9 verify.

This deploys a complete organization → environment → project → component stack.
For deploying a workload (greeter service) to all environments, continue to [Step 12](#step-12--deploy-greeter-service-to-all-environments).

### 11.1 — Create Organization

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Organization
metadata:
  name: my-org
  annotations:
    openchoreo.dev/display-name: "My Organization"
    openchoreo.dev/description: "Sample organization for testing"
EOF
```

Wait for it to become ready:
```bash
kubectl --context k3d-openchoreo wait organization/my-org \
  --for=condition=Ready --timeout=60s
```

Apply the namespace label (required — see Step 9):
```bash
kubectl --context k3d-openchoreo label namespace my-org \
  "openchoreo.dev/controlplane-namespace=true" --overwrite
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get organization my-org \
  -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'
```
Expected: `True`

### 11.2 — Create Environment

> **KNOWN ISSUE — dataPlaneRef must be an object, not a string:**
> The helm chart's default resources template (`templates/default-resources/environments.yaml`)
> still generates `dataPlaneRef: default` (string). This is a known chart bug.
> When creating environments manually, always use the object form below.
> Using the string form with API binary ≥ 0.16.0 will block the controller-manager cache.

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Environment
metadata:
  name: development
  namespace: my-org
  annotations:
    openchoreo.dev/display-name: "Development"
    openchoreo.dev/description: "Development environment"
  labels:
    openchoreo.dev/organization: my-org
    openchoreo.dev/name: development
spec:
  dataPlaneRef:
    kind: DataPlane
    name: default
  isProduction: false
  gateway:
    dnsPrefix: dev
EOF
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get environment development -n my-org \
  -o jsonpath='{.spec.dataPlaneRef}'
```
Expected: `{"kind":"DataPlane","name":"default"}` — must be an object, not a string.

### 11.3 — Create Project

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Project
metadata:
  name: hello-world
  namespace: my-org
  annotations:
    openchoreo.dev/display-name: "Hello World"
    openchoreo.dev/description: "Sample hello world project"
  labels:
    openchoreo.dev/organization: my-org
    openchoreo.dev/name: hello-world
spec:
  deploymentPipelineRef: default
EOF
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get project hello-world -n my-org \
  -o jsonpath='{.status.conditions[?(@.type=="Created")].status}'
```
Expected: `True`

### 11.4 — Create Component

> **KNOWN ISSUE — `autoDeploy: true` does not work in binary v0.16.0:**
> When `autoDeploy: true`, the controller auto-creates a `ComponentRelease` from the component's
> `ComponentType`. However, the v0.16.0 binary webhook requires `spec.workload.container`
> (singular) to be present in the ComponentRelease, but the controller creates it with only
> `spec.workload.containers` (plural map). This causes the auto-created ComponentRelease to
> be rejected by the webhook, leaving the component perpetually in a non-deployed state.
> Use `autoDeploy: false` and deploy manually via ComponentRelease + ReleaseBinding (Step 12).

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Component
metadata:
  name: greeter-service
  namespace: my-org
  annotations:
    openchoreo.dev/display-name: "Greeter Service"
    openchoreo.dev/description: "A simple HTTP greeter"
spec:
  owner:
    projectName: hello-world
  componentType:
    kind: ComponentType
    name: deployment/service
  autoDeploy: false
  parameters:
    exposed: true
    port: 9090
    replicas: 1
    resources:
      requests:
        cpu: "100m"
        memory: "128Mi"
      limits:
        cpu: "500m"
        memory: "256Mi"
EOF
```

**VERIFY:**
```bash
kubectl --context k3d-openchoreo get component greeter-service -n my-org \
  -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'
```
Expected: `True`

### 11.5 — View in UI

1. Open `https://openchoreo.localhost:8443`
2. Log in: `admin@openchoreo.dev` / `Admin@123`
3. Navigate: **My Organization → Hello World → greeter-service**
4. Status: **Ready** (component exists; no deployment yet — see Step 12 for full workload deployment)

---

## Step 12 — Deploy Greeter Service to All Environments

**PRECONDITIONS:**
- Control plane, data plane, cluster-gateway all running (Steps 5-8 done).
- Environments (`development`, `staging`, `production`) exist in the target org namespace.
- Component (`greeter-service`) exists in the target org namespace.

This section deploys the `ghcr.io/openchoreo/samples/greeter-service:latest` binary to
development, staging, and production using a `ComponentRelease` (describes _what_ to deploy
and _how_) and per-environment `ReleaseBinding` resources (describes _where_ to deploy).

> **Background — CEL expression constraints in binary v0.16.0:**
> The deployed binary's webhook validates ComponentRelease templates using native Go struct types.
> Two constraints apply to all `spec.componentType.resources[].template` CEL expressions:
>
> 1. **Workload access:** Use `workload.container.image` (not `workload.containers[name].image`).
>    The binary's webhook type-checker uses a `WorkloadData` struct with a `Container` field
>    (singular), while the source code uses `Containers map[string]ContainerData`. At runtime
>    the engine evaluates against the JSON-serialized struct context, where the key is also
>    `container` (from `WorkloadData.Container` in the binary, but note: the runtime context
>    uses `containers` plural). Both fields must be present in `spec.workload` — see the
>    manifest below.
> 2. **DataPlane hostname:** Use `dataplane.publicVirtualHost`. The runtime context serializes
>    `DataPlaneData.PublicVirtualHost` as `publicVirtualHost`, not `gateway`.
>
> Both constraints are specific to binary v0.16.0. Future binaries align these.

### 12.1 — Verify environments exist

```bash
kubectl --context k3d-openchoreo get environment -n default --no-headers
```
Expected: at least `development`, `staging`, `production` listed.

If missing, create them:
```bash
for ENV_NAME in development staging production; do
  IS_PROD="false"
  [ "$ENV_NAME" = "production" ] && IS_PROD="true"
  kubectl --context k3d-openchoreo apply -f - <<EOF
apiVersion: openchoreo.dev/v1alpha1
kind: Environment
metadata:
  name: $ENV_NAME
  namespace: default
  labels:
    openchoreo.dev/organization: default
    openchoreo.dev/name: $ENV_NAME
spec:
  dataPlaneRef:
    kind: DataPlane
    name: default
  isProduction: $IS_PROD
  gateway:
    dnsPrefix: $ENV_NAME
EOF
done
```

### 12.2 — Create ComponentRelease

A `ComponentRelease` is the versioned deployment descriptor. It is **immutable** after
creation (`spec.workload`, `spec.componentType`, `spec.componentProfile`, and `spec.owner`
are all locked by CRD CEL rules). To change any of these fields, delete and recreate.

The manifest below includes **both** `spec.workload.containers` (required by the CRD schema)
and `spec.workload.container` (required by the v0.16.0 binary webhook validator):

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentRelease
metadata:
  name: greeter-service-v1
  namespace: default
spec:
  owner:
    componentName: greeter-service
    projectName: greeter-demo
  componentProfile:
    parameters:
      containerName: main
      exposed: true
      imagePullPolicy: IfNotPresent
      port: 9090
      replicas: 1
      resources:
        limits:
          cpu: 500m
          memory: 256Mi
        requests:
          cpu: 100m
          memory: 128Mi
  componentType:
    workloadType: deployment
    allowedWorkflows:
    - google-cloud-buildpacks
    - ballerina-buildpack
    - docker
    resources:
    - id: deployment
      targetPlane: dataplane
      template:
        apiVersion: apps/v1
        kind: Deployment
        metadata:
          labels: "${metadata.labels}"
          name: "${metadata.name}"
          namespace: "${metadata.namespace}"
        spec:
          replicas: "${parameters.replicas}"
          selector:
            matchLabels: "${metadata.podSelectors}"
          template:
            metadata:
              labels: "${metadata.podSelectors}"
            spec:
              containers:
              - command: "${has(workload.container.command) ? workload.container.command : oc_omit()}"
                args: "${has(workload.container.args) ? workload.container.args : oc_omit()}"
                image: "${workload.container.image}"
                imagePullPolicy: "${parameters.imagePullPolicy}"
                name: "${parameters.containerName}"
                ports:
                - containerPort: "${parameters.port}"
                  name: http
                  protocol: TCP
                resources:
                  limits:
                    cpu: "${parameters.resources.limits.cpu}"
                    memory: "${parameters.resources.limits.memory}"
                  requests:
                    cpu: "${parameters.resources.requests.cpu}"
                    memory: "${parameters.resources.requests.memory}"
    - id: service
      targetPlane: dataplane
      template:
        apiVersion: v1
        kind: Service
        metadata:
          labels: "${metadata.labels}"
          name: "${metadata.componentName}"
          namespace: "${metadata.namespace}"
        spec:
          ports:
          - name: http
            port: 80
            protocol: TCP
            targetPort: "${parameters.port}"
          selector: "${metadata.podSelectors}"
          type: ClusterIP
    - id: httproute
      includeWhen: "${parameters.exposed == true}"
      targetPlane: dataplane
      template:
        apiVersion: gateway.networking.k8s.io/v1
        kind: HTTPRoute
        metadata:
          labels: "${metadata.labels}"
          name: "${metadata.name}"
          namespace: "${metadata.namespace}"
        spec:
          hostnames:
          - "${metadata.environmentName}.${dataplane.publicVirtualHost}"
          parentRefs:
          - name: gateway-default
            namespace: openchoreo-data-plane
          rules:
          - backendRefs:
            - name: "${metadata.componentName}"
              port: 80
            filters:
            - type: URLRewrite
              urlRewrite:
                path:
                  replacePrefixMatch: /
                  type: ReplacePrefixMatch
            matches:
            - path:
                type: PathPrefix
                value: "/${metadata.componentName}"
    schema:
      parameters:
        containerName: string | default=main
        exposed: boolean | default=false
        imagePullPolicy: string | default=IfNotPresent
        port: integer | default=80
        replicas: integer | default=1
        resources: ResourceRequirements | default={}
      types:
        ResourceQuantity:
          cpu: string | default=100m
          memory: string | default=256Mi
        ResourceRequirements:
          limits: ResourceQuantity | default={}
          requests: ResourceQuantity | default={}
  workload:
    # containers (plural) — required by CRD schema; used by runtime template engine
    containers:
      main:
        image: ghcr.io/openchoreo/samples/greeter-service:latest
        command:
        - ./go-greeter
        - --port
        - "9090"
        env:
        - key: LOG_LEVEL
          value: info
    # container (singular) — required by v0.16.0 binary webhook validator
    container:
      image: ghcr.io/openchoreo/samples/greeter-service:latest
      command:
      - ./go-greeter
      - --port
      - "9090"
    endpoints:
      greet:
        port: 9090
        type: HTTP
EOF
```

**VERIFY — webhook accepted the ComponentRelease:**
```bash
kubectl --context k3d-openchoreo get componentrelease greeter-service-v1 -n default \
  --no-headers
```
Expected: one line (no error printed means the webhook accepted it).

If webhook rejects → see [T9 — ComponentRelease webhook validation failures](#t9--componentrelease-webhook-validation-failures).

### 12.3 — Create ReleaseBindings for all three environments

A `ReleaseBinding` binds a `ComponentRelease` to a specific `Environment`. Create one per environment:

```bash
for ENV_NAME in development staging production; do
  kubectl --context k3d-openchoreo apply -f - <<EOF
apiVersion: openchoreo.dev/v1alpha1
kind: ReleaseBinding
metadata:
  name: greeter-service-${ENV_NAME}
  namespace: default
spec:
  environment: ${ENV_NAME}
  owner:
    componentName: greeter-service
    projectName: greeter-demo
  releaseName: greeter-service-v1
EOF
done
```

**VERIFY — all ReleaseBindings synced:**
```bash
kubectl --context k3d-openchoreo get releasebinding -n default \
  -o custom-columns='NAME:.metadata.name,SYNCED:.status.conditions[0].status,MSG:.status.conditions[0].message' \
  --no-headers
```
Expected: all three show `True` in the SYNCED column and a message like `updated with 3 resources`.

If a ReleaseBinding shows `False` → check its message for the CEL error and see
[T10 — ReleaseBinding sync fails with CEL error](#t10--releasebinding-sync-fails-with-cel-error).

### 12.4 — Verify pods running in all environments

```bash
# Find the dataplane namespaces for this org+project
kubectl --context k3d-openchoreo get ns | grep "greeter-demo"
```
Expected: three namespaces like:
```
dp-default-greeter-demo-development-XXXXXXXX   Active
dp-default-greeter-demo-production-XXXXXXXX    Active
dp-default-greeter-demo-staging-XXXXXXXX       Active
```

Wait for all pods to be Running:
```bash
for NS in $(kubectl --context k3d-openchoreo get ns \
    -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | grep "greeter-demo"); do
  echo "=== $NS ==="
  kubectl --context k3d-openchoreo get pods -n $NS --no-headers
done
```
Expected: each namespace has one pod with status `Running` (1/1).

### 12.5 — Verify HTTPRoutes

```bash
for NS in $(kubectl --context k3d-openchoreo get ns \
    -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | grep "greeter-demo"); do
  kubectl --context k3d-openchoreo get httproute -n $NS \
    -o custom-columns='ENV:.spec.hostnames[0],STATUS:.status.conditions[0].reason' \
    --no-headers 2>/dev/null
done
```
Expected: three lines, each with an `Accepted` status and hostname like
`development.openchoreoapis.localhost`.

### 12.6 — Test workloads via gateway

> **Greeter service path:** The `ghcr.io/openchoreo/samples/greeter-service:latest` binary
> (`go-greeter`, Go module `github.com/wso2/choreo-sample-apps/go/greeter`) registers its
> handler at `/greeter/greet`. The HTTPRoute uses a `PathPrefix` match on `/{componentName}`
> with a `ReplacePrefixMatch: /` rewrite, so the full gateway path is:
> `/{componentName}/greeter/greet` → `/greeter/greet` at the pod.

```bash
# Test all three environments
for ENV_NAME in development staging production; do
  RESPONSE=$(curl -s \
    "http://localhost:9080/greeter-service/greeter/greet?name=World" \
    -H "Host: ${ENV_NAME}.openchoreoapis.localhost")
  echo "${ENV_NAME}: ${RESPONSE}"
done
```
Expected:
```
development: Hello, World!
staging: Hello, World!
production: Hello, World!
```

**ON FAILURE — curl returns `404 page not found`:**
- If the 404 comes from the greeter pod directly (port-forward test): wrong path — use `/greeter/greet`
- If the 404 comes from the gateway: HTTPRoute not accepted or wrong hostname header
- See [T11 — Greeter service returns 404](#t11--greeter-service-returns-404)

**ON FAILURE — `curl: (7) Failed to connect`:** Envoy Gateway not running or port 9080 not mapped.
Check: `kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane`

---

## Upgrade

**PRECONDITIONS:** Existing working installation. Working directory is repo root.

```bash
# 1. Pull latest
git pull origin main

# 2. ALWAYS apply CRDs first — prevents schema drift from blocking controllers
kubectl --context k3d-openchoreo apply -f config/crd/bases/ --server-side

# 3. Detect and remove incompatible Environment resources (string dataPlaneRef)
kubectl --context k3d-openchoreo get environments -A -o json 2>/dev/null | python3 -c "
import json, sys
items = json.load(sys.stdin).get('items', [])
for item in items:
    if isinstance(item['spec'].get('dataPlaneRef', {}), str):
        ns = item['metadata']['namespace']
        name = item['metadata']['name']
        print(f'kubectl --context k3d-openchoreo delete environment {name} -n {ns}')
" | bash

# 4. Upgrade Control Plane
#    Use --no-hooks if cert-manager restarts during the upgrade cause a hook timeout.
#    The --no-hooks flag skips post-upgrade hook execution; hooks ran correctly on install.
helm upgrade openchoreo-control-plane install/helm/openchoreo-control-plane \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --skip-crds \
  --values install/k3d/single-cluster/values-cp.yaml \
  --wait --timeout 10m
# If the above fails with "post-upgrade hooks failed: context deadline exceeded":
# helm upgrade openchoreo-control-plane install/helm/openchoreo-control-plane \
#   --kube-context k3d-openchoreo --namespace openchoreo-control-plane \
#   --skip-crds --values install/k3d/single-cluster/values-cp.yaml --no-hooks

# 5. Upgrade Data Plane
helm upgrade openchoreo-data-plane install/helm/openchoreo-data-plane \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-data-plane \
  --skip-crds \
  --values install/k3d/single-cluster/values-dp.yaml \
  --wait --timeout 5m

# 6. Upgrade Build Plane (only if installed)
# helm upgrade openchoreo-build-plane install/helm/openchoreo-build-plane \
#   --kube-context k3d-openchoreo --namespace openchoreo-build-plane \
#   --skip-crds --values install/k3d/single-cluster/values-bp.yaml --wait --timeout 5m

# 7. Re-apply namespace labels to all organizations
for ORG in $(kubectl --context k3d-openchoreo get organizations \
    -o jsonpath='{.items[*].metadata.name}' 2>/dev/null); do
  kubectl --context k3d-openchoreo label namespace "$ORG" \
    "openchoreo.dev/controlplane-namespace=true" --overwrite
done

# 8. Re-apply service ComponentType patch (upgrade resets it to dataplane.gateway)
kubectl --context k3d-openchoreo get componenttype service -n default -o json \
  | python3 -c "
import json, sys
ct = json.load(sys.stdin)
for r in ct['spec']['resources']:
    if r['id'] == 'httproute':
        hostnames = r['template']['spec']['hostnames']
        r['template']['spec']['hostnames'] = [
            h.replace('dataplane.gateway', 'dataplane.publicVirtualHost')
            for h in hostnames
        ]
print(json.dumps(ct))
" | kubectl --context k3d-openchoreo apply -f -
```

> **PostgreSQL data on upgrade:** The PostgreSQL StatefulSet uses a PersistentVolumeClaim.
> Data (Thunder identity/runtime data and Casbin policies) persists across chart upgrades.
> A full cluster teardown (`k3d cluster delete`) removes the PVC and all data.

**VERIFY after upgrade:**
```bash
curl -sf https://api.openchoreo.localhost:8443/health && echo "API: OK"
kubectl --context k3d-openchoreo port-forward svc/openchoreo-api 9999:8080 \
  -n openchoreo-control-plane &>/tmp/pf-up.log &
sleep 3
curl -s http://localhost:9999/api/v1/namespaces | \
  python3 -c "import json,sys; d=json.load(sys.stdin); print('orgs:', d['data']['totalCount'])"
kill %1 2>/dev/null
```
Expected: `API: OK` and `orgs: <number ≥ 1>`

---

## Teardown

```bash
# Delete cluster — removes all Kubernetes data (irreversible)
k3d cluster delete openchoreo

# Stop Colima VM — keeps disk image, fast to restart
colima stop

# Delete Colima VM entirely — frees disk space
# colima delete
```

---

## Troubleshooting

Error pattern matching guide for AI agents: search logs/output for the exact strings in each entry.

---

### T1 — UI shows empty organizations / projects / components

**Error pattern:** API returns `"totalCount":0` on `/api/v1/namespaces`

**Diagnosis:**
```bash
kubectl --context k3d-openchoreo port-forward svc/openchoreo-api 9999:8080 \
  -n openchoreo-control-plane &>/dev/null &
sleep 3
curl -s http://localhost:9999/api/v1/namespaces | python3 -m json.tool
kill %1 2>/dev/null
```

**Root cause:** Namespace missing label `openchoreo.dev/controlplane-namespace=true`.
The API binary ≥ 0.16.0 uses this label (not the old `openchoreo.dev/managed-by` label) to
find organization namespaces. Source: `internal/openchoreo-api/services/namespace/service.go`,
`ListNamespaces` function.

**Fix:** → [Step 9 — Label Organization Namespaces](#step-9--label-organization-namespaces)

---

### T2 — Controllers not reconciling

**Error pattern in controller-manager logs:** `WaitForCacheSync` stalls indefinitely.
Check with:
```bash
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=controller-manager' --tail=50 \
  | grep -iE "error|failed|cache"
```

**Root cause:** An existing resource in etcd has a schema incompatible with the running binary.
Most common: `Environment.spec.dataPlaneRef` is a string `"default"` but binary ≥ 0.16.0
requires object `{kind: DataPlane, name: default}`. The controller-runtime informer fails to
deserialize it and blocks the entire cache.

**Fix:**
```bash
# Find environments with string dataPlaneRef and delete them
kubectl --context k3d-openchoreo get environments -A -o json | python3 -c "
import json, sys
for item in json.load(sys.stdin).get('items', []):
    if isinstance(item['spec'].get('dataPlaneRef', {}), str):
        ns, name = item['metadata']['namespace'], item['metadata']['name']
        print(f'kubectl --context k3d-openchoreo delete environment {name} -n {ns}')
" | bash
```

After deletion, controller-manager will restart automatically and the cache will sync.
Recreate the environments using the object form from [Step 11.2](#112--create-environment).

---

### T3 — Login fails: "Invalid redirect URI"

**Error pattern in browser URL:** `errorCode=invalid_request&errorMessage=Invalid+redirect+URI`

**Root cause:** The OAuth2 app registered in Thunder has the wrong `redirect_uri`. The correct
Backstage provider ID is `openchoreo-auth` (not `default-idp`). The correct URI is:
```
https://openchoreo.localhost:8443/api/auth/openchoreo-auth/handler/frame
```

**Fix (live, no restart needed):**
```bash
APP_ID=$(curl -s http://thunder.openchoreo.localhost:8443/applications \
  | python3 -c "import json,sys; print(json.load(sys.stdin)[0]['id'])")

curl -sf -X PUT "http://thunder.openchoreo.localhost:8443/applications/$APP_ID" \
  --header 'Content-Type: application/json' \
  --data '{
    "name": "backstage-portal",
    "inbound_auth_config": [{
      "type": "oauth2",
      "config": {
        "client_id": "backstage-portal",
        "redirect_uris": [
          "https://openchoreo.localhost:8443/api/auth/openchoreo-auth/handler/frame"
        ],
        "grant_types": ["authorization_code", "client_credentials"]
      }
    }]
  }' && echo "App updated"
```

The helm chart template is already correct at:
`install/helm/openchoreo-control-plane/templates/asgardeo-thunder/post-install-hook.yaml`

---

### T4 — Backstage catalog shows `unauthorized_client`

**Error pattern in Backstage/API logs:** `unauthorized_client`

**Root cause:** Thunder's OAuth2 app is missing the `client_credentials` grant type.
Backstage's catalog provider uses this grant for background service tokens.

**Fix:** Get `APP_ID` from T3, then:
```bash
curl -sf -X PUT "http://thunder.openchoreo.localhost:8443/applications/$APP_ID" \
  --header 'Content-Type: application/json' \
  --data '{"inbound_auth_config":[{"type":"oauth2","config":{
    "grant_types":["authorization_code","client_credentials"]
  }}]}' && echo "Grant types updated"
```

---

### T5 — HTTPS endpoint not responding

**Error pattern:** `curl: (7) Failed to connect` or HTTP 502/503

**Diagnosis steps (run in order, stop at first failure):**
```bash
# 1. Is the pod running?
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  --field-selector=status.phase!=Running --no-headers

# 2. Does the ingress exist and have TLS?
kubectl --context k3d-openchoreo get ingress -n openchoreo-control-plane

# 3. Is the TLS secret present?
kubectl --context k3d-openchoreo get secret openchoreo-tls-localhost \
  -n openchoreo-control-plane

# 4. Does the cert cover this hostname?
openssl x509 -in /tmp/openchoreo.localhost+2.pem -noout -text | grep -A1 "Subject Alternative"

# 5. Is /etc/hosts correct?
grep openchoreo /etc/hosts
```

---

### T6 — API returns 403/500 on namespace-related endpoints

**Error pattern in API pod logs:** `namespaces is forbidden: User system:serviceaccount:openchoreo-control-plane:openchoreo-api cannot list resource "namespaces"`

**Root cause:** `openchoreo-api` ClusterRole missing Kubernetes namespace RBAC.

**Fix:** Already applied in `install/helm/openchoreo-control-plane/templates/openchoreo-api/clusterrole.yaml`.
If it reoccurs (e.g., after rollback):
```bash
kubectl --context k3d-openchoreo patch clusterrole openchoreo-api --type=json -p='[
  {"op":"add","path":"/rules/-","value":{
    "apiGroups":[""],"resources":["namespaces"],"verbs":["get","list","watch"]
  }}
]'
```

---

### T7 — Thunder cannot connect to PostgreSQL

**Error pattern in Thunder pod logs:**
```
dial tcp: lookup port=5432: no such host
```
or
```
yaml: unmarshal errors: line 22: cannot unmarshal !!str '5432' into int
```

**Cause 1 — wrong config key (`host:` instead of `hostname:`):**
Thunder 0.11.0 uses `hostname:` as the config key for the PostgreSQL host. If the configmap
has `host:` instead, Thunder's hostname field is empty and it assembles the dial address
incorrectly (resulting in `lookup port=5432: no such host`).

**Cause 2 — port rendered as a quoted string:**
Thunder expects the port field as a YAML integer, not a quoted string. If the Helm template
renders `port: "5432"` instead of `port: 5432`, Thunder fails to unmarshal it.

Both are fixed in the current chart. To verify the rendered configmap is correct:
```bash
kubectl --context k3d-openchoreo get configmap -n openchoreo-control-plane \
  -l app.kubernetes.io/component=asgardeo-thunder -o yaml \
  | grep -A 20 "deployment.yaml:" | grep -E "hostname|port"
```
Expected: `hostname: "openchoreo-postgresql"` and `port: 5432` (no quotes around port).

---

### T8 — Thunder schema not initialized (`sp_app` missing)

**Error pattern in Thunder post-install hook or pod logs:**
```
pq: relation "sp_app" does not exist
```

**Root cause:** Asgardeo Thunder 0.11.0 does not auto-create its PostgreSQL schema on first
start (unlike its SQLite mode). The schema must be applied manually from the SQL scripts
bundled in the Thunder container image at `/opt/thunder/dbscripts/`.

**Fix:** → [Step 5.4 — Initialize Thunder PostgreSQL schemas](#54--initialize-thunder-postgresql-schemas)

After applying the schemas, re-run the post-install hook via:
```bash
helm upgrade openchoreo-control-plane install/helm/openchoreo-control-plane \
  --kube-context k3d-openchoreo --namespace openchoreo-control-plane \
  --skip-crds --values install/k3d/single-cluster/values-cp.yaml --wait --timeout 10m
```

---

### T9 — ComponentRelease webhook validation failures

#### T9a — `spec.workload.container.image: Required value`

**Error pattern:** Webhook returns `spec.workload.container.image: Required value`

**Root cause:** The v0.16.0 binary webhook validates `spec.workload` using native Go struct
types. It requires `spec.workload.container` (singular object with `image` field) in addition
to `spec.workload.containers` (plural map). The source code's CRD schema only requires
`containers`, but the deployed binary adds an additional `container` requirement.

**Fix:** Add `spec.workload.container` alongside `spec.workload.containers` in the manifest:
```yaml
spec:
  workload:
    containers:            # required by CRD schema (map form)
      main:
        image: your-image:tag
        command: [...]
    container:             # required by v0.16.0 binary webhook
      image: your-image:tag
      command: [...]
```

#### T9b — `undefined field 'containers'` in CEL type-check

**Error pattern:** Webhook returns type-check error: `undefined field 'containers'`

**Root cause:** The v0.16.0 binary registers `workload` in its webhook CEL environment as a
native Go `WorkloadData` struct which exposes `container` (singular). Accessing
`workload.containers[name]` fails type-check because `containers` is not a field on the
native struct type used for type-checking.

**Fix:** In `spec.componentType.resources[].template` CEL expressions, use
`workload.container.image` (not `workload.containers[name].image`):
```yaml
# WRONG (fails type-check in v0.16.0 binary):
image: "${workload.containers[parameters.containerName].image}"

# CORRECT (passes both type-check and runtime evaluation):
image: "${workload.container.image}"
```

---

### T10 — ReleaseBinding sync fails with CEL error

**Error pattern in ReleaseBinding status:**
```
CEL evaluation error in expression 'dataplane.gateway': no such key: gateway
```
or
```
CEL evaluation error in expression 'workload.containers[...].image': no such key: containers
```

**Root cause — `dataplane.gateway` does not exist at runtime:**
At runtime, the template engine serializes the `DataPlaneData` Go struct to `map[string]any`
using JSON field names. The field `DataPlaneData.PublicVirtualHost` serializes to
`publicVirtualHost`, not `gateway`. This expression passes webhook type-check (because the
binary's CEL env uses native struct types where `dataplane.gateway` may not even be checked,
or a different struct is used) but fails at runtime.

**Fix:** Replace `dataplane.gateway` with `dataplane.publicVirtualHost` in all
`spec.componentType.resources[].template` hostnames:
```yaml
# WRONG:
hostnames:
- "${metadata.environmentName}.${dataplane.gateway}"

# CORRECT:
hostnames:
- "${metadata.environmentName}.${dataplane.publicVirtualHost}"
```

Since `ComponentRelease.spec.componentType` is immutable, you must delete and recreate:
```bash
kubectl --context k3d-openchoreo delete componentrelease <name> -n <namespace>
# Then recreate with the correct expression
```

**Root cause — `workload.containers` not in runtime context:**
At runtime, `workload` in the CEL context is `{"container": {...}}` (for the v0.16.0 binary's
runtime context). Accessing `workload.containers[name].image` fails.

**Fix:** Use `workload.container.image` in templates (see T9b above).

---

### T11 — Greeter service returns 404

**Error pattern:**
```
curl "http://localhost:9080/greeter-service/" -H "Host: development.openchoreoapis.localhost"
→ 404 page not found
```

**Root cause — wrong URL path:**
The `ghcr.io/openchoreo/samples/greeter-service:latest` binary (Go module:
`github.com/wso2/choreo-sample-apps/go/greeter`) registers its HTTP handler at `/greeter/greet`,
not at `/` or `/greet`. The HTTPRoute applies a `ReplacePrefixMatch: /` rewrite, so
`/greeter-service/*` becomes `/*` at the pod. Requesting `/greeter-service/` sends `/` to
the pod, which has no handler → 404.

**Working URL:**
```bash
# Direct pod test (port-forward to pod port 9090):
curl "http://localhost:9090/greeter/greet?name=World"
# → Hello, World!

# Via gateway (port 9080, Host header required):
curl "http://localhost:9080/greeter-service/greeter/greet?name=World" \
  -H "Host: development.openchoreoapis.localhost"
# → Hello, World!

# Without name parameter:
curl "http://localhost:9080/greeter-service/greeter/greet" \
  -H "Host: development.openchoreoapis.localhost"
# → Hello, Stranger!
```

**Path breakdown:**
```
Gateway URL:  /greeter-service / greeter/greet
               ↑ PathPrefix     ↑ passed-through after ReplacePrefixMatch:/
Pod receives: /greeter/greet
```

---

### Debug command reference

```bash
# Stream controller-manager logs (correct label selector)
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=controller-manager' -f --tail=50

# Stream API server logs (correct label selector)
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=api-server' -f --tail=50

# Stream Thunder logs
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=asgardeo-thunder' -f --tail=50

# Cluster agent connectivity
kubectl --context k3d-openchoreo logs -n openchoreo-data-plane \
  -l app=cluster-agent --tail=20

# All pods status
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane
kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane

# List labeled org namespaces
kubectl --context k3d-openchoreo get namespaces \
  -l 'openchoreo.dev/controlplane-namespace=true'

# ComponentRelease and ReleaseBinding status
kubectl --context k3d-openchoreo get componentrelease -n default
kubectl --context k3d-openchoreo get releasebinding -n default \
  -o custom-columns='NAME:.metadata.name,STATUS:.status.conditions[0].status,MSG:.status.conditions[0].message'

# List dataplane workload namespaces (dp-* pattern)
kubectl --context k3d-openchoreo get ns | grep "^dp-"

# Check pods in all dataplane namespaces for an org+project
for NS in $(kubectl --context k3d-openchoreo get ns \
    -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n' | grep "^dp-"); do
  COUNT=$(kubectl --context k3d-openchoreo get pods -n $NS --no-headers 2>/dev/null | wc -l | tr -d ' ')
  echo "$NS: $COUNT pods"
done

# Check HTTPRoute status
kubectl --context k3d-openchoreo get httproute -A \
  -o custom-columns='NS:.metadata.namespace,NAME:.metadata.name,HOST:.spec.hostnames[0],STATUS:.status.conditions[0].reason'

# PostgreSQL — list databases
PG_POD=$(kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane \
  -l app.kubernetes.io/component=postgresql -o jsonpath='{.items[0].metadata.name}')
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -c '\l'

# PostgreSQL — list tables in thunderdb
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -d thunderdb -c '\dt'

# PostgreSQL — list tables in runtimedb
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -d runtimedb -c '\dt'

# PostgreSQL — list tables in casbindb (created when authz is enabled)
kubectl --context k3d-openchoreo exec -n openchoreo-control-plane $PG_POD \
  -- psql -U openchoreo -d casbindb -c '\dt'

# Enable debug logging on API pod (temporary — reverts on next rollout)
kubectl --context k3d-openchoreo patch deployment openchoreo-api \
  -n openchoreo-control-plane --type=json \
  -p='[{"op":"add","path":"/spec/template/spec/containers/0/args","value":["--log-level=debug"]}]'
kubectl --context k3d-openchoreo rollout status deployment/openchoreo-api \
  -n openchoreo-control-plane --timeout=60s
# Revert debug logging
kubectl --context k3d-openchoreo patch deployment openchoreo-api \
  -n openchoreo-control-plane --type=json \
  -p='[{"op":"remove","path":"/spec/template/spec/containers/0/args"}]'

# Restart a specific deployment
kubectl --context k3d-openchoreo rollout restart deployment/<name> -n openchoreo-control-plane
kubectl --context k3d-openchoreo rollout status deployment/<name> -n openchoreo-control-plane --timeout=60s
```
