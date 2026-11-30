package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/store"
	"github.com/barisMarathon/kubenotes/internal/web/templates"
)

const (
	authorCookieName   = "kubenotes_author"
	viewModeCookieName = "kubenotes_view_mode"
)

// Server handles both the HTMX + Templ web UI and the JSON API v1 (for future FreeLens extension/CLI).
type Server struct {
	inspector k8s.Inspector
	notes     store.NoteStore
	users     store.UserStore
	logger    *slog.Logger
	events    *eventHub
	mux       *http.ServeMux
}

// NewServer constructs an HTTP handler wired to a read-only K8s Inspector, NoteStore, and UserStore.
func NewServer(inspector k8s.Inspector, notes store.NoteStore, users store.UserStore, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		inspector: inspector,
		notes:     notes,
		users:     users,
		logger:    logger,
		events:    newEventHub(),
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	opsRoles := []domain.Role{domain.RoleAdmin, domain.RoleEngineer}
	adminOnly := []domain.Role{domain.RoleAdmin}

	// Embedded static assets (CSS + vendored HTMX — air-gap ready).
	staticSub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(fmt.Errorf("embed static fs: %w", err))
	}
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))

	// PWA manifest, root-scoped service worker, and touch/favicon icons (always unauthenticated).
	s.mux.HandleFunc("GET /manifest.webmanifest", s.serveStaticAsset("static/manifest.webmanifest", "application/manifest+json; charset=utf-8", "public, max-age=3600"))
	s.mux.HandleFunc("GET /sw.js", s.serveStaticAsset("static/sw.js", "application/javascript; charset=utf-8", "no-cache"))
	s.mux.HandleFunc("GET /apple-touch-icon.png", s.serveStaticAsset("static/apple-touch-icon.png", "image/png", "public, max-age=86400"))
	s.mux.HandleFunc("GET /favicon.ico", s.serveStaticAsset("static/icon-192.png", "image/png", "public, max-age=86400"))

	// Health / probes (always unauthenticated for Kubernetes liveness/readiness).
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleHealthz)

	// Authentication & one-time initial Admin setup.
	s.mux.HandleFunc("GET /setup", s.handleSetupPage)
	s.mux.HandleFunc("POST /setup", s.handleSetupSubmit)
	s.mux.HandleFunc("GET /login", s.handleLoginPage)
	s.mux.HandleFunc("POST /login", s.handleLoginSubmit)
	s.mux.HandleFunc("POST /logout", s.handleLogout)

	// Public Live Cluster Preview (read-only bubbles, Kubernetes terms only, zero confidential data).
	s.mux.HandleFunc("GET /{$}", s.handleLandingRoot)
	s.mux.HandleFunc("GET /demo", s.handleDemoPage)
	s.mux.HandleFunc("GET /ui/demo", s.handleDemoFragment)
	s.mux.HandleFunc("GET /ui/demo/events", s.handleDemoEventsSSE)
	s.mux.HandleFunc("GET /ui/demo/close", s.handleDemoDrawerClose)
	s.mux.HandleFunc("GET /ui/demo/preview/{kind}/{namespace}/{name}", s.handleDemoPreviewDrawer)

	// Full-page authenticated views.
	s.mux.HandleFunc("GET /map", s.requireAuth(s.handleMapPage))
	s.mux.HandleFunc("GET /notes", s.requireAuth(s.handleNotesFeedPage))
	s.mux.HandleFunc("GET /resources/{kind}", s.requireRole(opsRoles, s.handleResourcesPage))

	// Admin user management (Admin only).
	s.mux.HandleFunc("GET /admin/users", s.requireRole(adminOnly, s.handleAdminUsersPage))
	s.mux.HandleFunc("POST /admin/users", s.requireRole(adminOnly, s.handleAdminCreateUser))
	s.mux.HandleFunc("POST /admin/users/{id}/role", s.requireRole(adminOnly, s.handleAdminUpdateUserRole))
	s.mux.HandleFunc("POST /admin/users/{id}/toggle", s.requireRole(adminOnly, s.handleAdminToggleUserActive))
	s.mux.HandleFunc("POST /admin/users/{id}/password", s.requireRole(adminOnly, s.handleAdminResetPassword))
	s.mux.HandleFunc("DELETE /admin/users/{id}", s.requireRole(adminOnly, s.handleAdminDeleteUser))

	// HTMX fragments (read views: all authenticated roles; note/profile mutations & K8s tables: Engineers & Admins).
	s.mux.HandleFunc("GET /ui/events", s.requireAuth(s.handleEventsSSE))
	s.mux.HandleFunc("GET /ui/map", s.requireAuth(s.handleMapFragment))
	s.mux.HandleFunc("GET /ui/notes-feed", s.requireAuth(s.handleNotesFeedFragment))
	s.mux.HandleFunc("GET /ui/drawer/close", s.requireAuth(s.handleDrawerClose))
	s.mux.HandleFunc("GET /ui/drawer/{kind}/{namespace}/{name}", s.requireAuth(s.handleResourceDrawer))
	s.mux.HandleFunc("GET /ui/notes/{id}/card", s.requireAuth(s.handleNoteCardUI))

	s.mux.HandleFunc("GET /ui/resources/{kind}", s.requireRole(opsRoles, s.handleResourcesTableFragment))
	s.mux.HandleFunc("POST /ui/notes", s.requireRole(opsRoles, s.handleCreateNoteUI))
	s.mux.HandleFunc("GET /ui/notes/{id}/edit", s.requireRole(opsRoles, s.handleEditNoteFormUI))
	s.mux.HandleFunc("PUT /ui/notes/{id}", s.requireRole(opsRoles, s.handleUpdateNoteUI))
	s.mux.HandleFunc("POST /ui/notes/{id}/pin", s.requireRole(opsRoles, s.handleTogglePinUI))
	s.mux.HandleFunc("POST /ui/notes/{id}/status", s.requireRole(opsRoles, s.handleSetNoteStatusUI))
	s.mux.HandleFunc("DELETE /ui/notes/{id}", s.requireRole(opsRoles, s.handleDeleteNoteUI))
	s.mux.HandleFunc("POST /ui/profile", s.requireRole(opsRoles, s.handleUpsertProfileUI))

	// Versioned JSON API (read endpoints: authenticated; write endpoints: Engineers & Admins).
	s.mux.HandleFunc("GET /api/v1/health", s.requireAuth(s.handleAPIHealth))
	s.mux.HandleFunc("GET /api/v1/kinds", s.requireAuth(s.handleAPIKinds))
	s.mux.HandleFunc("GET /api/v1/resources/{kind}", s.requireAuth(s.handleAPIListResources))
	s.mux.HandleFunc("GET /api/v1/resources/{kind}/{namespace}/{name}", s.requireAuth(s.handleAPIGetResource))
	s.mux.HandleFunc("GET /api/v1/notes", s.requireAuth(s.handleAPIListNotes))
	s.mux.HandleFunc("POST /api/v1/notes", s.requireRole(opsRoles, s.handleAPICreateNote))
	s.mux.HandleFunc("PUT /api/v1/notes/{id}", s.requireRole(opsRoles, s.handleAPIUpdateNote))
	s.mux.HandleFunc("DELETE /api/v1/notes/{id}", s.requireRole(opsRoles, s.handleAPIDeleteNote))
}

