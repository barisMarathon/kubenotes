package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/store"
)

func TestSQLiteUsersSessionsAndLastAdminGuard(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	ctx := context.Background()

	// Create initial admin, engineer, and IT support users.
	admin, err := s.CreateUser(ctx, domain.CreateUserInput{
		Username:    "baris",
		DisplayName: "Baris",
		Role:        domain.RoleAdmin,
		Password:    "super-secret-123",
	})
	if err != nil {
		t.Fatalf("CreateUser admin failed: %v", err)
	}

	eng, err := s.CreateUser(ctx, domain.CreateUserInput{
		Username:    "ece",
		DisplayName: "Ece (Platform)",
		Role:        domain.RoleEngineer,
		Password:    "engineer-pass-123",
	})
	if err != nil {
		t.Fatalf("CreateUser engineer failed: %v", err)
	}

	sup, err := s.CreateUser(ctx, domain.CreateUserInput{
		Username:    "helpdesk",
		DisplayName: "IT Support Desk",
		Role:        domain.RoleSupport,
		Password:    "support-pass-123",
	})
	if err != nil {
		t.Fatalf("CreateUser support failed: %v", err)
	}

	// Duplicate username fails with ErrConflict.
	if _, err := s.CreateUser(ctx, domain.CreateUserInput{
		Username: "BARIS",
		Role:     domain.RoleSupport,
		Password: "another-password",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict for duplicate username, got %v", err)
	}

	// Authentication succeeds with valid credentials and fails with wrong password.
	authed, err := s.Authenticate(ctx, "ece", "engineer-pass-123")
	if err != nil || authed.ID != eng.ID {
		t.Fatalf("Authenticate valid user failed: %+v err=%v", authed, err)
	}
	if _, err := s.Authenticate(ctx, "ece", "wrong-password"); !errors.Is(err, store.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	// Last active admin cannot be demoted, disabled, or deleted.
	if _, err := s.UpdateUserRole(ctx, admin.ID, domain.RoleEngineer); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on demote, got %v", err)
	}
	if _, err := s.SetUserActive(ctx, admin.ID, false); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on disable, got %v", err)
	}
	if err := s.DeleteUser(ctx, admin.ID); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin on delete, got %v", err)
	}

	// Session creation & revocation on disable.
	sess, err := s.CreateSession(ctx, sup.ID, 3600)
	if err != nil || sess.Token == "" {
		t.Fatalf("CreateSession failed: %+v err=%v", sess, err)
	}
	resolvedUser, err := s.GetUserBySession(ctx, sess.Token)
	if err != nil || resolvedUser.ID != sup.ID {
		t.Fatalf("GetUserBySession failed: %+v err=%v", resolvedUser, err)
	}

	// Disabling user immediately revokes their session and blocks login.
	if _, err := s.SetUserActive(ctx, sup.ID, false); err != nil {
		t.Fatalf("SetUserActive false failed: %v", err)
	}
	if _, err := s.GetUserBySession(ctx, sess.Token); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected session revoked after disable, got %v", err)
	}
	if _, err := s.Authenticate(ctx, "helpdesk", "support-pass-123"); !errors.Is(err, store.ErrInvalidCredentials) {
		t.Fatalf("expected disabled user auth rejected, got %v", err)
	}

	// Resetting password invalidates old sessions and allows login with new password.
	engSess, err := s.CreateSession(ctx, eng.ID, 3600)
	if err != nil {
		t.Fatalf("CreateSession eng failed: %v", err)
	}
	if err := s.ResetPassword(ctx, eng.ID, "new-engineer-pass"); err != nil {
		t.Fatalf("ResetPassword failed: %v", err)
	}
	if _, err := s.GetUserBySession(ctx, engSess.Token); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected old session invalidated after password reset, got %v", err)
	}
	if _, err := s.Authenticate(ctx, "ece", "new-engineer-pass"); err != nil {
		t.Fatalf("Authenticate with new password failed: %v", err)
	}
}
