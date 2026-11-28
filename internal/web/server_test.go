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

func newTestServer(t *testing.T) *Server {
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
	return NewServer(inspector, st, nil)
}

func TestHTMXResourceWorkflow(t *testing.T) {
	srv := newTestServer(t)

	// 1. Render Deployments page.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/resources/deployments", nil))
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
		"author":    {"baris"},
		"severity":  {"runbook"},
		"tags":      {"billing, oncall"},
		"body":      {"Always verify webhook queue before restarting."},
		"pinned":    {"true"},
	}
	req := httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/drawer/pods/staging/billing-abc123-xyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET pod drawer status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Parent Deployment") || !strings.Contains(body, "Always verify webhook queue") {
		t.Fatalf("expected inherited deployment note in pod drawer")
	}
}

func TestJSONAPIV1NotesAndReadOnlyHealth(t *testing.T) {
	srv := newTestServer(t)

	// Health check confirms readOnly: true.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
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
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/notes", bytes.NewBufferString(payload)))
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
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/resources/namespaces", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"noteCount":1`) {
		t.Fatalf("expected noteCount:1 on namespaces API response: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