func (s *Server) serveStaticAsset(embedPath, contentType, cacheControl string) http.HandlerFunc {
	data, err := staticFS.ReadFile(embedPath)
	if err != nil {
		panic(fmt.Errorf("read embedded asset %s: %w", embedPath, err))
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if cacheControl != "" {
			w.Header().Set("Cache-Control", cacheControl)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleMapPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := currentUser(r)
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	showSystem := r.URL.Query().Get("sys") == "1"
	simpleMode := readSimpleMode(r, w)
	if !user.CanUseK8sMode() {
		// IT Support stays in the clean, beginner-friendly Simple View with system plumbing hidden.
		simpleMode = true
		showSystem = false
		if domain.IsSystemNamespace(selectedNS) {
			selectedNS = ""
		}
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	focusKey := strings.TrimSpace(r.URL.Query().Get("focus"))

	shell := s.buildShellData(ctx, r, "map", selectedNS, query)
	stage, err := s.buildMapView(ctx, selectedNS, showSystem, simpleMode, query)
	if err != nil {
		s.logger.Error("build bubble map failed", "err", err)
		shell.ErrorMessage = fmt.Sprintf("Failed to read cluster topology: %v", err)
	}
	stage.FocusedKey = focusKey
	stage.CanUseK8sMode = user.CanUseK8sMode()
	stage.CanWriteNotes = user.CanWriteNotes()
	stage.Now = time.Now().UTC()

	renderTempl(w, r, http.StatusOK, templates.MapPage(templates.MapPageData{
		Shell: shell,
		Stage: stage,
	}))
}

func (s *Server) handleMapFragment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := currentUser(r)
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	showSystem := r.URL.Query().Get("sys") == "1"
	simpleMode := readSimpleMode(r, w)
	if !user.CanUseK8sMode() {
		simpleMode = true
		showSystem = false
		if domain.IsSystemNamespace(selectedNS) {
			selectedNS = ""
		}
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	focusKey := strings.TrimSpace(r.URL.Query().Get("focus"))

	stage, err := s.buildMapView(ctx, selectedNS, showSystem, simpleMode, query)
	if err != nil {
		s.logger.Error("build bubble map fragment failed", "err", err)
		http.Error(w, fmt.Sprintf("Failed to read cluster topology: %v", err), http.StatusBadGateway)
		return
	}
	stage.FocusedKey = focusKey
	stage.CanUseK8sMode = user.CanUseK8sMode()
	stage.CanWriteNotes = user.CanWriteNotes()
	stage.Now = time.Now().UTC()

	renderLiveFragment(w, r, templates.MapStage(stage), func() {
		if r.Header.Get("HX-Request") != "true" {
			return
		}
		q := url.Values{}
		if selectedNS != "" {
			q.Set("ns", selectedNS)
		}
		if focusKey != "" {
			q.Set("focus", focusKey)
		}
		if showSystem {
			q.Set("sys", "1")
		}
		if !simpleMode {
			q.Set("mode", "k8s")
		}
		if query != "" {
			q.Set("q", query)
		}
		pushURL := "/map"
		if enc := q.Encode(); enc != "" {
			pushURL += "?" + enc
		}
		w.Header().Set("HX-Replace-Url", pushURL)

		modeStr := "simple"
		if !simpleMode {
			modeStr = "k8s"
		}
		sysStr := ""
		if showSystem {
			sysStr = "1"
		}
		triggerPayload, _ := json.Marshal(map[string]any{
			"mapStateChanged": map[string]string{
				"ns":   selectedNS,
				"sys":  sysStr,
				"mode": modeStr,
			},
		})
		w.Header().Set("HX-Trigger", string(triggerPayload))
	})
}

func (s *Server) handleResourcesPage(w http.ResponseWriter, r *http.Request) {
	spec, ok := domain.LookupKind(r.PathValue("kind"))
	if !ok {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	if !spec.Namespaced {
		selectedNS = ""
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	shell := s.buildShellData(ctx, r, string(spec.Kind), selectedNS, query)
	items, err := s.fetchResourcesWithStats(ctx, spec.Kind, selectedNS, query)
	if err != nil {
		s.logger.Error("list resources failed", "kind", spec.Kind, "err", err)
		shell.ErrorMessage = fmt.Sprintf("Failed to read %s from Kubernetes API: %v", spec.Plural, err)
	}

	data := templates.ResourcePageData{
		Shell:    shell,
		KindSpec: spec,
		Items:    items,
		Now:      time.Now().UTC(),
	}
	renderTempl(w, r, http.StatusOK, templates.ResourcesPage(data))
}

func (s *Server) handleResourcesTableFragment(w http.ResponseWriter, r *http.Request) {
	spec, ok := domain.LookupKind(r.PathValue("kind"))
	if !ok {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	if !spec.Namespaced {
		selectedNS = ""
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	items, err := s.fetchResourcesWithStats(ctx, spec.Kind, selectedNS, query)
	if err != nil {
		s.logger.Error("list resources fragment failed", "kind", spec.Kind, "err", err)
		http.Error(w, fmt.Sprintf("Failed to read %s: %v", spec.Plural, err), http.StatusBadGateway)
		return
	}

	// Keep browser URL synced with namespace / search filters when triggered interactively.
	if r.Header.Get("HX-Request") == "true" {
		q := url.Values{}
		if selectedNS != "" {
			q.Set("ns", selectedNS)
		}
		if query != "" {
			q.Set("q", query)
		}
		pushURL := "/resources/" + string(spec.Kind)
		if enc := q.Encode(); enc != "" {
			pushURL += "?" + enc
		}
		w.Header().Set("HX-Replace-Url", pushURL)
	}

	data := templates.ResourcePageData{
		Shell: templates.ShellData{
			SelectedNS:  selectedNS,
			SearchQuery: query,
		},
		KindSpec: spec,
		Items:    items,
		Now:      time.Now().UTC(),
	}
	renderTempl(w, r, http.StatusOK, templates.ResourceTable(data))
}

func (s *Server) handleNotesFeedPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	selectedKind := strings.TrimSpace(r.URL.Query().Get("kind"))
	selectedSev := strings.TrimSpace(r.URL.Query().Get("severity"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	filter := buildNoteFilter(selectedKind, selectedNS, selectedSev, query)
	notes, err := s.notes.ListAll(ctx, filter)
	shell := s.buildShellData(ctx, r, "notes", selectedNS, query)
	if err != nil {
		s.logger.Error("list all notes failed", "err", err)
		shell.ErrorMessage = fmt.Sprintf("Failed to load team notes: %v", err)
	}

	data := templates.NotesFeedData{
		Shell:            shell,
		Notes:            notes,
		SelectedKind:     selectedKind,
		SelectedSeverity: selectedSev,
	}
	renderTempl(w, r, http.StatusOK, templates.NotesFeedPage(data))
}

func (s *Server) handleNotesFeedFragment(w http.ResponseWriter, r *http.Request) {
	filter := buildNoteFilter(
		r.URL.Query().Get("kind"),
		r.URL.Query().Get("ns"),
		r.URL.Query().Get("severity"),
		r.URL.Query().Get("q"),
	)
	notes, err := s.notes.ListAll(r.Context(), filter)
	if err != nil {
		http.Error(w, "Failed to load notes", http.StatusInternalServerError)
		return
	}
	renderTempl(w, r, http.StatusOK, templates.NotesFeedList(notes))
}

func (s *Server) handleDrawerClose(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleResourceDrawer(w http.ResponseWriter, r *http.Request) {
	ref, spec, err := parseResourceRefPath(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	detail, err := s.inspector.GetResource(ctx, ref)
	if err != nil {
		if errors.Is(err, k8s.ErrResourceNotFound) {
			// Even if the pod/resource was deleted, still allow viewing historical notes!
			detail = domain.ResourceDetail{
				Summary: domain.ResourceSummary{
					Ref:        ref,
					Status:     "Not Found in Cluster",
					StatusTone: "muted",
				},
			}
		} else {
			s.logger.Error("get resource failed", "ref", ref.Key(), "err", err)
			http.Error(w, fmt.Sprintf("Failed to inspect resource: %v", err), http.StatusBadGateway)
			return
		}
	}

	var (
		notes     []domain.Note
		inherited []domain.Note
	)

	if ref.Kind == domain.KindDeployment {
		// Deployment drawer shows unified direct Deployment notes + pod-originated notes linked to it.
		notes, err = s.notes.ListWorkloadNotes(ctx, ref)
	} else {
		notes, err = s.notes.ListByResource(ctx, ref)
	}
	if err != nil {
		s.logger.Error("list resource notes failed", "ref", ref.Key(), "err", err)
		http.Error(w, "Failed to load resource notes", http.StatusInternalServerError)
		return
	}

	if detail.Summary.OwnerRef != nil {
		// On a Pod, show all notes belonging to the parent Deployment AND previous/sibling pods
		// (excluding notes already shown in this exact pod's direct notes section above).
		if workloadNotes, wErr := s.notes.ListWorkloadNotes(ctx, *detail.Summary.OwnerRef); wErr == nil {
			for _, wn := range workloadNotes {
				if wn.ResourceKind == ref.Kind && wn.Namespace == ref.Namespace && wn.ResourceName == ref.Name {
					continue
				}
				inherited = append(inherited, wn)
			}
		}
	}

	// Resolve friendly profile (for Pods owned by a Deployment, prefer the Deployment's profile so it survives restarts!).
	profileTarget := ref
	if detail.Summary.OwnerRef != nil {
		profileTarget = *detail.Summary.OwnerRef
	}
	profile, _ := s.notes.GetProfile(ctx, profileTarget)
	if profile.DisplayName == "" && profileTarget != ref {
		if directProf, pErr := s.notes.GetProfile(ctx, ref); pErr == nil {
			profile = directProf
		}
	}
	detail.Summary.DisplayName = profile.DisplayName
	detail.Summary.Description = profile.Description

	user, _ := currentUser(r)
	simpleMode := readSimpleMode(r, nil)
	if !user.CanUseK8sMode() {
		simpleMode = true
	}

	data := templates.DrawerData{
		Detail:         detail,
		KindSpec:       spec,
		ProfileTarget:  profileTarget,
		Notes:          notes,
		InheritedNotes: inherited,
		DefaultAuthor:  user.Name(),
		CanWriteNotes:  user.CanWriteNotes(),
		SimpleMode:     simpleMode,
		Now:            time.Now().UTC(),
	}
	renderTempl(w, r, http.StatusOK, templates.ResourceDrawer(data))
}

func (s *Server) handleCreateNoteUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form data", http.StatusBadRequest)
		return
	}
	ref, err := (domain.ResourceRef{
		Kind:      domain.ResourceKind(r.FormValue("kind")),
		Namespace: r.FormValue("namespace"),
		Name:      r.FormValue("name"),
	}).Normalize()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var formOwnerRef *domain.ResourceRef
	if oKind := strings.TrimSpace(r.FormValue("owner_kind")); oKind != "" {
		if oName := strings.TrimSpace(r.FormValue("owner_name")); oName != "" {
			if normOwner, oErr := (domain.ResourceRef{
				Kind:      domain.ResourceKind(oKind),
				Namespace: ref.Namespace,
				Name:      oName,
			}).Normalize(); oErr == nil {
				formOwnerRef = &normOwner
			}
		}
	}

	var linkedOwner *domain.ResourceRef
	if formOwnerRef != nil && (r.FormValue("link_owner") == "true" || r.FormValue("link_owner") == "on") {
		linkedOwner = formOwnerRef
	}

	author := user.Name()
	if author == "" {
		author = "teammate"
	}

	_, createErr := s.notes.Create(r.Context(), domain.CreateNoteInput{
		Ref:            ref,
		OwnerRef:       linkedOwner,
		Author:         author,
		Severity:       domain.ParseSeverity(r.FormValue("severity")),
		Status:         domain.ParseNoteStatus(r.FormValue("status")),
		SupportMessage: r.FormValue("support_message"),
		Pinned:         r.FormValue("pinned") == "true" || r.FormValue("pinned") == "on",
		Tags:           domain.ParseTags(r.FormValue("tags")),
		Body:           r.FormValue("body"),
	})

	notes := s.listNotesForView(r.Context(), ref)
	formErr := ""
	if createErr != nil {
		formErr = createErr.Error()
	} else {
		w.Header().Set("HX-Trigger", "notesChanged")
		s.notifyNotesChanged()
	}
	renderTempl(w, r, http.StatusOK, templates.NotesSection(ref, formOwnerRef, notes, author, user.CanWriteNotes(), formErr))
}

func (s *Server) handleEditNoteFormUI(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	note, err := s.notes.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to load note", http.StatusInternalServerError)
		return
	}
	renderTempl(w, r, http.StatusOK, templates.NoteEditForm(note, viewRefFromQuery(r, note.Ref())))
}

func (s *Server) handleNoteCardUI(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	note, err := s.notes.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to load note", http.StatusInternalServerError)
		return
	}
	user, _ := currentUser(r)
	renderTempl(w, r, http.StatusOK, templates.NoteCard(note, viewRefFromQuery(r, note.Ref()), user.CanWriteNotes()))
}

func (s *Server) handleUpdateNoteUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form data", http.StatusBadRequest)
		return
	}
	pinned := r.FormValue("pinned") == "true" || r.FormValue("pinned") == "on"
	updated, err := s.notes.Update(r.Context(), id, domain.UpdateNoteInput{
		Severity:       domain.ParseSeverity(r.FormValue("severity")),
		Status:         domain.ParseNoteStatus(r.FormValue("status")),
		SupportMessage: r.FormValue("support_message"),
		Pinned:         &pinned,
		Tags:           domain.ParseTags(r.FormValue("tags")),
		Body:           r.FormValue("body"),
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("HX-Trigger", "notesChanged")
	s.notifyNotesChanged()
	renderTempl(w, r, http.StatusOK, templates.NoteCard(updated, viewRefFromQuery(r, updated.Ref()), user.CanWriteNotes()))
}

func (s *Server) handleSetNoteStatusUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	nextStatus := domain.ParseNoteStatus(r.URL.Query().Get("status"))
	if r.FormValue("status") != "" {
		nextStatus = domain.ParseNoteStatus(r.FormValue("status"))
	}
	note, err := s.notes.SetStatus(r.Context(), id, nextStatus)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to update note status", http.StatusInternalServerError)
		return
	}
	viewRef := viewRefFromQuery(r, note.Ref())
	notes := s.listNotesForView(r.Context(), viewRef)
	ownerRef := s.resolveOwnerForForm(r.Context(), viewRef)
	w.Header().Set("HX-Trigger", "notesChanged")
	s.notifyNotesChanged()
	renderTempl(w, r, http.StatusOK, templates.NotesSection(viewRef, ownerRef, notes, user.Name(), user.CanWriteNotes(), ""))
}

func (s *Server) handleUpsertProfileUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form data", http.StatusBadRequest)
		return
	}
	ref, err := (domain.ResourceRef{
		Kind:      domain.ResourceKind(r.FormValue("kind")),
		Namespace: r.FormValue("namespace"),
		Name:      r.FormValue("name"),
	}).Normalize()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	saved, err := s.notes.UpsertProfile(r.Context(), domain.ResourceProfile{
		ResourceKind: ref.Kind,
		Namespace:    ref.Namespace,
		ResourceName: ref.Name,
		DisplayName:  r.FormValue("display_name"),
		Description:  r.FormValue("description"),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("HX-Trigger", "notesChanged")
	s.notifyNotesChanged()
	renderTempl(w, r, http.StatusOK, templates.ProfileEditorCard(ref, saved.DisplayName, saved.Description, user.CanWriteNotes(), true))
}

func (s *Server) handleTogglePinUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	note, err := s.notes.TogglePin(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to toggle pin", http.StatusInternalServerError)
		return
	}
	viewRef := viewRefFromQuery(r, note.Ref())
	notes := s.listNotesForView(r.Context(), viewRef)
	ownerRef := s.resolveOwnerForForm(r.Context(), viewRef)
	w.Header().Set("HX-Trigger", "notesChanged")
	s.notifyNotesChanged()
	renderTempl(w, r, http.StatusOK, templates.NotesSection(viewRef, ownerRef, notes, user.Name(), user.CanWriteNotes(), ""))
}

func (s *Server) handleDeleteNoteUI(w http.ResponseWriter, r *http.Request) {
	user, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid note id", http.StatusBadRequest)
		return
	}
	existing, err := s.notes.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to load note", http.StatusInternalServerError)
		return
	}
	if err := s.notes.Delete(r.Context(), id); err != nil {
		http.Error(w, "failed to delete note", http.StatusInternalServerError)
		return
	}
	viewRef := viewRefFromQuery(r, existing.Ref())
	notes := s.listNotesForView(r.Context(), viewRef)
	ownerRef := s.resolveOwnerForForm(r.Context(), viewRef)
	w.Header().Set("HX-Trigger", "notesChanged")
	s.notifyNotesChanged()
	renderTempl(w, r, http.StatusOK, templates.NotesSection(viewRef, ownerRef, notes, user.Name(), user.CanWriteNotes(), ""))
}

func (s *Server) handleSetAuthorCookie(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	author := strings.TrimSpace(r.FormValue("author"))
	if author != "" {
		setAuthorCookie(w, author)
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- JSON API v1 (for future FreeLens extension / CLI integrations) ---

func (s *Server) handleAPIHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"readOnly": true,
		"cluster":  s.inspector.ClusterInfo(r.Context()),
	})
}

