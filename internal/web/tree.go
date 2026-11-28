package web

import (
	"context"
	"hash/fnv"
	"sort"
	"strings"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/web/templates"
)

var orbPalettes = []string{
	"orb-cyan",
	"orb-violet",
	"orb-emerald",
	"orb-amber",
	"orb-rose",
	"orb-indigo",
	"orb-teal",
	"orb-magenta",
}

func paletteForNamespace(ns string) string {
	switch ns {
	case "default":
		return "orb-cyan"
	case "kube-system":
		return "orb-indigo"
	case "kubenotes":
		return "orb-teal"
	case "argocd":
		return "orb-amber"
	case "payments":
		return "orb-emerald"
	case "platform":
		return "orb-violet"
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(ns))
	return orbPalettes[int(h.Sum32())%len(orbPalettes)]
}

func orbSizePx(base, step, count, maxPx int) int {
	sz := base + count*step
	if sz > maxPx {
		return maxPx
	}
	if sz < base {
		return base
	}
	return sz
}

// buildMapView constructs the beginner-friendly Agar.io Bubble Map (Namespaces -> Pods directly)
// along with the Active Issues triage strip for IT Support.
// Deployments remain tracked under the hood so pod notes and friendly names survive pod restarts.
func (s *Server) buildMapView(
	ctx context.Context,
	selectedNS string,
	showSystem bool,
	simpleMode bool,
	query string,
) (templates.MapStageData, error) {
	q := strings.ToLower(strings.TrimSpace(query))

	// If the user explicitly navigated to a system namespace, keep it visible.
	if selectedNS != "" && domain.IsSystemNamespace(selectedNS) {
		showSystem = true
	}

	nsList, err := s.fetchResourcesWithStats(ctx, domain.KindNamespace, "", "")
	if err != nil {
		return templates.MapStageData{}, err
	}
	podList, err := s.fetchResourcesWithStats(ctx, domain.KindPod, selectedNS, "")
	if err != nil {
		return templates.MapStageData{}, err
	}
	activeNotes, _ := s.notes.ListActiveIssues(ctx, selectedNS)
	profiles, _ := s.notes.ListProfiles(ctx)

	// Group pods by namespace.
	podsByNS := make(map[string][]domain.ResourceSummary)
	for _, p := range podList {
		podsByNS[p.Ref.Namespace] = append(podsByNS[p.Ref.Namespace], p)
	}

	stage := templates.MapStageData{
		SelectedNS:  selectedNS,
		ShowSystem:  showSystem,
		SimpleMode:  simpleMode,
		SearchQuery: strings.TrimSpace(query),
	}

	// Track visible namespaces for filtering Active Issues consistently.
	visibleNS := make(map[string]bool)

	for _, ns := range nsList {
		isSys := domain.IsSystemNamespace(ns.Ref.Name)
		if isSys {
			stage.HiddenSystemCount++
			if !showSystem {
				continue
			}
		}
		stage.DropdownNamespaces = append(stage.DropdownNamespaces, ns.Ref.Name)

		if selectedNS != "" && ns.Ref.Name != selectedNS {
			continue
		}
		visibleNS[ns.Ref.Name] = true

		palette := paletteForNamespace(ns.Ref.Name)
		node := templates.NamespaceNode{
			Resource:            ns,
			Palette:             palette,
			TotalNotes:          ns.NoteCount,
			ActiveAlertSeverity: ns.ActiveAlertSeverity,
		}

		// Track deployment note counts already counted per namespace to avoid double-counting shared workload notes.
		seenDeployNotes := make(map[string]bool)
		nsDirectMatch := q == "" ||
			strings.Contains(strings.ToLower(ns.Ref.Name), q) ||
			strings.Contains(strings.ToLower(ns.DisplayName), q) ||
			strings.Contains(strings.ToLower(ns.Description), q)

		for _, p := range podsByNS[ns.Ref.Name] {
			if q != "" && !nsDirectMatch && !matchesQuery(p, q) {
				continue
			}
			node.Pods = append(node.Pods, p)
			node.TotalPods++
			if p.StatusTone == "error" || p.StatusTone == "warn" {
				node.UnhealthyPods++
				if p.StatusTone == "error" {
					node.ActiveAlertSeverity = domain.SeverityIncident
				} else if domain.SeverityRank(domain.SeverityWarning) > domain.SeverityRank(node.ActiveAlertSeverity) {
					node.ActiveAlertSeverity = domain.SeverityWarning
				}
			}

			if p.OwnerRef != nil {
				dKey := p.OwnerRef.Key()
				if !seenDeployNotes[dKey] {
					seenDeployNotes[dKey] = true
					node.TotalNotes += p.WorkloadNoteCount
					if domain.SeverityRank(p.WorkloadAlertSeverity) > domain.SeverityRank(node.ActiveAlertSeverity) {
						node.ActiveAlertSeverity = p.WorkloadAlertSeverity
					}
				}
			} else {
				node.TotalNotes += p.NoteCount
			}

			if domain.SeverityRank(p.ActiveAlertSeverity) > domain.SeverityRank(node.ActiveAlertSeverity) {
				node.ActiveAlertSeverity = p.ActiveAlertSeverity
			}
		}

		if q != "" && selectedNS == "" && !nsDirectMatch && len(node.Pods) == 0 {
			continue
		}

		// Sort pods inside a namespace: unhealthy/alerting pods first, then friendly name.
		sort.Slice(node.Pods, func(i, j int) bool {
			ai := podUrgencyRank(node.Pods[i])
			aj := podUrgencyRank(node.Pods[j])
			if ai != aj {
				return ai > aj
			}
			return node.Pods[i].Ref.Name < node.Pods[j].Ref.Name
		})

		node.SizePx = orbSizePx(158, 9, node.TotalPods, 224)
		stage.Namespaces = append(stage.Namespaces, node)
	}

	// Sort namespaces on Cluster Map: active issues first, then noted namespaces, then pod count, then name.
	sort.Slice(stage.Namespaces, func(i, j int) bool {
		si := domain.SeverityRank(stage.Namespaces[i].ActiveAlertSeverity)
		sj := domain.SeverityRank(stage.Namespaces[j].ActiveAlertSeverity)
		if si != sj {
			return si > sj
		}
		if stage.Namespaces[i].TotalNotes != stage.Namespaces[j].TotalNotes {
			return stage.Namespaces[i].TotalNotes > stage.Namespaces[j].TotalNotes
		}
		if stage.Namespaces[i].TotalPods != stage.Namespaces[j].TotalPods {
			return stage.Namespaces[i].TotalPods > stage.Namespaces[j].TotalPods
		}
		return stage.Namespaces[i].Resource.Ref.Name < stage.Namespaces[j].Resource.Ref.Name
	})

	if selectedNS != "" && len(stage.Namespaces) == 1 {
		nsCopy := stage.Namespaces[0]
		stage.FocusedNS = &nsCopy
	}

	// Build Active Issues strip (combines unresolved Incident/Warning notes + live unhealthy pods).
	stage.ActiveIssues = buildActiveIssues(activeNotes, podList, profiles, visibleNS, showSystem, simpleMode)

	return stage, nil
}

