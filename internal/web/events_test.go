package web

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/store/sqlite"
)

func readSSEEvent(t *testing.T, r *bufio.Reader, timeout time.Duration) (string, string) {
	t.Helper()
	type result struct {
		event string
		data  string
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var evName, data string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if evName != "" || data != "" {
					ch <- result{event: evName, data: data}
					return
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				evName = strings.TrimSpace(after)
			} else if after, ok := strings.CutPrefix(line, "data:"); ok {
				data = strings.TrimSpace(after)
			}
		}
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("read SSE event failed: %v", res.err)
		}
		return res.event, res.data
	case <-time.After(timeout):
		t.Fatalf("timed out after %s waiting for SSE event", timeout)
		return "", ""
	}
}

func TestLiveSSEClusterAndNotesUpdates(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "payments", ResourceVersion: "1"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-system", ResourceVersion: "1"},
			Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
		},
	)

	inspector := k8s.NewClient(cs, "cpi-cluster", "in-cluster")
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cookie := seedUserAndCookie(t, st, "baris", "baris", domain.RoleAdmin)
	srv := NewServer(inspector, st, st, nil)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	srv.Start(ctx)

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	// 1. Unauthenticated /ui/events redirects to /login.
	noRedirectClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	unauthResp, err := noRedirectClient.Get(ts.URL + "/ui/events")
	if err != nil {
		t.Fatalf("GET unauthenticated /ui/events: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 for unauthenticated /ui/events, got %d", unauthResp.StatusCode)
	}

	// 2. Authenticated /ui/events streams connected + live clusterChanged + notesChanged.
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/ui/events", nil)
	if err != nil {
		t.Fatalf("new SSE request: %v", err)
	}
	sseReq.AddCookie(cookie)

	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect /ui/events: %v", err)
	}
	t.Cleanup(func() { _ = sseResp.Body.Close() })

	if ct := sseResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if buf := sseResp.Header.Get("X-Accel-Buffering"); buf != "no" {
		t.Fatalf("expected X-Accel-Buffering: no, got %q", buf)
	}

	reader := bufio.NewReader(sseResp.Body)
	ev, data := readSSEEvent(t, reader, 2*time.Second)
	if ev != "connected" || !strings.Contains(data, `"live":true`) {
		t.Fatalf("unexpected initial SSE event: %q data=%q", ev, data)
	}

	// 3. Also connect /ui/demo/events to verify hidden namespaces and notes are never leaked.
	demoReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/ui/demo/events", nil)
	if err != nil {
		t.Fatalf("new demo SSE request: %v", err)
	}
	demoResp, err := http.DefaultClient.Do(demoReq)
	if err != nil {
		t.Fatalf("connect /ui/demo/events: %v", err)
	}
	t.Cleanup(func() { _ = demoResp.Body.Close() })

	demoReader := bufio.NewReader(demoResp.Body)
	demoEv, _ := readSSEEvent(t, demoReader, 2*time.Second)
	if demoEv != "connected" {
		t.Fatalf("expected connected on demo SSE, got %q", demoEv)
	}

	// 4. Create a crashing pod in a non-system namespace -> both auth SSE and demo SSE receive clusterChanged.
	_, err = cs.CoreV1().Pods("payments").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-broken-1", Namespace: "payments", ResourceVersion: "10"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "api:v1"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:  "api",
					Ready: false,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				},
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create failing pod: %v", err)
	}

	ev, data = readSSEEvent(t, reader, 3*time.Second)
	if ev != "clusterChanged" || strings.Contains(data, "api-broken-1") {
		t.Fatalf("unexpected auth clusterChanged event: %q data=%q", ev, data)
	}

	demoEv, demoData := readSSEEvent(t, demoReader, 3*time.Second)
	if demoEv != "clusterChanged" || demoData != "{}" {
		t.Fatalf("unexpected demo clusterChanged event: %q data=%q", demoEv, demoData)
	}

	// 5. Creating a note broadcasts notesChanged to authenticated SSE (and never to demo SSE).
	srv.notifyNotesChanged()
	ev, _ = readSSEEvent(t, reader, 2*time.Second)
	if ev != "notesChanged" {
		t.Fatalf("expected notesChanged event, got %q", ev)
	}
}

func TestLiveMapFragmentETagSkipsUnchangedRefresh(t *testing.T) {
	srv, cookie := newTestServer(t)

	// Initial fragment returns 200 OK with an ETag.
	req := httptest.NewRequest(http.MethodGet, "/ui/map", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial GET /ui/map status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on /ui/map response")
	}

	// Background live refresh with matching ETag returns 204 No Content (no DOM swap).
	req2 := httptest.NewRequest(http.MethodGet, "/ui/map", nil)
	req2.Header.Set("HX-Request", "true")
	req2.Header.Set("X-Live-Refresh", "1")
	req2.Header.Set("If-None-Match", etag)
	req2.AddCookie(cookie)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNoContent {
		t.Fatalf("expected 204 No Content for unchanged live refresh, got %d", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("expected empty body on 204, got %d bytes", rec2.Body.Len())
	}
}
