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
	// Pin a few common Kubernetes namespaces to instantly recognizable harmonious hues.
	switch ns {
	case "default":
		return "orb-cyan"
	case "kube-system":
		return "orb-indigo"
	case "kubenotes":
		return "orb-teal"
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

// buildMapView constructs the hierarchical Agar.io bubble map directly from the existing
// read-only Kubernetes Inspector and NoteStore (zero backend changes required).
func (s *Server) buildMapView(
	ctx context.Context,
	selectedNS string,
	expandedDeploy string,
	expandAll bool,
	query string,
) (templates.MapStageData, error) {
	q := strings.ToLower(strings.TrimSpace(query))

	// Fetch namespaces (always full list so dropdown + cluster view are complete).
	nsList, err := s.fetchResourcesWithStats(ctx, domain.KindNamespace, "", "")
	if err != nil {
		return templates.MapStageData{}, err
	}
	depList, err := s.fetchResourcesWithStats(ctx, domain.KindDeployment, selectedNS, "")
	if err != nil {
		return templates.MapStageData{}, err
	}
	podList, err := s.fetchResourcesWithStats(ctx, domain.KindPod, selectedNS, "")
	if err != nil {
		return templates.MapStageData{}, err
	}

	// Group deployments by namespace.
	depsByNS := make(map[string][]domain.ResourceSummary)
	for _, d := range depList {
		depsByNS[d.Ref.Namespace] = append(depsByNS[d.Ref.Namespace], d)
	}

	// Group pods by owning Deployment key or standalone by namespace.
	podsByDeployKey := make(map[string][]domain.ResourceSummary)
	standaloneByNS := make(map[string][]domain.ResourceSummary)
	for _, p := range podList {
		if p.OwnerRef != nil && p.OwnerRef.Kind == domain.KindDeployment {
			podsByDeployKey[p.OwnerRef.Key()] = append(podsByDeployKey[p.OwnerRef.Key()], p)
		} else {
			standaloneByNS[p.Ref.Namespace] = append(standaloneByNS[p.Ref.Namespace], p)
		}
	}

	stage := templates.MapStageData{
		SelectedNS:     selectedNS,
		ExpandedDeploy: expandedDeploy,
		ExpandAll:      expandAll,
		SearchQuery:    strings.TrimSpace(query),
	}

	for _, ns := range nsList {
		if selectedNS != "" && ns.Ref.Name != selectedNS {
			continue
		}

		palette := paletteForNamespace(ns.Ref.Name)
		node := templates.NamespaceNode{
			Resource:                ns,
			Palette:                 palette,
			TotalNotes:              ns.NoteCount,
			HighestSubtreeSeverity:  ns.HighestSeverity,
		}

		for _, dep := range depsByNS[ns.Ref.Name] {
			depPods := podsByDeployKey[dep.Ref.Key()]
			// Filter pods/deployments if search query is active.
			if q != "" {
				depMatch := matchesQuery(dep, q) || strings.Contains(strings.ToLower(ns.Ref.Name), q)
				if !depMatch {
					var matchedPods []domain.ResourceSummary
					for _, p := range depPods {
						if matchesQuery(p, q) {
							matchedPods = append(matchedPods, p)
						}
					}
					if len(matchedPods) == 0 {
						continue
					}
					depPods = matchedPods
				}
			}

			depNode := templates.DeploymentNode{
				Resource: dep,
				Pods:     depPods,
				Palette:  palette,
				SizePx:   orbSizePx(148, 12, len(depPods), 196),
				Expanded: expandAll || (expandedDeploy != "" && expandedDeploy == dep.Ref.Name) || (q != "" && len(depPods) > 0),
			}
			node.Deployments = append(node.Deployments, depNode)
			node.TotalPods += len(depPods)

			// Count notes on the deployment (which already includes pod-linked workload notes)
			// plus any unlinked direct pod notes.
			node.TotalNotes += dep.NoteCount
			if domain.SeverityRank(dep.HighestSeverity) > domain.SeverityRank(node.HighestSubtreeSeverity) {
				node.HighestSubtreeSeverity = dep.HighestSeverity
			}
			for _, p := range depPods {
				if domain.SeverityRank(p.HighestSeverity) > domain.SeverityRank(node.HighestSubtreeSeverity) {
					node.HighestSubtreeSeverity = p.HighestSeverity
				}
			}
		}

		for _, sp := range standaloneByNS[ns.Ref.Name] {
			if q != "" && !matchesQuery(sp, q) && !strings.Contains(strings.ToLower(ns.Ref.Name), q) {
				continue
			}
			node.StandalonePods = append(node.StandalonePods, sp)
			node.TotalPods++
			node.TotalNotes += sp.NoteCount
			if domain.SeverityRank(sp.HighestSeverity) > domain.SeverityRank(node.HighestSubtreeSeverity) {
				node.HighestSubtreeSeverity = sp.HighestSeverity
			}
		}

		// In Cluster view with search query, drop namespaces that don't match anything.
		if q != "" && selectedNS == "" {
			nsDirectMatch := strings.Contains(strings.ToLower(ns.Ref.Name), q)
			if !nsDirectMatch && len(node.Deployments) == 0 && len(node.StandalonePods) == 0 {
				continue
			}
		}

		node.SizePx = orbSizePx(156, 8, len(node.Deployments)*2+node.TotalPods, 224)
		stage.Namespaces = append(stage.Namespaces, node)
	}

	// Sort cluster view namespaces so richer/noted namespaces stand out cleanly, then alphabetically.
	sort.Slice(stage.Namespaces, func(i, j int) bool {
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

	return stage, nil
}
