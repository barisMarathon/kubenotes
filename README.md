# KubeNotes

**KubeNotes** is a strictly read-only, team-shared Kubernetes note-taking web application built with **Go + Templ + HTMX** and styled after **FreeLens**.

Deploy KubeNotes into your Kubernetes cluster to let your team attach shared runbooks, incident notes, warnings, and operational context directly to Kubernetes resources without granting any mutation permissions to the cluster.

## Core Design Principles

1. **Strictly Read-Only on Kubernetes**
   - Enforced at **RBAC level**: the `ClusterRole` only allows `get`, `list`, and `watch`.
   - Enforced at **code level**: `internal/k8s` exposes only read-only inspection methods.
2. **Team-Shared Notes**
   - Notes are persisted in the cluster (SQLite on a PersistentVolumeClaim in the prototype, behind a clean `store.NoteStore` interface ready for PostgreSQL).
   - Notes support authors, severity levels (`info`, `warning`, `incident`, `runbook`), tags, and pinning.
   - Viewing a Pod also surfaces notes attached to its parent Deployment so team knowledge survives pod restarts and rollouts.
3. **Upgradable & Extensible**
   - Resource kinds (`Namespace`, `Deployment`, `Pod`) are registered via `internal/domain` registry, making it straightforward to add Services, Ingresses, StatefulSets, DaemonSets, ConfigMaps, and CRDs.
   - Includes a versioned JSON API (`/api/v1/...`) alongside the HTMX UI to support a future **FreeLens extension**.
4. **Zero Host Dependencies**
   - All `templ generate`, `go test`, `go vet`, and image builds run inside Docker containers.

## Quick Start (Docker + kind)

```bash
# 1. Build the containerized Go + Templ toolchain image
make tools-image

# 2. Run code generation and unit tests inside Docker
make test

# 3. Spin up an isolated local kind cluster and deploy KubeNotes
make kind-up
make kind-demo
make kind-deploy

# 4. Access the UI directly via kind NodePort mapping:
#    http://localhost:30080
#    (or run `make port-forward` for http://localhost:8080)
```

## Deployment

Production runs on the **devops-marathon** k3s cluster via **Argo CD** at `https://kubenotes.devopsdelisi.fun` (reachable only over Tailscale).

- Production Kubernetes manifests live in [`barisMarathon/devops-marathon-gitops`](https://github.com/barisMarathon/devops-marathon-gitops) under `manifests/kubenotes/`.
- Every push to `main` runs `.github/workflows/ci.yml` to verify generated Templ code and tests, push `ghcr.io/barismarathon/kubernotes` (`sha-<7>` and `latest`), and bump `newTag:` in `devops-marathon-gitops/manifests/kubenotes/kustomization.yaml`.
- The `deploy/k8s` and `deploy/kind` directories in this repository are for **local `kind` development only**.

## Architecture

```text
cmd/kubenotes/         Entrypoint, config, HTTP server wiring
internal/
  domain/              Extensible ResourceKind registry, Resource & Note models
  store/               Pluggable NoteStore interface
    sqlite/            Pure-Go SQLite implementation with migrations (WAL mode)
  k8s/                 Strictly read-only Kubernetes inspector client (in-cluster / kubeconfig / mock)
  web/                 HTTP router, HTMX fragment handlers, JSON API v1, embedded static assets
    templates/         Templ components (FreeLens-inspired dark UI)
    static/            Embedded CSS and vendored HTMX (air-gap friendly)
deploy/
  k8s/                 Kustomize manifests (Namespace, read-only RBAC, PVC, Deployment, Service)
  kind/                Local kind cluster configuration
  demo/                Sample workloads for local testing
```
