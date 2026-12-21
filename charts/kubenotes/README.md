# KubeNotes Helm Chart

Official Helm chart for **[KubeNotes](https://github.com/barisMarathon/kubenotes)** — a strictly read-only, team-shared Kubernetes note-taking & live cluster status map.

## Highlights & Invariants

* **Strictly Read-Only RBAC:** The `ClusterRole` grants **only** `get`, `list`, and `watch` on `namespaces`, `pods`, and `apps/deployments`. No mutating verbs are ever requested.
* **Safe SQLite Persistence:** `replicas: 1` and `strategy.type: Recreate` are enforced so two pods never concurrently lock the same `ReadWriteOnce` SQLite volume (`/data/kubenotes.db`).
* **Restricted Pod Security Standards:** Runs as non-root UID/GID `10001`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, and `seccompProfile.type: RuntimeDefault`.
* **Safe Uninstalls by Default:** `persistence.keepOnDelete: true` attaches `"helm.sh/resource-policy": keep` to the PVC so `helm uninstall` does not wipe your team's notes.

## Quick Start

### Install from GHCR OCI Registry (Recommended)

```bash
helm install kubenotes oci://ghcr.io/barismarathon/charts/kubenotes \
  --version 0.2.0 \
  --namespace kubenotes \
  --create-namespace

kubectl -n kubenotes port-forward svc/kubenotes 8080:8080
# Open http://localhost:8080 (first-run /setup creates your initial Admin account)
```

### Install from a Local Checkout

```bash
helm install kubenotes ./charts/kubenotes \
  --namespace kubenotes \
  --create-namespace
```

Verify the deployment using the built-in Helm test hook:

```bash
helm test kubenotes -n kubenotes
```

## Common Configurations

### Fixed `NodePort` (e.g. behind HAProxy / pfSense)

```bash
helm upgrade --install kubenotes ./charts/kubenotes \
  --namespace kubenotes \
  --create-namespace \
  --set clusterName=my-cluster \
  --set service.type=NodePort \
  --set service.nodePort=30080
```

### Ingress with TLS (Traefik / NGINX + cert-manager)

```yaml
# values-ingress.yaml
clusterName: prod-cluster
ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt-prod
  hosts:
    - host: kubenotes.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: kubenotes-tls
      hosts:
        - kubenotes.example.com
```

```bash
helm upgrade --install kubenotes ./charts/kubenotes -n kubenotes --create-namespace -f values-ingress.yaml
```

### Migrating from `install.yaml` Without Losing Notes

If you previously installed KubeNotes with `deploy/install.yaml` and already have a `kubenotes-data` PVC:

1. Delete the non-Helm resources **except** the `kubenotes-data` PVC (and `kubenotes` Namespace):
   ```bash
   kubectl -n kubenotes delete deploy/kubenotes svc/kubenotes sa/kubenotes
   kubectl delete clusterrole/kubenotes-readonly clusterrolebinding/kubenotes-readonly
   ```
2. Install the chart pointing at the existing PVC:
   ```bash
   helm install kubenotes ./charts/kubenotes \
     --namespace kubenotes \
     --set persistence.existingClaim=kubenotes-data
   ```

### Declarative Initial Admin Bootstrap

Create a Secret containing `username`, `password`, and optionally `displayName`:

```bash
kubectl -n kubenotes create secret generic kubenotes-admin \
  --from-literal=username=admin \
  --from-literal=password='change-me-strong-password' \
  --from-literal=displayName='Platform Admin'

helm upgrade --install kubenotes ./charts/kubenotes \
  --namespace kubenotes \
  --set adminBootstrap.existingSecret=kubenotes-admin
```

*(Only applied when the SQLite database has 0 users.)*

## Key Parameters

| Key | Default | Description |
| :--- | :--- | :--- |
| `image.repository` | `ghcr.io/barismarathon/kubenotes` | Container image repository |
| `image.tag` | `""` (uses `Chart.appVersion`) | Container image tag override |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy |
| `clusterName` | `"in-cluster"` | Display name shown in the UI (`KUBENOTES_CLUSTER_NAME`) |
| `serviceAccount.create` | `true` | Create ServiceAccount |
| `serviceAccount.automount` | `true` | Mount SA token for read-only in-cluster K8s API access |
| `rbac.create` | `true` | Create strictly read-only `ClusterRole` & `ClusterRoleBinding` |
| `persistence.enabled` | `true` | Persist `/data/kubenotes.db` on a RWO PVC |
| `persistence.size` | `1Gi` | PVC storage size |
| `persistence.storageClass` | `""` | StorageClass name (`""` = cluster default, `"-"` = disable dynamic provisioning) |
| `persistence.existingClaim` | `""` | Reuse an existing PVC instead of creating one |
| `persistence.keepOnDelete` | `true` | Add `helm.sh/resource-policy: keep` to PVC |
| `service.type` | `ClusterIP` | Service type (`ClusterIP`, `NodePort`, `LoadBalancer`) |
| `service.port` | `8080` | Service HTTP port |
| `service.nodePort` | `null` | Fixed NodePort (`30000`–`32767`) when `service.type=NodePort` |
| `ingress.enabled` | `false` | Create a `networking.k8s.io/v1` Ingress |
| `adminBootstrap.existingSecret` | `""` | Optional Secret to bootstrap initial admin when DB is empty |
| `extraEnv` | `[]` | Extra env vars appended to the container |
| `resources` | `25m/48Mi` req, `250m/256Mi` lim | Container CPU/memory requests and limits |
| `nodeSelector` / `tolerations` / `affinity` | `{}` / `[]` / `{}` | Pod scheduling constraints |
