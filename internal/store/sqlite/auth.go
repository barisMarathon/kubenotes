package sqlite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/store"
)

const minPasswordLength = 8

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)

const userSelectCols = `id, username, display_name, role, password_hash, active, created_at, updated_at`

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

func (s *Store) ListUsers(ctx context.Context) ([]domain.User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		ORDER BY
			CASE role WHEN 'admin' THEN 0 WHEN 'engineer' THEN 1 ELSE 2 END ASC,
			active DESC,
			username ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) GetUser(ctx context.Context, id int64) (domain.User, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+userSelectCols+` FROM users WHERE id = ?`, id)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (domain.User, error) {
	norm := strings.ToLower(strings.TrimSpace(username))
	row := s.db.QueryRowContext(ctx, `SELECT `+userSelectCols+` FROM users WHERE username = ?`, norm)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	return u, err
}

func (s *Store) CreateUser(ctx context.Context, in domain.CreateUserInput) (domain.User, error) {
	username := strings.ToLower(strings.TrimSpace(in.Username))
	if !usernamePattern.MatchString(username) {
		return domain.User{}, fmt.Errorf("%w: username must be 2-32 chars (lowercase letters, digits, ., _, -)", store.ErrInvalidInput)
	}
	role, ok := domain.ParseRole(string(in.Role))
	if !ok {
		return domain.User{}, fmt.Errorf("%w: invalid role %q", store.ErrInvalidInput, in.Role)
	}
	if len(in.Password) < minPasswordLength {
		return domain.User{}, fmt.Errorf("%w: password must be at least %d characters", store.ErrInvalidInput, minPasswordLength)
	}

	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = username
	}
	if len(displayName) > 64 {
		displayName = displayName[:64]
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		return domain.User{}, fmt.Errorf("hash password: %w", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, display_name, role, password_hash, active, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, ?)
	`, username, displayName, string(role), string(hash), nowStr, nowStr)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return domain.User{}, fmt.Errorf("%w: username %q is already taken", store.ErrConflict, username)
		}
		return domain.User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, id)
}

func (s *Store) Authenticate(ctx context.Context, username, password string) (domain.User, error) {
	u, err := s.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.User{}, store.ErrInvalidCredentials
		}
		return domain.User{}, err
	}
	if !u.Active {
		return domain.User{}, store.ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return domain.User{}, store.ErrInvalidCredentials
	}
	return u, nil
}

func (s *Store) UpdateUserRole(ctx context.Context, id int64, role domain.Role) (domain.User, error) {
	normRole, ok := domain.ParseRole(string(role))
	if !ok {
		return domain.User{}, fmt.Errorf("%w: invalid role %q", store.ErrInvalidInput, role)
	}
	existing, err := s.GetUser(ctx, id)
	if err != nil {
		return domain.User{}, err
	}
	if existing.Role == domain.RoleAdmin && existing.Active && normRole != domain.RoleAdmin {
		if err := s.ensureAnotherActiveAdmin(ctx, id); err != nil {
			return domain.User{}, err
		}
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET role = ?, updated_at = ? WHERE id = ?`, string(normRole), nowStr, id); err != nil {
		return domain.User{}, err
	}
	return s.GetUser(ctx, id)
}

func (s *Store) SetUserActive(ctx context.Context, id int64, active bool) (domain.User, error) {
	existing, err := s.GetUser(ctx, id)
	if err != nil {
		return domain.User{}, err
	}
	if !active && existing.Role == domain.RoleAdmin && existing.Active {
		if err := s.ensureAnotherActiveAdmin(ctx, id); err != nil {
			return domain.User{}, err
		}
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET active = ?, updated_at = ? WHERE id = ?`, boolToInt(active), nowStr, id); err != nil {
		return domain.User{}, err
	}
	if !active {
		_ = s.DeleteUserSessions(ctx, id)
	}
	return s.GetUser(ctx, id)
}

func (s *Store) ResetPassword(ctx context.Context, id int64, newPassword string) error {
	if len(newPassword) < minPasswordLength {
		return fmt.Errorf("%w: password must be at least %d characters", store.ErrInvalidInput, minPasswordLength)
	}
	if _, err := s.GetUser(ctx, id); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, string(hash), nowStr, id); err != nil {
		return err
	}
	return s.DeleteUserSessions(ctx, id)
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	existing, err := s.GetUser(ctx, id)
	if err != nil {
		return err
	}
	if existing.Role == domain.RoleAdmin && existing.Active {
		if err := s.ensureAnotherActiveAdmin(ctx, id); err != nil {
			return err
		}
	}
	_ = s.DeleteUserSessions(ctx, id)
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) ensureAnotherActiveAdmin(ctx context.Context, excludeID int64) error {
	var others int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM users WHERE role = 'admin' AND active = 1 AND id != ?
	`, excludeID).Scan(&others)
	if err != nil {
		return err
	}
	if others == 0 {
		return store.ErrLastAdmin
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, userID int64, ttlSeconds int64) (domain.Session, error) {
	if ttlSeconds <= 0 {
		ttlSeconds = 60 * 60 * 24 * 7 // 7 days default
	}
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return domain.Session{}, fmt.Errorf("generate session token: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes)
	tokenHash := hashSessionToken(rawToken)

	now := time.Now().UTC()
	exp := now.Add(time.Duration(ttlSeconds) * time.Second)

	// Opportunistically clean up expired sessions.
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, now.Format(time.RFC3339Nano))

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		VALUES (?, ?, ?, ?)
	`, tokenHash, userID, exp.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return domain.Session{}, err
	}
	return domain.Session{
		Token:     rawToken,
		UserID:    userID,
		ExpiresAt: exp,
		CreatedAt: now,
	}, nil
}

func (s *Store) GetUserBySession(ctx context.Context, rawToken string) (domain.User, error) {
	if strings.TrimSpace(rawToken) == "" {
		return domain.User{}, store.ErrNotFound
	}
	tokenHash := hashSessionToken(rawToken)
	var expiresStr string
	var u domain.User
	var roleStr, createdStr, updatedStr string
	var activeInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.display_name, u.role, u.password_hash, u.active, u.created_at, u.updated_at, s.expires_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?
	`, tokenHash).Scan(
		&u.ID, &u.Username, &u.DisplayName, &roleStr, &u.PasswordHash, &activeInt, &createdStr, &updatedStr, &expiresStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	if err != nil {
		return domain.User{}, err
	}

	exp, _ := time.Parse(time.RFC3339Nano, expiresStr)
	if exp.IsZero() || time.Now().UTC().After(exp) {
		_ = s.DeleteSession(ctx, rawToken)
		return domain.User{}, store.ErrNotFound
	}

	u.Role = domain.Role(roleStr)
	u.Active = activeInt != 0
	if !u.Active {
		_ = s.DeleteSession(ctx, rawToken)
		return domain.User{}, store.ErrNotFound
	}
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	u.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return u, nil
}

func (s *Store) DeleteSession(ctx context.Context, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashSessionToken(rawToken))
	return err
}

func (s *Store) DeleteUserSessions(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

func hashSessionToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func scanUser(sc rowScanner) (domain.User, error) {
	var u domain.User
	var roleStr, createdStr, updatedStr string
	var activeInt int
	if err := sc.Scan(
		&u.ID,
		&u.Username,
		&u.DisplayName,
		&roleStr,
		&u.PasswordHash,
		&activeInt,
		&createdStr,
		&updatedStr,
	); err != nil {
		return domain.User{}, err
	}
	u.Role = domain.Role(roleStr)
	u.Active = activeInt != 0
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	u.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return u, nil
}
