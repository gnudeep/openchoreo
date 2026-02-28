# Fork Changes: gnudeep/openchoreo

This file documents the differences between this fork's `local-dev-v2` branch and the
upstream [`openchoreo/openchoreo`](https://github.com/openchoreo/openchoreo) `main` branch.

**This file lives only in the fork and is not intended for upstream contribution.**

---

## Upstream sync status

| Item | Value |
|------|-------|
| Upstream base commit | `8bca244f` |
| Fork branch | `local-dev-v2` |
| Last synced | 2026-02-28 |
| Divergence | 1 commit ahead, 0 behind |

To re-sync with upstream:
```bash
git checkout main
git pull origin main          # origin = upstream openchoreo/openchoreo
git checkout local-dev-v2
git rebase main               # or: git merge main
# Resolve any conflicts (see "Conflict-prone files" below)
git push gnudeep local-dev-v2 --force-with-lease
```

---

## Changes in this fork

### 1. `AGENT.md` (new file, repo root)

**Why:** Codebase guide for AI coding assistants and new contributors. Covers the
CRD resource hierarchy, ComponentRelease immutability rules, the CEL webhook vs
runtime environment mismatch, common debugging patterns, and key architectural
decisions that are not obvious from reading the code alone.

**Upstream intent:** Could be contributed upstream as developer documentation.

---

### 2. `docs/` (new directory, 9 files)

**Why:** Practical operational documentation for local development and production
deployment on macOS + Colima + k3d. Upstream docs are sparse for this stack.

| File | Purpose |
|------|---------|
| `docs/install-guide-macos-colima-k3d.md` | Full local dev setup walkthrough including k3d, Colima, cert-manager, Helm install, greeter service deployment end-to-end |
| `docs/install-guide-macos-colima-k3d-local-dev.md` | Condensed version of the above |
| `docs/kubectl-command-reference.md` | Quick reference for common `kubectl` commands used with OpenChoreo CRDs |
| `docs/planes-architecture-and-setup.md` | Explanation of the control/data/build plane architecture |
| `docs/build-and-deploy-new-version.md` | How to build and deploy a new version of a component |
| `docs/deploy-service-new-organization.md` | Step-by-step: creating an org, project, component, and deploying a service |
| `docs/production-deployment-with-dr.md` | Production multi-cluster deployment with disaster recovery |
| `docs/upgrade-guide-macos-colima-k3d-0.14.md` | Upgrade guide from v0.14 on macOS/k3d |

**Key non-obvious details documented:**
- `service` ComponentType uses `dataplane.publicVirtualHost` (not `dataplane.gateway`) in CEL templates
- `autoDeploy: true` does not work in v0.16.0 for manual deployments — use `autoDeploy: false`
- ComponentRelease is immutable after creation; delete-and-recreate to change `spec.workload`
- The `go-greeter` binary registers its handler at `/greeter/greet`; the full gateway path is `/greeter-service/greeter/greet`
- CEL expressions: use `workload.container.image` for webhook compatibility and `dataplane.publicVirtualHost` for runtime compatibility

**Upstream intent:** The install guide could be contributed upstream as a community
guide. The other docs would benefit the project if contributed.

---

### 3. `install/helm/openchoreo-control-plane/templates/postgresql/` (3 new files)

**Why:** Bundled PostgreSQL 16 StatefulSet for local development. Provides databases
for Thunder (identity provider) when it is deployed separately pointing to this instance.

**Files:**
- `secret.yaml` — Kubernetes Secret with PostgreSQL credentials (from `values.postgresql.auth`)
- `service.yaml` — ClusterIP Service on port 5432
- `statefulset.yaml` — Single-replica PostgreSQL 16 with init script that creates:
  `thunderdb`, `runtimedb`, `userdb`, `casbindb`

**Disabled by default** (`postgresql.enabled: false` in `values.yaml`).
Enabled in `install/k3d/single-cluster/values-cp.yaml` for local k3d.

**Upstream intent:** Not suitable for upstream (upstream uses external managed PostgreSQL
or separate Thunder chart with its own persistence).

---

### 4. `install/helm/openchoreo-control-plane/values.yaml` (modified)

**Change:** Added top-level `postgresql:` section at end of file:
```yaml
postgresql:
  enabled: false
  image:
    repository: postgres
    tag: "16"
  auth:
    username: "openchoreo"
    password: "openchoreo"
    postgresPassword: "postgres"
  persistence:
    enabled: true
    size: 2Gi
    storageClassName: ""
  resources:
    requests: { cpu: "100m", memory: "256Mi" }
    limits:   { cpu: "500m", memory: "512Mi" }
  service:
    port: 5432
```

**Conflict-prone:** Low risk — appended at end of file. If upstream adds anything after
the `gateway.tls.certificateRefs` section, a conflict may occur.

---

### 5. `install/helm/openchoreo-control-plane/values.schema.json` (modified)

**Change:** Added `postgresql` property definition in the top-level `properties` object
(before the final closing braces). Matches the structure in `values.yaml`.

**Note:** The upstream chart has a pre-existing schema validation bug where sub-chart
values for `traefik` and `cert-manager` are rejected by `additionalProperties: false`
on the root schema. This is unrelated to our change and affects the upstream chart too.

**Conflict-prone:** Medium risk — modified near the end of a large JSON file.
Re-applying: add the `postgresql` block before the last `}` that closes `properties`.

---

### 6. `install/k3d/single-cluster/values-cp.yaml` (modified)

**Change:** Added at end of file:
```yaml
# Enable the bundled PostgreSQL StatefulSet for local development.
# Thunder (deployed separately) and other components can connect to:
#   host: <release-name>-postgresql  (e.g. openchoreo-cp-postgresql)
#   port: 5432, user: openchoreo / password: openchoreo
# Databases created on first start: thunderdb, runtimedb, userdb
postgresql:
  enabled: true
```

**Conflict-prone:** Low risk — appended at end of file.

---

### 7. `k3s_oc_deployment/` (new directory)

**Why:** Reference deployment artifacts and documentation from earlier work deploying
OpenChoreo on k3s. Contains the Thunder Helm chart (with PostgreSQL support), kgateway
chart, Backstage templates, cluster-gateway templates, CRD snapshots, and sample
OpenChoreo resource manifests.

**Not intended for upstream contribution** — this is local experimentation scaffolding.

---

## What was intentionally dropped from the previous `local-dev` branch

These changes from `local-dev` were NOT carried into `local-dev-v2` because upstream
already addressed them or rendered them obsolete:

| Old change | Reason dropped |
|------------|---------------|
| Casbin PostgreSQL adapter (`internal/authz/casbin/adapter.go`, `casbin.go`) | Upstream redesigned Casbin to use K8s CRDs (`AuthzRole`, `AuthzClusterRole`, etc.) instead of a database — the SQLite/PostgreSQL adapter is gone entirely |
| `AUTHZ_DATABASE_TYPE` / `AUTHZ_DATABASE_DSN` env vars in `deployment.yaml` | No longer needed; Casbin is CRD-based |
| Asgardeo Thunder Helm templates (`templates/asgardeo-thunder/`) | Thunder is now deployed as a separate Helm chart; main chart no longer owns it |
| `cluster-gateway` `planeName`/`planeType` param rename | Upstream reverted back to `planeID` and added a new Plane Lifecycle API |
| `internal/authz/init.go` `DatabaseType`/`DatabaseDSN` fields | Removed with Casbin redesign |
| `cmd/openchoreo-api/main.go` database env var wiring | Removed with Casbin redesign |
| `openchoreo-api/clusterrole.yaml` namespace RBAC | Already merged upstream |
| `config/crd/bases/openchoreo.dev_componentreleases.yaml` preserve-unknown-fields patch | Upstream CRD now has a proper typed schema for `spec.workload` including `container` (singular) as a first-class field |

---

## How to update this file after a rebase

After syncing `local-dev-v2` with a new upstream `main`:

1. Update the **Upstream sync status** table at the top with the new base commit SHA and date.
2. Review each changed file section — if upstream has modified the same file, update
   the "Conflict-prone" notes and re-describe the merge strategy.
3. If any of our changes become redundant (e.g., upstream adds an official install guide),
   move them to the "Intentionally dropped" table with the reason.
4. Run `git log main..local-dev-v2 --oneline` to verify the commit list is still accurate.
