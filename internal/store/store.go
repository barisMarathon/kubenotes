package store

import (
	"context"
	"errors"

	"github.com/barisMarathon/kubenotes/internal/domain"
)

var (
	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrInvalidInput is returned when input fails validation.
	ErrInvalidInput = errors.New("invalid input")
	// ErrConflict is returned when a unique constraint (such as username) is violated.
	ErrConflict = errors.New("already exists")
	// ErrInvalidCredentials is returned when login credentials are incorrect or the account is disabled.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrLastAdmin is returned when an operation would remove or disable the last active admin account.
	ErrLastAdmin = errors.New("cannot remove or disable the last active admin")
)

// UserStore defines the persistence contract for KubeNotes users and login sessions.
type UserStore interface {
	CountUsers(ctx context.Context) (int, error)
	ListUsers(ctx context.Context) ([]domain.User, error)
	GetUser(ctx context.Context, id int64) (domain.User, error)
	GetUserByUsername(ctx context.Context, username string) (domain.User, error)
	CreateUser(ctx context.Context, in domain.CreateUserInput) (domain.User, error)
	Authenticate(ctx context.Context, username, password string) (domain.User, error)
	UpdateUserRole(ctx context.Context, id int64, role domain.Role) (domain.User, error)
	SetUserActive(ctx context.Context, id int64, active bool) (domain.User, error)
	ResetPassword(ctx context.Context, id int64, newPassword string) error
	DeleteUser(ctx context.Context, id int64) error
	CreateSession(ctx context.Context, userID int64, ttlSeconds int64) (domain.Session, error)
	GetUserBySession(ctx context.Context, rawToken string) (domain.User, error)
	DeleteSession(ctx context.Context, rawToken string) error
	DeleteUserSessions(ctx context.Context, userID int64) error
}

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
