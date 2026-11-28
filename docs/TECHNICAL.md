# KubeNotes — Technical & Engineering Guide

[← Back to Product Overview](../README.md)

This document covers the architecture, security boundaries, persistence model, API endpoints, local Docker/`kind` workflow, and GitOps production deployment for **KubeNotes**.

---

## Architecture

KubeNotes is a single static Go binary (`CGO_ENABLED=0`) that embeds its Templ-compiled views, CSS, vendored HTMX, and PWA assets directly into the binary — making it lightweight and air-gap friendly.

```mermaid
flowchart LR
    Browser["Browser / Mobile PWA\n(HTMX + Interactive Map JS + SW)"]
    Server["KubeNotes HTTP Server\n(Go + Templ + Auth Middleware)"]
    K8s["Read-Only K8s Client\n(get / list / watch only)"]
    DB["SQLite (WAL Mode)\n/data/kubenotes.db"]
    Cluster["Kubernetes API Server"]

    Browser <-->|"HTML / HTMX / JSON v1"| Server
    Server -->|"Read-Only Queries"| K8s
    K8s -->|"ClusterRole (RO)"| Cluster
    Server <-->|"Notes, Profiles, Users, Sessions"| DB
```

### Repository Layout

```text
cmd/kubenotes/          Entrypoint, flags/env config, HTTP server & store wiring
internal/
  domain/               Extensible ResourceKind registry, Resource, Note, User & Role models
  k8s/                  Strictly read-only Kubernetes inspector client (in-cluster / kubeconfig / mock)
  store/                Pluggable NoteStore & UserStore interfaces (ready for PostgreSQL)
    sqlite/             Pure-Go SQLite implementation with additive WAL migrations
  web/                  HTTP router, auth/role middleware, HTMX fragment handlers, JSON API v1, PWA routes
    templates/          Templ components (Bubble Map, Public Demo, FreeLens Table UI, Drawers, Auth)
    static/             Embedded CSS, map physics JS, vendored HTMX, PWA manifest, service worker & icons
deploy/
  install.yaml          Single-file read-only install manifest (uses published GHCR multi-arch image)
  k8s/                  Local Kustomize manifests (kind development only)
  kind/                 Local kind cluster configuration
  demo/                 Sample workloads for local testing
docs/
  TECHNICAL.md          This engineering guide
```

---

## Security, Read-Only RBAC & Runtime Constraints

### 1. Strictly Read-Only Kubernetes Access
- **RBAC Level**: The production `ClusterRole` grants only `get`, `list`, and `watch` on supported resources. No write verbs (`create`, `update`, `patch`, `delete`) are ever requested.
- **Code Level**: `internal/k8s` exposes only read-only inspection methods (`List`, `Get`, cluster info). No mutating Kubernetes client calls exist in the codebase.

### 2. Container Runtime Hardening
- Runs as **non-root UID `10001`** on a minimal `alpine:3.21` runtime image.
- Compatible with a **read-only root filesystem** (writable paths limited to `/data` for SQLite and `/tmp`).
- Listens on port **`8080`** with unauthenticated Kubernetes probes at `GET /healthz` and `GET /readyz`.

### 3. Authentication, Roles & Public Preview Redaction
On first launch with an empty user table, `/setup` creates the initial `admin` account and locks itself automatically. Passwords are stored with `bcrypt` and sessions use HTTP-only cookies.

| Role | Bubble Map | Table View & K8s Mode | Create / Edit / Resolve Notes & Aliases | Manage Users |
| :--- | :---: | :---: | :---: | :---: |
| **`admin`** | ✅ | ✅ | ✅ | ✅ |
| **`engineer`** | ✅ | ✅ | ✅ | ❌ |
| **`support`** | ✅ (Simple Mode) | ❌ | ❌ (Read-only) | ❌ |

- **Public Demo (`/`, `/demo`, `/ui/demo`)**: Strictly sanitized preview exposing only live non-infrastructure namespace & pod names/statuses (plus a safe Argo CD GitOps showcase). All team notes, friendly profiles, pod IPs, node names, container images, labels, annotations, service accounts, and hidden infrastructure namespaces (`kube-system`, `tailscale`, etc.) are stripped server-side.

---

## Persistence & Pod-to-Deployment Lineage

