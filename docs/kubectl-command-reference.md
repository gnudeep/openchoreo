# kubectl Command Reference: Org to Deployment

End-to-end command reference covering organization setup, service deployment, observability,
version updates, and rollback.

## Table of Contents

1. [Create the Organization](#1-create-the-organization)
2. [Bootstrap Platform Resources](#2-bootstrap-platform-resources)
3. [Create the Project](#3-create-the-project)
4. [Deploy the Service](#4-deploy-the-service)
5. [Observe the Deployment](#5-observe-the-deployment)
6. [Test the Service](#6-test-the-service)
7. [Deploy a New Version](#7-deploy-a-new-version)
8. [Full Status Snapshot](#8-full-status-snapshot)
9. [Rollback](#9-rollback)
10. [Observe Logs](#10-observe-logs)
11. [Clean Up](#11-clean-up)

---

## 1. Create the Organization

```bash
kubectl apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Organization
metadata:
  name: wso2-cloud
spec: {}
EOF

# Wait for the namespace to be created by the organization controller
kubectl wait --for=jsonpath='{.status.phase}'=Active namespace/wso2-cloud --timeout=60s
```

---

## 2. Bootstrap Platform Resources

OpenChoreo does not auto-populate platform resources into a new organization namespace.
A Platform Engineer must create these before developers can deploy components.

```bash
# Copy the ComponentType from the default namespace
kubectl get componenttype service -n default -o json \
  | python3 -c "
import json, sys
ct = json.load(sys.stdin)
ct['metadata'] = {'name': ct['metadata']['name'], 'namespace': 'wso2-cloud'}
print(json.dumps(ct))
" \
  | kubectl apply -f -

# Create the Environment and DeploymentPipeline
kubectl apply -f - <<'EOF'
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

# Verify all platform resources are present
kubectl get componenttype,environment,deploymentpipeline -n wso2-cloud
```

---

## 3. Create the Project

```bash
kubectl apply -f - <<'EOF'
apiVersion: openchoreo.dev/v1alpha1
kind: Project
metadata:
  name: asgardeo
  namespace: wso2-cloud
spec:
  deploymentPipelineRef: default
EOF

kubectl get project asgardeo -n wso2-cloud
```

---

## 4. Deploy the Service

```bash
kubectl apply -f - <<'EOF'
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
  endpoints:
    greet:
      port: 9090
      type: HTTP
      visibility:
        - external
EOF
```

---

## 5. Observe the Deployment

```bash
# Watch Component become ready
kubectl get component greeter-service -n wso2-cloud -w

# Check the auto-created ComponentRelease and ReleaseBinding
kubectl get componentrelease,releasebinding -n wso2-cloud

# Wait for ReleaseBinding to be Ready
kubectl wait releasebinding greeter-service-development \
  -n wso2-cloud --for=condition=Ready --timeout=120s

# Inspect ReleaseBinding conditions in detail
kubectl get releasebinding greeter-service-development \
  -n wso2-cloud -o jsonpath='{.status.conditions}' | python3 -m json.tool

# Find the running pod (in the auto-created data plane namespace)
kubectl get pods -A -l openchoreo.dev/component=greeter-service

# Check the Deployment in the data plane namespace
kubectl get deployment -A -l openchoreo.dev/component=greeter-service

# Check the HTTPRoute (routing rules for Envoy Gateway)
kubectl get httproute -A -l openchoreo.dev/component=greeter-service

# Inspect the rendered Release resource (final K8s manifests)
kubectl get release greeter-service-development -n wso2-cloud -o yaml
```

---

## 6. Test the Service

```bash
# Test via localhost:9080 (Envoy Gateway)
curl http://localhost:9080/greeter-service/greeter/greet \
  -H "Host: development.openchoreoapis.localhost"

# With a name parameter
curl "http://localhost:9080/greeter-service/greeter/greet?name=Alice" \
  -H "Host: development.openchoreoapis.localhost"
```

> [!NOTE]
> If port 9080 is occupied by another process, use port-forwarding:
> ```bash
> kubectl port-forward -n openchoreo-data-plane svc/gateway-default 19080:9080 &
> curl http://localhost:19080/greeter-service/greeter/greet \
>   -H "Host: development.openchoreoapis.localhost"
> ```
> If the port was previously occupied and is now free, restart the k3d load balancer to
> re-establish the port binding:
> ```bash
> docker restart k3d-openchoreo-serverlb
> ```

---

## 7. Deploy a New Version

```bash
# Update the image tag in the Workload
kubectl patch workload greeter-service-workload -n wso2-cloud \
  --type merge \
  -p '{"spec":{"containers":{"main":{"image":"ghcr.io/openchoreo/samples/greeter-service:v2.0.0"}}}}'

# Watch a new ComponentRelease being created (the hash changes)
kubectl get componentrelease -n wso2-cloud -w

# Watch the ReleaseBinding switch to the new release
kubectl get releasebinding greeter-service-development -n wso2-cloud -w

# Watch the rolling update in the data plane
kubectl get pods -A -l openchoreo.dev/component=greeter-service -w
```

---

## 8. Full Status Snapshot

```bash
echo "=== Organization ===" && \
kubectl get organization wso2-cloud && \
echo "=== Platform Resources ===" && \
kubectl get componenttype,environment,deploymentpipeline,project -n wso2-cloud && \
echo "=== Component + Workload ===" && \
kubectl get component,workload -n wso2-cloud && \
echo "=== Releases ===" && \
kubectl get componentrelease,releasebinding,release -n wso2-cloud && \
echo "=== Data Plane Pod ===" && \
kubectl get pods -A -l openchoreo.dev/component=greeter-service && \
echo "=== HTTPRoute ===" && \
kubectl get httproute -A -l openchoreo.dev/component=greeter-service
```

---

## 9. Rollback

Every image or configuration change creates a new immutable `ComponentRelease`. Rolling back
means pointing the `ReleaseBinding` at an older one.

```bash
# List all ComponentReleases to find the target
kubectl get componentrelease -n wso2-cloud

# Roll back to a specific release
kubectl patch releasebinding greeter-service-development -n wso2-cloud \
  --type merge \
  -p '{"spec":{"releaseName":"greeter-service-<old-hash>"}}'

# Confirm the pod has rolled back
kubectl get pods -A -l openchoreo.dev/component=greeter-service -w
```

---

## 10. Observe Logs

```bash
# Get the data plane namespace where the pod runs
NS=$(kubectl get pods -A -l openchoreo.dev/component=greeter-service \
  --no-headers -o custom-columns=NS:.metadata.namespace | head -1)

# Stream pod logs
kubectl logs -n $NS -l openchoreo.dev/component=greeter-service -f

# Cluster-gateway logs (control plane ↔ data plane tunnel)
kubectl logs -n openchoreo-control-plane -l app=cluster-gateway --tail=50

# Cluster-agent logs (data plane side of the tunnel)
kubectl logs -n openchoreo-data-plane -l app=cluster-agent --tail=50

# Controller manager logs (reconciler activity)
kubectl logs -n openchoreo-control-plane \
  -l app.kubernetes.io/name=openchoreo-control-plane --tail=100 | grep greeter
```

---

## 11. Clean Up

```bash
# Remove component and workload
# (also triggers deletion of ComponentRelease, ReleaseBinding, Release, and the data plane pod)
kubectl delete component greeter-service -n wso2-cloud
kubectl delete workload greeter-service-workload -n wso2-cloud

# Remove platform resources
kubectl delete project asgardeo -n wso2-cloud
kubectl delete deploymentpipeline default -n wso2-cloud
kubectl delete environment development -n wso2-cloud
kubectl delete componenttype service -n wso2-cloud

# Remove the organization (also deletes the namespace and everything inside it)
kubectl delete organization wso2-cloud
```
