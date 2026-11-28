package domain

import (
	"fmt"
	"strings"
	"time"
)

// ResourceKind identifies a Kubernetes resource type tracked by KubeNotes.
// New kinds (services, ingresses, statefulsets, etc.) can be registered here
// without changing the note storage schema.
type ResourceKind string

const (
	KindNamespace  ResourceKind = "namespaces"
	KindDeployment ResourceKind = "deployments"
	KindPod        ResourceKind = "pods"
)

// KindSpec describes metadata for a supported Kubernetes resource kind.
type KindSpec struct {
	Kind        ResourceKind `json:"kind"`
	Singular    string       `json:"singular"`
	Plural      string       `json:"plural"`
	Group       string       `json:"group"`
	Version     string       `json:"version"`
	Namespaced  bool         `json:"namespaced"`
	Category    string       `json:"category"`
	Description string       `json:"description"`
}

var kindRegistry = []KindSpec{
	{
		Kind:        KindNamespace,
		Singular:    "Namespace",
		Plural:      "Namespaces",
		Group:       "",
		Version:     "v1",
		Namespaced:  false,
		Category:    "Cluster",
		Description: "Logical cluster boundaries and team environments",
	},
	{
		Kind:        KindDeployment,
		Singular:    "Deployment",
		Plural:      "Deployments",
		Group:       "apps",
		Version:     "v1",
		Namespaced:  true,
		Category:    "Workloads",
		Description: "Declarative stateless application rollouts",
	},
	{
		Kind:        KindPod,
		Singular:    "Pod",
		Plural:      "Pods",
		Group:       "",
		Version:     "v1",
		Namespaced:  true,
		Category:    "Workloads",
		Description: "Smallest deployable compute units",
	},
}

// SupportedKinds returns an ordered copy of all supported Kubernetes resource kinds.
func SupportedKinds() []KindSpec {
	out := make([]KindSpec, len(kindRegistry))
	copy(out, kindRegistry)
	return out
}

// LookupKind resolves a plural, singular, or shorthand resource kind name.
func LookupKind(raw string) (KindSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "ns", "namespace", "namespaces":
		norm = string(KindNamespace)
	case "deploy", "deployment", "deployments":
		norm = string(KindDeployment)
	case "po", "pod", "pods":
		norm = string(KindPod)
	}
	for _, spec := range kindRegistry {
		if string(spec.Kind) == norm {
			return spec, true
		}
	}
	return KindSpec{}, false
}

// ResourceRef uniquely identifies a Kubernetes resource within the cluster.
type ResourceRef struct {
	Kind      ResourceKind `json:"kind"`
	Namespace string       `json:"namespace"`
	Name      string       `json:"name"`
}

// Normalize canonicalizes the resource kind and clears namespace for cluster-scoped kinds.
func (r ResourceRef) Normalize() (ResourceRef, error) {
	spec, ok := LookupKind(string(r.Kind))
	if !ok {
		return ResourceRef{}, fmt.Errorf("unsupported resource kind: %q", r.Kind)
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		return ResourceRef{}, fmt.Errorf("resource name is required")
	}
	ns := strings.TrimSpace(r.Namespace)
	if !spec.Namespaced {
		ns = ""
	} else if ns == "" {
		return ResourceRef{}, fmt.Errorf("namespace is required for %s", spec.Plural)
	}
	return ResourceRef{
		Kind:      spec.Kind,
		Namespace: ns,
		Name:      name,
	}, nil
}

// Key returns a deterministic map/lookup key for this resource reference.
func (r ResourceRef) Key() string {
	ns := r.Namespace
	if ns == "" {
		ns = "_cluster"
	}
	return fmt.Sprintf("%s/%s/%s", r.Kind, ns, r.Name)
}

// Severity classifies the operational importance of a team note.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityRunbook  Severity = "runbook"
	SeverityWarning  Severity = "warning"
	SeverityIncident Severity = "incident"
)

// AllSeverities returns the supported note severities in display order.
func AllSeverities() []Severity {
	return []Severity{SeverityInfo, SeverityRunbook, SeverityWarning, SeverityIncident}
}

// ParseSeverity normalizes a severity value, defaulting to SeverityInfo.
func ParseSeverity(raw string) Severity {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SeverityRunbook):
		return SeverityRunbook
	case string(SeverityWarning):
		return SeverityWarning
	case string(SeverityIncident):
		return SeverityIncident
	default:
		return SeverityInfo
	}
}

