package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/store"
	"github.com/barisMarathon/kubenotes/internal/web/templates"
)

const (
	sessionCookieName = "kubenotes_session"
	sessionTTLSeconds = 60 * 60 * 24 * 7 // 7 days
)

type ctxKey string

const userCtxKey ctxKey = "kubenotes_user"

func currentUser(r *http.Request) (domain.User, bool) {
	u, ok := r.Context().Value(userCtxKey).(domain.User)
	return u, ok
}

// requireAuth verifies the session cookie and attaches the authenticated User to context.
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			if user, uErr := s.users.GetUserBySession(ctx, c.Value); uErr == nil {
				recordAccessUser(r, user)
				next(w, r.WithContext(context.WithValue(ctx, userCtxKey, user)))
				return
			}
			clearSessionCookie(w, r)
		}

		// API callers receive JSON 401 rather than HTML redirects.
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}

		target := "/login"
		if count, err := s.users.CountUsers(ctx); err == nil && count == 0 {
			target = "/setup"
		} else if safeNext := sanitizeNextURL(r.URL.RequestURI()); safeNext != "" && safeNext != "/" {
			target = "/login?next=" + url.QueryEscape(safeNext)
		}

		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
	}
}

// requireRole ensures the authenticated user holds one of the allowed roles.
func (s *Server) requireRole(allowed []domain.Role, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		user, ok := currentUser(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		for _, role := range allowed {
			if user.Role == role {
				next(w, r)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient permissions"})
			return
		}
		http.Error(w, "Forbidden: your role does not have permission for this action.", http.StatusForbidden)
	})
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	count, err := s.users.CountUsers(r.Context())
	if err != nil {
		http.Error(w, "failed to check setup state", http.StatusInternalServerError)
		return
	}
	if count > 0 {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	renderTempl(w, r, http.StatusOK, templates.SetupPage("", ""))
}

func (s *Server) handleSetupSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	count, err := s.users.CountUsers(ctx)
	if err != nil {
		http.Error(w, "failed to check setup state", http.StatusInternalServerError)
		return
	}
	if count > 0 {
		s.logger.Warn("initial admin setup rejected",
			"event", "auth.setup.failure",
			"reason", "already_completed",
			"ip", clientIP(r),
			"user_agent", r.UserAgent(),
		)
		http.Error(w, "Initial admin setup is already complete.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		renderTempl(w, r, http.StatusBadRequest, templates.SetupPage("Invalid form submission.", ""))
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	displayName := strings.TrimSpace(r.FormValue("display_name"))
	password := r.FormValue("password")
	confirm := r.FormValue("confirm_password")

	if password != confirm {
		renderTempl(w, r, http.StatusBadRequest, templates.SetupPage("Passwords do not match.", username))
		return
	}

	adminUser, err := s.users.CreateUser(ctx, domain.CreateUserInput{
		Username:    username,
		DisplayName: displayName,
		Role:        domain.RoleAdmin,
		Password:    password,
	})
	if err != nil {
		renderTempl(w, r, http.StatusBadRequest, templates.SetupPage(err.Error(), username))
		return
	}

	sess, err := s.users.CreateSession(ctx, adminUser.ID, sessionTTLSeconds)
	if err != nil {
		s.logger.Error("create initial admin session failed", "err", err)
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	setSessionCookie(w, r, sess.Token)
	recordAccessUser(r, adminUser)
	s.logger.Info("initial admin setup succeeded",
		"event", "auth.setup.success",
		"username", adminUser.Username,
		"role", string(adminUser.Role),
		"ip", clientIP(r),
		"user_agent", r.UserAgent(),
	)
	http.Redirect(w, r, "/map", http.StatusFound)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if count, err := s.users.CountUsers(ctx); err == nil && count == 0 {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if _, uErr := s.users.GetUserBySession(ctx, c.Value); uErr == nil {
			http.Redirect(w, r, "/map", http.StatusFound)
			return
		}
	}
	nextURL := sanitizeNextURL(r.URL.Query().Get("next"))
	renderTempl(w, r, http.StatusOK, templates.LoginPage("", "", nextURL))
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if count, err := s.users.CountUsers(ctx); err == nil && count == 0 {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.logger.Warn("login failed",
			"event", "auth.login.failure",
			"reason", "invalid_form",
			"ip", clientIP(r),
			"user_agent", r.UserAgent(),
		)
		renderTempl(w, r, http.StatusBadRequest, templates.LoginPage("Invalid login submission.", "", ""))
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	nextURL := sanitizeNextURL(r.FormValue("next"))

	user, err := s.users.Authenticate(ctx, username, password)
	if err != nil {
		msg := "Invalid username or password."
		if errors.Is(err, store.ErrInvalidCredentials) {
			s.logger.Warn("login failed",
				"event", "auth.login.failure",
				"username", username,
				"reason", "invalid_credentials",
				"ip", clientIP(r),
				"user_agent", r.UserAgent(),
			)
		} else {
			s.logger.Error("login failed",
				"event", "auth.login.error",
				"username", username,
				"reason", "internal_error",
				"ip", clientIP(r),
				"user_agent", r.UserAgent(),
				"err", err,
			)
			msg = "Sign-in failed. Please try again."
		}
		renderTempl(w, r, http.StatusUnauthorized, templates.LoginPage(msg, username, nextURL))
		return
	}

	sess, err := s.users.CreateSession(ctx, user.ID, sessionTTLSeconds)
	if err != nil {
		s.logger.Error("create session failed",
			"event", "auth.login.error",
			"username", user.Username,
			"reason", "session_create_failed",
			"ip", clientIP(r),
			"err", err,
		)
		renderTempl(w, r, http.StatusInternalServerError, templates.LoginPage("Could not start session.", username, nextURL))
		return
	}
	setSessionCookie(w, r, sess.Token)
	recordAccessUser(r, user)
	s.logger.Info("login succeeded",
		"event", "auth.login.success",
		"username", user.Username,
		"role", string(user.Role),
		"ip", clientIP(r),
		"user_agent", r.UserAgent(),
	)

	dest := nextURL
	if dest == "" {
		dest = "/map"
	}
	http.Redirect(w, r, dest, http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if user, uErr := s.users.GetUserBySession(r.Context(), c.Value); uErr == nil {
			recordAccessUser(r, user)
			s.logger.Info("logout",
				"event", "auth.logout",
				"username", user.Username,
				"role", string(user.Role),
				"ip", clientIP(r),
			)
		}
		_ = s.users.DeleteSession(r.Context(), c.Value)
	}
	clearSessionCookie(w, r)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

// --- Admin User Management Handlers ---

func (s *Server) handleAdminUsersPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	shell := s.buildShellData(ctx, r, "users", "", "")
	users, err := s.users.ListUsers(ctx)
	if err != nil {
		shell.ErrorMessage = fmt.Sprintf("Failed to load users: %v", err)
	}
	renderTempl(w, r, http.StatusOK, templates.AdminUsersPage(templates.AdminUsersData{
		Shell:       shell,
		Users:       users,
		CurrentUser: shell.CurrentUser,
	}))
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := currentUser(r)
	if err := r.ParseForm(); err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid form input.")
		return
	}
	role, ok := domain.ParseRole(r.FormValue("role"))
	if !ok {
		s.renderAdminUsersPanel(w, r, actor, "", "Please select a valid role.")
		return
	}
	created, err := s.users.CreateUser(ctx, domain.CreateUserInput{
		Username:    r.FormValue("username"),
		DisplayName: r.FormValue("display_name"),
		Role:        role,
		Password:    r.FormValue("password"),
	})
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", err.Error())
		return
	}
	msg := fmt.Sprintf("Created %s account for %s (%s).", domain.RoleLabel(created.Role), created.Name(), created.Username)
	s.renderAdminUsersPanel(w, r, actor, msg, "")
}

func (s *Server) handleAdminUpdateUserRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid user ID.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid form input.")
		return
	}
	role, ok := domain.ParseRole(r.FormValue("role"))
	if !ok {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid role.")
		return
	}
	updated, err := s.users.UpdateUserRole(ctx, id, role)
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", err.Error())
		return
	}
	msg := fmt.Sprintf("Updated %s to %s.", updated.Username, domain.RoleLabel(updated.Role))
	s.renderAdminUsersPanel(w, r, actor, msg, "")
}

