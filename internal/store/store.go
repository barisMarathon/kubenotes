package store

import (
	"context"
	"errors"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

var (
	// ErrNotFound is returned when a requested note does not exist.
	ErrNotFound = errors.New("note not found")
	// ErrInvalidInput is returned when note input fails validation.
	ErrInvalidInput = errors.New("invalid note input")
)

// NoteStore defines the persistence contract for team-shared Kubernetes resource notes.
// The initial prototype uses SQLite on a PVC; future iterations can plug in PostgreSQL
// or another shared database without changing HTTP or UI layers.
type NoteStore interface {
	ListByResource(ctx context.Context, ref domain.ResourceRef) ([]domain.Note, error)
	ListByOwner(ctx context.Context, owner domain.ResourceRef) ([]domain.Note, error)
	ListWorkloadNotes(ctx context.Context, owner domain.ResourceRef) ([]domain.Note, error)
	Get(ctx context.Context, id int64) (domain.Note, error)
	Create(ctx context.Context, in domain.CreateNoteInput) (domain.Note, error)
	Update(ctx context.Context, id int64, in domain.UpdateNoteInput) (domain.Note, error)
	SetStatus(ctx context.Context, id int64, status domain.NoteStatus) (domain.Note, error)
	TogglePin(ctx context.Context, id int64) (domain.Note, error)
	Delete(ctx context.Context, id int64) error
	StatsByKind(ctx context.Context, kind domain.ResourceKind, namespace string) (map[string]domain.NoteStats, error)
	ListAll(ctx context.Context, filter domain.NoteFilter) ([]domain.Note, error)
	ListActiveIssues(ctx context.Context, namespace string) ([]domain.Note, error)
	CountAll(ctx context.Context) (int, error)
	GetProfile(ctx context.Context, ref domain.ResourceRef) (domain.ResourceProfile, error)
	UpsertProfile(ctx context.Context, p domain.ResourceProfile) (domain.ResourceProfile, error)
	ListProfiles(ctx context.Context) (map[string]domain.ResourceProfile, error)
	Close() error
}