// SeverityRank orders severities by urgency for summary badges.
func SeverityRank(s Severity) int {
	switch s {
	case SeverityIncident:
		return 4
	case SeverityWarning:
		return 3
	case SeverityRunbook:
		return 2
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}

// NoteStatus tracks the resolution lifecycle of an operational note/incident.
type NoteStatus string

const (
	StatusOpen          NoteStatus = "open"
	StatusInvestigating NoteStatus = "investigating"
	StatusResolved      NoteStatus = "resolved"
)

// AllNoteStatuses returns lifecycle statuses in display order.
func AllNoteStatuses() []NoteStatus {
	return []NoteStatus{StatusOpen, StatusInvestigating, StatusResolved}
}

// ParseNoteStatus normalizes a note lifecycle status, defaulting to StatusOpen.
func ParseNoteStatus(raw string) NoteStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(StatusInvestigating):
		return StatusInvestigating
	case string(StatusResolved):
		return StatusResolved
	default:
		return StatusOpen
	}
}

// ResourceProfile stores team-defined plain-English metadata (friendly alias & purpose)
// for any Kubernetes resource inside KubeNotes without mutating the cluster.
type ResourceProfile struct {
	ResourceKind ResourceKind `json:"resourceKind"`
	Namespace    string       `json:"namespace"`
	ResourceName string       `json:"resourceName"`
	DisplayName  string       `json:"displayName"`
	Description  string       `json:"description"`
	UpdatedAt    time.Time    `json:"updatedAt"`
}

// Ref returns the canonical ResourceRef for this profile.
func (p ResourceProfile) Ref() ResourceRef {
	return ResourceRef{
		Kind:      p.ResourceKind,
		Namespace: p.Namespace,
		Name:      p.ResourceName,
	}
}

// Note represents a shared team note attached to a Kubernetes resource.
// For ephemeral resources like Pods owned by a Deployment, OwnerKind and OwnerName
// optionally link the note to the owning workload controller so it survives pod recreation.
type Note struct {
	ID             int64        `json:"id"`
	ResourceKind   ResourceKind `json:"resourceKind"`
	Namespace      string       `json:"namespace"`
	ResourceName   string       `json:"resourceName"`
	OwnerKind      ResourceKind `json:"ownerKind,omitempty"`
	OwnerName      string       `json:"ownerName,omitempty"`
	Author         string       `json:"author"`
	Severity       Severity     `json:"severity"`
	Status         NoteStatus   `json:"status"`
	SupportMessage string       `json:"supportMessage,omitempty"`
	Pinned         bool         `json:"pinned"`
	Tags           []string     `json:"tags"`
	Body           string       `json:"body"`
	CreatedAt      time.Time    `json:"createdAt"`
	UpdatedAt      time.Time    `json:"updatedAt"`
}

// IsActiveIssue returns true when this note represents an unresolved incident or warning.
func (n Note) IsActiveIssue() bool {
	return n.Status != StatusResolved && (n.Severity == SeverityIncident || n.Severity == SeverityWarning)
}

// Ref returns the canonical ResourceRef this note was written on.
func (n Note) Ref() ResourceRef {
	return ResourceRef{
		Kind:      n.ResourceKind,
		Namespace: n.Namespace,
		Name:      n.ResourceName,
	}
}

// OwnerRef returns the owning workload controller reference if this note is linked to one.
func (n Note) OwnerRef() *ResourceRef {
	if n.OwnerKind == "" || n.OwnerName == "" {
		return nil
	}
	return &ResourceRef{
		Kind:      n.OwnerKind,
		Namespace: n.Namespace,
		Name:      n.OwnerName,
	}
}

// NoteStats summarizes notes attached to a resource for fast table and bubble rendering.
type NoteStats struct {
	Total               int      `json:"total"`
	Pinned              int      `json:"pinned"`
	ActiveIssues        int      `json:"activeIssues"`
	HighestSeverity     Severity `json:"highestSeverity,omitempty"`
	ActiveAlertSeverity Severity `json:"activeAlertSeverity,omitempty"`
}

// CreateNoteInput contains fields required to create a team note.
type CreateNoteInput struct {
	Ref            ResourceRef
	OwnerRef       *ResourceRef
	Author         string
	Severity       Severity
	Status         NoteStatus
	SupportMessage string
	Pinned         bool
	Tags           []string
	Body           string
}

// UpdateNoteInput contains editable fields for an existing team note.
type UpdateNoteInput struct {
	Severity       Severity
	Status         NoteStatus
	SupportMessage string
	Pinned         *bool
	Tags           []string
	Body           string
}

