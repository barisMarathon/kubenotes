package web

import (
	"context"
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

func seedUserAndCookie(t *testing.T, st *sqlite.Store, username, displayName string, role domain.Role) *http.Cookie {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, domain.CreateUserInput{
		Username:    username,
		DisplayName: displayName,
		Role:        role,
		Password:    "test-password-123",
	})
	if err != nil {
		t.Fatalf("seed user %s: %v", username, err)
	}
	sess, err := st.CreateSession(ctx, u.ID, 3600)
	if err != nil {
		t.Fatalf("seed session %s: %v", username, err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: sess.Token}
}

func TestFirstRunSetupAndLoginFlow(t *testing.T) {
	cs := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "payments"},
		Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
	})
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	srv := NewServer(k8s.NewClient(cs, "kind-test", "kubeconfig"), st, st, nil)

	// 1. Kubernetes health probes remain publicly accessible without login.
	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200 without auth, got %d", path, rec.Code)
		}
	}

	// 2. With 0 users, visiting /map redirects to /setup.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/map", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("expected redirect to /setup, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// 3. Submitting /setup creates the first Admin, signs them in, and permanently locks /setup.
	setupForm := url.Values{
		"username":         {"baris"},
		"display_name":     {"Baris"},
		"password":         {"admin-pass-123"},
		"confirm_password": {"admin-pass-123"},
	}
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(setupForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/map" {
		t.Fatalf("POST /setup expected 302 -> /map, got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatalf("expected session cookie after setup")
	}

	// 4. Subsequent /setup POST is permanently forbidden (403) and GET redirects to /login.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(setupForm.Encode())))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected second POST /setup to return 403, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected GET /setup after init to redirect to /login, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// 5. Unauthenticated /map redirects to /login and /api/v1/notes returns 401 JSON.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/map", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("expected redirect to /login, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/notes", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated API, got %d", rec.Code)
	}
}

func TestRoleSeparationAdminEngineerSupport(t *testing.T) {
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
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "payments"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "checkout:1.0"}}},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "checkout-abc123-pod1",
				Namespace: "payments",
				Labels:    map[string]string{"app": "checkout"},
				OwnerReferences: []metav1.OwnerReference{
					{Kind: "ReplicaSet", Name: "checkout-abc123"},
				},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "checkout:1.0"}}},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
			},
		},
	)
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	srv := NewServer(k8s.NewClient(cs, "kind-test", "kubeconfig"), st, st, nil)

	adminCookie := seedUserAndCookie(t, st, "baris", "Baris", domain.RoleAdmin)

	// 1. Admin creates an Engineer and an IT Support user via /admin/users.
	for _, u := range []url.Values{
		{"username": {"ece"}, "display_name": {"Ece"}, "role": {"engineer"}, "password": {"eng-pass-123"}},
		{"username": {"itdesk"}, "display_name": {"IT Support"}, "role": {"support"}, "password": {"sup-pass-123"}},
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(u.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), u.Get("username")) {
			t.Fatalf("admin create user %s failed: status=%d", u.Get("username"), rec.Code)
		}
	}

	login := func(username, password string) *http.Cookie {
		form := url.Values{"username": {username}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("login %s failed: status=%d", username, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				return c
			}
		}
		t.Fatalf("no session cookie returned for %s", username)
		return nil
	}

	engCookie := login("ece", "eng-pass-123")
	supCookie := login("itdesk", "sup-pass-123")

	// 2. Engineer CAN create notes (attributed automatically to "Ece") & view K8s tables, CANNOT access /admin/users.
	noteForm := url.Values{
		"kind":            {"pods"},
		"namespace":       {"payments"},
		"name":            {"checkout-abc123-pod1"},
		"severity":        {"incident"},
		"support_message": {"Checkout slow — ETA 10 min."},
		"body":            {"Upstream timeout on payment gateway"},
	}
	req := httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(noteForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(engCookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Ece") {
		t.Fatalf("engineer POST /ui/notes failed: status=%d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/resources/deployments", nil)
	req.AddCookie(engCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("engineer GET /resources/deployments expected 200, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.AddCookie(engCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("engineer GET /admin/users expected 403, got %d", rec.Code)
	}

	// 3. IT Support CAN view /map and read notes in drawer (view-only, Simple Mode forced, kube-system hidden),
	//    CANNOT mutate notes, edit profiles, view K8s tables, or access /admin/users.
	req = httptest.NewRequest(http.MethodGet, "/map?mode=k8s&sys=1", nil)
	req.AddCookie(supCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("support GET /map expected 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `data-drag-id="ns:kube-system"`) {
		t.Fatalf("support user must not see hidden system namespaces even with ?sys=1")
	}

	req = httptest.NewRequest(http.MethodGet, "/ui/drawer/pods/payments/checkout-abc123-pod1", nil)
	req.AddCookie(supCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	drawerHTML := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(drawerHTML, "Checkout slow") || !strings.Contains(drawerHTML, "View-Only (IT Support)") {
		t.Fatalf("support drawer should show read-only notes and View-Only badge, status=%d", rec.Code)
	}
	if strings.Contains(drawerHTML, "Add Team Note") {
		t.Fatalf("support drawer must not show Add Team Note form")
	}

	for _, check := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/resources/deployments"},
		{http.MethodPost, "/ui/notes"},
		{http.MethodPost, "/ui/profile"},
		{http.MethodPost, "/api/v1/notes"},
		{http.MethodGet, "/admin/users"},
	} {
		req := httptest.NewRequest(check.method, check.path, nil)
		req.AddCookie(supCookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("support %s %s expected 403, got %d", check.method, check.path, rec.Code)
		}
	}
}
