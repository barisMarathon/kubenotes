package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

func TestReadOnlyClientInspection(t *testing.T) {
	replicas := int32(2)
	now := metav1.NewTime(time.Now().Add(-20 * time.Minute))

	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "payments",
				CreationTimestamp: now,
			},
			Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "checkout",
				Namespace:         "payments",
				CreationTimestamp: now,
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "api", Image: "checkout:v1.2"}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{
				ReadyReplicas:     2,
				AvailableReplicas: 2,
				UpdatedReplicas:   2,
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "checkout-7df9c6-abc12",
				Namespace:         "payments",
				Labels:            map[string]string{"app": "checkout"},
				CreationTimestamp: now,
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "checkout-7df9c6"},
				},
			},
			Spec: corev1.PodSpec{
				NodeName:   "kind-worker",
				Containers: []corev1.Container{{Name: "api", Image: "checkout:v1.2"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: "10.244.0.15",
				ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:         "api",
						Ready:        false,
						RestartCount: 4,
						State: corev1.ContainerState{
							Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
						},
					},
				},
			},
		},
	)

	client := NewClient(cs, "kind-test", "kubeconfig")
	ctx := context.Background()

	// Verify cluster info reports read-only mode.
	info := client.ClusterInfo(ctx)
	if !info.ReadOnly || !info.Connected || info.Namespaces != 1 {
		t.Fatalf("unexpected cluster info: %+v", info)
	}

	// Verify deployments list.
	deps, err := client.ListResources(ctx, domain.KindDeployment, "payments")
	if err != nil || len(deps) != 1 {
		t.Fatalf("ListResources deployments failed: len=%d err=%v", len(deps), err)
	}
	if deps[0].Status != "Available" || deps[0].Ready != "2/2" {
		t.Fatalf("unexpected deployment summary: %+v", deps[0])
	}

	// Verify pods list resolves parent Deployment and CrashLoopBackOff status.
	pods, err := client.ListResources(ctx, domain.KindPod, "payments")
	if err != nil || len(pods) != 1 {
		t.Fatalf("ListResources pods failed: len=%d err=%v", len(pods), err)
	}
	if pods[0].Status != "CrashLoopBackOff" || pods[0].StatusTone != "error" || pods[0].Restarts != 4 {
		t.Fatalf("unexpected pod summary: %+v", pods[0])
	}
	if pods[0].OwnerRef == nil || pods[0].OwnerRef.Name != "checkout" {
		t.Fatalf("expected pod OwnerRef checkout, got %+v", pods[0].OwnerRef)
	}

	// Verify Deployment detail includes child pods.
	depDetail, err := client.GetResource(ctx, domain.ResourceRef{
		Kind:      domain.KindDeployment,
		Namespace: "payments",
		Name:      "checkout",
	})
	if err != nil {
		t.Fatalf("GetResource deployment failed: %v", err)
	}
	if len(depDetail.ChildPods) != 1 || depDetail.ChildPods[0].Ref.Name != "checkout-7df9c6-abc12" {
		t.Fatalf("expected 1 child pod on deployment detail, got %+v", depDetail.ChildPods)
	}

	// Verify not found error mapping.
	_, err = client.GetResource(ctx, domain.ResourceRef{
		Kind:      domain.KindPod,
		Namespace: "payments",
		Name:      "does-not-exist",
	})
	if !errors.Is(err, ErrResourceNotFound) {
		t.Fatalf("expected ErrResourceNotFound, got %v", err)
	}
}

func TestReadOnlyClientShortTTLCache(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "payments"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
	)

	client := NewClient(cs, "cpi-cluster", "in-cluster")
	client.SetCacheTTL(200 * time.Millisecond)
	ctx := context.Background()

	names, err := client.ListNamespaces(ctx)
	if err != nil || len(names) != 1 {
		t.Fatalf("initial ListNamespaces failed: %v %v", names, err)
	}

	// Add a second namespace; within TTL it stays cached (avoids redundant API List calls).
	_, err = cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "analytics"},
		Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	cached, err := client.ListNamespaces(ctx)
	if err != nil || len(cached) != 1 {
		t.Fatalf("expected cached namespace list within TTL, got %v err=%v", cached, err)
	}

	time.Sleep(220 * time.Millisecond)
	refreshed, err := client.ListNamespaces(ctx)
	if err != nil || len(refreshed) != 2 {
		t.Fatalf("expected refreshed namespace list after TTL, got %v err=%v", refreshed, err)
	}
}
