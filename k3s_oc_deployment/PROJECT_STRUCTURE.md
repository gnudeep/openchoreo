# OpenChoreo Project Structure (Org → Project → Component → Workflows)

This document explains the OpenChoreo object model and how **DataPlane** and **BuildPlane** fit into the organization structure.

## 1) High‑level hierarchy

```
Organization (cluster‑scoped)
└── Namespace: <org-name> (e.g., wso2-cloud)
    ├── Environment(s)
    ├── DeploymentPipeline
    ├── Project(s)
    │   └── Component(s)
    │       └── ComponentWorkflowRun(s)
    ├── DataPlane (org‑level)
    └── BuildPlane (org‑level)
```

Key idea: **Organization = namespace**, and everything for that org lives inside it.

---

## 2) Core objects and relationships

### Organization (cluster‑scoped)
- Defines a top‑level org.
- Creates the namespace where the org’s resources live.
- Example: `Organization` named `wso2-cloud` → namespace `wso2-cloud`.

### Environment
- Represents a deployment stage (dev/qa/preprod/prod).
- Each environment references a `DataPlane`.
- Example: `Environment` “development” → `dataPlaneRef: default`.

### DeploymentPipeline
- Defines promotion paths between environments (dev → qa → preprod → prod).
- Projects bind to a pipeline.

### Project
- Logical grouping of components within the org.
- References a `DeploymentPipeline`.

### Component
- A deployable unit (service, web app, job, etc.).
- Defines build/deploy behavior and parameters.
- References a `ComponentWorkflow` by name.

### ComponentWorkflow
- Template for building/deploying a component.
- Defines schema + `runTemplate` for workflow (Argo Workflow).

### ComponentWorkflowRun
- A specific execution of a workflow.
- Uses `owner` + `workflow` to render a concrete workflow resource.

---

## 3) DataPlane and BuildPlane

### DataPlane (org‑level)
- Represents where **runtime workloads** are deployed.
- Used by environments.
- When a component is deployed, workloads are created in the DataPlane cluster.

### BuildPlane (org‑level)
- Represents where **build workflows** run.
- Used by `ComponentWorkflowRun`.
- Builds container images and pushes them to a registry.

### Agent mode
In your setup, both planes use the cluster agent to connect back to the control plane:
- BuildPlane and DataPlane CRs include `spec.agent`.
- Agents connect via the `cluster-gateway` WebSocket.

---

## 4) Example: Thunder in wso2‑cloud

```
Organization: wso2-cloud
├── Environment: development (dataPlaneRef: default)
├── DeploymentPipeline: default
├── Project: thunder
│   └── Component: thunder
│       └── ComponentWorkflowRun: thunder-build-01
├── BuildPlane: default
└── DataPlane: default
```

Build flow:
1. `ComponentWorkflowRun` created in `wso2-cloud`.
2. Control plane renders the workflow template.
3. Workflow is applied to the BuildPlane cluster (namespace `openchoreo-ci-wso2-cloud`).
4. Image is built and pushed.

Deploy flow:
1. Component uses the pipeline → environment mapping.
2. Workload is created in the DataPlane cluster.
3. Gateway routes traffic to the workload.

---

## 5) Recommended file layout (local project)

```
/Users/deep/Works/OpenChoreo/openchoreo/k3s_oc_deployment/
├── org.yaml
├── environments.yaml
├── deployment-pipeline.yaml
├── project-thunder.yaml
├── component-thunder.yaml
├── componentworkflowrun-thunder.yaml
├── buildplane-default-defaultns.yaml
└── THUNDER_DEPLOYMENT.md
```

---

## 6) Key namespaces

- `openchoreo-control-plane` → control plane services (API, UI, gateway)
- `openchoreo-data-plane` → runtime gateway + observability stack
- `openchoreo-build-plane` → build workflows (Argo) + agent
- `openchoreo-ci-<org>` → build workloads for a specific org
- `<org>` (e.g., `wso2-cloud`) → org‑level resources

---

If you want, I can add diagrams (ASCII or Mermaid) or include a troubleshooting section for common issues.
