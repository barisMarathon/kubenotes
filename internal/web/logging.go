package web

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

const accessMetaCtxKey ctxKey = "kubenotes_access_meta"

type accessMeta struct {
	username string
	role     string
}

func recordAccessUser(r *http.Request, u domain.User) {
	if m, ok := r.Context().Value(accessMetaCtxKey).(*accessMeta); ok && m != nil {
		m.username = u.Username
		m.role = string(u.Role)
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	if sr.status == 0 {
		sr.status = http.StatusOK
	}
	n, err := sr.ResponseWriter.Write(b)
	sr.bytes += n
	return n, err
}

// Unwrap allows http.ResponseController to access optional interfaces (e.g. Flusher).
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (s *Server) serveWithLogging(w http.ResponseWriter, r *http.Request) {
	if shouldSkipVisitLog(r) {
		s.mux.ServeHTTP(w, r)
		return
	}

	start := time.Now()
	meta := &accessMeta{}
	req := r.WithContext(context.WithValue(r.Context(), accessMetaCtxKey, meta))
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

	s.mux.ServeHTTP(rec, req)

	attrs := []any{
		"event", "http.visit",
		"method", r.Method,
		"path", r.URL.Path,
		"status", rec.status,
		"bytes", rec.bytes,
		"duration_ms", time.Since(start).Milliseconds(),
		"ip", clientIP(r),
	}
	if r.URL.RawQuery != "" {
		attrs = append(attrs, "query", r.URL.RawQuery)
	}
	if meta.username != "" {
		attrs = append(attrs, "user", meta.username, "role", meta.role)
	}
	if ref := strings.TrimSpace(r.Referer()); ref != "" {
		attrs = append(attrs, "referer", ref)
	}
	if ua := strings.TrimSpace(r.UserAgent()); ua != "" {
		attrs = append(attrs, "user_agent", ua)
	}

	s.logger.Info("http visit", attrs...)
}

// shouldSkipVisitLog filters out Kubernetes health probes, static/PWA asset fetches,
// and 12s background auto-refresh polls so real visitor traffic stays high-signal.
func shouldSkipVisitLog(r *http.Request) bool {
	if r.Header.Get("X-Poll-Refresh") == "1" {
		return true
	}
	p := r.URL.Path
	switch p {
	case "/healthz", "/readyz", "/favicon.ico", "/apple-touch-icon.png", "/manifest.webmanifest", "/sw.js":
		return true
	}
	return strings.HasPrefix(p, "/static/")
}

// clientIP extracts the real visitor IP behind Traefik/Cloudflare/reverse proxies.
func clientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			if ip := strings.TrimSpace(first); ip != "" {
				return ip
			}
		} else {
			return xff
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
