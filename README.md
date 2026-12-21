<div align="center">

<img src="internal/web/static/icon.svg" alt="KubeNotes" width="84" height="84" />

# KubeNotes

### **Pods restart. Your team's knowledge shouldn't.**

A strictly read-only, interactive bubble map and shared team notebook for Kubernetes — built so Engineers and IT Support see the same live truth without digging through Slack threads.

<p>
  <a href="https://kubenotes.devopsdelisi.fun/"><strong>🌐 Live Demo (My Real Cluster)</strong></a>
  &nbsp;·&nbsp;
  <a href="#21-second-product-tour"><strong>▶ Watch 1080p Tour (with Audio)</strong></a>
  &nbsp;·&nbsp;
  <a href="docs/TECHNICAL.md"><strong>Technical &amp; Architecture Docs →</strong></a>
  &nbsp;·&nbsp;
  <a href="#try-it-locally"><strong>Try Locally</strong></a>
</p>

<p>
  <a href="https://kubenotes.devopsdelisi.fun/"><img src="https://img.shields.io/badge/Live_Demo-kubenotes.devopsdelisi.fun-10b981?style=flat-square" alt="Live Demo on Real Cluster" /></a>
  <a href="https://github.com/barisMarathon/kubenotes/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/barisMarathon/kubenotes/ci.yml?branch=main&style=flat-square&label=CI" alt="CI Status" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue?style=flat-square" alt="Apache-2.0 License" /></a>
  <img src="https://img.shields.io/badge/Kubernetes_RBAC-Read--Only_(get%2Flist%2Fwatch)-2ea043?style=flat-square" alt="Read-Only RBAC" />
  <img src="https://img.shields.io/badge/Arch-linux%2Famd64_%7C_linux%2Farm64-0ea5e9?style=flat-square" alt="Multi-arch amd64 and arm64" />
  <img src="https://img.shields.io/badge/Stack-Go_%2B_Templ_%2B_HTMX-3d90ce?style=flat-square" alt="Go + Templ + HTMX" />
  <img src="https://img.shields.io/badge/Mobile-Responsive_%2B_PWA-8b5cf6?style=flat-square" alt="Mobile PWA" />
</p>

</div>

---

