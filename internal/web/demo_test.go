package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/store/sqlite"
)

func TestPublicDemoViewWelcomesNewcomersAndRedactsConfidentialInfo(t *testing.T) {
	replicas := int32(1)
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "payments"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-system"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "argocd"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "tailscale"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "payments"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "private.registry.internal/secret-billing:v9.9"}}},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "checkout-abc123-pod1",
				Namespace:   "payments",
				Labels:      map[string]string{"app": "checkout", "internal-owner": "secret-team"},
				Annotations: map[string]string{"vault.hashicorp.com/role": "secret-vault-role"},
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "checkout-abc123"},
				},
			},
			Spec: corev1.PodSpec{
				NodeName:           "k3s-prod-worker-01",
				ServiceAccountName: "secret-sa",
				Containers:         []corev1.Container{{Name: "app", Image: "private.registry.internal/secret-billing:v9.9"}},
			},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				PodIP:             "10.244.9.99",
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "argocd-server-1", Namespace: "argocd"},
			Spec:       corev1.PodSpec{NodeName: "k3s-prod-worker-01", Containers: []corev1.Container{{Name: "argocd", Image: "quay.io/argoproj/argocd:v2.13.99"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.8.88"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "tailscale-operator-1", Namespace: "tailscale"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "ts", Image: "tailscale/k8s-operator:latest"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)

	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	// Seed an admin user + confidential team note + internal friendly description.
	adminCookie := seedUserAndCookie(t, st, "john", "John", domain.RoleAdmin)
	ctx := context.Background()
	_, err = st.Create(ctx, domain.CreateNoteInput{
		Ref:            domain.ResourceRef{Kind: domain.KindPod, Namespace: "payments", Name: "checkout-abc123-pod1"},
		Author:         "John",
		Severity:       domain.SeverityIncident,
		SupportMessage: "CONFIDENTIAL_SUPPORT_MSG",
		Body:           "CONFIDENTIAL_INCIDENT_NOTE_DO_NOT_LEAK",
	})
	if err != nil {
		t.Fatalf("seed note: %v", err)
	}
	_, _ = st.UpsertProfile(ctx, domain.ResourceProfile{
		ResourceKind: domain.KindDeployment,
		Namespace:    "payments",
		ResourceName: "checkout",
		DisplayName:  "CONFIDENTIAL_ALIAS",
		Description:  "CONFIDENTIAL_DESCRIPTION",
	})

	srv := NewServer(k8s.NewClient(cs, "prod-secret-cluster", "in-cluster"), st, st, nil)

	// 1. Unauthenticated GET / serves the welcoming public Demo View (not a login wall!).
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("unauthenticated GET / expected 200 demo landing page, got %d", rec.Code)
	}
	landing := rec.Body.String()
	for _, want := range []string{
		"Welcome to KubeNotes", "LIVE PREVIEW", "Sign In", "NAMESPACE",
		"payments", "argocd", "GitOps CD",
		`href="https://github.com/barisMarathon"`,
		`href="/login"`,
		`rel="manifest" href="/manifest.webmanifest"`,
		`id="btn-dismiss-hero"`,
		`data-toggle-panel="filter"`,
		`data-pwa-install`,
	} {
		if !strings.Contains(landing, want) {
			t.Fatalf("expected %q on public demo landing page", want)
		}
	}
	// Hidden infrastructure namespaces & confidential data must NEVER appear on landing page.
	for _, forbidden := range []string{
		"kube-system", "tailscale", "prod-secret-cluster",
		"CONFIDENTIAL_INCIDENT_NOTE_DO_NOT_LEAK", "CONFIDENTIAL_SUPPORT_MSG",
		"CONFIDENTIAL_ALIAS", "CONFIDENTIAL_DESCRIPTION",
		"10.244.9.99", "10.244.8.88", "k3s-prod-worker-01",
		"private.registry.internal", "quay.io/argoproj/argocd:v2.13.99",
		"secret-team", "secret-vault-role", "secret-sa",
	} {
		if strings.Contains(landing, forbidden) {
			t.Fatalf("confidential value %q leaked on public demo landing page", forbidden)
		}
	}

	// 2. Drilling into namespace 'payments' via /ui/demo?ns=payments shows live Pods (K8s terms only).
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/demo?ns=payments", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/demo?ns=payments status = %d", rec.Code)
	}
	nsHTML := rec.Body.String()
	for _, want := range []string{"POD", "checkout", "Running", `data-bounds-box="true"`} {
		if !strings.Contains(nsHTML, want) {
			t.Fatalf("expected %q in public demo namespace view", want)
		}
	}
	if strings.Contains(nsHTML, "CONFIDENTIAL_") || strings.Contains(nsHTML, "10.244.9.99") {
		t.Fatalf("confidential details leaked in public demo namespace view")
	}

	// 3. Clicking a Pod opens the strictly sanitized preview drawer with Sign In CTA and zero confidential leaks.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/demo/preview/pods/payments/checkout-abc123-pod1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pod demo preview status = %d", rec.Code)
	}
	previewHTML := rec.Body.String()
	for _, want := range []string{"checkout-abc123-pod1", "payments", "Running", "Sign In to KubeNotes"} {
		if !strings.Contains(previewHTML, want) {
			t.Fatalf("expected %q in public demo pod preview drawer", want)
		}
	}
	for _, forbidden := range []string{
		"CONFIDENTIAL_INCIDENT_NOTE_DO_NOT_LEAK", "CONFIDENTIAL_SUPPORT_MSG",
		"10.244.9.99", "k3s-prod-worker-01", "private.registry.internal",
		"secret-team", "secret-vault-role", "secret-sa",
	} {
		if strings.Contains(previewHTML, forbidden) {
			t.Fatalf("confidential value %q leaked in public demo preview drawer", forbidden)
		}
	}

	// 4. Argo CD showcase pod preview shows GitOps role note without leaking image tag, IP, or node!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/demo/preview/pods/argocd/argocd-server-1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "GitOps continuous delivery") {
		t.Fatalf("expected Argo CD GitOps showcase preview, status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "v2.13.99") || strings.Contains(rec.Body.String(), "10.244.8.88") {
		t.Fatalf("Argo CD preview leaked container image tag or Pod IP")
	}

	// 5. Hidden security/networking namespaces (tailscale, kube-system) cannot be probed.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/demo/preview/pods/tailscale/tailscale-operator-1", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for hidden namespace preview, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/demo?ns=tailscale", nil))
	if strings.Contains(rec.Body.String(), "tailscale-operator-1") {
		t.Fatalf("hidden namespace tailscale pods must not be exposed via ?ns=tailscale")
	}

	// 5. Authenticated users visiting / still redirect cleanly straight to /map.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(adminCookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/map" {
		t.Fatalf("authenticated GET / expected 302 -> /map, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// 6. PWA manifest, root service worker, and Apple touch icon are publicly reachable for phone install.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/manifest+json") || !strings.Contains(rec.Body.String(), `"display": "standalone"`) {
		t.Fatalf("expected valid PWA manifest at /manifest.webmanifest, status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") || !strings.Contains(rec.Body.String(), "kubenotes-shell") {
		t.Fatalf("expected root service worker at /sw.js, status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.Len() < 1000 {
		t.Fatalf("expected PNG apple-touch-icon, status=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}
}
