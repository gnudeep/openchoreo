# Deploying a Service to a New Organization

This guide walks through setting up a new organization from scratch and deploying your first service.
It covers the full platform bootstrapping process that a Platform Engineer performs before application
teams can deploy workloads.

We use the **Go Greeter Service** (pre-built image) as the example application.

## Overview

When you create a new Organization in OpenChoreo, the organization controller automatically creates
a Kubernetes namespace for it — but it does **not** pre-populate any platform resources. Before
developers can deploy components, a Platform Engineer must create:

1. **ComponentType** — defines the resource templates (Deployment, Service, HTTPRoute) for a class
   of component (e.g. `deployment/service`)
2. **DeploymentPipeline** — defines the promotion flow between environments
3. **Environment** — a deployment target (dev, staging, production) bound to a DataPlane
4. **Project** — a logical grouping of components

Only after these platform resources exist can developers create Components and Workloads.

```
  RESOURCE HIERARCHY  (what must exist before what)

  Cluster-scoped                    Namespace-scoped (inside org namespace)
  ──────────────────                ──────────────────────────────────────────────────────────

  Organization                      ComponentType   DeploymentPipeline   Environment
  "wso2-cloud"                      "service"       "default"            "development"
       │                                │                │                    │
       │ creates namespace              │                │          references │
       ▼                                │                │          DataPlane  │
  namespace/wso2-cloud                 │                │                    │
       │                                │                │                    │
       │ all below live here            │           references ───────────────┘
       │                                │           Environment
       │                                │                │
       │                                │           Project
       │                                │           "asgardeo"
       │                                │                │
       │                                │           references
       │                                │           DeploymentPipeline
       │                                │                │
       └────────────────────────────────┼────────────────┘
                                        │
                                    Component
                                    "greeter-service"
                                        │
                                    references ComponentType ──────────────────────────────┘
                                    owned by   Project
                                        │
                                    auto-creates (autoDeploy: true)
                                        ├──► ComponentRelease   (immutable snapshot)
                                        └──► ReleaseBinding     (per environment)
                                                  │
                                             renders via
                                             ComponentType templates
                                                  │
                                                  ▼
                                             Release
                                             (Deployment + Service + HTTPRoute)
                                                  │
                                             applied to
                                             Data Plane cluster
                                                  │
                                                  ▼
                                             Pod running in
                                             dp-wso2-cloud-asgardeo-development-<hash>
```

## Prerequisites

A running OpenChoreo cluster with:
- Control Plane installed
- Data Plane installed and the `default` DataPlane resource registered

Verify:
```bash
kubectl --context k3d-openchoreo get dataplane default -n default
```

## Step 1: Create the Organization

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Organization
metadata:
  name: wso2-cloud
spec: {}
EOF
```

Wait for the namespace to be created by the organization controller:

```bash
kubectl --context k3d-openchoreo wait --for=jsonpath='{.status.phase}'=Active \
  namespace/wso2-cloud --timeout=60s
```

## Step 2: Bootstrap the ComponentType

ComponentTypes are namespace-scoped and must be created in each organization namespace. The
`deployment/service` ComponentType provides templates for Deployment, ClusterIP Service, and
HTTPRoute resources.

Copy the standard `service` ComponentType from the `default` namespace:

```bash
kubectl --context k3d-openchoreo get componenttype service -n default -o json \
  | python3 -c "
import json, sys
ct = json.load(sys.stdin)
ct['metadata'] = {'name': ct['metadata']['name'], 'namespace': 'wso2-cloud'}
print(json.dumps(ct))
" \
  | kubectl --context k3d-openchoreo apply -f -
