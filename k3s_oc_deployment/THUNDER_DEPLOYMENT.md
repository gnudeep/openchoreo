# Deploy Thunder in OpenChoreo (k3d + single cluster)

This guide deploys the **Thunder** project into the `wso2-cloud` organization and `thunder` project.

## Prerequisites

- Cluster context: `k3d-openchoreo`
- OpenChoreo control plane, data plane, build plane are installed and running
- Organization + environments + deployment pipeline + project are applied
- External Secrets webhook is ready

Quick checks:

```bash
kubectl --context k3d-openchoreo -n openchoreo-control-plane get pods
kubectl --context k3d-openchoreo -n openchoreo-data-plane get pods
kubectl --context k3d-openchoreo -n openchoreo-build-plane get pods
kubectl --context k3d-openchoreo -n external-secrets get pods
```

## Step 1: Register DataPlane and BuildPlane for the org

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

## Step 2: Install the Docker build workflow in the org

```bash
sed 's/namespace: default/namespace: wso2-cloud/' \
  samples/component-workflows/docker.yaml \
  | kubectl --context k3d-openchoreo apply -f -
```

Verify:

```bash
kubectl --context k3d-openchoreo -n wso2-cloud get componentworkflows
```

## Step 3: Create the Thunder Component

Create this file as `/Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/component-thunder.yaml`:

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: Component
metadata:
  name: thunder
  namespace: wso2-cloud
spec:
  owner:
    projectName: thunder

  componentType: deployment/service
  autoDeploy: true
  expose:
    enabled: true

  parameters:
    replicas: 1
    port: 8090

  workflow:
    name: docker
    parameters:
      systemParameters:
        repository:
          url: https://github.com/asgardeo/thunder
          revision:
            branch: main
          appPath: .
      parameters:
        docker:
          context: .
          filePath: ./Dockerfile
```

Apply it:

```bash
kubectl --context k3d-openchoreo apply -f /Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/component-thunder.yaml
```

## Step 4: Trigger a build

Create a workflow run:

```bash
cat <<'EOF' | kubectl --context k3d-openchoreo apply -f -
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentWorkflowRun
metadata:
  name: thunder-build-01
  namespace: wso2-cloud
spec:
  componentRef:
    name: thunder
  workflowRef:
    name: docker
EOF
```

Monitor:

```bash
kubectl --context k3d-openchoreo -n wso2-cloud get componentworkflowruns
kubectl --context k3d-openchoreo -n openchoreo-ci-wso2-cloud get workflows
```

## Step 5: Verify deployment

```bash
kubectl --context k3d-openchoreo -n wso2-cloud get components
kubectl --context k3d-openchoreo -n wso2-cloud get workloads
kubectl --context k3d-openchoreo -n wso2-cloud get deployments
```

## Step 6: Access the service

Once deployed, you can access it via the OpenChoreo gateway for the **development** environment.

Check the gateway DNS prefix:

```bash
kubectl --context k3d-openchoreo -n wso2-cloud get environment development -o yaml | grep dnsPrefix
```

Then inspect the ingress/gateway routes for the component to determine the exact URL.

---

If any step fails, capture the error output and we can fix it quickly.
