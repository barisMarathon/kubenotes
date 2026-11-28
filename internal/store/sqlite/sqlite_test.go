package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/store"
)

func TestSQLiteNoteStoreCRUDAndStats(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	deployRef := domain.ResourceRef{
		Kind:      domain.KindDeployment,
		Namespace: "payments",
		Name:      "checkout-api",
	}

	n1, err := s.Create(ctx, domain.CreateNoteInput{
		Ref:      deployRef,
		Author:   "alice",
		Severity: domain.SeverityRunbook,
		Tags:     []string{"oncall", "rollout"},
		Body:     "Drain queue before scaling down below 2 replicas.",
	})
	if err != nil {
		t.Fatalf("Create n1 failed: %v", err)
	}

	n2, err := s.Create(ctx, domain.CreateNoteInput{
		Ref:      deployRef,
		Author:   "bob",
		Severity: domain.SeverityIncident,
		Pinned:   true,
		Tags:     []string{"oom"},
		Body:     "Memory spike observed during nightly batch sync.",
	})
	if err != nil {
		t.Fatalf("Create n2 failed: %v", err)
	}

	// Pinned note should come first.
	notes, err := s.ListByResource(ctx, deployRef)
	if err != nil {
		t.Fatalf("ListByResource failed: %v", err)
	}
	if len(notes) != 2 {
		t.Fatalf("expected 2 notes, got %d", len(notes))
	}
	if notes[0].ID != n2.ID || !notes[0].Pinned {
		t.Fatalf("expected pinned note %d first, got %+v", n2.ID, notes[0])
	}

	// Verify stats aggregation.
	stats, err := s.StatsByKind(ctx, domain.KindDeployment, "payments")
	if err != nil {
		t.Fatalf("StatsByKind failed: %v", err)
	}
	st := stats[deployRef.Key()]
	if st.Total != 2 || st.Pinned != 1 || st.HighestSeverity != domain.SeverityIncident {
		t.Fatalf("unexpected stats: %+v", st)
	}

	// Update note.
	updated, err := s.Update(ctx, n1.ID, domain.UpdateNoteInput{
		Severity: domain.SeverityWarning,
		Tags:     []string{"scaling"},
		Body:     "Updated runbook instructions.",
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.Severity != domain.SeverityWarning || updated.Body != "Updated runbook instructions." {
		t.Fatalf("unexpected updated note: %+v", updated)
	}

	// Toggle pin on n1.
	toggled, err := s.TogglePin(ctx, n1.ID)
	if err != nil {
		t.Fatalf("TogglePin failed: %v", err)
	}
	if !toggled.Pinned {
		t.Fatalf("expected n1 to be pinned after toggle")
	}

	// Global search.
	found, err := s.ListAll(ctx, domain.NoteFilter{Query: "memory spike"})
	if err != nil {
		t.Fatalf("ListAll failed: %v", err)
	}
	if len(found) != 1 || found[0].ID != n2.ID {
		t.Fatalf("expected 1 match for query, got %+v", found)
	}

	// Delete note and verify ErrNotFound.
	if err := s.Delete(ctx, n1.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := s.Get(ctx, n1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestSQLiteOwnerLinkedPodNotes(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	deployRef := domain.ResourceRef{
		Kind:      domain.KindDeployment,
		Namespace: "payments",
		Name:      "checkout-api",
	}
	oldPodRef := domain.ResourceRef{
		Kind:      domain.KindPod,
		Namespace: "payments",
		Name:      "checkout-api-7df9c6-old11",
	}

	// Create a direct Deployment note.
	_, err = s.Create(ctx, domain.CreateNoteInput{
		Ref:      deployRef,
		Author:   "alice",
		Severity: domain.SeverityRunbook,
		Body:     "Standard rollout runbook.",
	})
	if err != nil {
		t.Fatalf("Create direct deploy note: %v", err)
	}

	// Create a Pod note linked to its parent Deployment so it survives pod deletion.
	podNote, err := s.Create(ctx, domain.CreateNoteInput{
		Ref:      oldPodRef,
		OwnerRef: &deployRef,
		Author:   "baris",
		Severity: domain.SeverityIncident,
		Pinned:   true,
		Tags:     []string{"oom"},
		Body:     "OOMKilled during 02:00 UTC sync job.",
	})
	if err != nil {
		t.Fatalf("Create pod note: %v", err)
	}
	if podNote.OwnerKind != domain.KindDeployment || podNote.OwnerName != "checkout-api" {
		t.Fatalf("expected owner lineage on pod note, got %+v", podNote)
	}

	// StatsByKind for Deployments must aggregate BOTH direct and pod-linked notes!
	depStats, err := s.StatsByKind(ctx, domain.KindDeployment, "payments")
	if err != nil {
		t.Fatalf("StatsByKind deployments: %v", err)
	}
	st := depStats[deployRef.Key()]
	if st.Total != 2 || st.Pinned != 1 || st.HighestSeverity != domain.SeverityIncident {
		t.Fatalf("expected deployment stats to include pod-linked incident note, got %+v", st)
	}

	// ListByOwner returns only child-pod linked notes.
	byOwner, err := s.ListByOwner(ctx, deployRef)
	if err != nil || len(byOwner) != 1 || byOwner[0].ResourceName != oldPodRef.Name {
		t.Fatalf("ListByOwner unexpected result: len=%d err=%v notes=%+v", len(byOwner), err, byOwner)
	}

	// ListWorkloadNotes returns BOTH direct deployment notes and pod-linked notes (pinned first).
	workloadNotes, err := s.ListWorkloadNotes(ctx, deployRef)
	if err != nil || len(workloadNotes) != 2 || workloadNotes[0].ID != podNote.ID {
		t.Fatalf("ListWorkloadNotes unexpected result: len=%d err=%v notes=%+v", len(workloadNotes), err, workloadNotes)
	}

	// Resolving the incident clears ActiveAlertSeverity and removes it from ListActiveIssues.
	activeBefore, err := s.ListActiveIssues(ctx, "payments")
	if err != nil || len(activeBefore) != 1 {
		t.Fatalf("expected 1 active issue before resolve, got len=%d err=%v", len(activeBefore), err)
	}
	resolved, err := s.SetStatus(ctx, podNote.ID, domain.StatusResolved)
	if err != nil || resolved.Status != domain.StatusResolved {
		t.Fatalf("SetStatus resolved failed: %+v err=%v", resolved, err)
	}
	activeAfter, err := s.ListActiveIssues(ctx, "payments")
	if err != nil || len(activeAfter) != 0 {
		t.Fatalf("expected 0 active issues after resolve, got len=%d err=%v", len(activeAfter), err)
	}
	statsAfter, err := s.StatsByKind(ctx, domain.KindDeployment, "payments")
	if err != nil || statsAfter[deployRef.Key()].ActiveAlertSeverity != "" {
		t.Fatalf("expected ActiveAlertSeverity cleared after resolve, got %+v", statsAfter[deployRef.Key()])
	}

	// Friendly resource profiles (plain-English aliases for IT Support).
	prof, err := s.UpsertProfile(ctx, domain.ResourceProfile{
		ResourceKind: domain.KindDeployment,
		Namespace:    "payments",
		ResourceName: "checkout-api",
		DisplayName:  "Card Payment Service",
		Description:  "Processes online customer checkouts",
	})
	if err != nil || prof.DisplayName != "Card Payment Service" {
		t.Fatalf("UpsertProfile failed: %+v err=%v", prof, err)
	}
	allProfiles, err := s.ListProfiles(ctx)
	if err != nil || allProfiles[deployRef.Key()].Description != "Processes online customer checkouts" {
		t.Fatalf("ListProfiles unexpected: %+v err=%v", allProfiles, err)
	}
}