```

Alternatively, apply the ComponentType directly:

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentType
metadata:
  name: service
  namespace: wso2-cloud
spec:
  workloadType: deployment
  allowedWorkflows:
    - google-cloud-buildpacks
    - ballerina-buildpack
    - docker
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
  resources:
    - id: deployment
      targetPlane: dataplane
      template:
        apiVersion: apps/v1
        kind: Deployment
        metadata:
          name: ${metadata.name}
          namespace: ${metadata.namespace}
          labels: ${metadata.labels}
        spec:
          replicas: ${parameters.replicas}
          selector:
            matchLabels: ${metadata.podSelectors}
          template:
            metadata:
              labels: ${metadata.podSelectors}
            spec:
              containers:
                - name: ${parameters.containerName}
                  image: ${workload.containers[parameters.containerName].image}
                  imagePullPolicy: ${parameters.imagePullPolicy}
                  command: |
                    ${has(workload.containers[parameters.containerName].command) ? workload.containers[parameters.containerName].command : oc_omit()}
                  args: |
                    ${has(workload.containers[parameters.containerName].args) ? workload.containers[parameters.containerName].args : oc_omit()}
                  ports:
                    - name: http
                      containerPort: ${parameters.port}
                      protocol: TCP
                  resources:
                    requests:
                      cpu: ${parameters.resources.requests.cpu}
                      memory: ${parameters.resources.requests.memory}
                    limits:
                      cpu: ${parameters.resources.limits.cpu}
                      memory: ${parameters.resources.limits.memory}
    - id: service
      targetPlane: dataplane
      template:
        apiVersion: v1
        kind: Service
        metadata:
          name: ${metadata.componentName}
          namespace: ${metadata.namespace}
          labels: ${metadata.labels}
        spec:
          type: ClusterIP
          selector: ${metadata.podSelectors}
          ports:
            - name: http
              port: 80
              protocol: TCP
              targetPort: ${parameters.port}
    - id: httproute
      includeWhen: ${parameters.exposed == true}
      targetPlane: dataplane
      template:
        apiVersion: gateway.networking.k8s.io/v1
        kind: HTTPRoute
        metadata:
          name: ${metadata.name}
          namespace: ${metadata.namespace}
          labels: ${metadata.labels}
        spec:
          hostnames:
            - ${metadata.environmentName}.${dataplane.publicVirtualHost}
          parentRefs:
            - name: gateway-default
              namespace: openchoreo-data-plane
          rules:
            - matches:
                - path:
                    type: PathPrefix
                    value: /${metadata.componentName}
              filters:
                - type: URLRewrite
                  urlRewrite:
                    path:
                      type: ReplacePrefixMatch
                      replacePrefixMatch: /
              backendRefs:
                - name: ${metadata.componentName}
                  port: 80
```

## Step 3: Create the Environment and DeploymentPipeline

Create the `development` environment bound to the default DataPlane, and a DeploymentPipeline
that references it:

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Environment
metadata:
  name: development
  namespace: wso2-cloud
spec:
  dataPlaneRef:
    kind: DataPlane
    name: default
  isProduction: false
---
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
```

## Step 4: Create the Project

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Project
metadata:
  name: asgardeo
  namespace: wso2-cloud
spec:
  deploymentPipelineRef: default
EOF
```

## Step 5: Deploy the Component and Workload

Create the Component (platform configuration) and Workload (developer contract) for the
Go Greeter Service:

```bash
kubectl --context k3d-openchoreo apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Component
metadata:
  name: greeter-service
  namespace: wso2-cloud
spec:
  owner:
    projectName: asgardeo
  componentType: deployment/service
  autoDeploy: true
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
---
apiVersion: openchoreo.dev/v1alpha1
kind: Workload
metadata:
  name: greeter-service-workload
  namespace: wso2-cloud
spec:
  owner:
    componentName: greeter-service
    projectName: asgardeo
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
        - key: GITHUB_REPOSITORY
          value: openchoreo/openchoreo
  endpoints:
    greet:
      port: 9090
      type: HTTP
      visibility:
        - external
EOF
```

Because `autoDeploy: true` is set on the Component, OpenChoreo automatically creates a
ComponentRelease and ReleaseBinding for each environment in the pipeline.

## Step 6: Verify the Deployment

### Check the Component is ready

```bash
kubectl --context k3d-openchoreo get component greeter-service -n wso2-cloud
```

Expected:
```
NAME               AGE
greeter-service    2m
```

### Check auto-created releases

```bash
kubectl --context k3d-openchoreo get componentrelease,releasebinding -n wso2-cloud
```

