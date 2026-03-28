# AGENT_DEPLOY_K3D-gpt-gpt-5.4-xhigh

Fast, agent-friendly deployment of OpenChoreo `v1.0.0` to local `k3d`.

This guide is for a quick, reliable local release deployment:
- uses released charts and images
- skips local image builds
- installs Control Plane + Data Plane
- includes the Thunder upgrade reconcile step
- includes the E2E prep and validation path that passed on this branch

## Critical Findings

1. Do not use `install/quick-start/.config.sh` as-is for `v1.0.0` on this branch. It still pins older dependency versions like Thunder `0.24.0`.
2. For `v1.0.0`, use these exact versions:
   - OpenChoreo Control Plane chart: `1.0.0`
   - OpenChoreo Data Plane chart: `1.0.0`
   - Thunder chart: `0.28.0`
   - cert-manager: `v1.19.4`
   - external-secrets: `2.0.1`
   - kgateway: `v2.2.1`
   - OpenBao chart: `0.25.6`
3. If upgrading an existing Thunder release, run `install/k3d/reconcile-thunder-upgrade.sh` right after the Helm upgrade. Thunder's published chart still relies on install-only setup hooks.
4. If upgrading an existing OpenChoreo Control Plane release, pre-apply the control-plane CRDs before the Helm upgrade.
5. Use Homebrew Go first in `PATH` on macOS before running E2E:
   - `export PATH="/opt/homebrew/bin:$PATH"`
   - this repo currently declares `go 1.24.12`
6. For E2E on this cluster, also register the shared `ClusterDataPlane` named `e2e-shared` and apply `test/e2e/k3d/internal-gateway.yaml`.
7. Run E2E with `E2E_CLUSTER_NAME=openchoreo`. The default make target context is not this cluster.
8. The validated result on this setup is:
   - base suite: `26/26` passed
   - `connections`: `9` passed, `2` skipped
   - `networkpolicy`: `10/10` passed
9. The expected `connections` skips on `v1.0.0` are:
   - cross-control-plane namespace dependency resolution
   - `environmentMapping`
10. The seeded local portal login is:
   - username: `admin@openchoreo.dev`
   - password: `Admin@123`
11. This branch should include these commits or equivalent changes:
   - `e7145caa` `Add Thunder upgrade reconcile step`
   - `d3adc4ff` `Align E2E suites with OpenChoreo v1.0.0`

---

## 0) Variables

```bash
export PATH="/opt/homebrew/bin:$PATH"
go version

REPO_DIR=/Users/deep/Works/OpenChoreo/openchoreo
CLUSTER=openchoreo
CTX=k3d-${CLUSTER}
CP_NS=openchoreo-control-plane
DP_NS=openchoreo-data-plane
THUNDER_NS=thunder
```

---

## 1) Fresh Cluster

Recommended for the fastest clean deployment.

```bash
k3d cluster delete ${CLUSTER} || true
k3d cluster create --config ${REPO_DIR}/install/k3d/single-cluster/config.yaml
docker exec k3d-${CLUSTER}-server-0 sh -c "cat /proc/sys/kernel/random/uuid | tr -d '-' > /etc/machine-id"
```

---

## 2) Install Prerequisites

```bash
kubectl apply --server-side \
  -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.4.1/experimental-install.yaml \
  --context ${CTX}

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
  --namespace cert-manager --create-namespace \
  --version v1.19.4 \
  --set crds.enabled=true \
  --kube-context ${CTX} \
  --wait --timeout 5m

helm upgrade --install external-secrets oci://ghcr.io/external-secrets/charts/external-secrets \
  --namespace external-secrets --create-namespace \
  --version 2.0.1 \
  --set installCRDs=true \
  --kube-context ${CTX} \
  --wait --timeout 5m

helm upgrade --install kgateway-crds oci://cr.kgateway.dev/kgateway-dev/charts/kgateway-crds \
  --namespace ${CP_NS} --create-namespace \
  --version v2.2.1 \
  --kube-context ${CTX}

helm upgrade --install kgateway oci://cr.kgateway.dev/kgateway-dev/charts/kgateway \
  --namespace ${CP_NS} --create-namespace \
  --version v2.2.1 \
  --set controller.extraEnv.KGW_ENABLE_GATEWAY_API_EXPERIMENTAL_FEATURES=true \
  --kube-context ${CTX} \
  --wait --timeout 5m
```

---

## 3) Install Thunder

```bash
helm upgrade --install thunder oci://ghcr.io/asgardeo/helm-charts/thunder \
  --namespace ${THUNDER_NS} --create-namespace \
  --version 0.28.0 \
  --values ${REPO_DIR}/install/k3d/common/values-thunder.yaml \
  --kube-context ${CTX} \
  --wait --timeout 10m
```

If this is an upgrade of an existing Thunder release, run:

