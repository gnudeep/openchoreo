# Planes: Architecture, Setup, and Registration

This document explains what the Control Plane, Data Plane, and Build Plane are, why each one
exists, how to install them, and how they connect to each other and to your organizations and
projects.

## Table of Contents

1. [The Big Picture](#1-the-big-picture)
2. [Why Three Planes?](#2-why-three-planes)
3. [How Planes Communicate](#3-how-planes-communicate)
4. [Control Plane](#4-control-plane)
5. [Data Plane](#5-data-plane)
6. [Build Plane](#6-build-plane)
7. [Registering Planes to the Control Plane](#7-registering-planes-to-the-control-plane)
8. [Connecting Planes to Organizations and Projects](#8-connecting-planes-to-organizations-and-projects)
9. [Single-Cluster vs Multi-Cluster](#9-single-cluster-vs-multi-cluster)

---

## 1. The Big Picture

OpenChoreo separates concerns into three distinct planes, each running in its own Kubernetes
cluster (or all sharing one cluster for local development):

```
  EXTERNAL TRAFFIC
  ┌───────────────────────────────────────────────────────────────────────────────┐
  │  Internet ──► DNS ──► Load Balancer                                          │
  │                           ├──► Traefik (Control Plane)  — API, UI, Thunder  │
  │                           └──► Envoy  (Data Plane)      — user workloads     │
  └───────────────────────────────────────────────────────────────────────────────┘

  CONTROL PLANE CLUSTER
  ┌───────────────────────────────────────────────────────────────────────────────┐
  │                                                                               │
  │  Traefik (ingress)    openchoreo-api    Asgardeo Thunder    Controller Mgr   │
  │                                                             (CRD reconcilers) │
  │                                                                               │
  │                         cluster-gateway  :8443                               │
  │                    ┌──────────────────────────────────────┐                  │
  │                    │  ConnectionManager                   │                  │
  │                    │  • dataplane/default  ◄─[WebSocket]  │                  │
  │                    │  • buildplane/default ◄─[WebSocket]  │                  │
  │                    └──────────────────────────────────────┘                  │
  └───────────────────────────────────────────────────────────────────────────────┘
                    ▲  WebSocket (mTLS)              ▲  WebSocket (mTLS)
                    │  agents initiate outbound      │  agents initiate outbound
                    │  gateway never dials in        │  gateway never dials in

  DATA PLANE CLUSTER                          BUILD PLANE CLUSTER
  ┌─────────────────────────────────┐         ┌─────────────────────────────────┐
  │  cluster-agent                  │         │  cluster-agent                  │
  │  (PLANE_TYPE=dataplane)         │         │  (PLANE_TYPE=buildplane)        │
  │                                 │         │                                 │
  │  Envoy Gateway                  │         │  Argo Workflows                 │
  │  (routes inbound HTTP/HTTPS)    │         │  (executes CI build jobs)       │
  │                                 │         │                                 │
  │  User Workload Pods             │         │  Container Registry             │
  │  ├─ dp-wso2-asgardeo-dev-*      │         │  (stores built images)          │
  │  └─ dp-foo-corp-backend-prod-*  │         │                                 │
  │                                 │         │                                 │
  │  External Secrets Operator      │         │                                 │
  │  (syncs secrets from CP)        │         │                                 │
  └─────────────────────────────────┘         └─────────────────────────────────┘
```

The arrows all point **outward from the data/build planes to the control plane**. The data and
build planes initiate the connections — the control plane never calls into them directly. This
is a key security and networking decision explained in [Section 3](#3-how-planes-communicate).

---

## 2. Why Three Planes?

### Why have a Control Plane at all?

Without a control plane you would manage every cluster directly: writing raw Kubernetes YAML for
Deployments, Services, HTTPRoutes, NetworkPolicies, and wiring them together manually. The
control plane provides the higher-level abstractions (Organization, Project, Component,
Environment) and the controllers that translate those abstractions into the right Kubernetes
resources across multiple clusters.

It is also the single source of truth. All state — which version is deployed where, which
environments exist, what the promotion pipeline looks like — lives here as CRDs. This makes
audit, rollback, and multi-team governance tractable.

### Why separate the Data Plane?

Running user workloads in the same cluster as the platform machinery creates problems:

| Problem | Consequence |
|---|---|
| A runaway workload exhausts cluster resources | Platform controllers crash, no more deployments |
| Platform upgrade requires downtime | Running services are interrupted |
| Different teams need different infrastructure | One cluster can't satisfy all security/compliance requirements |
| Cost | Build workloads on beefy nodes conflict with steady-state serving workloads |

A separate data plane means your running services are entirely unaffected by what happens to
the platform. You can upgrade, restart, or even replace the control plane without touching
any production pods.

You can also have **multiple data planes** — a cluster in one region, another in a different
cloud, one with GPUs — and the control plane manages all of them through the same abstractions.

### Why separate the Build Plane?

Builds are noisy. They clone repos, run compilers, build container images, and execute test
suites. They need large ephemeral disks, Docker-in-Docker or similar tooling, and lots of CPU
bursts. None of that belongs on the same nodes as your production services.

A separate build plane lets you:
- Use cheaper spot/preemptible nodes that can be terminated mid-build without affecting services
- Apply different security policies (builds need secrets like registry credentials; services don't)
- Scale build capacity independently of serving capacity
- Isolate build failures from production

The build plane is **optional** — for local development or simple setups you can run builds in
the same cluster as the data plane.

---

## 3. How Planes Communicate

This is the most important architectural concept to understand.

### The problem with "control plane calls data plane"

In a naive architecture, the control plane would hold Kubernetes API credentials for every data
plane cluster and call them directly. This requires:
- Every data plane cluster to expose its API server to the control plane network
- Firewall rules, VPN tunnels, or public IPs for each data plane
- Static credentials stored in the control plane

This breaks down at scale and creates a large attack surface.

### OpenChoreo's solution: reverse WebSocket tunnel

Instead, the data and build planes **call home** to the control plane via a WebSocket connection:

```
  STARTUP                                         DEPLOY-TIME
  ───────────────────────────────                 ──────────────────────────────────────────────

  Data Plane                                      Control Plane
  ┌─────────────┐                                 ┌────────────────────────────────────────────┐
  │             │  1. agent boots                 │                                            │
  │ cluster-    │                                 │  ReleaseBinding controller                 │
  │ agent       ├──── opens WebSocket ───────────►│  needs to deploy to data plane             │
  │             │     (mTLS, client cert)         │         │                                  │
  │             │                                 │         ▼                                  │
  │             │  2. gateway verifies cert        │  cluster-gateway.SendHTTPTunnelRequest()  │
  │             │     against DataPlane CR         │         │                                  │
  │             │     (reads clientCA field)       │         │ writes request into              │
  │             │                                 │         │ existing WebSocket connection     │
  │             │◄────────────────────────────────┼─────────┘                                  │
  │             │  3. receives HTTPTunnelRequest   │                                            │
  │             │     (e.g. apply Deployment)      │                                            │
  │             │                                 │                                            │
  │             │  4. executes against local K8s   │                                            │
  │             │     API using ServiceAccount     │                                            │
  │             │                                 │                                            │
  │             ├──── sends HTTPTunnelResponse ───►│  controller receives result                │
  │             │                                 │                                            │
  └─────────────┘                                 └────────────────────────────────────────────┘

  KEY POINT: The control plane never opens a new connection to the data plane.
             All communication flows through the single long-lived WebSocket
             that the agent established at startup.
```

**What this means for you:**
- Data plane clusters do **not** need to expose their Kubernetes API server externally
- No firewall rules are needed on the data plane side
- The data plane works behind NAT, in private networks, anywhere the outbound HTTPS is allowed
- Authentication is mutual TLS — both sides verify each other's certificates

### The cluster-agent

Every data plane and build plane runs a `cluster-agent` pod. It:
1. Reads its plane type and name from environment variables (`PLANE_TYPE=dataplane`, `PLANE_NAME=default`)
2. Opens a WebSocket connection to `cluster-gateway` using a client TLS certificate
3. Listens for HTTP tunnel requests from the control plane
4. Executes them against the local Kubernetes API using its in-cluster ServiceAccount
5. Returns the response back through the WebSocket
6. Reconnects automatically if the connection drops

### The cluster-gateway

The `cluster-gateway` runs in the control plane. It:
1. Accepts WebSocket connections from agents on port 8443
2. Verifies each agent's client certificate against the CA stored in the corresponding
   `DataPlane` or `BuildPlane` CR
3. Registers the connection under the plane's identity (type + name)
4. When a controller needs to reach a plane, routes the request through the registered connection
5. Supports multiple agents per plane for high-availability (round-robin)

---

## 4. Control Plane

### What it installs

```bash
helm install openchoreo-control-plane install/helm/openchoreo-control-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-control-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-cp.yaml
```

This deploys:

| Component | Purpose |
|---|---|
| **openchoreo-controller-manager** | Kubernetes controllers for all CRDs |
| **cluster-gateway** | WebSocket bridge accepting agent connections |
| **openchoreo-api** | REST API server (used by UI and `choreoctl`) |
| **openchoreo-ui** | Developer portal (Backstage) |
| **Asgardeo Thunder** | Identity provider / token service |
| **Traefik** | Ingress for the control plane services |
| **cert-manager** | TLS certificate management |

### Wait for it to be ready

```bash
kubectl --context k3d-openchoreo wait \
  --for=condition=available deployment/cluster-gateway \
  -n openchoreo-control-plane --timeout=120s
```

### What it does NOT do

The control plane **does not run your workloads**. It contains no Envoy Gateway, no Argo
Workflows, and no user namespaces. It is purely platform machinery.

---

## 5. Data Plane

### What it installs

```bash
helm install openchoreo-data-plane install/helm/openchoreo-data-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-data-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-dp.yaml
```

This deploys:

| Component | Purpose |
|---|---|
| **cluster-agent** | WebSocket agent that connects back to cluster-gateway |
| **KGateway / Envoy Gateway** | Ingress router — handles all inbound traffic to user workloads |
| **External Secrets Operator** | Syncs secrets from control plane into user namespaces |
| **Fluent Bit** | Collects and ships pod logs to observability plane |
| **Cilium** | Enforces network policies between components (cell isolation) |

### What the cluster-agent does here

After Helm installs the data plane, the `cluster-agent` pod starts and immediately tries to
connect to `cluster-gateway`. Once connected, the control plane can deploy Kubernetes resources
(Deployments, Services, HTTPRoutes) into this cluster — without having direct API credentials.

```bash
# Verify agent connected successfully
kubectl --context k3d-openchoreo logs -n openchoreo-data-plane \
  -l app=cluster-agent --tail=20 | grep "connected"
```

### What it does NOT know yet

After Helm installation, the data plane cluster is running but the control plane **does not know
it exists**. You must register it (see [Section 7](#7-registering-planes-to-the-control-plane)).

---

## 6. Build Plane

### What it installs

```bash
helm install openchoreo-build-plane install/helm/openchoreo-build-plane \
  --dependency-update \
  --kube-context k3d-openchoreo \
  --namespace openchoreo-build-plane \
  --create-namespace \
  --values install/k3d/single-cluster/values-bp.yaml
```

This deploys:

| Component | Purpose |
|---|---|
| **cluster-agent** | Same WebSocket agent as in data plane, but `PLANE_TYPE=buildplane` |
| **Argo Workflows** | Pipeline engine that executes build jobs |
| **Container Registry** | Local registry for storing built images |

### How builds run

When a developer creates a `ComponentWorkflowRun`, the control plane's
`ComponentWorkflowRunReconciler`:
1. Renders an Argo `Workflow` resource from the `ComponentWorkflow` template
2. Sends it to the build plane **through the cluster-agent tunnel**
3. Creates it in the `openchoreo-ci-<org>` namespace on the build plane
4. Polls the workflow status every 20 seconds (also through the tunnel)
5. When the workflow completes, extracts the built image URI and writes it to the `Workload`

The build plane never pushes results to the control plane — the control plane polls and pulls.

### Build plane vs data plane agent: the difference

Both run the same `cluster-agent` binary. The only difference is the `PLANE_TYPE` environment
variable: `buildplane` vs `dataplane`. The cluster-gateway uses this to look up the right
`BuildPlane` CR when verifying the agent's certificate.

---

## 7. Registering Planes to the Control Plane

Installing a Helm chart deploys the agent and workload infrastructure into the cluster, but it
does not tell the control plane about it. Registration is a separate step: creating a `DataPlane`
or `BuildPlane` **CRD in the control plane cluster**.

### Why is registration a separate step?

Because the CRD and the cluster are independent concerns:
- The CRD is metadata in the control plane: "here is a cluster I want to use"
- The Helm chart is infrastructure in the target cluster: "here are the agents and operators"

By keeping them separate, you can:
- Pre-register a cluster before its agent is deployed
- Replace the underlying cluster without changing the CRD (just re-deploy the Helm chart)
- Use the same CRD across environments without re-running Helm

### Register a Data Plane

The `add-data-plane.sh` script extracts TLS credentials from the target cluster and creates
the `DataPlane` CRD in the control plane.

```bash
# Single-cluster (agent mode — recommended)
./install/add-data-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default

# Multi-cluster (agent connects from a separate cluster)
./install/add-data-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo-cp \
  --dataplane-context k3d-openchoreo-dp \
  --name production
```

What the script does:
1. Extracts the cluster-agent's client CA certificate from the data plane namespace
2. Encodes it as base64
3. Creates a `DataPlane` CR in the control plane:

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: DataPlane
metadata:
  name: default
  namespace: default
spec:
  agent:
    enabled: true
    clientCA:
      value: <base64-encoded-CA-cert>   # used to verify agent's client certificate
  gateway:
    publicVirtualHost: openchoreoapis.localhost
    organizationVirtualHost: openchoreoapis.internal
```

Once this CR exists, the cluster-gateway starts accepting WebSocket connections from agents
that present a certificate signed by that CA, and associates them with the `default` data plane.

### Register a Build Plane

```bash
./install/add-build-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --name default
```

Creates a `BuildPlane` CR (simpler than DataPlane — no gateway config needed):

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: BuildPlane
metadata:
  name: default
  namespace: default
spec:
  agent:
    enabled: true
    clientCA:
      value: <base64-encoded-CA-cert>
```

> [!IMPORTANT]
> The `BuildPlane` CRD **requires agent mode**. Direct Kubernetes API access is not supported
> for build planes.

### Verify registration

```bash
# Data plane registered and agent connected
kubectl --context k3d-openchoreo get dataplane default -n default

kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l app=cluster-gateway | grep "agent registered" | tail -5

# Build plane registered and agent connected
kubectl --context k3d-openchoreo get buildplane default -n default

kubectl --context k3d-openchoreo logs -n openchoreo-build-plane \
  -l app=cluster-agent --tail=5 | grep "connected"
```

---

## 8. Connecting Planes to Organizations and Projects

After registration, the planes are available for use — but not yet associated with any
organization. You make that association through the `Environment` and `DeploymentPipeline`
resources.

### The connection chain

```
DataPlane (cluster reference)
    └── Environment (deployment context)
            └── DeploymentPipeline (promotion rules)
                    └── Project (application boundary)
                            └── Component (deployable unit)
```

Each layer answers one question:

| Resource | Question it answers |
|---|---|
| `DataPlane` | Which Kubernetes cluster runs workloads? |
| `Environment` | What is the runtime context (dev, staging, prod) and which cluster hosts it? |
| `DeploymentPipeline` | In what order do environments receive new releases? |
| `Project` | Which application does this component belong to, and what pipeline does it follow? |
| `Component` | What is the deployable unit and what are its runtime parameters? |

### Why this chain?

**DataPlane → Environment**: A single data plane cluster can host multiple environments.
For example, a `staging` and `integration` environment might both live on the same cluster,
but be completely isolated by namespace. The `Environment` resource names the context;
the `DataPlane` provides the cluster.

**Environment → DeploymentPipeline**: The pipeline defines which environments exist and in
what order releases flow through them (dev → staging → production). By pointing the pipeline
at specific environments, you declare the promotion path.

**DeploymentPipeline → Project**: Different applications may have different promotion strategies.
A fast-moving microservice team might want dev → prod with no gates. A regulated service might
need dev → QA → UAT → prod with manual approvals. Projects reference different pipelines.

**Project → Component**: Components inherit the pipeline from their project. When `autoDeploy`
is true, a component is automatically released to all environments in the pipeline without any
additional configuration.

### Create the connection (example)

```bash
# 1. Create an Environment that references the registered DataPlane
kubectl apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Environment
metadata:
  name: development
  namespace: wso2-cloud
spec:
  dataPlaneRef:
    kind: DataPlane
    name: default        # must match the DataPlane CR name created in Section 7
  isProduction: false
EOF

# 2. Create a DeploymentPipeline that includes the Environment
kubectl apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: DeploymentPipeline
metadata:
  name: default
  namespace: wso2-cloud
spec:
  promotionPaths:
    - sourceEnvironmentRef: development
      targetEnvironmentRefs: []
EOF

# 3. Create a Project that follows the DeploymentPipeline
kubectl apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Project
metadata:
  name: asgardeo
  namespace: wso2-cloud
spec:
  deploymentPipelineRef: default    # must match the DeploymentPipeline name above
EOF
```

At this point the chain is complete. Any Component created in project `asgardeo` with
`autoDeploy: true` will be automatically deployed to the `development` environment, which
maps to the `default` DataPlane cluster.

### What happens at deployment time

When the control plane deploys a component, the reconciliation chain does:

```
Component controller
  → reads DeploymentPipeline (to find root environment)
  → reads Environment (to find DataPlane reference)
  → reads DataPlane (to find agent connection details)
  → sends Kubernetes resources through cluster-gateway
      → cluster-gateway finds agent connection for "dataplane/default"
      → sends HTTPTunnelRequest through WebSocket
      → cluster-agent on data plane applies Deployment/Service/HTTPRoute
      → response returns through WebSocket
  → data plane now has the pod running
```

---

## 9. Single-Cluster vs Multi-Cluster

### Single-cluster (local development)

All three planes run in one k3d cluster. The agents still connect to the cluster-gateway,
but via the in-cluster service name (`cluster-gateway.openchoreo-control-plane.svc.cluster.local`).

```
k3d-openchoreo (one cluster)
├── openchoreo-control-plane namespace  → Control Plane
├── openchoreo-data-plane namespace     → Data Plane
├── openchoreo-build-plane namespace    → Build Plane
└── dp-<org>-<project>-<env>-<hash>    → User workload namespaces
```

The plane separation still provides isolation (separate namespaces, RBAC, network policies)
even within a single cluster.

### Multi-cluster (production)

Each plane runs in a dedicated cluster. The only change is that agents connect to the
cluster-gateway over the external network rather than in-cluster:

```yaml
# Data plane Helm values (multi-cluster)
clusterAgent:
  serverUrl: wss://cluster-gateway.your-domain.com:8443/ws
```

The `DataPlane` and `BuildPlane` CRDs, and everything else, remain identical. The
architecture is the same — only the network path changes.

### Summary: what you need for each scenario

| Scenario | Control Plane | Data Plane | Build Plane | Registration |
|---|---|---|---|---|
| Local dev (single cluster) | Helm install in k3d | Same cluster | Same cluster (optional) | `add-data-plane.sh --enable-agent` |
| Production (multi-cluster) | Dedicated cluster | Separate cluster(s) | Separate cluster (optional) | Same scripts, different contexts |
| Multiple data planes | One control plane | N clusters | Shared or per-cluster | One `DataPlane` CR per cluster |
