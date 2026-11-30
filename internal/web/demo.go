package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/k8s"
	"github.com/barisMarathon/kubenotes/internal/web/templates"
)

// isDemoHiddenNamespace hides sensitive infrastructure/control-plane namespaces from the public demo
// while allowing safe portfolio showcase namespaces such as argocd (strictly sanitized).
func isDemoHiddenNamespace(ns string) bool {
	switch strings.ToLower(strings.TrimSpace(ns)) {
	case "kube-system", "kube-public", "kube-node-lease", "local-path-storage",
		"tailscale", "cert-manager", "ingress-nginx", "traefik",
		"metallb-system", "monitoring", "prometheus", "loki", "velero",
		"longhorn-system", "vault", "external-secrets", "flux-system":
		return true
	default:
		return false
	}
}

// demoShowcaseSubtitle returns a brief, non-confidential architectural blurb for highlighted namespaces.
func demoShowcaseSubtitle(ns string) string {
	switch strings.ToLower(strings.TrimSpace(ns)) {
	case "argocd":
		return "GitOps continuous delivery — syncs cluster state automatically from Git"
	case "kubenotes":
		return "Running this live read-only Kubernetes notebook app"
	default:
		return ""
	}
}

// sanitizeDemoStatus maps Kubernetes pod/namespace status to safe public K8s phase terms
// without leaking container crash details, image pull paths, or internal failure strings.
func sanitizeDemoStatus(rawStatus, tone string) string {
	switch rawStatus {
	case "Active", "Terminating", "Running", "Pending", "Succeeded", "Failed":
		return rawStatus
	default:
		if tone == "error" {
			return "Failed"
		}
		if tone == "warn" {
			return "Pending"
		}
		return "Running"
	}
}

// handleLandingRoot routes visitors at "/":
//   - Authenticated users go straight to /map.
//   - Fresh installs with 0 users go to one-time /setup.
//   - Public / unauthenticated newcomers see the welcoming live read-only Demo View.
func (s *Server) handleLandingRoot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if _, uErr := s.users.GetUserBySession(ctx, c.Value); uErr == nil {
			http.Redirect(w, r, "/map", http.StatusFound)
			return
		}
	}

	if count, err := s.users.CountUsers(ctx); err == nil && count == 0 {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}

	s.renderDemoPage(w, r)
}

func (s *Server) handleDemoPage(w http.ResponseWriter, r *http.Request) {
	s.renderDemoPage(w, r)
}

func (s *Server) renderDemoPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	signedIn := false
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if _, uErr := s.users.GetUserBySession(ctx, c.Value); uErr == nil {
			signedIn = true
		}
	}

	stage, err := s.buildDemoStage(ctx, selectedNS, query)
	errMsg := ""
	if err != nil {
		s.logger.Error("build public demo stage failed", "err", err)
		errMsg = "Cluster preview is temporarily unavailable."
	}

	renderTempl(w, r, http.StatusOK, templates.DemoPage(templates.DemoPageData{
		Stage:        stage,
		SignedIn:     signedIn,
		ErrorMessage: errMsg,
	}))
}

