# AGENT.md — OpenChoreo Codebase Guide for AI Agents and Contributors

This file captures the non-obvious patterns, architectural decisions, and hard-won debugging
insights needed to work effectively in this repo. It is intended for AI coding agents (Claude
Code, Copilot, etc.) and human contributors who want to understand *why*, not just *what*.

Maintained in the fork: contributions and corrections welcome via PR.

---

## Table of Contents

- [Codebase Map](#codebase-map)
- [Key Binaries and Their Roles](#key-binaries-and-their-roles)
- [CRD and Controller Architecture](#crd-and-controller-architecture)
- [The ComponentRelease Deployment Pipeline](#the-componentrelease-deployment-pipeline)
- [CEL Templating System](#cel-templating-system)
- [Critical: Webhook vs Runtime CEL Environments](#critical-webhook-vs-runtime-cel-environments)
- [Development Workflow](#development-workflow)
- [Local k3d Cluster Patterns](#local-k3d-cluster-patterns)
- [Common Debugging Patterns](#common-debugging-patterns)
- [Binary Version Notes (v0.16.0)](#binary-version-notes-v0160)
- [Helm Chart Structure](#helm-chart-structure)

---

## Codebase Map

```
openchoreo/
├── api/v1alpha1/           CRD Go type definitions (structs, validation markers)
├── cmd/
│   ├── manager/            controller-manager binary (controllers + webhooks)
│   ├── openchoreo-api/     REST API server binary
│   └── cluster-gateway/    WebSocket gateway for cross-cluster agent communication
├── config/
│   ├── crd/bases/          Generated CRD YAML — apply with --server-side
│   └── rbac/               RBAC manifests (ClusterRoles, etc.)
├── docs/
│   ├── contributors/       Development guides, CRD guide, build engines
│   ├── crds/               CRD design docs (release.md is very useful)
│   ├── proposals/          Feature proposals (design history)
│   ├── templating/         CEL templating reference (templating.md, schema.md)
│   └── install-guide-macos-colima-k3d.md   Full local install runbook
├── install/
│   ├── helm/               Helm charts (control-plane, data-plane, build-plane)
│   └── k3d/                k3d cluster configs and per-cluster values files
├── internal/
│   ├── authz/              Casbin RBAC (SQLite + PostgreSQL adapters)
│   ├── cluster-gateway/    WebSocket server for cluster-agent connections
│   ├── controller/         One directory per CRD controller
│   ├── dataplane/          Client abstraction for talking to data plane clusters
│   ├── openchoreo-api/     API handler implementations
│   ├── pipeline/           ComponentContext building (component.go, types.go)
│   ├── template/           CEL template engine (engine.go, custom_functions.go)
│   ├── validation/         CEL type-checker for ComponentType/Trait webhooks
│   └── webhook/            Admission webhooks for each CRD
├── pkg/cli/                choreoctl CLI (cobra-based)
└── samples/                Sample YAML manifests for all CRD kinds
```

---

## Key Binaries and Their Roles

| Binary | Path | Role |
|--------|------|------|
| `manager` | `cmd/manager/` | Kubernetes controller-manager: runs all CRD controllers and admission webhooks |
| `openchoreo-api` | `cmd/openchoreo-api/` | REST API server behind Backstage UI; reads CRDs via informer cache |
| `cluster-gateway` | `cmd/cluster-gateway/` | WebSocket server; cluster-agents in data/build planes connect here |
| `choreoctl` | `cmd/choreoctl/` | CLI tool for interacting with OpenChoreo |

The `manager` binary is the most critical. It runs every controller **and** the admission webhooks.
When a new CRD type is created, both the controller and its webhook live in the same binary.

---

## CRD and Controller Architecture

OpenChoreo is a Kubebuilder project. CRD types live in `api/v1alpha1/`; controllers in
`internal/controller/<resource>/controller.go`. All controllers follow the standard
`Reconcile(ctx, req) (Result, error)` pattern.

### CRD Hierarchy (from organization down to deployed workload)

```
Organization
  └── Project
        └── Component          (what to build/deploy; references a ComponentType)
              └── ComponentRelease  (versioned deployment descriptor; immutable after creation)
                    └── ReleaseBinding  (binds a ComponentRelease to an Environment)
                          └── Release   (rendered K8s manifests; sent to data plane)
                                └── [Deployment, Service, HTTPRoute, ...]  (in data plane)

Environment   ─────────────────────────────────────────────────────╯  (target of ReleaseBinding)
DataPlane     ──────────────────────────────────────────────────────── (cluster for Environment)
ComponentType ────── defines templates + schema ──────────────────╮
                                                                   ↑
BuildPlane    ────── builds images ─────────────────────────────── ComponentRelease.workload.container.image
```

### Key Controller Locations

| Controller | Directory | Notes |
|-----------|-----------|-------|
| ComponentRelease | `internal/controller/componentrelease/` | Renders CEL templates into Release |
| ReleaseBinding | `internal/controller/releasebinding/` | Creates Release in correct namespace |
| Release | `internal/controller/release/` | Applies resources to data plane cluster |
| Organization | `internal/controller/organization/` | Creates namespace; sets controlplane label |
| DataPlane | `internal/controller/dataplane/` | Manages cluster-gateway connection |

### CRD Immutability Rules

Several CRDs use CEL `x-kubernetes-validations` to make fields immutable. Check
`config/crd/bases/openchoreo.dev_<kind>.yaml` for `x-kubernetes-validations` entries.

**ComponentRelease** — these fields are immutable after creation:
- `spec.workload`
- `spec.componentType`
- `spec.componentProfile`
- `spec.owner`
- `spec.traits`

**Consequence:** To change any of these, you must **delete and recreate** the ComponentRelease.
Use a version suffix in the name (e.g., `greeter-service-v1`, `greeter-service-v2`) to avoid
naming conflicts when doing rolling updates.

---

## The ComponentRelease Deployment Pipeline

Understanding the full chain from "developer pushes image" to "pod running in data plane":

```
1. Developer creates/updates ComponentRelease
   spec.workload.containers.<name>.image = "my-image:tag"
   spec.componentType.resources[].template = CEL templates
   spec.componentProfile.parameters = {port: 9090, exposed: true, ...}

2. ComponentRelease controller renders CEL templates
   Inputs: ComponentContext{metadata, workload, parameters, dataplane, ...}
   Output: []RenderedResource (fully resolved Kubernetes manifests)

3. ReleaseBinding controller
   Watches: ComponentRelease + Environment
   Creates: Release CR in the organization namespace
   Release.spec.resources = the rendered manifests from step 2

4. Release controller (internal/controller/release/)
   Watches: Release CR
   Action: Applies spec.resources to the data plane cluster via cluster-gateway
   Manages: Namespace pre-creation, stale resource cleanup, status tracking

5. Data plane cluster
   Namespace: dp-{org}-{project}-{environment}-{hash}
   Resources: Deployment, Service, HTTPRoute (or whatever the ComponentType defines)
```

### ReleaseBinding → Release name convention

The Release name is based on `{releasebinding-name}`, and the namespace created in the data
plane follows: `dp-{org-name}-{project-name}-{environment-name}-{8-char-hash}`.

### Checking deployment status end-to-end

```bash
# 1. ComponentRelease accepted by webhook?
kubectl get componentrelease <name> -n <org-ns>

# 2. ReleaseBinding synced?
kubectl get releasebinding <name> -n <org-ns> \
  -o jsonpath='{.status.conditions[0].message}'

# 3. Release created in data plane namespace?
kubectl get ns | grep "dp-"
kubectl get release -n <org-ns>   # release lives in org namespace

# 4. Pod running in data plane namespace?
kubectl get pods -n dp-<org>-<project>-<env>-<hash>

# 5. HTTPRoute accepted?
kubectl get httproute -n dp-<org>-<project>-<env>-<hash>
```

---

## CEL Templating System

Templates in `spec.componentType.resources[].template` use `${...}` expressions evaluated
with CEL. See `docs/templating/templating.md` for the full reference.

### Available top-level CEL variables at runtime

These are the variables available when the template engine evaluates expressions.
They come from `ComponentContext.ToMap()` in `internal/pipeline/component/context/component.go`,
which JSON-marshals the Go struct using JSON field names:

| CEL variable | Go type | JSON-serialized keys |
|---|---|---|
| `metadata` | `ComponentContextMetadata` | `name`, `namespace`, `componentName`, `environmentName`, `labels`, `podSelectors`, ... |
| `workload` | `WorkloadData` | `containers` (map), `endpoints` |
| `parameters` | `map[string]any` | whatever is in `spec.componentProfile.parameters` |
| `dataplane` | `DataPlaneData` | `publicVirtualHost`, `secretStore` |

**Source:** `internal/pipeline/component/context/types.go`

### Custom functions

| Function | Description |
|----------|-------------|
| `oc_omit()` | Sentinel value; causes the parent YAML key to be removed from output |
| `oc_merge(a, b, ...)` | Shallow-merge maps; later args override earlier |
| `oc_generate_name(args...)` | Generates valid K8s name with 8-char hash suffix |

**Source:** `internal/template/custom_functions.go`

### includeWhen and forEach

```yaml
resources:
- id: httproute
  includeWhen: "${parameters.exposed == true}"   # skip entire resource if false
  targetPlane: dataplane
  template: ...

- id: config-per-db
  forEach: "${parameters.databases}"             # generate one resource per item
  var: db
  template: ...
```

---

## Critical: Webhook vs Runtime CEL Environments

**This is the most important non-obvious pattern in the codebase.**

There are TWO separate CEL environments and they are NOT the same:

### 1. Webhook CEL environment (admission time)

- **Location:** `internal/validation/component/cel_env.go`
- **Purpose:** Type-checks `${...}` expressions in ComponentType/ComponentRelease templates
  when the resource is submitted to the API server
- **How variables are declared:** Native Go struct types (in source code: `cel.MapType`)
- **When it fails:** Returns HTTP 422 with `type check error: undefined field 'X'`

### 2. Runtime CEL environment (reconciliation time)

- **Location:** `internal/template/engine.go` — `buildEnv()` function
- **Purpose:** Actually evaluates `${...}` expressions during controller reconciliation
- **How variables are declared:** All variables declared as `cel.DynType`
- **How inputs are built:** `ComponentContext.ToMap()` JSON-marshals Go structs → `map[string]any`
- **When it fails:** ReleaseBinding status shows `CEL evaluation error: no such key: X`

### The mismatch problem

The runtime uses JSON field names from Go struct tags. If the webhook type-checker uses
native struct types, the field names it validates may differ from the JSON-serialized keys
the runtime actually provides.

**Confirmed mapping for the deployed v0.16.0 binary:**

| Expression | Webhook | Runtime | Verdict |
|---|---|---|---|
| `workload.container.image` | ✅ passes type-check | ✅ works (binary runtime) | Use this |
| `workload.containers[name].image` | ❌ type-check fails | would work in source | Do not use |
| `dataplane.publicVirtualHost` | ✅ passes type-check | ✅ JSON key from `PublicVirtualHost` | Use this |
| `dataplane.gateway` | context-dependent | ❌ key does not exist | Do not use |

**Rule:** When writing ComponentType/ComponentRelease templates, verify expressions against
the deployed binary version (not just source code) using a probe object if uncertain.

**Probe technique:** Create a minimal `ComponentType` or `ComponentRelease` with the
expression you want to test. If the webhook rejects it, the expression fails type-check.
If it's accepted but the ReleaseBinding fails, the expression fails at runtime.

---

## Development Workflow

### Build everything

```bash
make go.build          # builds all binaries to bin/dist/
make test              # unit tests
make lint              # golangci-lint
make lint-fix          # auto-fix lint issues
make code.gen          # regenerate CRD manifests and DeepCopy methods
make code.gen-check    # verify generated code is up-to-date (CI check)
```

### k3d development cluster

```bash
make k3d               # create cluster + build + load + install (all-in-one, 5-15 min)
make k3d.up            # create cluster only
make k3d.build         # build all component images
make k3d.load          # load images into cluster (skips registry pull)
make k3d.install       # helm install all planes
make k3d.configure     # register DataPlane resource
make k3d.status        # check pod status across all planes
make k3d.down          # delete cluster

# Component-level iteration
make k3d.update.controller      # rebuild + reload + restart controller-manager
make k3d.update.openchoreo-api  # rebuild + reload + restart api server
make k3d.logs.controller        # stream controller-manager logs
make k3d.logs.openchoreo-api    # stream api server logs
```

### Running controller locally (fast iteration)

```bash
# Scale down the cluster deployment
kubectl --context k3d-openchoreo-dev \
  -n openchoreo-control-plane scale deployment openchoreo-controller-manager --replicas=0

# Run locally with webhooks disabled (webhooks need cert-manager in cluster)
make go.run.manager ENABLE_WEBHOOKS=false
```

### Applying CRD schema changes

Always use `--server-side` to avoid ownership conflicts and handle large CRDs:

```bash
kubectl apply -f config/crd/bases/ --server-side
```

**Never skip this before a helm upgrade.** CRD drift (old schema in cluster, new binary
expecting new schema) causes controller-manager to fail to sync its informer cache — it
blocks *silently* with no error in pod logs, only in `WaitForCacheSync` output.

### Adding a new CRD

Follow `docs/contributors/adding-new-crd.md`. Key steps:
1. Add Go type to `api/v1alpha1/<kind>_types.go`
2. Run `make code.gen` to regenerate CRD YAML and DeepCopy
3. Add controller to `internal/controller/<kind>/`
4. Register controller in `cmd/manager/main.go`
5. Add webhook to `internal/webhook/<kind>/` if validation needed
6. Register webhook in `cmd/manager/main.go`

---

## Local k3d Cluster Patterns

### Context name

The single-cluster setup uses context `k3d-openchoreo` (production-like runbook in
`docs/install-guide-macos-colima-k3d.md`). The dev multi-node setup from `make k3d` uses
`k3d-openchoreo-dev`. Always pass `--context` explicitly.

### Namespace layout

| Namespace | Contents |
|-----------|----------|
| `openchoreo-control-plane` | API, UI, Thunder, controller-manager, cluster-gateway, PostgreSQL |
| `openchoreo-data-plane` | Envoy Gateway, cluster-agent, external-secrets |
| `openchoreo-build-plane` | Argo Workflows, container registry, cluster-agent (optional) |
| `default` | DataPlane CR, Organization CRs, ComponentType CRs |
| `<org-name>` | Project, Component, ComponentRelease, ReleaseBinding CRs |
| `dp-<org>-<project>-<env>-<hash>` | Actual workload pods in data plane |

### Organization namespace label requirement

The API binary ≥ 0.16.0 requires this label on organization namespaces to list them:
```bash
kubectl label namespace <org-name> "openchoreo.dev/controlplane-namespace=true" --overwrite
```

Without it, the UI and API show zero organizations/projects/components. This label is
normally set by the Organization controller — apply manually if the controller is not present.

### `service` ComponentType patch

The helm chart's default `service` ComponentType (in `default` namespace) uses
`${metadata.environmentName}.${dataplane.gateway}` for the HTTPRoute hostname. This fails
at runtime because `dataplane.gateway` does not exist as a JSON key. Patch it to
`dataplane.publicVirtualHost` after each install/upgrade:

```bash
kubectl get componenttype service -n default -o json \
  | python3 -c "
import json, sys
ct = json.load(sys.stdin)
for r in ct['spec']['resources']:
    if r['id'] == 'httproute':
        r['template']['spec']['hostnames'] = [
            h.replace('dataplane.gateway', 'dataplane.publicVirtualHost')
            for h in r['template']['spec']['hostnames']
        ]
print(json.dumps(ct))
" | kubectl apply -f -
```

---

## Common Debugging Patterns

### ComponentRelease rejected by webhook

```bash
# Apply and capture the full error
kubectl apply -f my-release.yaml 2>&1

# Common causes:
# "spec.workload.container.image: Required value"
#   → Add spec.workload.container: {image: ..., command: [...]} alongside containers map
#
# "type check error: undefined field 'containers'"
#   → Use workload.container.image, not workload.containers[name].image
#
# "type check error: undefined field 'X'"
#   → X is not in the binary's native CEL type environment; probe to find the correct name
```

### ReleaseBinding stuck in False / CEL runtime error

```bash
kubectl get releasebinding <name> -n <org-ns> \
  -o jsonpath='{.status.conditions[0].message}'

# "no such key: gateway"
#   → Change dataplane.gateway to dataplane.publicVirtualHost in componentType template
#
# "no such key: containers"
#   → Use workload.container.image in template (runtime has container singular, not containers map)
#
# ComponentRelease.spec is immutable → must delete and recreate
kubectl delete componentrelease <name> -n <org-ns>
kubectl apply -f corrected-release.yaml
```

### Controller-manager not reconciling (WaitForCacheSync)

```bash
kubectl logs -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=controller-manager' --tail=50 \
  | grep -iE "error|failed|cache|waitfor"

# Most common cause: Environment.spec.dataPlaneRef is a string instead of object
kubectl get environments -A -o json | python3 -c "
import json, sys
for item in json.load(sys.stdin).get('items', []):
    if isinstance(item['spec'].get('dataPlaneRef', {}), str):
        ns, name = item['metadata']['namespace'], item['metadata']['name']
        print(f'DELETE: {ns}/{name}')
"
# Delete the bad resources; controller will restart and sync
```

### Cluster-agent not connecting

```bash
# Check agent logs
kubectl logs -n openchoreo-data-plane -l app=cluster-agent --tail=20

# Check gateway logs
kubectl logs -n openchoreo-control-plane -l app=cluster-gateway --tail=20

# Version mismatch: gateway uses planeName+planeType; old binary used planeID
# Fix: ensure gateway image matches agent version
```

### Pod running but HTTP returns 404

Check what paths the application actually serves:
```bash
# Exec into pod and test directly
kubectl exec <pod> -n <dp-ns> -- wget -q -O- "http://localhost:<port>/<your-path>"

# Check binary for registered route strings
kubectl exec <pod> -n <dp-ns> -- strings /path/to/binary | grep "^/"
```

**Example:** `ghcr.io/openchoreo/samples/greeter-service:latest` serves at `/greeter/greet`,
not `/` or `/greet`. The HTTPRoute rewrites `/{componentName}/*` → `/*`, so the full gateway
path is `/{componentName}/greeter/greet`.

---

## Binary Version Notes (v0.16.0)

The GHCR images (`ghcr.io/openchoreo/*:latest-dev`) may not match the local source code.
Always check which binary is running:

```bash
# Get binary git revision from running pod
kubectl exec -n openchoreo-control-plane \
  $(kubectl get pod -n openchoreo-control-plane -l 'app.kubernetes.io/component=controller-manager' \
    -o jsonpath='{.items[0].metadata.name}') \
  -- /manager version 2>/dev/null || \
kubectl get pod -n openchoreo-control-plane \
  -l 'app.kubernetes.io/component=controller-manager' \
  -o jsonpath='{.items[0].spec.containers[0].image}'
```

### v0.16.0 specific constraints

These apply when running the v0.16.0 binary (gitRevision `8efc4077`):

1. **`workload.container` (singular) required in `spec.workload`:**
   The webhook validates using a native `WorkloadData` struct that expects `.Container`
   (singular). Both `spec.workload.container` and `spec.workload.containers` must be present.

2. **`dataplane.publicVirtualHost` (not `.gateway`):**
   The runtime JSON-serializes `DataPlaneData.PublicVirtualHost` as key `publicVirtualHost`.

3. **`autoDeploy: true` does not work:**
   The controller auto-creates ComponentReleases using `workload.containers[name]` expressions
   which fail the webhook. Use `autoDeploy: false` and create ComponentRelease manually.

4. **`ConnectionBinding` CRD is NOT in source:**
   If the controller pulls a newer `latest-dev` image, it may crash with
   `no kind is registered for the type *v1alpha1.ConnectionBinding`. Pin to a known-good
   image SHA if this happens.

### Pinning to a known-good image

```bash
# Pin controller-manager to v0.16.0 (SHA verified 2026-02-27)
kubectl set image deployment/controller-manager \
  manager="ghcr.io/openchoreo/controller@sha256:309d657959af26c5a0fe9282e43af061215c78bf1837fa4c46f4bc47dd5094b0" \
  -n openchoreo-control-plane
```

---

## Helm Chart Structure

```
install/helm/
├── openchoreo-control-plane/
│   ├── Chart.yaml
│   ├── values.yaml                      global defaults; postgresql.enabled=false
│   └── templates/
│       ├── asgardeo-thunder/
│       │   ├── configmap.yaml           Thunder DB config (postgres or sqlite)
│       │   └── post-install-hook.yaml   Registers Backstage OAuth app in Thunder
│       ├── openchoreo-api/
│       │   ├── clusterrole.yaml         RBAC — includes namespace list/get/watch
│       │   └── deployment.yaml          Reads AUTHZ_DATABASE_TYPE, AUTHZ_DATABASE_DSN
│       ├── postgresql/                  Bundled PostgreSQL (StatefulSet + Service + Secret)
│       └── default-resources/           Creates default Organization, Environments, etc.
├── openchoreo-data-plane/
│   └── values.yaml                      gateway.envoy.mountTmpVolume required on macOS
└── openchoreo-build-plane/
```

### PostgreSQL vs SQLite

Default `values.yaml`: SQLite everywhere (no external dependencies).
`install/k3d/single-cluster/values-cp.yaml`: PostgreSQL enabled (bundled StatefulSet).

Thunder does **not** auto-create its PostgreSQL schema. After first install:
```bash
# See install-guide-macos-colima-k3d.md Step 5.4 for full commands
kubectl exec $THUNDER_POD -- cat /opt/thunder/dbscripts/thunderdb/postgres.sql \
  | kubectl exec -i $PG_POD -- psql -U openchoreo -d thunderdb
kubectl exec $THUNDER_POD -- cat /opt/thunder/dbscripts/runtimedb/postgres.sql \
  | kubectl exec -i $PG_POD -- psql -U openchoreo -d runtimedb
```

### Key values to know

| values.yaml path | Effect |
|-----------------|--------|
| `postgresql.enabled` | Deploy bundled PostgreSQL StatefulSet |
| `asgardeoThunder.config.database.identity.type` | `"postgres"` or `"sqlite"` |
| `security.authz.databaseType` | `"postgres"` or `"sqlite"` for Casbin |
| `security.authz.databaseDSN` | PostgreSQL connection string for Casbin |
| `global.tls.enabled` | Enable HTTPS ingresses |
| `clusterGateway.enabled` | Deploy cluster-gateway for agent connections |
| `controllerManager.clusterGateway.enabled` | Tell controller to use local gateway |

---

## Useful References

| File | What it explains |
|------|-----------------|
| `docs/templating/templating.md` | Full CEL expression guide, forEach, includeWhen, oc_omit() |
| `docs/templating/schema.md` | ComponentType schema definition language |
| `docs/crds/release.md` | Release controller internals, stale resource cleanup |
| `docs/proposals/0537-introduce-component-type-definitions.md` | Design rationale for ComponentType |
| `docs/proposals/0482-modular-architecture-proposal.md` | Plane architecture design |
| `docs/install-guide-macos-colima-k3d.md` | Complete install + deploy + troubleshoot runbook |
| `internal/pipeline/component/context/types.go` | Runtime CEL variable types |
| `internal/template/engine.go` | CEL evaluation at reconciliation time |
| `internal/validation/component/cel_env.go` | CEL type environment for webhook |
| `samples/` | Working YAML examples for all CRD kinds |
