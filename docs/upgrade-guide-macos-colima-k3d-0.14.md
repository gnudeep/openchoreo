# OpenChoreo Upgrade Guide (macOS + Colima + k3d) to v0.14.0

This guide documents the upgrade process we used to move an existing single-cluster OpenChoreo
deployment on macOS (Colima + k3d) from v0.13.x / latest-dev to **v0.14.0**.

It covers:
- Control Plane upgrade
- Data Plane upgrade
- External Secrets / ClusterSecretStore hook issue
- TLS listener re-check

## Prerequisites

- You already have a working OpenChoreo single-cluster install on k3d.
- You can access the cluster via `kubectl --context k3d-openchoreo`.

## 1) Export current Helm values

```bash
helm get values openchoreo-control-plane -n openchoreo-control-plane -o yaml > /tmp/oc-cp-values.yaml
helm get values openchoreo-data-plane -n openchoreo-data-plane -o yaml > /tmp/oc-dp-values.yaml
```

## 2) Clean deprecated keys in data-plane values

The v0.14.0 chart rejects deprecated `external-secrets` keys. Remove them from your values.

```bash
python3 - <<'PY'
p='/tmp/oc-dp-values.yaml'
with open(p) as f:
    lines = f.readlines()
out=[]
i=0
while i < len(lines):
    line = lines[i]
    if line.startswith('external-secrets:'):
        i += 1
        while i < len(lines) and (lines[i].startswith(' ') or lines[i].startswith('\t')):
            i += 1
        continue
    out.append(line)
    i += 1
with open('/tmp/oc-dp-values.clean.yaml','w') as f:
    f.writelines(out)
print('cleaned -> /tmp/oc-dp-values.clean.yaml')
PY
```

## 3) Upgrade Control Plane to v0.14.0

```bash
helm upgrade openchoreo-control-plane oci://ghcr.io/openchoreo/helm-charts/openchoreo-control-plane \
  --version 0.14.0 \
  --namespace openchoreo-control-plane \
  -f /tmp/oc-cp-values.yaml
```

## 4) Data Plane upgrade – handling External Secrets hook

The v0.14.0 data-plane chart includes a post-upgrade hook that creates a
`ClusterSecretStore` (for a fake dev SecretStore). If External Secrets CRDs
are missing, the upgrade fails.

We solved this by **disabling the fakeSecretStore hook during upgrade**:

```bash
helm upgrade openchoreo-data-plane oci://ghcr.io/openchoreo/helm-charts/openchoreo-data-plane \
  --version 0.14.0 \
  --namespace openchoreo-data-plane \
  -f /tmp/oc-dp-values.clean.yaml \
  --set fakeSecretStore.enabled=false
```

> If you need fake secrets for local testing later, you can re-enable
> `fakeSecretStore.enabled=true` once External Secrets CRDs are installed and working.

## 5) Confirm versions

```bash
helm list -A | grep openchoreo
```

Expected:
- `openchoreo-control-plane-0.14.0`
- `openchoreo-data-plane-0.14.0`

## 6) Optional: verify pods

```bash
kubectl --context k3d-openchoreo get pods -n openchoreo-control-plane
kubectl --context k3d-openchoreo get pods -n openchoreo-data-plane
```

## 7) TLS/wildcard listener (if using local HTTPS)

If you use local HTTPS access, ensure `gateway-default` has a wildcard HTTPS listener for
`*.openchoreo.localhost`. If you already added it previously, do **not** add again.

To check current listeners:

```bash
kubectl --context k3d-openchoreo -n openchoreo-control-plane get gateway gateway-default -o yaml
```

If missing, add it once:

```bash
kubectl --context k3d-openchoreo -n openchoreo-control-plane patch gateway gateway-default --type='json' -p='[
  {"op":"add","path":"/spec/listeners/-","value":{
    "name":"https-wildcard",
    "protocol":"HTTPS",
    "port":443,
    "hostname":"*.openchoreo.localhost",
    "allowedRoutes":{"namespaces":{"from":"Same"}},
    "tls":{"mode":"Terminate","certificateRefs":[{"kind":"Secret","name":"control-plane-tls","namespace":"openchoreo-control-plane"}]}
  }}
]'
```