func (s *Server) handleDemoFragment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	selectedNS := strings.TrimSpace(r.URL.Query().Get("ns"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	stage, err := s.buildDemoStage(ctx, selectedNS, query)
	if err != nil {
		s.logger.Error("build public demo fragment failed", "err", err)
		http.Error(w, "Cluster preview is temporarily unavailable.", http.StatusBadGateway)
		return
	}

	renderPollableFragment(w, r, templates.DemoStage(stage), func() {
		if r.Header.Get("HX-Request") != "true" {
			return
		}
		q := url.Values{}
		if stage.SelectedNS != "" {
			q.Set("ns", stage.SelectedNS)
		}
		if query != "" {
			q.Set("q", query)
		}
		pushURL := "/demo"
		if enc := q.Encode(); enc != "" {
			pushURL += "?" + enc
		}
		w.Header().Set("HX-Replace-Url", pushURL)

		triggerPayload, _ := json.Marshal(map[string]any{
			"demoStateChanged": map[string]string{
				"ns": stage.SelectedNS,
			},
		})
		w.Header().Set("HX-Trigger", string(triggerPayload))
	})
}

func (s *Server) handleDemoDrawerClose(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// handleDemoPreviewDrawer returns a strictly sanitized read-only preview of a public Pod or Namespace.
// It NEVER reads notes, profiles, pod IPs, node names, images, labels, annotations, or cluster version.
func (s *Server) handleDemoPreviewDrawer(w http.ResponseWriter, r *http.Request) {
	ref, spec, err := parseResourceRefPath(r)
	if err != nil || (ref.Kind != domain.KindNamespace && ref.Kind != domain.KindPod) {
		http.NotFound(w, r)
		return
	}

	nsName := ref.Namespace
	if ref.Kind == domain.KindNamespace {
		nsName = ref.Name
	}
	if isDemoHiddenNamespace(nsName) {
		http.NotFound(w, r)
		return
	}

	detail, err := s.inspector.GetResource(r.Context(), ref)
	if err != nil {
		if errors.Is(err, k8s.ErrResourceNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Resource preview unavailable.", http.StatusBadGateway)
		return
	}

	now := time.Now().UTC()
	preview := templates.DemoPreviewData{
		KindSingular: spec.Singular,
		Name:         detail.Summary.Ref.Name,
		Namespace:    detail.Summary.Ref.Namespace,
		Status:       sanitizeDemoStatus(detail.Summary.Status, detail.Summary.StatusTone),
		StatusTone:   detail.Summary.StatusTone,
		Ready:        detail.Summary.Ready,
		Age:          domain.FormatAge(detail.Summary.CreatedAt, now),
		PodCount:     len(detail.ChildPods),
		ShowcaseNote: demoShowcaseSubtitle(nsName),
	}
	if detail.Summary.OwnerRef != nil {
		preview.AppName = detail.Summary.OwnerRef.Name
	}

	renderTempl(w, r, http.StatusOK, templates.DemoPreviewDrawer(preview))
}

// buildDemoStage builds a strictly sanitized Namespace -> Pod bubble map directly from K8s read-only state.
// Deliberately does NOT query notes, profiles, users, or confidential metadata.
func (s *Server) buildDemoStage(ctx context.Context, selectedNS, query string) (templates.DemoStageData, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	now := time.Now().UTC()

	// Block drilling into hidden infrastructure namespaces even via crafted query params.
	if selectedNS != "" && isDemoHiddenNamespace(selectedNS) {
		selectedNS = ""
	}

	nsList, err := s.inspector.ListResources(ctx, domain.KindNamespace, "")
	if err != nil {
		return templates.DemoStageData{}, err
	}
	podList, err := s.inspector.ListResources(ctx, domain.KindPod, selectedNS)
	if err != nil {
		return templates.DemoStageData{}, err
	}

	podsByNS := make(map[string][]domain.ResourceSummary)
	for _, p := range podList {
		if isDemoHiddenNamespace(p.Ref.Namespace) {
			continue
		}
		podsByNS[p.Ref.Namespace] = append(podsByNS[p.Ref.Namespace], p)
	}

	stage := templates.DemoStageData{
		SelectedNS:  selectedNS,
		SearchQuery: strings.TrimSpace(query),
	}

	for _, ns := range nsList {
		if isDemoHiddenNamespace(ns.Ref.Name) {
			continue
		}
		stage.DropdownNamespaces = append(stage.DropdownNamespaces, ns.Ref.Name)

		if selectedNS != "" && ns.Ref.Name != selectedNS {
			continue
		}

		nsMatch := q == "" || strings.Contains(strings.ToLower(ns.Ref.Name), q)
		node := templates.DemoNamespaceNode{
			Name:         ns.Ref.Name,
			Palette:      paletteForNamespace(ns.Ref.Name),
			Status:       sanitizeDemoStatus(ns.Status, ns.StatusTone),
			StatusTone:   ns.StatusTone,
			Age:          domain.FormatAge(ns.CreatedAt, now),
			ShowcaseNote: demoShowcaseSubtitle(ns.Ref.Name),
		}

		for _, p := range podsByNS[ns.Ref.Name] {
			appName := ""
			if p.OwnerRef != nil {
				appName = p.OwnerRef.Name
			}
			if q != "" && !nsMatch &&
				!strings.Contains(strings.ToLower(p.Ref.Name), q) &&
				!strings.Contains(strings.ToLower(appName), q) {
				continue
			}
			node.Pods = append(node.Pods, templates.DemoPodNode{
				Name:       p.Ref.Name,
				Namespace:  p.Ref.Namespace,
				AppName:    appName,
				Status:     sanitizeDemoStatus(p.Status, p.StatusTone),
				StatusTone: p.StatusTone,
				Ready:      p.Ready,
				Age:        domain.FormatAge(p.CreatedAt, now),
			})
		}

		node.PodCount = len(node.Pods)
		if q != "" && selectedNS == "" && !nsMatch && node.PodCount == 0 {
			continue
		}

		sort.Slice(node.Pods, func(i, j int) bool {
			return node.Pods[i].Name < node.Pods[j].Name
		})

		node.SizePx = orbSizePx(158, 9, node.PodCount, 224)
		stage.TotalPods += node.PodCount
		stage.Namespaces = append(stage.Namespaces, node)
	}

	sort.Slice(stage.Namespaces, func(i, j int) bool {
		if stage.Namespaces[i].PodCount != stage.Namespaces[j].PodCount {
			return stage.Namespaces[i].PodCount > stage.Namespaces[j].PodCount
		}
		return stage.Namespaces[i].Name < stage.Namespaces[j].Name
	})

	if selectedNS != "" && len(stage.Namespaces) == 1 {
		nsCopy := stage.Namespaces[0]
		stage.FocusedNS = &nsCopy
	}

	return stage, nil
}
