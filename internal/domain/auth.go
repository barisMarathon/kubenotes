package domain

import (
	"strings"
	"time"
)

// Role defines a user's access level inside KubeNotes.
// Note: KubeNotes itself is always strictly read-only against Kubernetes regardless of user role.
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleEngineer Role = "engineer"
	RoleSupport  Role = "support"
)

// AllRoles returns all supported user roles in privilege order.
func AllRoles() []Role {
	return []Role{RoleAdmin, RoleEngineer, RoleSupport}
}

// ParseRole normalizes a role string and reports whether it is valid.
func ParseRole(raw string) (Role, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(RoleAdmin):
		return RoleAdmin, true
	case string(RoleEngineer):
		return RoleEngineer, true
	case string(RoleSupport), "it", "it-support", "it_support":
		return RoleSupport, true
	default:
		return "", false
	}
}

// RoleLabel returns a human-friendly display name for a role.
func RoleLabel(r Role) string {
	switch r {
	case RoleAdmin:
		return "Admin"
	case RoleEngineer:
		return "Engineer"
	case RoleSupport:
		return "IT Support"
	default:
		return string(r)
	}
}

// User represents a KubeNotes account stored in SQLite.
type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"displayName"`
	Role         Role      `json:"role"`
	PasswordHash string    `json:"-"`
	Active       bool      `json:"active"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Name returns DisplayName when set, otherwise Username.
func (u User) Name() string {
	if strings.TrimSpace(u.DisplayName) != "" {
		return u.DisplayName
	}
	return u.Username
}

// CanWriteNotes reports whether the user can create, edit, resolve, pin, or delete notes and friendly profiles.
func (u User) CanWriteNotes() bool {
	return u.Active && (u.Role == RoleAdmin || u.Role == RoleEngineer)
}

// CanUseK8sMode reports whether the user can toggle technical K8s mode, system namespaces, and FreeLens table views.
func (u User) CanUseK8sMode() bool {
	return u.Active && (u.Role == RoleAdmin || u.Role == RoleEngineer)
}

// CanManageUsers reports whether the user can access the Admin user management panel.
func (u User) CanManageUsers() bool {
	return u.Active && u.Role == RoleAdmin
}

// Session represents an authenticated server-side login session.
type Session struct {
	Token     string    `json:"-"` // Raw token returned once on creation (only SHA-256 hash is stored)
	UserID    int64     `json:"userId"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedAt time.Time `json:"createdAt"`
}

// CreateUserInput contains fields required to create a new KubeNotes user.
type CreateUserInput struct {
	Username    string
	DisplayName string
	Role        Role
	Password    string
}
