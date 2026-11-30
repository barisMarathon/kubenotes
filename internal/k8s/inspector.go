package k8s

import (
	"context"
	"errors"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

// ErrResourceNotFound is returned when the requested Kubernetes resource no longer exists.
var ErrResourceNotFound = errors.New("kubernetes resource not found")

// Inspector is the strictly read-only boundary to Kubernetes.
// By design, this interface exposes ONLY read operations (list/get/watch) and never
// creates, updates, patches, or deletes Kubernetes resources.
type Inspector interface {
	ClusterInfo(ctx context.Context) domain.ClusterInfo
	ListNamespaces(ctx context.Context) ([]string, error)
	ListResources(ctx context.Context, kind domain.ResourceKind, namespace string) ([]domain.ResourceSummary, error)
	GetResource(ctx context.Context, ref domain.ResourceRef) (domain.ResourceDetail, error)
	ResourceCounts(ctx context.Context, namespace string) (map[domain.ResourceKind]int, error)
}

// WatchEvent describes a live cluster resource change emitted by a Watcher.
type WatchEvent struct {
	Kind      domain.ResourceKind `json:"kind"`
	Namespace string              `json:"namespace,omitempty"`
	Name      string              `json:"name,omitempty"`
	Action    string              `json:"action"` // "add", "update", "delete"
}

// Watcher is optionally implemented by Inspectors that maintain live Kubernetes
// SharedInformer watches and broadcast resource changes to subscribers.
type Watcher interface {
	Start(ctx context.Context) error
	Subscribe() (<-chan WatchEvent, func())
}