> [!TIP]
> **Explore KubeNotes live on my real portfolio Kubernetes cluster:** [**https://kubenotes.devopsdelisi.fun/**](https://kubenotes.devopsdelisi.fun/)
>
> Drag the live **Namespace** and **Pod** bubbles (including the **Argo CD** GitOps showcase), pinch-to-zoom on mobile, or install it as a phone PWA. All team notes, internal IPs, nodes, and infrastructure namespaces are strictly redacted on the public preview.

## 21-Second Product Tour

https://github.com/user-attachments/assets/bdc41ec9-17e4-4257-9662-c944b027ef97

<sub><em>Turn sound on for the original soundtrack. All cluster names, pod IDs, and note authors shown in the demo are fictional.</em></sub>

### Desktop & Mobile Preview

<table>
  <tr>
    <td width="76%" align="center">
      <a href="https://kubenotes.devopsdelisi.fun/"><img src="docs/images/desktop-map.png" alt="KubeNotes Desktop Bubble Map" /></a>
      <br />
      <sub><em>Desktop Bubble Map — interactive namespace &amp; pod orbs</em></sub>
    </td>
    <td width="24%" align="center">
      <a href="https://kubenotes.devopsdelisi.fun/"><img src="docs/images/mobile-map.png" alt="KubeNotes Mobile PWA View" /></a>
      <br />
      <sub><em>Mobile PWA — portrait-aware &amp; pinch-to-zoom</em></sub>
    </td>
  </tr>
</table>

---

## Kubernetes forgets. KubeNotes remembers.

Every ops team knows the drill: a pod crashes, an engineer figures out why, drops a note in Slack, and two rollouts later the pod has a brand-new hash and nobody remembers the fix. Meanwhile, IT Support is stuck asking *"is checkout down right now?"*

**KubeNotes** pins runbooks, incident context, warnings, and plain-English support notes directly onto your live Kubernetes **Namespaces**, **Deployments**, and **Pods** — on a visual map anyone on the team can read in seconds.

---

## What Sets KubeNotes Apart

### 1. Your Whole Cluster, as a Live Map
- **Interactive Bubble Map** — Explore namespaces as free-floating orbs, click into any namespace to see its live pods, drag bubbles to organize your view, or pinch-to-zoom on your phone.
- **Active Issues Strip** — Failing pods and open incidents surface at the top of the screen; click any alert chip to jump straight into its namespace, spotlight the affected pod, and open its notes.
- **Installable Phone PWA** — Minimalistic, orientation-aware mobile UI that installs directly onto iOS and Android home screens.

### 2. Notes Stick — Even When Pods Don't
- **Pod → Deployment Inheritance** — Pin a note to a Deployment and it automatically surfaces on every Pod it owns. When a pod gets evicted, crashes, or rolls out with a new name (`checkout-api-7f9c4-x7k2p` → `-q9m4d`), your team's note is still right there.
- **Structured Triage** — Tag notes by severity (`info`, `runbook`, `warning`, `incident`), track lifecycle (`open`, `investigating`, `resolved`), pin critical context to the top, and write a dedicated customer-facing **IT Support message**.

### 3. Plain English for IT Support. Full Depth for Engineers.
- **One-Click Simple Mode** — Translates raw Kubernetes jargon into human-readable status (`CrashLoopBackOff` → **Crashing (Restarting)**, `Running` → **Healthy**) and hides low-level system namespaces by default.
- **Role-Based Views** — **Engineers & Admins** get both the Bubble Map and a FreeLens-inspired Table View with full metadata and note editing; **IT Support** gets a clean, distraction-free Simple View focused on live status and support guidance.

### 4. Strictly Read-Only. Zero Blast Radius.
KubeNotes can **never** restart a pod, edit a deployment, or mutate your cluster:

| Allowed (Read-Only) | Blocked Everywhere |
| :--- | :--- |
| ✅ `get` &nbsp;·&nbsp; ✅ `list` &nbsp;·&nbsp; ✅ `watch` | ❌ ~~`create`~~ &nbsp;·&nbsp; ❌ ~~`update`~~ &nbsp;·&nbsp; ❌ ~~`patch`~~ &nbsp;·&nbsp; ❌ ~~`delete`~~ |

Enforced at **both** the Kubernetes RBAC `ClusterRole` level and inside the Go Kubernetes client.

> [!NOTE]
> ### Why not store notes in Kubernetes Annotations?
> - **Breaks strictly read-only posture** — Writing annotations requires `patch`/`update` RBAC on live workloads; KubeNotes never needs more than `get`, `list`, and `watch`.
> - **Breaks GitOps (Argo CD / Flux)** — Editing live annotations triggers `OutOfSync` drift — or gets silently wiped out on the next automated sync.
> - **Vanishes on Pod restarts** — Pod annotations disappear when a pod crashes, evicts, or rolls out; KubeNotes resolves `Pod → ReplicaSet → Deployment` lineage dynamically so notes stick.

---

## Built for Both Sides of Ops

| Role | What they get in KubeNotes |
| :--- | :--- |
| **DevOps / SREs** | Bubble Map + FreeLens-style Table View, persistent Deployment/Pod runbooks & incident notes, friendly aliases, and full Kubernetes metadata. |
| **IT Support** | Instant **Active Issues** status bar, plain-English **Simple Mode**, and engineer-written customer guidance — zero `kubectl` required. |
| **Visitors / Showcase** | Sanitized **Live Preview** on my real cluster at [**kubenotes.devopsdelisi.fun**](https://kubenotes.devopsdelisi.fun/) displaying live namespace and pod bubbles while strictly hiding team notes, IPs, nodes, images, and internal infrastructure. |

---

## Try It Locally

### 10-Second Install on an Existing Cluster (`amd64` & `arm64`)

Deploy the strictly read-only multi-arch image (`ghcr.io/barismarathon/kubenotes`) straight to any existing Kubernetes, k3s, kind, OrbStack, or homelab cluster:

#### Option A — Helm Chart (Recommended, OCI via GHCR)

```bash
helm install kubenotes oci://ghcr.io/barismarathon/charts/kubenotes \
  --version 0.2.0 \
  --namespace kubenotes \
  --create-namespace

kubectl -n kubenotes port-forward svc/kubenotes 8080:8080
# Open http://localhost:8080 (first-run /setup creates your initial Admin account)
```

See [`charts/kubenotes/README.md`](charts/kubenotes/README.md) for NodePort, Ingress + TLS, existing PVC migration, and declarative admin bootstrap options.

#### Option B — Single-File Manifest (`kubectl apply`)

```bash
kubectl apply -f https://raw.githubusercontent.com/barisMarathon/kubenotes/v0.2.0/deploy/install.yaml
kubectl -n kubenotes port-forward svc/kubenotes 8080:8080
# Open http://localhost:8080 (first-run /setup creates your initial Admin account)
```

### No Cluster Yet? Spin Up Local `kind` (Zero Host Dependencies)

Everything builds and tests inside Docker — no local Go or Templ installation required:

```bash
make tools-image && make test
make kind-up && make kind-demo && make kind-deploy
# Open http://localhost:30080
```

---

## Technical Documentation

All engineering, architecture, security, API, and GitOps deployment details live separately so this page stays focused on the product:

- **[`docs/TECHNICAL.md`](docs/TECHNICAL.md)** — Architecture diagram, repository layout, read-only RBAC & container hardening, role permissions, SQLite persistence & lineage, JSON API v1, Docker + `kind` workflow, and GitOps / Argo CD production deployment.

---

## Contributing

Contributions, bug reports, and ideas are welcome — browse the [open issues](https://github.com/barisMarathon/kubenotes/issues) and read [`CONTRIBUTING.md`](CONTRIBUTING.md) to get started with the zero-dependency Docker dev workflow.

---

<div align="center">
  <sub>Built by <a href="https://github.com/barisMarathon"><strong>barisMarathon</strong></a> · Go + Templ + HTMX + SQLite</sub>
</div>
