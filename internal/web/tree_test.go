package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestBubbleMapSubtreeNavigationAndNoteBadges(t *testing.T) {
	replicas := int32(1)
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "staging"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-system"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: "staging"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "billing"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "billing"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "app", Image: "billing:1.0"}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "billing-abc123-xyz",
				Namespace: "staging",
				Labels:    map[string]string{"app": "billing"},
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "billing-abc123"},
				},
			},
			Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "app", Image: "billing:1.0"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "app", Ready: true},
				},
			},
		},
	)
	inspector := k8s.NewClient(cs, "kind-test", "kubeconfig")
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	cookie := seedUserAndCookie(t, st, "baris", "baris", domain.RoleAdmin)
	srv := NewServer(inspector, st, st, nil)

	// 1. Root redirects to /map.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/map" {
		t.Fatalf("GET / expected redirect to /map, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. Cluster Bubble Map: namespaces float freely (NO data-bounds-box), kube-system hidden by default, Healthy strip shown.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/map", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /map status = %d", rec.Code)
	}
	html := rec.Body.String()
	for _, want := range []string{
		"orb-namespace",
		"staging",
		"ns-jump-select",
		"orb-note-btn",
		"✎",
		"/static/map.js",
		"id=\"map-viewport\"",
		"id=\"map-world\"",
		"data-drag-id=\"ns:staging\"",
		"id=\"btn-stage-reset\"",
		"All Systems Healthy",
		"1 hidden",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in /map HTML", want)
		}
	}
	if strings.Contains(html, `data-bounds-box="true"`) {
		t.Fatalf("Cluster view namespaces should NOT be enclosed in a bounds rectangle")
	}
	if strings.Contains(html, `data-drag-id="ns:kube-system"`) {
		t.Fatalf("expected kube-system to be hidden by default")
	}

	// 3. Toggling ?sys=1 reveals kube-system.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/map?sys=1", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-drag-id="ns:kube-system"`) {
		t.Fatalf("expected kube-system when sys=1, status=%d", rec.Code)
	}

	// 4. Save a Friendly Name profile for billing deployment and add an Investigating incident with IT Support message.
	profForm := url.Values{
		"kind":         {"deployments"},
		"namespace":    {"staging"},
		"name":         {"billing"},
		"display_name": {"Card Payment Service"},
		"description":  {"Handles online checkout"},
	}
	req = httptest.NewRequest(http.MethodPost, "/ui/profile", strings.NewReader(profForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/profile status = %d", rec.Code)
	}

	noteForm := url.Values{
		"kind":            {"pods"},
		"namespace":       {"staging"},
		"name":            {"billing-abc123-xyz"},
		"owner_kind":      {"deployments"},
		"owner_name":      {"billing"},
		"link_owner":      {"true"},
		"severity":        {"incident"},
		"status":          {"investigating"},
		"support_message": {"Checkout is slow — tell customers to retry in 10 mins."},
		"body":            {"Payment gateway latency spike"},
	}
	req = httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(noteForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/notes status = %d", rec.Code)
	}

	// 5. Opening namespace 'staging' with focus highlights the failing/issue pod and issue chips link to the namespace!
	req = httptest.NewRequest(http.MethodGet, "/ui/map?ns=staging&focus=pods%2Fstaging%2Fbilling-abc123-xyz", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/map?ns=staging status = %d", rec.Code)
	}
	nsHTML := rec.Body.String()
	for _, want := range []string{
		`data-bounds-box="true"`,
		"orb-pod",
		"orb-focused",
		`data-focused="true"`,
		`hx-get="/ui/map?mode=simple&amp;ns=staging&amp;focus=pods%2Fstaging%2Fbilling-abc123-xyz"`,
		`data-open-drawer="/ui/drawer/pods/staging/billing-abc123-xyz"`,
		"Card Payment Service",
		"Healthy",
		"1 Active",
		"INVESTIGATING",
		"Checkout is slow",
		"orb-alert-incident",
	} {
		if !strings.Contains(nsHTML, want) {
			t.Fatalf("expected %q in namespace pods view", want)
		}
	}
	if strings.Contains(nsHTML, "orb-deployment") {
		t.Fatalf("expected Deployment bubbles to be removed from Bubble Map visuals")
	}

	// 6. Resolving the incident clears the Active Issues strip back to All Systems Healthy!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/ui/notes/1/status?status=resolved", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/notes/1/status status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/map?ns=staging", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "All Systems Healthy") {
		t.Fatalf("expected All Systems Healthy after resolving incident")
	}
}
