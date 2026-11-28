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