```bash
bash ${REPO_DIR}/install/k3d/reconcile-thunder-upgrade.sh \
  --kube-context ${CTX} \
  --release thunder \
  --namespace ${THUNDER_NS} \
  --timeout 600
```

---

## 4) CoreDNS + Backstage Secret

```bash
kubectl apply -f ${REPO_DIR}/install/k3d/common/coredns-custom.yaml --context ${CTX}

kubectl create namespace ${CP_NS} --dry-run=client -o yaml | kubectl apply -f - --context ${CTX}

kubectl create secret generic backstage-secrets \
  -n ${CP_NS} \
  --context ${CTX} \
  --from-literal=backend-secret="$(head -c 32 /dev/urandom | base64)" \
  --from-literal=client-secret="backstage-portal-secret" \
  --from-literal=jenkins-api-key="placeholder-not-in-use"
```

---

## 5) Install Control Plane

Pre-apply CRDs before the chart install. This is also the safe path for upgrades.

```bash
kubectl apply --server-side --force-conflicts \
  -f ${REPO_DIR}/install/helm/openchoreo-control-plane/crds/ \
  --context ${CTX}

helm upgrade --install openchoreo-control-plane oci://ghcr.io/openchoreo/helm-charts/openchoreo-control-plane \
  --namespace ${CP_NS} --create-namespace \
  --version 1.0.0 \
  --values ${REPO_DIR}/install/k3d/single-cluster/values-cp.yaml \
  --kube-context ${CTX} \
  --wait --timeout 10m

kubectl wait -n ${CP_NS} \
  --for=condition=available deployment --all \
  --timeout=300s \
  --context ${CTX}
```

Extract the cluster-gateway CA into a ConfigMap:

```bash
kubectl wait -n ${CP_NS} \
  --for=condition=Ready certificate/cluster-gateway-ca \
  --timeout=180s \
  --context ${CTX}

kubectl get secret cluster-gateway-ca -n ${CP_NS} \
  -o jsonpath='{.data.ca\.crt}' \
  --context ${CTX} \
  | base64 -d \
  | kubectl create configmap cluster-gateway-ca \
      --from-file=ca.crt=/dev/stdin \
      -n ${CP_NS} \
      --dry-run=client -o yaml \
  | kubectl apply -f - --context ${CTX}
```

---

## 6) Install OpenBao

This creates the default `ClusterSecretStore` used by the local Data Plane.

```bash
bash ${REPO_DIR}/install/prerequisites/openbao/setup.sh --dev --seed-dev-secrets
```

---

## 7) Install Data Plane

Copy the cluster-gateway CA first:

```bash
kubectl create namespace ${DP_NS} --dry-run=client -o yaml | kubectl apply -f - --context ${CTX}

CA_CRT=$(kubectl get configmap cluster-gateway-ca \
  -n ${CP_NS} \
  -o jsonpath='{.data.ca\.crt}' \
  --context ${CTX})

kubectl create configmap cluster-gateway-ca \
  --from-literal=ca.crt="$CA_CRT" \
  -n ${DP_NS} \
  --dry-run=client -o yaml \
  | kubectl apply -f - --context ${CTX}
```

Install the Data Plane:

```bash
helm upgrade --install openchoreo-data-plane oci://ghcr.io/openchoreo/helm-charts/openchoreo-data-plane \
  --namespace ${DP_NS} --create-namespace \
  --version 1.0.0 \
  --values ${REPO_DIR}/install/k3d/single-cluster/values-dp.yaml \
  --kube-context ${CTX} \
  --wait --timeout 10m
```

Register the `DataPlane` resource:

```bash
kubectl wait -n ${DP_NS} \
  --for=condition=Ready certificate/cluster-agent-dataplane-tls \
  --timeout=180s \
  --context ${CTX}

AGENT_CA=$(kubectl get secret cluster-agent-tls \
  -n ${DP_NS} \
  -o jsonpath='{.data.ca\.crt}' \
  --context ${CTX} | base64 -d)

kubectl apply --context ${CTX} -f - <<EOF
apiVersion: openchoreo.dev/v1alpha1
kind: DataPlane
metadata:
  name: default
  namespace: default
spec:
  planeID: default
  clusterAgent:
    clientCA:
      value: |
$(echo "$AGENT_CA" | sed 's/^/        /')
  secretStoreRef:
    name: default
  gateway:
    ingress:
      external:
        http:
          host: openchoreoapis.localhost
          listenerName: http
          port: 19080
        name: gateway-default
        namespace: ${DP_NS}
EOF
```

---

## 8) Apply Default Sample Resources

```bash
kubectl apply -f ${REPO_DIR}/samples/getting-started/all.yaml --context ${CTX}
kubectl label namespace default openchoreo.dev/controlplane-namespace=true --overwrite --context ${CTX}
```

---

## 9) Prepare E2E Shared Data Plane Resources

The `connections` and `networkpolicy` suites use a shared `ClusterDataPlane`
named `e2e-shared`. Apply it after the local `DataPlane` is registered.

