# Contributing to KubeNotes

Thanks for your interest in contributing to **KubeNotes**! Whether you are fixing a bug, improving documentation, or tackling one of the [open issues](https://github.com/barisMarathon/kubenotes/issues), pull requests are very welcome.

## Core Design Principles

Please keep these invariants in mind when proposing changes:

1. **Strictly read-only Kubernetes access** — KubeNotes must never mutate a cluster. Only `get`, `list`, and `watch` verbs are allowed in RBAC manifests and `internal/k8s`.
2. **Additive SQLite migrations** — Schema changes in `internal/store/sqlite` must be backward-compatible so existing team notes survive upgrades.
3. **Commit generated Templ files** — After editing any `.templ` file in `internal/web/templates/`, run `make generate` and commit the updated `*_templ.go` files (CI verifies `git diff --exit-code` after running `templ generate`).
4. **Sanitized Public Demo** — Any data exposed on public preview routes (`/`, `/demo`, `/ui/demo*`) must never leak team notes, pod IPs, node names, container images, or internal infrastructure namespaces.

## Local Development Workflow (Zero Host Dependencies)

Everything builds, generates, and runs inside Docker (Go 1.24 + Templ `v0.3.857`), so you do not need Go or Templ installed locally:

```bash
# 1. Build the containerized Go + Templ toolchain image (first time only)
make tools-image

# 2. Regenerate Templ files, run go vet, and execute all unit & HTTP tests
make test

# 3. Format Go code
make fmt
```

### Testing on a Local `kind` Cluster

If you have [`kind`](https://kind.sigs.k8s.io/) and `kubectl` installed:

```bash
make kind-up        # Create isolated kind cluster (kubenotes-dev)
make kind-demo      # Deploy sample workloads
make kind-deploy    # Build image, load into kind, and apply deploy/k8s
# Open http://localhost:30080
```

Clean up when finished:

```bash
make kind-down
```

## Submitting a Pull Request

1. Fork the repository and create a topic branch from `main` (e.g., `feat/statefulset-lineage`, `fix/mobile-zoom`, `docs/helm-guide`).
2. Keep commits focused and descriptive (e.g., `feat(k8s): ...`, `fix(web): ...`, `docs: ...`).
3. Run `make test` and ensure all checks pass with no uncommitted `*_templ.go` diffs.
4. Open a Pull Request against `main` describing **what** changed, **why**, and any manual verification steps (screenshots or GIFs are appreciated for UI changes).