func (s *Server) handleAPIKinds(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"kinds": domain.SupportedKinds(),
	})
}

func (s *Server) handleAPIListResources(w http.ResponseWriter, r *http.Request) {
	spec, ok := domain.LookupKind(r.PathValue("kind"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unsupported resource kind"})
		return
	}
	ns := strings.TrimSpace(r.URL.Query().Get("ns"))
	if !spec.Namespaced {
		ns = ""
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	items, err := s.fetchResourcesWithStats(r.Context(), spec.Kind, ns, q)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"kind":      spec.Kind,
		"namespace": ns,
		"items":     items,
	})
}

func (s *Server) handleAPIGetResource(w http.ResponseWriter, r *http.Request) {
	ref, _, err := parseResourceRefPath(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx := r.Context()
	detail, err := s.inspector.GetResource(ctx, ref)
	if err != nil {
		if errors.Is(err, k8s.ErrResourceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "resource not found"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	var notes []domain.Note
	if ref.Kind == domain.KindDeployment {
		notes, err = s.notes.ListWorkloadNotes(ctx, ref)
	} else {
		notes, err = s.notes.ListByResource(ctx, ref)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var inherited []domain.Note
	if detail.Summary.OwnerRef != nil {
		if workloadNotes, wErr := s.notes.ListWorkloadNotes(ctx, *detail.Summary.OwnerRef); wErr == nil {
			for _, wn := range workloadNotes {
				if wn.ResourceKind == ref.Kind && wn.Namespace == ref.Namespace && wn.ResourceName == ref.Name {
					continue
				}
				inherited = append(inherited, wn)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":       detail,
		"notes":          notes,
		"inheritedNotes": inherited,
	})
}

func (s *Server) handleAPIListNotes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kindStr := strings.TrimSpace(r.URL.Query().Get("kind"))
	ns := strings.TrimSpace(r.URL.Query().Get("ns"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))

	if kindStr != "" && name != "" {
		ref, err := (domain.ResourceRef{
			Kind:      domain.ResourceKind(kindStr),
			Namespace: ns,
			Name:      name,
		}).Normalize()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var notes []domain.Note
		if ref.Kind == domain.KindDeployment {
			notes, err = s.notes.ListWorkloadNotes(ctx, ref)
		} else {
			notes, err = s.notes.ListByResource(ctx, ref)
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
		return
	}

	filter := buildNoteFilter(kindStr, ns, r.URL.Query().Get("severity"), r.URL.Query().Get("q"))
	notes, err := s.notes.ListAll(ctx, filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}

type apiCreateNotePayload struct {
	ResourceKind   string   `json:"resourceKind"`
	Namespace      string   `json:"namespace"`
	ResourceName   string   `json:"resourceName"`
	OwnerKind      string   `json:"ownerKind,omitempty"`
	OwnerName      string   `json:"ownerName,omitempty"`
	Author         string   `json:"author"`
	Severity       string   `json:"severity"`
	Status         string   `json:"status,omitempty"`
	SupportMessage string   `json:"supportMessage,omitempty"`
	Pinned         bool     `json:"pinned"`
	Tags           []string `json:"tags"`
	Body           string   `json:"body"`
}

func (s *Server) handleAPICreateNote(w http.ResponseWriter, r *http.Request) {
	var p apiCreateNotePayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}
	var ownerRef *domain.ResourceRef
	if strings.TrimSpace(p.OwnerKind) != "" && strings.TrimSpace(p.OwnerName) != "" {
		ownerRef = &domain.ResourceRef{
			Kind:      domain.ResourceKind(p.OwnerKind),
			Namespace: p.Namespace,
			Name:      p.OwnerName,
		}
	}
	user, _ := currentUser(r)
	author := strings.TrimSpace(p.Author)
	if author == "" {
		author = user.Name()
	}
	note, err := s.notes.Create(r.Context(), domain.CreateNoteInput{
		Ref: domain.ResourceRef{
			Kind:      domain.ResourceKind(p.ResourceKind),
			Namespace: p.Namespace,
			Name:      p.ResourceName,
		},
		OwnerRef:       ownerRef,
		Author:         author,
		Severity:       domain.ParseSeverity(p.Severity),
		Status:         domain.ParseNoteStatus(p.Status),
		SupportMessage: p.SupportMessage,
		Pinned:         p.Pinned,
		Tags:           p.Tags,
		Body:           p.Body,
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrInvalidInput) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	s.notifyNotesChanged()
	writeJSON(w, http.StatusCreated, note)
}

type apiUpdateNotePayload struct {
	Severity string   `json:"severity"`
	Pinned   *bool    `json:"pinned"`
	Tags     []string `json:"tags"`
	Body     string   `json:"body"`
}

func (s *Server) handleAPIUpdateNote(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid note id"})
		return
	}
	var p apiUpdateNotePayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}
	note, err := s.notes.Update(r.Context(), id, domain.UpdateNoteInput{
		Severity: domain.ParseSeverity(p.Severity),
		Pinned:   p.Pinned,
		Tags:     p.Tags,
		Body:     p.Body,
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, store.ErrInvalidInput) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	s.notifyNotesChanged()
	writeJSON(w, http.StatusOK, note)
}

func (s *Server) handleAPIDeleteNote(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid note id"})
		return
	}
	if err := s.notes.Delete(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "note not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.notifyNotesChanged()
	w.WriteHeader(http.StatusNoContent)
}

// --- Helpers ---

func (s *Server) buildShellData(ctx context.Context, r *http.Request, activeNav, selectedNS, query string) templates.ShellData {
	user, _ := currentUser(r)
	namespaces, _ := s.inspector.ListNamespaces(ctx)
	counts, _ := s.inspector.ResourceCounts(ctx, selectedNS)
	if counts == nil {
		counts = map[domain.ResourceKind]int{}
	}
	totalNotes, _ := s.notes.CountAll(ctx)

	return templates.ShellData{
		ActiveNav:      activeNav,
		Cluster:        s.inspector.ClusterInfo(ctx),
		CurrentUser:    user,
		Namespaces:     namespaces,
		SelectedNS:     selectedNS,
		SearchQuery:    query,
		Author:         user.Name(),
		ResourceCounts: counts,
		TotalNotes:     totalNotes,
	}
}

func (s *Server) fetchResourcesWithStats(ctx context.Context, kind domain.ResourceKind, namespace, query string) ([]domain.ResourceSummary, error) {
	items, err := s.inspector.ListResources(ctx, kind, namespace)
	if err != nil {
		return nil, err
	}
	stats, err := s.notes.StatsByKind(ctx, kind, namespace)
	if err != nil {
		s.logger.Warn("stats lookup failed", "kind", kind, "err", err)
		stats = map[string]domain.NoteStats{}
	}

	// For Pods, also fetch Deployment workload note stats so recreated pods immediately show carried-over notes.
	var deployStats map[string]domain.NoteStats
	if kind == domain.KindPod {
		if ds, dsErr := s.notes.StatsByKind(ctx, domain.KindDeployment, namespace); dsErr == nil {
			deployStats = ds
		}
	}
	profiles, _ := s.notes.ListProfiles(ctx)

	q := strings.ToLower(strings.TrimSpace(query))
	filtered := make([]domain.ResourceSummary, 0, len(items))
	for _, it := range items {
		if st, ok := stats[it.Ref.Key()]; ok {
			it.NoteCount = st.Total
			it.PinnedNoteCount = st.Pinned
			it.ActiveIssueCount = st.ActiveIssues
			it.HighestSeverity = st.HighestSeverity
			it.ActiveAlertSeverity = st.ActiveAlertSeverity
		}
		if it.OwnerRef != nil && deployStats != nil {
			if dst, ok := deployStats[it.OwnerRef.Key()]; ok {
				it.WorkloadNoteCount = dst.Total
				it.WorkloadHighestSeverity = dst.HighestSeverity
				it.WorkloadAlertSeverity = dst.ActiveAlertSeverity
			}
		}
		if profiles != nil {
			if prof, ok := profiles[it.Ref.Key()]; ok {
				it.DisplayName = prof.DisplayName
				it.Description = prof.Description
			} else if it.OwnerRef != nil {
				if prof, ok := profiles[it.OwnerRef.Key()]; ok {
					it.DisplayName = prof.DisplayName
					it.Description = prof.Description
				}
			}
		}
		if q != "" && !matchesQuery(it, q) {
			continue
		}
		filtered = append(filtered, it)
	}
	return filtered, nil
}

func (s *Server) listNotesForView(ctx context.Context, viewRef domain.ResourceRef) []domain.Note {
	if viewRef.Kind == domain.KindDeployment {
		notes, _ := s.notes.ListWorkloadNotes(ctx, viewRef)
		return notes
	}
	notes, _ := s.notes.ListByResource(ctx, viewRef)
	return notes
}

func (s *Server) resolveOwnerForForm(ctx context.Context, viewRef domain.ResourceRef) *domain.ResourceRef {
	if viewRef.Kind != domain.KindPod {
		return nil
	}
	detail, err := s.inspector.GetResource(ctx, viewRef)
	if err != nil {
		return nil
	}
	return detail.Summary.OwnerRef
}

func viewRefFromQuery(r *http.Request, fallback domain.ResourceRef) domain.ResourceRef {
	vk := strings.TrimSpace(r.URL.Query().Get("view_kind"))
	vn := strings.TrimSpace(r.URL.Query().Get("view_name"))
	if vk == "" || vn == "" {
		return fallback
	}
	norm, err := (domain.ResourceRef{
		Kind:      domain.ResourceKind(vk),
		Namespace: strings.TrimSpace(r.URL.Query().Get("view_ns")),
		Name:      vn,
	}).Normalize()
	if err != nil {
		return fallback
	}
	return norm
}

func matchesQuery(it domain.ResourceSummary, q string) bool {
	if strings.Contains(strings.ToLower(it.Ref.Name), q) ||
		strings.Contains(strings.ToLower(it.Ref.Namespace), q) ||
		strings.Contains(strings.ToLower(it.DisplayName), q) ||
		strings.Contains(strings.ToLower(it.Description), q) ||
		strings.Contains(strings.ToLower(it.Status), q) ||
		strings.Contains(strings.ToLower(domain.PlainStatus(it.Status, it.StatusTone)), q) ||
		strings.Contains(strings.ToLower(it.NodeName), q) {
		return true
	}
	if it.OwnerRef != nil && strings.Contains(strings.ToLower(it.OwnerRef.Name), q) {
		return true
	}
	for _, img := range it.Images {
		if strings.Contains(strings.ToLower(img), q) {
			return true
		}
	}
	return false
}

func parseResourceRefPath(r *http.Request) (domain.ResourceRef, domain.KindSpec, error) {
	spec, ok := domain.LookupKind(r.PathValue("kind"))
	if !ok {
		return domain.ResourceRef{}, domain.KindSpec{}, fmt.Errorf("unsupported resource kind")
	}
	ns := r.PathValue("namespace")
	if ns == "_cluster" {
		ns = ""
	}
	name := r.PathValue("name")
	ref, err := (domain.ResourceRef{
		Kind:      spec.Kind,
		Namespace: ns,
		Name:      name,
	}).Normalize()
	if err != nil {
		return domain.ResourceRef{}, domain.KindSpec{}, err
	}
	return ref, spec, nil
}

func buildNoteFilter(kindRaw, ns, sevRaw, query string) domain.NoteFilter {
	f := domain.NoteFilter{
		Namespace: strings.TrimSpace(ns),
		Query:     strings.TrimSpace(query),
	}
	if spec, ok := domain.LookupKind(kindRaw); ok {
		f.Kind = spec.Kind
	}
	if strings.TrimSpace(sevRaw) != "" {
		f.Severity = domain.ParseSeverity(sevRaw)
	}
	return f
}

func parseID(raw string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
}

func readAuthorCookie(r *http.Request) string {
	c, err := r.Cookie(authorCookieName)
	if err != nil {
		return ""
	}
	val, err := url.QueryUnescape(c.Value)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

func setAuthorCookie(w http.ResponseWriter, author string) {
	http.SetCookie(w, &http.Cookie{
		Name:     authorCookieName,
		Value:    url.QueryEscape(author),
		Path:     "/",
		MaxAge:   60 * 60 * 24 * 365,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// readSimpleMode returns true (beginner / IT Support friendly mode) by default,
// honoring ?mode=k8s|simple and persisting the preference in a cookie.
func readSimpleMode(r *http.Request, w http.ResponseWriter) bool {
	if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode"))); q == "k8s" || q == "simple" {
		if w != nil {
			http.SetCookie(w, &http.Cookie{
				Name:     viewModeCookieName,
				Value:    q,
				Path:     "/",
				MaxAge:   60 * 60 * 24 * 365,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
			})
		}
		return q == "simple"
	}
	if c, err := r.Cookie(viewModeCookieName); err == nil {
		return strings.ToLower(strings.TrimSpace(c.Value)) != "k8s"
	}
	return true
}

func renderTempl(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = c.Render(r.Context(), w)
}

// renderLiveFragment renders a fragment to a buffer and computes a content ETag.
// For background live refreshes (X-Live-Refresh: 1) whose HTML hasn't changed,
// it returns 204 No Content so HTMX skips swapping the DOM altogether.
func renderLiveFragment(w http.ResponseWriter, r *http.Request, c templ.Component, setHeaders func()) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		http.Error(w, "failed to render fragment", http.StatusInternalServerError)
		return
	}

	h := fnv.New64a()
	_, _ = h.Write(buf.Bytes())
	etag := fmt.Sprintf(`W/"%x"`, h.Sum64())
	w.Header().Set("ETag", etag)

	if r.Header.Get("X-Live-Refresh") == "1" && r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if setHeaders != nil {
		setHeaders()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
