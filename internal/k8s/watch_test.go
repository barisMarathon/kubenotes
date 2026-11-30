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

func TestSharedInformerCacheAndWatchEvents(t *testing.T) {
	replicas := int32(1)
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "payments", ResourceVersion: "1"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "payments", ResourceVersion: "1"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "api", Image: "checkout:v1"}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "checkout-abc12-xyz",
				Namespace:       "payments",
				ResourceVersion: "1",
				Labels:          map[string]string{"app": "checkout"},
				OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "checkout-abc12"}},
			},
			Spec: corev1.PodSpec{
				NodeName:   "worker01",
				Containers: []corev1.Container{{Name: "api", Image: "checkout:v1"}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "api", Ready: true},
				},
			},
		},
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := NewClient(cs, "cpi-cluster", "in-cluster")
	if err := client.Start(ctx); err != nil {
		t.Fatalf("client.Start failed: %v", err)
	}

	evCh, unsub := client.Subscribe()
	defer unsub()

	// Verify lister-backed reads work immediately after sync.
	counts, err := client.ResourceCounts(ctx, "payments")
	if err != nil {
		t.Fatalf("ResourceCounts failed: %v", err)
	}
	if counts[domain.KindNamespace] != 1 || counts[domain.KindDeployment] != 1 || counts[domain.KindPod] != 1 {
		t.Fatalf("unexpected counts from informer cache: %+v", counts)
	}

	// Simulate a pod crashing into CrashLoopBackOff.
	crashingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "checkout-abc12-xyz",
			Namespace:       "payments",
			ResourceVersion: "2",
			Labels:          map[string]string{"app": "checkout"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "checkout-abc12"}},
		},
		Spec: corev1.PodSpec{
			NodeName:   "worker01",
			Containers: []corev1.Container{{Name: "api", Image: "checkout:v1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "api",
					Ready:        false,
					RestartCount: 3,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				},
			},
		},
	}
	if _, err := cs.CoreV1().Pods("payments").Update(ctx, crashingPod, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pod: %v", err)
	}

	select {
	case ev := <-evCh:
		if ev.Kind != domain.KindPod || ev.Namespace != "payments" || ev.Name != "checkout-abc12-xyz" || ev.Action != "update" {
			t.Fatalf("unexpected watch event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CrashLoopBackOff watch event")
	}

	// Verify informer cache immediately reflects CrashLoopBackOff.
	pods, err := client.ListResources(ctx, domain.KindPod, "payments")
	if err != nil || len(pods) != 1 {
		t.Fatalf("ListResources pods failed: len=%d err=%v", len(pods), err)
	}
	if pods[0].Status != "CrashLoopBackOff" || pods[0].StatusTone != "error" || pods[0].OwnerRef == nil {
		t.Fatalf("expected CrashLoopBackOff pod from informer cache, got %+v", pods[0])
	}

	// No-op heartbeat update (same visible status, new ResourceVersion) should NOT emit an event.
	noopPod := crashingPod.DeepCopy()
	noopPod.ResourceVersion = "3"
	if _, err := cs.CoreV1().Pods("payments").Update(ctx, noopPod, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("noop update pod: %v", err)
	}
	select {
	case ev := <-evCh:
		t.Fatalf("expected no watch event for no-op pod update, got %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}

	// Deleting the pod should emit a delete event and return ErrResourceNotFound from cache.
	if err := cs.CoreV1().Pods("payments").Delete(ctx, "checkout-abc12-xyz", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod: %v", err)
	}
	select {
	case ev := <-evCh:
		if ev.Kind != domain.KindPod || ev.Action != "delete" {
			t.Fatalf("expected pod delete watch event, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pod delete watch event")
	}

	_, err = client.GetResource(ctx, domain.ResourceRef{
		Kind:      domain.KindPod,
		Namespace: "payments",
		Name:      "checkout-abc12-xyz",
	})
	if !errors.Is(err, ErrResourceNotFound) {
		t.Fatalf("expected ErrResourceNotFound after pod delete, got %v", err)
	}
}