```bash
kubectl apply --context ${CTX} -f - <<EOF
apiVersion: openchoreo.dev/v1alpha1
kind: ClusterDataPlane
metadata:
  name: e2e-shared
spec:
  planeID: default
  clusterAgent:
    clientCA:
      value: |
$(echo "$AGENT_CA" | sed 's/^/        /')
  secretStoreRef:
    name: default
  gateway:
    ingress:
      external:
        name: gateway-default
        namespace: ${DP_NS}
        http:
          port: 29080
          host: e2e-dp.local
        https:
          port: 29443
          host: e2e-dp.local
      internal:
        name: gateway-internal
        namespace: ${DP_NS}
        http:
          port: 18080
          host: e2e-dp-internal.local
EOF

kubectl apply -f ${REPO_DIR}/test/e2e/k3d/internal-gateway.yaml --context ${CTX}

kubectl get clusterdataplane e2e-shared --context ${CTX}
kubectl get gateway gateway-internal -n ${DP_NS} --context ${CTX}
```

---

## 10) Fast Verification

Cluster state:

```bash
kubectl get pods -n ${CP_NS} --context ${CTX}
kubectl get pods -n ${DP_NS} --context ${CTX}
kubectl get pods -n ${THUNDER_NS} --context ${CTX}
kubectl get dataplane default -n default --context ${CTX} -o jsonpath='{.status.agentConnection.connected}{"\n"}'
kubectl get clusterdataplane e2e-shared --context ${CTX}
```

HTTP smoke tests:

```bash
curl -sS http://openchoreo.localhost:8080/ | head
curl -sS http://api.openchoreo.localhost:8080/health
curl -sS http://api.openchoreo.localhost:8080/ready
curl -sS http://api.openchoreo.localhost:8080/version
curl -sS http://thunder.openchoreo.localhost:8080/oauth2/jwks | head
curl -sS -u service_mcp_client:service_mcp_client_secret \
  -d grant_type=client_credentials \
  http://thunder.openchoreo.localhost:8080/oauth2/token
```

Browser login:

- URL: `http://openchoreo.localhost:8080/`
- Username: `admin@openchoreo.dev`
- Password: `Admin@123`

Expected results:
- portal returns `200`
- API health and ready return `200`
- API version reports `1.0.0`
- Thunder token request returns `access_token`

---

## 11) Run E2E And Validate

Preferred command:

```bash
cd ${REPO_DIR}
PATH="/opt/homebrew/bin:$PATH" make e2e.test \
  E2E_CLUSTER_NAME=${CLUSTER} \
  E2E_TEST_TIMEOUT=30m
```

Direct commands for suite-only reruns:

```bash
PATH="/opt/homebrew/bin:$PATH" go test ./test/e2e/ \
  -v -ginkgo.v -timeout 30m --e2e.kubecontext=${CTX}

PATH="/opt/homebrew/bin:$PATH" go test ./test/e2e/suites/connections \
  -v -ginkgo.v -timeout 30m -args -e2e.kubecontext=${CTX}

PATH="/opt/homebrew/bin:$PATH" go test ./test/e2e/suites/networkpolicy \
  -v -ginkgo.v -timeout 30m -args -e2e.kubecontext=${CTX}
```

Expected result on this `v1.0.0` setup:

- base suite: `26/26` passed
- `connections`: `9` passed, `2` skipped
- `networkpolicy`: `10/10` passed

Expected `connections` skips:

- `cross-control-plane-namespace dependency resolution is not supported by the v1.0.0 workload dependencies schema`
- `environmentMapping is not supported by the v1.0.0 workload dependencies schema`

If `make e2e.test` points at the wrong cluster, fix it by setting:

```bash
E2E_CLUSTER_NAME=${CLUSTER}
```

---

## 12) One-Block Summary

If you want the short operational summary for an agent:

1. Create fresh `k3d` cluster from `install/k3d/single-cluster/config.yaml`
2. Install Gateway API CRDs, cert-manager `v1.19.4`, external-secrets `2.0.1`, kgateway `v2.2.1`
3. Install Thunder `0.28.0` with `install/k3d/common/values-thunder.yaml`
4. If Thunder already existed, run `install/k3d/reconcile-thunder-upgrade.sh`
5. Apply CoreDNS config and create `backstage-secrets`
6. Pre-apply CP CRDs, then install OpenChoreo Control Plane chart `1.0.0`
7. Extract `cluster-gateway-ca` ConfigMap
8. Run OpenBao local setup
9. Install OpenChoreo Data Plane chart `1.0.0`
10. Register `DataPlane`
11. Apply `ClusterDataPlane e2e-shared` plus `test/e2e/k3d/internal-gateway.yaml`
12. Run smoke tests
13. Run `make e2e.test E2E_CLUSTER_NAME=openchoreo E2E_TEST_TIMEOUT=30m`

This is the fastest reliable release deployment plus E2E validation path verified against local `k3d` for `v1.0.0`.
