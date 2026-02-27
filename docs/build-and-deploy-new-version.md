# Building and Deploying a New Version

This guide explains how to release a new version of a service in OpenChoreo, covering both
deployment paths: updating a pre-built image and building from source.

## Two Deployment Paths

OpenChoreo supports two ways to get a new version running:

```
FROM-IMAGE (fast path):
  Update Workload image → Component detects change → new ComponentRelease → ReleaseBinding → Pod

FROM-SOURCE (build path):
  Create ComponentWorkflowRun → Argo Workflow builds image → Workload updated → same pipeline above
```

Both paths converge at the same immutable release pipeline once an image is available.

---

## Path 1: Deploy a New Pre-built Image

If your CI system (GitHub Actions, etc.) builds and pushes images externally, you only need to
update the image reference in the `Workload`.

```bash
kubectl patch workload greeter-service-workload -n wso2-cloud \
  --type merge \
  -p '{"spec":{"containers":{"main":{"image":"ghcr.io/openchoreo/samples/greeter-service:v2.0.0"}}}}'
```

That single change is enough. The Component controller detects the Workload changed, computes a new
hash, and kicks off the rest of the pipeline automatically.

### What happens internally

```
Workload updated (new image tag)
  └─ Component controller: computes hash(ComponentType + Workload + parameters)
      └─ Hash differs → creates new ComponentRelease  (immutable snapshot)
          └─ Updates ReleaseBinding to point at the new ComponentRelease
              └─ ReleaseBinding controller: re-renders Deployment manifest
                  └─ Release controller: applies to data plane → rolling update
```

---

## Path 2: Build from Source

This path uses the **Build Plane** (Argo Workflows) to build an image from source code.

### Prerequisites

- A Build Plane must be installed and configured (see [configure-build-plane.md](./configure-build-plane.md))
- A `ComponentWorkflow` must exist in your organization namespace

### Step 1: Copy a ComponentWorkflow into your namespace

`ComponentWorkflow` resources are namespace-scoped. The standard workflows (`docker`,
`google-cloud-buildpacks`) live in the `default` namespace — copy one to your org:

```bash
# Copy the docker workflow to wso2-cloud
kubectl get componentworkflow docker -n default -o json \
  | python3 -c "
import json, sys
cw = json.load(sys.stdin)
cw['metadata'] = {'name': cw['metadata']['name'], 'namespace': 'wso2-cloud'}
print(json.dumps(cw))
" \
  | kubectl apply -f -
```

### Step 2: Reference the workflow in your Component

Add `spec.workflow` to your Component to declare which workflow and repository it uses:

```yaml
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

  # Build configuration
  workflow:
    name: docker                              # references ComponentWorkflow
    systemParameters:
      repository:
        url: "https://github.com/your-org/your-repo"
        revision:
          branch: "main"
        appPath: "/path/to/service"           # subdirectory within repo
    parameters:
      docker:
        context: "/path/to/service"
        filePath: "/path/to/service/Dockerfile"
```

Apply the change:

```bash
kubectl apply -f component.yaml
```

### Step 3: Trigger a build with ComponentWorkflowRun

A **`ComponentWorkflowRun`** is one execution of the build workflow — analogous to a CI pipeline
run. Create a new one each time you want to build:

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: ComponentWorkflowRun
metadata:
  name: greeter-service-build-01          # increment for each build
  namespace: wso2-cloud
spec:
  owner:
    projectName: asgardeo
    componentName: greeter-service
  workflow:
    name: docker
    systemParameters:
      repository:
        url: "https://github.com/your-org/your-repo"
        revision:
          branch: "main"
          # commit: "abc1234"             # optional: pin to a specific commit
        appPath: "/path/to/service"
    parameters:
      docker:
        context: "/path/to/service"
        filePath: "/path/to/service/Dockerfile"
```

```bash
kubectl apply -f componentworkflowrun.yaml
```

### Step 4: Monitor the build

```bash
# Watch overall status
kubectl get componentworkflowrun greeter-service-build-01 -n wso2-cloud -w

