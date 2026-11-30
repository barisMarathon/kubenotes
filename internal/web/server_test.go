package web

import (
	"bytes"
	"encoding/json"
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

func newTestServer(t *testing.T) (*Server, *http.Cookie) {
	t.Helper()
	replicas := int32(1)
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "staging"},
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
			Spec:   corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "app", Image: "billing:1.0"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	inspector := k8s.NewClient(cs, "kind-test", "kubeconfig")
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cookie := seedUserAndCookie(t, st, "baris", "baris", domain.RoleAdmin)
	return NewServer(inspector, st, st, nil), cookie
}

func TestHTMXResourceWorkflow(t *testing.T) {
	srv, cookie := newTestServer(t)

	// 1. Render Deployments page.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/resources/deployments", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /resources/deployments status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "billing") {
		t.Fatalf("expected deployment 'billing' in HTML response")
	}

	// 2. Create a team note via HTMX form POST.
	form := url.Values{
		"kind":      {"deployments"},
		"namespace": {"staging"},
		"name":      {"billing"},
		"severity":  {"runbook"},
		"tags":      {"billing, oncall"},
		"body":      {"Always verify webhook queue before restarting."},
		"pinned":    {"true"},
	}
	req = httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/notes status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("HX-Trigger") != "notesChanged" {
		t.Fatalf("expected HX-Trigger=notesChanged, got %q", rec.Header().Get("HX-Trigger"))
	}
	if !strings.Contains(rec.Body.String(), "Always verify webhook queue") {
		t.Fatalf("expected created note body in HTMX response")
	}

	// 3. Open child Pod drawer and verify inherited Deployment note appears!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/drawer/pods/staging/billing-abc123-xyz", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pod drawer status = %d", rec.Code)
	}
	body := rec.Body.String()
	if (!strings.Contains(body, "Service History") && !strings.Contains(body, "Workload History")) || !strings.Contains(body, "Always verify webhook queue") {
		t.Fatalf("expected inherited deployment note in pod drawer")
	}
}

func TestPodNoteSurvivesPodDeletionAndRecreation(t *testing.T) {
	replicas := int32(1)
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "payments"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "payments"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "app", Image: "checkout:1.0"}},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "checkout-7df9c6-old11",
				Namespace: "payments",
				Labels:    map[string]string{"app": "checkout"},
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "checkout-7df9c6"},
				},
			},
			Spec:   corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "app", Image: "checkout:1.0"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	inspector := k8s.NewClient(cs, "kind-test", "kubeconfig")
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	cookie := seedUserAndCookie(t, st, "baris", "baris", domain.RoleEngineer)
	srv := NewServer(inspector, st, st, nil)

	// 1. User writes a note on old Pod with default link_owner=true (tracked on Deployment).
	form := url.Values{
		"kind":       {"pods"},
		"namespace":  {"payments"},
		"name":       {"checkout-7df9c6-old11"},
		"owner_kind": {"deployments"},
		"owner_name": {"checkout"},
		"link_owner": {"true"},
		"severity":   {"incident"},
		"body":       {"OOMKilled during nightly batch sync — bump memory limit to 512Mi."},
	}
	req := httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/notes status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Simulate Kubernetes deleting the old Pod and Deployment recreating a brand-new Pod!
	ctx := req.Context()
	if err := cs.CoreV1().Pods("payments").Delete(ctx, "checkout-7df9c6-old11", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete old pod: %v", err)
	}
	if _, err := cs.CoreV1().Pods("payments").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "checkout-7df9c6-new99",
			Namespace: "payments",
			Labels:    map[string]string{"app": "checkout"},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: "checkout-7df9c6"},
			},
		},
		Spec:   corev1.PodSpec{NodeName: "node-2", Containers: []corev1.Container{{Name: "app", Image: "checkout:1.0"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create recreated pod: %v", err)
	}

	// 3. Deployment table is marked with the pod's note!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/resources/deployments?ns=payments", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "note-pill-incident") {
		t.Fatalf("expected Deployment table to be marked with incident note pill, status=%d", rec.Code)
	}

	// 4. Deployment drawer displays the pod-originated note with origin badge!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/drawer/deployments/payments/checkout", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	depBody := rec.Body.String()
	if !strings.Contains(depBody, "OOMKilled during nightly batch sync") || !strings.Contains(depBody, "from pod/checkout-7df9c6-old11") {
		t.Fatalf("expected Deployment drawer to show pod-originated note with origin chip")
	}

	// 5. Pods table marks the newly recreated Pod with carried-over workload badge!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/resources/pods?ns=payments", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	podTable := rec.Body.String()
	if !strings.Contains(podTable, "checkout-7df9c6-new99") || !strings.Contains(podTable, "note-pill-workload") {
		t.Fatalf("expected recreated Pod in table to show carried-over workload badge")
	}

	// 6. Newly recreated Pod drawer displays the note taken on the deleted old Pod!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ui/drawer/pods/payments/checkout-7df9c6-new99", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	newPodDrawer := rec.Body.String()
	if !strings.Contains(newPodDrawer, "OOMKilled during nightly batch sync") || !strings.Contains(newPodDrawer, "from pod/checkout-7df9c6-old11") {
		t.Fatalf("expected recreated Pod drawer to surface note from deleted Pod")
	}
}

func TestJSONAPIV1NotesAndReadOnlyHealth(t *testing.T) {
	srv, cookie := newTestServer(t)

	// Health check confirms readOnly: true.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health status = %d", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if health["readOnly"] != true {
		t.Fatalf("expected readOnly=true, got %#v", health)
	}

	// Create note via JSON API.
	payload := `{"resourceKind":"namespaces","resourceName":"staging","author":"alice","severity":"warning","tags":["env"],"body":"Shared staging namespace - notify #dev before load tests."}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/notes", bytes.NewBufferString(payload))
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/notes status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created domain.Note
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal note: %v", err)
	}
	if created.ID == 0 || created.ResourceKind != domain.KindNamespace || created.Namespace != "" {
		t.Fatalf("unexpected created note: %+v", created)
	}

	// Verify note stats appear on /api/v1/resources/namespaces.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/resources/namespaces", nil)
	req.AddCookie(cookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"noteCount":1`) {
		t.Fatalf("expected noteCount:1 on namespaces API response: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPollRefreshETagReturns204WhenUnchanged(t *testing.T) {
	srv, cookie := newTestServer(t)

	// 1. Initial map fragment returns 200 OK + ETag.
	req := httptest.NewRequest(http.MethodGet, "/ui/map", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/map status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on /ui/map")
	}

	// 2. Poll request with matching ETag returns 204 No Content.
	req2 := httptest.NewRequest(http.MethodGet, "/ui/map", nil)
	req2.Header.Set("X-Poll-Refresh", "1")
	req2.Header.Set("If-None-Match", etag)
	req2.AddCookie(cookie)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNoContent || rec2.Body.Len() != 0 {
		t.Fatalf("expected 204 empty body on unchanged poll, got %d len=%d", rec2.Code, rec2.Body.Len())
	}
}