// NoteFilter filters the global team notes feed.
type NoteFilter struct {
	Kind      ResourceKind
	Namespace string
	Severity  Severity
	Query     string
	Limit     int
}

// ResourceSummary is the read-only projection rendered in FreeLens-style tables.
type ResourceSummary struct {
	Ref             ResourceRef       `json:"ref"`
	UID             string            `json:"uid"`
	Status          string            `json:"status"`
	StatusTone      string            `json:"statusTone"` // ok, warn, error, muted
	Ready           string            `json:"ready,omitempty"`
	Restarts        int32             `json:"restarts,omitempty"`
	NodeName        string            `json:"nodeName,omitempty"`
	PodIP           string            `json:"podIP,omitempty"`
	Images          []string          `json:"images,omitempty"`
	OwnerRef        *ResourceRef      `json:"ownerRef,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	CreatedAt       time.Time         `json:"createdAt"`
	NoteCount               int               `json:"noteCount"`
	PinnedNoteCount         int               `json:"pinnedNoteCount"`
	ActiveIssueCount        int               `json:"activeIssueCount,omitempty"`
	HighestSeverity         Severity          `json:"highestSeverity,omitempty"`
	ActiveAlertSeverity     Severity          `json:"activeAlertSeverity,omitempty"`
	WorkloadNoteCount       int               `json:"workloadNoteCount,omitempty"`
	WorkloadHighestSeverity Severity          `json:"workloadHighestSeverity,omitempty"`
	WorkloadAlertSeverity   Severity          `json:"workloadAlertSeverity,omitempty"`
	DisplayName             string            `json:"displayName,omitempty"`
	Description             string            `json:"description,omitempty"`
}

// ResourceCondition mirrors standard Kubernetes status conditions (read-only).
type ResourceCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// ContainerInfo represents read-only container state for Pods and Deployments.
type ContainerInfo struct {
	Name     string `json:"name"`
	Image    string `json:"image"`
	State    string `json:"state"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
}

// ResourceDetail provides rich read-only metadata for the right-hand inspector drawer.
type ResourceDetail struct {
	Summary    ResourceSummary     `json:"summary"`
	Conditions []ResourceCondition `json:"conditions,omitempty"`
	Containers []ContainerInfo     `json:"containers,omitempty"`
	ChildPods  []ResourceSummary   `json:"childPods,omitempty"`
	Extra      map[string]string   `json:"extra,omitempty"`
}

// ClusterInfo describes read-only metadata about the connected Kubernetes cluster.
type ClusterInfo struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Mode       string `json:"mode"` // in-cluster, kubeconfig, demo
	ReadOnly   bool   `json:"readOnly"`
	Connected  bool   `json:"connected"`
	LastError  string `json:"lastError,omitempty"`
	Namespaces int    `json:"namespaces"`
}

// ParseTags cleans and deduplicates a comma-separated tag list.
func ParseTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		t := strings.ToLower(strings.TrimSpace(p))
		if t == "" {
			continue
		}
		if len(t) > 32 {
			t = t[:32]
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

// FormatAge renders a Kubernetes-style compact age string (e.g., 4m, 3h, 12d).
func FormatAge(created time.Time, now time.Time) string {
	if created.IsZero() {
		return "-"
	}
	d := now.Sub(created)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// IsSystemNamespace reports whether a namespace is internal Kubernetes plumbing
// that can be hidden by default in beginner / IT Support views.
func IsSystemNamespace(ns string) bool {
	switch strings.ToLower(strings.TrimSpace(ns)) {
	case "kube-system", "kube-public", "kube-node-lease", "local-path-storage", "kubenotes", "ingress-nginx", "cert-manager":
		return true
	default:
		return false
	}
}

// PlainStatus translates Kubernetes jargon into beginner-friendly health labels for IT Support.
func PlainStatus(status, tone string) string {
	switch status {
	case "Active", "Available", "Running":
		if tone == "warn" {
			return "Starting Up"
		}
		return "Healthy"
	case "CrashLoopBackOff":
		return "Crashing (Restarting)"
	case "OOMKilled":
		return "Out of Memory"
	case "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError":
		return "Failed to Start"
	case "Pending", "ContainerCreating", "PodInitializing", "Progressing":
		return "Starting Up"
	case "Terminating":
		return "Shutting Down"
	case "Degraded", "Failed", "Error":
		return "Down / Issue"
	case "Succeeded", "Completed":
		return "Completed"
	case "Scaled to 0":
		return "Turned Off"
	default:
		if tone == "error" {
			return "Issue Detected"
		}
		if tone == "warn" {
			return "Warning"
		}
		return status
	}
}
