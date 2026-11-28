package k8s

import (
	"context"
	"errors"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

// ErrResourceNotFound is returned when the requested Kubernetes resource no longer exists.
var ErrResourceNotFound = errors.New("kubernetes resource not found")

// Inspector is the strictly read-only boundary to Kubernetes.
// By design, this interface exposes ONLY read operations (list/get) and never
// creates, updates, patches, or deletes Kubernetes resources.
type Inspector interface {
	ClusterInfo(ctx context.Context) domain.ClusterInfo
	ListNamespaces(ctx context.Context) ([]string, error)
	ListResources(ctx context.Context, kind domain.ResourceKind, namespace string) ([]domain.ResourceSummary, error)
	GetResource(ctx context.Context, ref domain.ResourceRef) (domain.ResourceDetail, error)
	ResourceCounts(ctx context.Context, namespace string) (map[domain.ResourceKind]int, error)
}
