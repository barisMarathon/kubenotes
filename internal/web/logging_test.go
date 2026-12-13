package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/store/sqlite"
)

func TestLoginAndVisitLogging(t *testing.T) {
	cs := fake.NewSimpleClientset(&corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "payments"},
		Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
	})
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := NewServer(k8s.NewClient(cs, "kind-test", "kubeconfig"), st, st, logger)

	adminCookie := seedUserAndCookie(t, st, "john", "John", domain.RoleAdmin)

	// 1. Public demo visit is logged with real proxied client IP and user-agent.
	logBuf.Reset()
	req := httptest.NewRequest(http.MethodGet, "/demo?ns=payments", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.42, 10.0.0.1")
	req.Header.Set("User-Agent", "Mozilla/5.0 TestBrowser")
	req.Header.Set("Referer", "https://github.com/barisMarathon/kubenotes")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /demo status = %d", rec.Code)
	}
	out := logBuf.String()
	for _, want := range []string{
		`msg="http visit"`,
		`event=http.visit`,
		`method=GET`,
		`path=/demo`,
		`query="ns=payments"`,
		`status=200`,
		`ip=203.0.113.42`,
		`user_agent="Mozilla/5.0 TestBrowser"`,
		`referer=https://github.com/barisMarathon/kubenotes`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in visit log, got:\n%s", want, out)
		}
	}

	// 2. Authenticated visit includes user and role.
	logBuf.Reset()
	req = httptest.NewRequest(http.MethodGet, "/map", nil)
	req.Header.Set("CF-Connecting-IP", "198.51.100.7")
	req.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /map status = %d", rec.Code)
	}
	out = logBuf.String()
	for _, want := range []string{
		`msg="http visit"`,
		`path=/map`,
		`ip=198.51.100.7`,
		`user=john`,
		`role=admin`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in authenticated visit log, got:\n%s", want, out)
		}
	}

	// 3. Unsuccessful login attempt logs WARN with username, reason, IP — and never the password.
	logBuf.Reset()
	badForm := url.Values{"username": {"john"}, "password": {"SUPER_SECRET_WRONG_PASS"}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(badForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Real-IP", "192.0.2.55")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", rec.Code)
	}
	out = logBuf.String()
	for _, want := range []string{
		`level=WARN`,
		`msg="login failed"`,
		`event=auth.login.failure`,
		`username=john`,
		`reason=invalid_credentials`,
		`ip=192.0.2.55`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in failed login log, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SUPER_SECRET_WRONG_PASS") {
		t.Fatalf("password leaked into logs:\n%s", out)
	}

	// 4. Successful login attempt logs INFO with username, role, IP — and never password or session token.
	logBuf.Reset()
	goodForm := url.Values{"username": {"john"}, "password": {"test-password-123"}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(goodForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", "198.51.100.99")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 on valid login, got %d", rec.Code)
	}
	out = logBuf.String()
	for _, want := range []string{
		`level=INFO`,
		`msg="login succeeded"`,
		`event=auth.login.success`,
		`username=john`,
		`role=admin`,
		`ip=198.51.100.99`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in successful login log, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "test-password-123") {
		t.Fatalf("password leaked into logs:\n%s", out)
	}

	// 5. Health probes, static assets, and 12s background auto-polls do NOT spam visit logs.
	logBuf.Reset()
	for _, noise := range []struct {
		path   string
		header string
	}{
		{"/healthz", ""},
		{"/readyz", ""},
		{"/static/app.css", ""},
		{"/favicon.ico", ""},
		{"/ui/demo", "1"},
	} {
		req := httptest.NewRequest(http.MethodGet, noise.path, nil)
		if noise.header != "" {
			req.Header.Set("X-Poll-Refresh", noise.header)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected probes/static/polls to be skipped from visit logs, got:\n%s", logBuf.String())
	}
}