# See the Argo Workflow created in the build plane
kubectl get workflow -n openchoreo-ci-wso2-cloud

# Check the built image once complete
kubectl get componentworkflowrun greeter-service-build-01 \
  -n wso2-cloud -o jsonpath='{.status.imageStatus.image}'
```

The `ComponentWorkflowRunReconciler` polls the Argo Workflow every 20 seconds. When the workflow
succeeds it extracts the built image URI from the Argo output and writes it into the `Workload`.
From that point the same pipeline as Path 1 takes over.

---

## How the Build Plane Works

```
  Developer creates ComponentWorkflowRun
              │
              ▼
  ┌───────────────────────────────────────────────────────────────────────────┐
  │  CONTROL PLANE                                                            │
  │                                                                           │
  │  ComponentWorkflowRunReconciler                                           │
  │  ┌─────────────────────────────────────────────────────────────────────┐ │
  │  │  1. Read ComponentWorkflow CR  (the build template)                 │ │
  │  │                                                                     │ │
  │  │  2. Substitute template variables:                                  │ │
  │  │       ${ctx.componentName}            → "greeter-service"           │ │
  │  │       ${ctx.orgName}                  → "wso2-cloud"                │ │
  │  │       ${systemParameters.repository.url} → "https://github.com/..." │ │
  │  │       ${parameters.docker.filePath}   → "/service/Dockerfile"       │ │
  │  │                                                                     │ │
  │  │  3. Send rendered Argo Workflow to build plane via cluster-gateway   │ │
  │  │     (WebSocket tunnel — same mechanism as all data plane calls)     │ │
  │  │                                                                     │ │
  │  │  4. Poll Argo Workflow status every 20s                             │ │
  │  │       Running   → requeue in 20s                                   │ │
  │  │       Failed    → mark ComponentWorkflowRun as failed               │ │
  │  │       Succeeded → extract built image URI from workflow output      │ │
  │  │                                                                     │ │
  │  │  5. Write built image to Workload.spec.containers.main.image        │ │
  │  └─────────────────────────────────────────────────────────────────────┘ │
  └───────────────────────────────────────────────┬───────────────────────────┘
                                                  │ Argo Workflow via tunnel
                                                  ▼
  ┌───────────────────────────────────────────────────────────────────────────┐
  │  BUILD PLANE  (namespace: openchoreo-ci-wso2-cloud)                       │
  │                                                                           │
  │  Argo Workflow execution steps:                                           │
  │  ┌───────────────────────────────────────────────────────────────────┐   │
  │  │  Step 1: git-clone                                                │   │
  │  │           git clone <url> --branch <branch>                       │   │
  │  │           git checkout <commit>  (if specified)                   │   │
  │  │                                                                   │   │
  │  │  Step 2: build                                                    │   │
  │  │           docker build -f <filePath> -t <image-name>:<tag> .      │   │
  │  │           OR: pack build using Google Cloud Buildpacks            │   │
  │  │                                                                   │   │
  │  │  Step 3: push                                                     │   │
  │  │           docker push <registry>/<image-name>:<tag>               │   │
  │  │                                                                   │   │
  │  │  Output:  image = "registry/wso2-cloud-greeter-service:v1"        │   │
  │  └───────────────────────────────────────────────────────────────────┘   │
  └───────────────────────────────────────────────────────────────────────────┘
                                                  │ image URI returned to control plane
                                                  ▼
                              Workload.spec.containers.main.image updated
                                                  │
                                                  ▼
                              Component controller detects change
                              → new ComponentRelease → new ReleaseBinding
                              → Release rendered → Pod updated in data plane