Expected:
```
NAME                                                    AGE
componentrelease.openchoreo.dev/greeter-service-...    2m

NAME                                                         READY   ...
releasebinding.openchoreo.dev/greeter-service-development    True    2m
```

Wait for the ReleaseBinding to become Ready:

```bash
kubectl --context k3d-openchoreo wait releasebinding greeter-service-development \
  -n wso2-cloud --for=condition=Ready --timeout=120s
```

### Check the pod is running

```bash
kubectl --context k3d-openchoreo get pods -A -l openchoreo.dev/component=greeter-service
```

The pod runs in a namespace derived from the organization, project, and environment:
`dp-wso2-cloud-asgardeo-development-<hash>`

### Check the HTTPRoute

```bash
kubectl --context k3d-openchoreo get httproute -A -l openchoreo.dev/component=greeter-service
```

## Step 7: Test the Service

The service is exposed via Envoy Gateway on port 9080 with hostname
`development.openchoreoapis.localhost`.

> [!NOTE]
> In a single-cluster k3d setup, `localhost:9080` is mapped to the Envoy Gateway. If another
> process is already occupying port 9080 on your host, use port-forwarding instead:
> ```bash
> kubectl --context k3d-openchoreo port-forward \
>   -n openchoreo-data-plane svc/gateway-default 19080:9080
> ```
> Then substitute `localhost:19080` for `localhost:9080` in the commands below.

### Basic greeting

```bash
curl http://localhost:9080/greeter-service/greeter/greet \
  -H "Host: development.openchoreoapis.localhost"
```

Expected response:
```
Hello, Stranger!
```

### Greeting with a name

```bash
curl "http://localhost:9080/greeter-service/greeter/greet?name=Alice" \
  -H "Host: development.openchoreoapis.localhost"
```

Expected response:
```
Hello, Alice!
```

## Troubleshooting

### ReleaseBinding stuck / not Ready

Check the ReleaseBinding conditions:

```bash
kubectl --context k3d-openchoreo get releasebinding greeter-service-development \
  -n wso2-cloud -o jsonpath='{.status.conditions}' | python3 -m json.tool
```

Check the cluster-gateway and cluster-agent logs:

```bash
kubectl --context k3d-openchoreo logs -n openchoreo-control-plane \
  -l app=cluster-gateway --tail=50

kubectl --context k3d-openchoreo logs -n openchoreo-data-plane \
  -l app=cluster-agent --tail=50
```

### ComponentType not found

Confirm the ComponentType exists in the organization namespace (not just in `default`):

```bash
kubectl --context k3d-openchoreo get componenttype -n wso2-cloud
```

OpenChoreo resolves all platform resources (ComponentType, DeploymentPipeline, Environment)
within the **same namespace as the Component**. Resources in the `default` namespace are not
visible to components in other namespaces.

### Cannot connect to localhost:9080

Check whether another process is (or was) listening on port 9080 on your host:

```bash
lsof -i :9080 -P
```

If another process occupied port 9080 when k3d was started, the Colima/Docker SSH port forwarder
may have failed to bind the port. Stopping the conflicting process and then restarting the k3d
load balancer re-establishes the binding:

```bash
# After stopping the conflicting process:
docker restart k3d-openchoreo-serverlb
```

If another process is still using port 9080, use port-forwarding instead as shown in [Step 7](#step-7-test-the-service).

## Clean Up

```bash
# Remove the component, workload, and auto-created releases
kubectl --context k3d-openchoreo delete component greeter-service -n wso2-cloud
kubectl --context k3d-openchoreo delete workload greeter-service-workload -n wso2-cloud

# Remove platform resources
kubectl --context k3d-openchoreo delete project asgardeo -n wso2-cloud
kubectl --context k3d-openchoreo delete deploymentpipeline default -n wso2-cloud
kubectl --context k3d-openchoreo delete environment development -n wso2-cloud
kubectl --context k3d-openchoreo delete componenttype service -n wso2-cloud

# Remove the organization (also deletes the namespace)
kubectl --context k3d-openchoreo delete organization wso2-cloud
```