func (s *Server) handleAdminToggleUserActive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid user ID.")
		return
	}
	target, err := s.users.GetUser(ctx, id)
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "User not found.")
		return
	}
	if target.ID == actor.ID && target.Active {
		s.renderAdminUsersPanel(w, r, actor, "", "You cannot disable your own active admin account.")
		return
	}
	updated, err := s.users.SetUserActive(ctx, id, !target.Active)
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", err.Error())
		return
	}
	stateWord := "enabled"
	if !updated.Active {
		stateWord = "disabled (sessions revoked)"
	}
	s.renderAdminUsersPanel(w, r, actor, fmt.Sprintf("Account %s %s.", updated.Username, stateWord), "")
}

func (s *Server) handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid user ID.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid form input.")
		return
	}
	if err := s.users.ResetPassword(ctx, id, r.FormValue("new_password")); err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", err.Error())
		return
	}
	target, _ := s.users.GetUser(ctx, id)
	s.renderAdminUsersPanel(w, r, actor, fmt.Sprintf("Password reset for %s (existing sessions signed out).", target.Username), "")
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _ := currentUser(r)
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", "Invalid user ID.")
		return
	}
	if id == actor.ID {
		s.renderAdminUsersPanel(w, r, actor, "", "You cannot delete your own account while signed in.")
		return
	}
	target, _ := s.users.GetUser(ctx, id)
	if err := s.users.DeleteUser(ctx, id); err != nil {
		s.renderAdminUsersPanel(w, r, actor, "", err.Error())
		return
	}
	s.renderAdminUsersPanel(w, r, actor, fmt.Sprintf("Deleted user %s.", target.Username), "")
}

func (s *Server) renderAdminUsersPanel(w http.ResponseWriter, r *http.Request, actor domain.User, flashOK, flashErr string) {
	users, err := s.users.ListUsers(r.Context())
	if err != nil && flashErr == "" {
		flashErr = err.Error()
	}
	renderTempl(w, r, http.StatusOK, templates.AdminUsersPanel(templates.AdminUsersData{
		Users:       users,
		CurrentUser: actor,
		FlashOK:     flashOK,
		FlashErr:    flashErr,
	}))
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   sessionTTLSeconds,
		HttpOnly: true,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func sanitizeNextURL(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") {
		return ""
	}
	if strings.HasPrefix(v, "/login") || strings.HasPrefix(v, "/setup") || strings.HasPrefix(v, "/logout") {
		return ""
	}
	return v
}