```

### ComponentWorkflow: the build template

A `ComponentWorkflow` is a **reusable build template** authored by Platform Engineers. It has two
parts:

**`schema`** — declares what parameters are required and their types/defaults:

```yaml
schema:
  systemParameters:          # fixed structure, PE can adjust defaults/descriptions
    repository:
      url: string
      revision:
        branch: string | default=main
        commit: string       # optional
      appPath: string | default=.
  parameters:                # PE-defined, developer-configurable
    docker:
      context: string | default=.
      filePath: string | default=./Dockerfile
```

**`runTemplate`** — an Argo Workflow template with `${...}` variable substitutions:

```yaml
runTemplate:
  apiVersion: argoproj.io/v1alpha1
  kind: Workflow
  spec:
    arguments:
      parameters:
        - name: git-repo
          value: ${systemParameters.repository.url}
        - name: branch
          value: ${systemParameters.repository.revision.branch}
        - name: docker-context
          value: ${parameters.docker.context}
```

Available template variables:

| Variable | Value |
|---|---|
| `${ctx.componentWorkflowRunName}` | Name of the ComponentWorkflowRun |
| `${ctx.componentName}` | Component name |
| `${ctx.projectName}` | Project name |
| `${ctx.orgName}` | Organization (namespace) |
| `${systemParameters.*}` | Repository URL, branch, commit, app path |
| `${parameters.*}` | Any PE-defined build parameters |

---

## The Immutable Release Pipeline

Both paths feed into the same pipeline once an image exists. The key design principle is that
**every version produces a new immutable `ComponentRelease`**.

```
Component controller computes:
  hash = SHA(ComponentType spec + Workload image + parameters + trait configs)

If hash changed → creates ComponentRelease/<component>-<hash>
                     (frozen snapshot of everything at this moment)
```

This means:

- **Rollback** is just pointing the ReleaseBinding at an older ComponentRelease:

  ```bash
  kubectl patch releasebinding greeter-service-development -n wso2-cloud \
    --type merge \
    -p '{"spec":{"releaseName":"greeter-service-968dd848f"}}'
  ```

- **Audit trail** — every ComponentRelease is preserved and shows exactly what was deployed.

- **Environment promotion** — a ReleaseBinding per environment (`development`, `staging`,
  `production`) can each point to a different ComponentRelease independently.

### Full pipeline diagram

```
Developer creates/updates:
  Workload (image)              ComponentWorkflowRun (source build)
       │                                    │
       │                          Argo Workflow runs in build plane
       │                                    │
       │                         Workload updated with built image
       └───────────────────┬──────────────────────┘
                           │
                           ▼
               Component controller
               computes release hash
                           │
                           ▼
               ComponentRelease/<name>-<hash>
               (immutable snapshot)
                           │
                           ▼
               ReleaseBinding/<name>-<env>
               (one per environment)
                           │
                           ▼
               ReleaseBinding controller
               renders K8s manifests
               using ComponentType templates
                           │
                           ▼
               Release/<name>-<env>
               (rendered Deployment, Service, HTTPRoute, ...)
                           │
                           ▼
               Release controller
               applies to data plane cluster
                           │
                           ▼
               Pod running  ✓
```

---

## Choosing a Workflow Type

Two standard `ComponentWorkflow` definitions ship with OpenChoreo:

| Workflow | Use when |
|---|---|
| `docker` | Your repo has a `Dockerfile` |
| `google-cloud-buildpacks` | No Dockerfile — auto-detects language and builds |

The `google-cloud-buildpacks` workflow also supports additional build parameters like `testMode`,
cache configuration, and resource limits for the build job. See
`samples/component-workflows/google-cloud-buildpacks.yaml` for the full schema.

---

## Quick Reference

| Goal | Action |
|---|---|
| Deploy a new image tag | `kubectl patch workload` with new image |
| Trigger a source build | Create a new `ComponentWorkflowRun` |
| Monitor build progress | `kubectl get componentworkflowrun -w` |
| See built image | Check `componentworkflowrun.status.imageStatus.image` |
| Roll back | Patch `releasebinding.spec.releaseName` to old ComponentRelease |
| See all releases | `kubectl get componentrelease -n <org>` |