func podUrgencyRank(p domain.ResourceSummary) int {
	rank := 0
	if p.StatusTone == "error" {
		rank += 40
	} else if p.StatusTone == "warn" {
		rank += 20
	}
	rank += domain.SeverityRank(p.ActiveAlertSeverity) * 5
	rank += domain.SeverityRank(p.WorkloadAlertSeverity) * 4
	return rank
}

func buildActiveIssues(
	activeNotes []domain.Note,
	pods []domain.ResourceSummary,
	profiles map[string]domain.ResourceProfile,
	visibleNS map[string]bool,
	showSystem bool,
	simpleMode bool,
) []templates.ActiveIssue {
	var issues []templates.ActiveIssue
	seenKey := make(map[string]bool)

	// 1. Open / Investigating Incident & Warning notes first (they carry human context & IT Support messages).
	for _, n := range activeNotes {
		ns := n.Namespace
		if n.ResourceKind == domain.KindNamespace {
			ns = n.ResourceName
		}
		if !showSystem && domain.IsSystemNamespace(ns) {
			continue
		}
		if len(visibleNS) > 0 && !visibleNS[ns] {
			continue
		}

		// Target drawer ref: if note is on a deleted pod with an owner deployment, open the deployment or active pod.
		targetRef := n.Ref()
		title := n.ResourceName
		if n.ResourceKind == domain.KindPod && n.OwnerName != "" {
			title = n.OwnerName
		}
		if prof, ok := profiles[targetRef.Key()]; ok && prof.DisplayName != "" {
			title = prof.DisplayName
		} else if n.OwnerRef() != nil {
			if prof, ok := profiles[n.OwnerRef().Key()]; ok && prof.DisplayName != "" {
				title = prof.DisplayName
			}
		}

		// For Simple Mode, if a note is attached to a Deployment and a live pod exists, we can still open the Deployment drawer cleanly.
		summary := strings.TrimSpace(n.SupportMessage)
		if summary == "" {
			summary = strings.TrimSpace(n.Body)
		}
		if len(summary) > 110 {
			summary = summary[:107] + "…"
		}

		badge := strings.ToUpper(string(n.Severity))
		if n.Status == domain.StatusInvestigating {
			badge = "INVESTIGATING"
		}

		key := fmtIssueKey(targetRef, n.OwnerRef())
		seenKey[key] = true

		issues = append(issues, templates.ActiveIssue{
			Ref:       targetRef,
			Namespace: ns,
			Title:     title,
			Badge:     badge,
			Tone:      issueToneFromSeverity(n.Severity),
			Message:   summary,
			Author:    n.Author,
			FromNote:  true,
		})
	}

	// 2. Live unhealthy pods in the cluster that don't yet have an open incident/warning note.
	for _, p := range pods {
		if p.StatusTone != "error" && p.StatusTone != "warn" {
			continue
		}
		if !showSystem && domain.IsSystemNamespace(p.Ref.Namespace) {
			continue
		}
		if len(visibleNS) > 0 && !visibleNS[p.Ref.Namespace] {
			continue
		}
		key := fmtIssueKey(p.Ref, p.OwnerRef)
		if seenKey[key] {
			continue
		}
		seenKey[key] = true

		title := p.DisplayName
		if title == "" {
			if p.OwnerRef != nil {
				title = p.OwnerRef.Name
			} else {
				title = p.Ref.Name
			}
		}
		statusLabel := p.Status
		if simpleMode {
			statusLabel = domain.PlainStatus(p.Status, p.StatusTone)
		}
		msg := "Live cluster health alert — no engineer note added yet."
		if p.Restarts > 0 {
			msg = "Restarting repeatedly — click to inspect or add a status note."
		}

		issues = append(issues, templates.ActiveIssue{
			Ref:       p.Ref,
			Namespace: p.Ref.Namespace,
			Title:     title,
			Badge:     strings.ToUpper(statusLabel),
			Tone:      p.StatusTone,
			Message:   msg,
		})
	}

	return issues
}

func fmtIssueKey(ref domain.ResourceRef, owner *domain.ResourceRef) string {
	if owner != nil {
		return owner.Key()
	}
	return ref.Key()
}

func issueToneFromSeverity(sev domain.Severity) string {
	if sev == domain.SeverityIncident {
		return "error"
	}
	return "warn"
}
