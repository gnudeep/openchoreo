# Install OpenChoreo 0.14 on k3d (multi-node) — notes + issues encountered

This doc captures the actual install steps used and the problems we hit, with fixes.

## Target setup
- macOS + Colima + k3d
- k3d cluster: 1 server + 2 agents
- OpenChoreo 0.14 control plane, data plane, build plane
- Org: `wso2-cloud` with environments + pipeline + project

---

## 1) Create multi-node k3d cluster

```bash
k3d cluster delete openchoreo

k3d cluster create openchoreo \
  --servers 1 \
  --agents 2 \
  --k3s-arg "--disable=traefik@server:0" \
  --port "80:80@loadbalancer" \
  --port "443:443@loadbalancer"

kubectl --context k3d-openchoreo get nodes
```

---

## 2) Install cert-manager and Gateway API CRDs

```bash
# cert-manager CRDs (required)
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.14.4/cert-manager.crds.yaml

helm repo add jetstack https://charts.jetstack.io
helm repo update

helm install cert-manager jetstack/cert-manager \
  --namespace cert-manager --create-namespace \
  --version v1.14.4

# Gateway API CRDs
kubectl apply -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.1.0/standard-install.yaml
```

**Issue:** cert-manager install timed out on first run but pods were actually running. Verified with:
```
kubectl -n cert-manager get pods
```

---

## 3) Patch OpenChoreo CRDs (CEL rule issue)

OpenChoreo 0.14 CRDs include CEL rules like:
```
!has(self.forEach) || has(self.var)
```
which are rejected by the apiserver. We created a patch script to remove them.

Script:
`/Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/patch_openchoreo_crds.py`

Usage:
```bash
/Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/patch_openchoreo_crds.py \
  /Users/deep/Works/OpenChoreo/openchoreo/config/crd/bases
```

Then apply CRDs:
```bash
kubectl --context k3d-openchoreo apply -f /Users/deep/Works/OpenChoreo/openchoreo/config/crd/bases
```

---

## 4) Install control plane (skip CRDs)

```bash
helm install openchoreo-control-plane \
  oci://ghcr.io/openchoreo/helm-charts/openchoreo-control-plane \
  --version 0.14.0 \
  -n openchoreo-control-plane --create-namespace \
  --skip-crds
```

Verify:
```bash
kubectl -n openchoreo-control-plane get pods
```

---

## 5) Install External Secrets (required by data plane hooks)

```bash
helm repo add external-secrets https://charts.external-secrets.io
helm repo update

helm install external-secrets external-secrets/external-secrets \
  -n external-secrets --create-namespace

kubectl -n external-secrets get pods
```

**Issue:** data plane post-install hook failed until external-secrets webhook was ready. Waited for pods to be ready.

---

## 6) Install data plane (single-cluster settings)

```bash
helm install openchoreo-data-plane \
  oci://ghcr.io/openchoreo/helm-charts/openchoreo-data-plane \
  --version 0.14.0 \
  -n openchoreo-data-plane --create-namespace \
  --set gatewayController.enabled=false \
  --set gateway.selfSignedIssuer.enabled=false
```

Verify:
```bash
kubectl -n openchoreo-data-plane get pods
```

---

## 7) Install build plane

```bash
helm install openchoreo-build-plane \
  oci://ghcr.io/openchoreo/helm-charts/openchoreo-build-plane \
  --version 0.14.0 \
  -n openchoreo-build-plane --create-namespace \
  --set openbao.server.dev.enabled=true
```

---

## 8) Org + environments + pipeline + project

Files created in:
`/Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/`

Apply in order:
```bash
kubectl --context k3d-openchoreo apply -f org.yaml
kubectl --context k3d-openchoreo apply -f environments.yaml
kubectl --context k3d-openchoreo apply -f deployment-pipeline.yaml
kubectl --context k3d-openchoreo apply -f project-thunder.yaml
```

---

## 9) Register DataPlane and BuildPlane for the org (agent mode)

```bash
./install/add-data-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --dataplane-context k3d-openchoreo \
  --name default \
  --namespace wso2-cloud

./install/add-build-plane.sh \
  --enable-agent \
  --control-plane-context k3d-openchoreo \
  --buildplane-context k3d-openchoreo \
  --name default \
  --namespace wso2-cloud
```

Verify:
```bash
kubectl --context k3d-openchoreo -n wso2-cloud get dataplane
kubectl --context k3d-openchoreo -n wso2-cloud get buildplane
```

---

## 10) Thunder component + workflow

Files created:
- `component-thunder.yaml`
- `componentworkflowrun-thunder.yaml`
- `component-workflow-docker-thunder.yaml`

Apply:
```bash
kubectl --context k3d-openchoreo apply -f component-workflow-docker-thunder.yaml
kubectl --context k3d-openchoreo apply -f component-thunder.yaml
kubectl --context k3d-openchoreo apply -f componentworkflowrun-thunder.yaml
```

Monitor:
```bash
kubectl --context k3d-openchoreo -n wso2-cloud get componentworkflowruns
kubectl --context k3d-openchoreo -n openchoreo-ci-wso2-cloud get workflows
```

---

## Issues encountered and fixes

### 1) CRD validation errors (CEL rule)
**Error:** `!has(self.forEach) || has(self.var)` invalid.
**Fix:** patch CRDs using `patch_openchoreo_crds.py` and re-apply.

### 2) cert-manager CRDs missing
**Error:** `no matches for kind Certificate`.
**Fix:** explicitly apply cert-manager CRDs before control plane install.

### 3) Data plane CRD adoption conflicts
**Error:** existing CRDs owned by control plane.
**Fix:** use single-cluster values (`gatewayController.enabled=false`).

### 4) External Secrets webhook not ready
**Error:** failed post-install hook for ClusterSecretStore.
**Fix:** install external-secrets and wait for webhook deployment.

### 5) ComponentWorkflowRun rendering errors
**Error:** `ctx.*` not found in CEL.
**Fix:** use a custom workflow `docker-thunder` that avoids `ctx`.

### 6) BuildPlane agent handshake failures
**Root causes:**
- BuildPlane spec stripped (`spec: {}`) because CRD schema not applied.
- Agent planeID mismatch (`default-buildplane` vs `default`).
- Gateway could not read CA for BuildPlane in namespace `default`.

**Fixes applied:**
- Re-apply patched CRDs from repo.
- Set `clusterAgent.planeID=default` in build plane chart.
- Create BuildPlane in `default` namespace with `secretRef` to CA.
- Restart agent and verify handshake.

---

## Current blocker (if any)

At the last step, the BuildPlane in `default` namespace was still stored as `spec: {}` even after applying CRDs. This prevented the gateway from reading the CA and blocked agent handshake.

**Next action if still blocked:** restart the k3d cluster to refresh CRD schema cache:
```bash
k3d cluster stop openchoreo
k3d cluster start openchoreo
```

Then re-create the BuildPlane and restart the agent.

---

If you want, I can add a troubleshooting appendix and final verification steps once the build-plane handshake is fixed.
