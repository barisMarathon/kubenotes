package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestBubbleMapSubtreeNavigationAndNoteBadges(t *testing.T) {
	srv := newTestServer(t)

	// 1. Root redirects to /map.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/map" {
		t.Fatalf("GET / expected redirect to /map, got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. Full Cluster Bubble Map renders namespace circle, dropdown menu, and note icon button.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/map", nil))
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
		"id=\"btn-zoom-in\"",
		"id=\"btn-zoom-out\"",
		"id=\"btn-zoom-fit\"",
		"id=\"btn-layout-reset\"",
		"id=\"btn-stage-reset\"",
		"data-bounds-box=\"true\"",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in /map HTML", want)
		}
	}

	// Verify embedded map.js is served cleanly.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/map.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "KubeNotesMap") {
		t.Fatalf("GET /static/map.js status=%d", rec.Code)
	}

	// 3. Add a note on deployment 'billing' so badges light up on the bubble map.
	form := url.Values{
		"kind":      {"deployments"},
		"namespace": {"staging"},
		"name":      {"billing"},
		"author":    {"baris"},
		"severity":  {"incident"},
		"body":      {"Payment gateway latency spike"},
	}
	req := httptest.NewRequest(http.MethodPost, "/ui/notes", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ui/notes status = %d", rec.Code)
	}

	// 4. Drilling into namespace 'staging' via HTMX /ui/map?ns=staging shows deployment orb + alert ring.
	req = httptest.NewRequest(http.MethodGet, "/ui/map?ns=staging", nil)
	req.Header.Set("HX-Request", "true")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/map?ns=staging status = %d", rec.Code)
	}
	nsHTML := rec.Body.String()
	if !strings.Contains(nsHTML, "orb-deployment") || !strings.Contains(nsHTML, "billing") || !strings.Contains(nsHTML, "orb-alert-incident") {
		t.Fatalf("expected deployment orb with incident alert in namespace subtree view")
	}
	if !strings.Contains(rec.Header().Get("HX-Trigger"), "mapStateChanged") {
		t.Fatalf("expected HX-Trigger mapStateChanged header, got %q", rec.Header().Get("HX-Trigger"))
	}

	// 5. Clicking deployment 'billing' expands its Pod orb subtree with carried-over workload badge!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/map?ns=staging&deploy=billing", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/map?ns=staging&deploy=billing status = %d", rec.Code)
	}
	podHTML := rec.Body.String()
	if !strings.Contains(podHTML, "orb-pod") || !strings.Contains(podHTML, "orb-note-inherited") || !strings.Contains(podHTML, `data-parent-id="deploy:staging/billing"`) {
		t.Fatalf("expected expanded pod orb with inherited deployment note badge and parent tether id")
	}
}