- Backed by **SQLite** in WAL mode at `/data/kubenotes.db` (mounted on a PersistentVolumeClaim in Kubernetes) behind clean `store.NoteStore` and `store.UserStore` interfaces.
- Schema migrations are strictly **additive and backward-compatible** so production data survives deploys.
- **Owner Lineage**: When inspecting a Pod, KubeNotes resolves its owning Deployment (via ReplicaSet `OwnerReferences`) and surfaces Deployment-level notes alongside direct Pod notes — ensuring operational context survives pod crashes, evictions, and rolling updates.

---

## HTTP Endpoints, PWA & JSON API v1

### Unauthenticated Endpoints
| Method & Path | Purpose |
| :--- | :--- |
| `GET /healthz`, `GET /readyz` | Kubernetes liveness and readiness probes |
| `GET /`, `GET /demo`, `GET /ui/demo*` | Sanitized public live cluster preview (redirects signed-in users from `/` to `/map`) |
| `GET /setup`, `GET /login`, `POST /login`, `POST /logout` | First-run admin setup and session authentication |
| `GET /manifest.webmanifest`, `GET /sw.js`, `GET /apple-touch-icon.png`, `GET /favicon.ico` | Root-scoped Progressive Web App manifest, service worker, and icons |

### Versioned JSON API (`/api/v1`)
Designed alongside the HTMX UI to support a future FreeLens extension or CLI:
- `GET /api/v1/health` — Cluster connection & read-only status
- `GET /api/v1/kinds` — Registered Kubernetes resource kinds
- `GET /api/v1/resources/{kind}` — List resources with note counts
- `GET /api/v1/resources/{kind}/{namespace}/{name}` — Resource detail + notes
- `GET /api/v1/notes` — Query team notes
- `POST /api/v1/notes`, `PUT /api/v1/notes/{id}`, `DELETE /api/v1/notes/{id}` — Note mutations (`admin` / `engineer` only)

### Extending Supported Resource Kinds
Resource kinds (`Namespace`, `Deployment`, `Pod`) are registered in `internal/domain`. Adding a new resource kind (e.g., `Service`, `Ingress`, `StatefulSet`, CRD) requires:
1. Registering the kind in `internal/domain` and adding read-only inspection in `internal/k8s`.
2. Adding the matching read-only `get`/`list`/`watch` rule in the GitOps `ClusterRole` manifest (`manifests/kubenotes/rbac.yaml`).

---

## Local Development (Docker + `kind`)

All code generation (`templ generate`), vetting, testing, and image builds run inside Docker containers — **nothing needs to be installed on the host**.

```bash
# 1. Build the containerized Go 1.24 + Templ v0.3.857 toolchain image
make tools-image

# 2. Regenerate Templ templates, run go vet, and execute all unit/HTTP tests
make test

# 3. Build the production container image locally
make build-image

# 4. Spin up a local kind cluster, load sample workloads, and deploy KubeNotes
make kind-up
make kind-demo
make kind-deploy

# 5. Access the local UI:
#    http://localhost:30080 (via kind NodePort)
#    or run `make port-forward` for http://localhost:8080
```

> **Note:** Always commit regenerated `*_templ.go` files after modifying `.templ` templates. CI enforces `git diff --exit-code` after running `templ generate`.

---

## Production Deployment & CI/CD

Production runs on the **devops-marathon** k3s cluster via **Argo CD** at [**https://kubenotes.devopsdelisi.fun/**](https://kubenotes.devopsdelisi.fun/) (public sanitized live preview on `/`, authenticated team workspaces behind `/login`).

- **GitOps Manifests**: Production Kubernetes manifests (Namespace, read-only RBAC, PVC, Deployment, Service, Ingress) live in [`barisMarathon/devops-marathon-gitops`](https://github.com/barisMarathon/devops-marathon-gitops) under `manifests/kubenotes/`.
- **Local-Only Manifests**: The `deploy/k8s` and `deploy/kind` directories in this repository are strictly for local `kind` development.
- **CI/CD Pipeline (`.github/workflows/ci.yml`)**:
  1. **`check`** — Runs `templ generate` (verifying zero drift), `go vet ./...`, and `go test -count=1 ./...` inside `golang:1.24-alpine`.
  2. **`build`** — Builds multi-arch (`linux/amd64`, `linux/arm64`) with Docker Buildx + QEMU; pushes `ghcr.io/barismarathon/kubenotes:sha-<7>` and `:latest` on pushes to `main` (plus `:vX.Y.Z` on version tags).
  3. **`deploy`** — On pushes to `main`, checks out `barisMarathon/devops-marathon-gitops` via `GITOPS_DEPLOY_KEY`, bumps `newTag:` in `manifests/kubenotes/kustomization.yaml`, and pushes so Argo CD rolls out automatically.
