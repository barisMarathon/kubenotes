package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/barisMarathon/kubenotes/internal/domain"
	"github.com/barisMarathon/kubenotes/internal/store"
)

// Store implements store.NoteStore using pure-Go SQLite (no CGO required).
type Store struct {
	db *sql.DB
}

// Open initializes a SQLite-backed NoteStore and runs pending schema migrations.
func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	dsn := path
	if path != ":memory:" && !strings.Contains(path, "?") {
		dsn = fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", path)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	const v1Schema = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS notes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	resource_kind TEXT NOT NULL,
	namespace TEXT NOT NULL DEFAULT '',
	resource_name TEXT NOT NULL,
	author TEXT NOT NULL,
	severity TEXT NOT NULL DEFAULT 'info',
	pinned INTEGER NOT NULL DEFAULT 0,
	tags_json TEXT NOT NULL DEFAULT '[]',
	body TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_notes_resource
	ON notes (resource_kind, namespace, resource_name);

CREATE INDEX IF NOT EXISTS idx_notes_updated
	ON notes (pinned DESC, updated_at DESC);
`
	if _, err := s.db.Exec(v1Schema); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.Exec(
		`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (1, ?)`, now,
	); err != nil {
		return err
	}

	// Migration v2: add owner_kind and owner_name for workload lineage (e.g. Pod -> Deployment).
	if err := s.runMigration(2, now, func() error {
		if err := s.addColumnIfMissing("notes", "owner_kind", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if err := s.addColumnIfMissing("notes", "owner_name", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		_, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_notes_owner ON notes (owner_kind, namespace, owner_name)`)
		return err
	}); err != nil {
		return err
	}

	// Migration v3: add note status lifecycle, IT Support message, and friendly resource profiles.
	if err := s.runMigration(3, now, func() error {
		if err := s.addColumnIfMissing("notes", "status", "TEXT NOT NULL DEFAULT 'open'"); err != nil {
			return err
		}
		if err := s.addColumnIfMissing("notes", "support_message", "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		const profilesTable = `
CREATE TABLE IF NOT EXISTS resource_profiles (
	resource_kind TEXT NOT NULL,
	namespace TEXT NOT NULL DEFAULT '',
	resource_name TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (resource_kind, namespace, resource_name)
);
CREATE INDEX IF NOT EXISTS idx_notes_status ON notes (status, severity);
`
		_, err := s.db.Exec(profilesTable)
		return err
	}); err != nil {
		return err
	}

	// Migration v4: additive users and sessions tables for role-based login (admin, engineer, support).
	if err := s.runMigration(4, now, func() error {
		const authTables = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	display_name TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'support',
	password_hash TEXT NOT NULL,
	active INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL,
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions (expires_at);
`
		_, err := s.db.Exec(authTables)
		return err
	}); err != nil {
		return err
	}

	return nil
}

func (s *Store) runMigration(version int, now string, fn func() error) error {
	var applied int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&applied); err != nil {
		return err
	}
	if applied > 0 {
		return nil
	}
	if err := fn(); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, now)
	return err
}

func (s *Store) addColumnIfMissing(table, column, def string) error {
	exists, err := s.hasColumn(table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, def))
	return err
}

func (s *Store) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) Close() error {
	return s.db.Close()
}

const noteSelectCols = `id, resource_kind, namespace, resource_name, owner_kind, owner_name, author, severity, status, support_message, pinned, tags_json, body, created_at, updated_at`

func (s *Store) ListByResource(ctx context.Context, ref domain.ResourceRef) ([]domain.Note, error) {
	norm, err := ref.Normalize()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+noteSelectCols+`
		FROM notes
		WHERE resource_kind = ? AND namespace = ? AND resource_name = ?
		ORDER BY (CASE WHEN status = 'resolved' THEN 1 ELSE 0 END) ASC, pinned DESC, updated_at DESC, id DESC
	`, string(norm.Kind), norm.Namespace, norm.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanNotes(rows)
}

func (s *Store) ListByOwner(ctx context.Context, owner domain.ResourceRef) ([]domain.Note, error) {
	norm, err := owner.Normalize()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+noteSelectCols+`
		FROM notes
		WHERE owner_kind = ? AND namespace = ? AND owner_name = ?
		ORDER BY (CASE WHEN status = 'resolved' THEN 1 ELSE 0 END) ASC, pinned DESC, updated_at DESC, id DESC
	`, string(norm.Kind), norm.Namespace, norm.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanNotes(rows)
}

func (s *Store) ListWorkloadNotes(ctx context.Context, owner domain.ResourceRef) ([]domain.Note, error) {
	norm, err := owner.Normalize()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT `+noteSelectCols+`
		FROM notes
		WHERE (resource_kind = ? AND namespace = ? AND resource_name = ?)
		   OR (owner_kind = ? AND namespace = ? AND owner_name = ?)
		ORDER BY (CASE WHEN status = 'resolved' THEN 1 ELSE 0 END) ASC, pinned DESC, updated_at DESC, id DESC
	`, string(norm.Kind), norm.Namespace, norm.Name, string(norm.Kind), norm.Namespace, norm.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanNotes(rows)
}

func (s *Store) Get(ctx context.Context, id int64) (domain.Note, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+noteSelectCols+`
		FROM notes
		WHERE id = ?
	`, id)
	note, err := scanNote(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Note{}, store.ErrNotFound
	}
	return note, err
}

func (s *Store) Create(ctx context.Context, in domain.CreateNoteInput) (domain.Note, error) {
	norm, err := in.Ref.Normalize()
	if err != nil {
		return domain.Note{}, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}
	body := strings.TrimSpace(in.Body)
	if body == "" {
		return domain.Note{}, fmt.Errorf("%w: note body cannot be empty", store.ErrInvalidInput)
	}
	author := strings.TrimSpace(in.Author)
	if author == "" {
		author = "anonymous"
	}
	if len(author) > 64 {
		author = author[:64]
	}

	var ownerKind, ownerName string
	if in.OwnerRef != nil && strings.TrimSpace(in.OwnerRef.Name) != "" {
		ownerNorm, ownerErr := in.OwnerRef.Normalize()
		if ownerErr != nil {
			return domain.Note{}, fmt.Errorf("%w: invalid owner ref: %v", store.ErrInvalidInput, ownerErr)
		}
		if ownerNorm.Namespace == norm.Namespace && (ownerNorm.Kind != norm.Kind || ownerNorm.Name != norm.Name) {
			ownerKind = string(ownerNorm.Kind)
			ownerName = ownerNorm.Name
		}
	}

	severity := domain.ParseSeverity(string(in.Severity))
	status := domain.ParseNoteStatus(string(in.Status))
	supportMsg := strings.TrimSpace(in.SupportMessage)
	if len(supportMsg) > 280 {
		supportMsg = supportMsg[:280]
	}

	tagsJSON, err := marshalTags(in.Tags)
	if err != nil {
		return domain.Note{}, err
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO notes (resource_kind, namespace, resource_name, owner_kind, owner_name, author, severity, status, support_message, pinned, tags_json, body, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, string(norm.Kind), norm.Namespace, norm.Name, ownerKind, ownerName, author, string(severity), string(status), supportMsg, boolToInt(in.Pinned), tagsJSON, body, nowStr, nowStr)
	if err != nil {
		return domain.Note{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.Note{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Update(ctx context.Context, id int64, in domain.UpdateNoteInput) (domain.Note, error) {
	existing, err := s.Get(ctx, id)
	if err != nil {
		return domain.Note{}, err
	}

	body := strings.TrimSpace(in.Body)
	if body == "" {
		return domain.Note{}, fmt.Errorf("%w: note body cannot be empty", store.ErrInvalidInput)
	}
	severity := domain.ParseSeverity(string(in.Severity))
	status := existing.Status
	if strings.TrimSpace(string(in.Status)) != "" {
		status = domain.ParseNoteStatus(string(in.Status))
	}
	supportMsg := strings.TrimSpace(in.SupportMessage)
	if len(supportMsg) > 280 {
		supportMsg = supportMsg[:280]
	}
	pinned := existing.Pinned
	if in.Pinned != nil {
		pinned = *in.Pinned
	}
	tagsJSON, err := marshalTags(in.Tags)
	if err != nil {
		return domain.Note{}, err
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE notes
		SET severity = ?, status = ?, support_message = ?, pinned = ?, tags_json = ?, body = ?, updated_at = ?
		WHERE id = ?
	`, string(severity), string(status), supportMsg, boolToInt(pinned), tagsJSON, body, nowStr, id)
	if err != nil {
		return domain.Note{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) SetStatus(ctx context.Context, id int64, status domain.NoteStatus) (domain.Note, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return domain.Note{}, err
	}
	normStatus := domain.ParseNoteStatus(string(status))
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		UPDATE notes SET status = ?, updated_at = ? WHERE id = ?
	`, string(normStatus), nowStr, id)
	if err != nil {
		return domain.Note{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) TogglePin(ctx context.Context, id int64) (domain.Note, error) {
	existing, err := s.Get(ctx, id)
	if err != nil {
		return domain.Note{}, err
	}
	next := !existing.Pinned
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		UPDATE notes SET pinned = ?, updated_at = ? WHERE id = ?
	`, boolToInt(next), nowStr, id)
	if err != nil {
		return domain.Note{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Delete(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id)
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

// StatsByKind aggregates note counts, active unresolved issues, and highest severities.
func (s *Store) StatsByKind(ctx context.Context, kind domain.ResourceKind, namespace string) (map[string]domain.NoteStats, error) {
	query := `
		SELECT resource_kind, namespace, resource_name, owner_kind, owner_name, severity, status, pinned
		FROM notes
		WHERE (resource_kind = ? OR owner_kind = ?)
	`
	args := []any{string(kind), string(kind)}
	if strings.TrimSpace(namespace) != "" {
		query += ` AND namespace = ?`
		args = append(args, strings.TrimSpace(namespace))
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := make(map[string]domain.NoteStats)
	for rows.Next() {
		var rKind, ns, name, oKind, oName, sevStr, statusStr string
		var pinned int
		if err := rows.Scan(&rKind, &ns, &name, &oKind, &oName, &sevStr, &statusStr, &pinned); err != nil {
			return nil, err
		}

		targetName := name
		if domain.ResourceKind(rKind) != kind && domain.ResourceKind(oKind) == kind && oName != "" {
			targetName = oName
		}

		key := (domain.ResourceRef{
			Kind:      kind,
			Namespace: ns,
			Name:      targetName,
		}).Key()

		cur := stats[key]
		cur.Total++
		if pinned != 0 {
			cur.Pinned++
		}
		sev := domain.ParseSeverity(sevStr)
		st := domain.ParseNoteStatus(statusStr)
		if domain.SeverityRank(sev) > domain.SeverityRank(cur.HighestSeverity) {
			cur.HighestSeverity = sev
		}
		// Only unresolved incident/warning notes trigger active alert halos!
		if st != domain.StatusResolved && (sev == domain.SeverityIncident || sev == domain.SeverityWarning) {
			cur.ActiveIssues++
			if domain.SeverityRank(sev) > domain.SeverityRank(cur.ActiveAlertSeverity) {
				cur.ActiveAlertSeverity = sev
			}
		}
		stats[key] = cur
	}
	return stats, rows.Err()
}

func (s *Store) ListActiveIssues(ctx context.Context, namespace string) ([]domain.Note, error) {
	query := `
		SELECT ` + noteSelectCols + `
		FROM notes
		WHERE status != 'resolved' AND severity IN ('incident', 'warning')
	`
	var args []any
	if strings.TrimSpace(namespace) != "" {
		query += ` AND (namespace = ? OR (resource_kind = 'namespaces' AND resource_name = ?))`
		ns := strings.TrimSpace(namespace)
		args = append(args, ns, ns)
	}
	query += `
		ORDER BY (CASE WHEN severity = 'incident' THEN 0 ELSE 1 END) ASC, pinned DESC, updated_at DESC
		LIMIT 50
	`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNotes(rows)
}

func (s *Store) ListAll(ctx context.Context, filter domain.NoteFilter) ([]domain.Note, error) {
	var clauses []string
	var args []any

	if filter.Kind != "" {
		clauses = append(clauses, "(resource_kind = ? OR owner_kind = ?)")
		args = append(args, string(filter.Kind), string(filter.Kind))
	}
	if strings.TrimSpace(filter.Namespace) != "" {
		clauses = append(clauses, "namespace = ?")
		args = append(args, strings.TrimSpace(filter.Namespace))
	}
	if filter.Severity != "" {
		clauses = append(clauses, "severity = ?")
		args = append(args, string(filter.Severity))
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		clauses = append(clauses, "(LOWER(body) LIKE ? OR LOWER(support_message) LIKE ? OR LOWER(resource_name) LIKE ? OR LOWER(owner_name) LIKE ? OR LOWER(author) LIKE ? OR LOWER(tags_json) LIKE ?)")
		args = append(args, like, like, like, like, like, like)
	}

	query := `SELECT ` + noteSelectCols + ` FROM notes`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY (CASE WHEN status = 'resolved' THEN 1 ELSE 0 END) ASC, pinned DESC, updated_at DESC, id DESC"
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	query += fmt.Sprintf(" LIMIT %d", limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNotes(rows)
}

func (s *Store) CountAll(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notes`).Scan(&count)
	return count, err
}

func (s *Store) GetProfile(ctx context.Context, ref domain.ResourceRef) (domain.ResourceProfile, error) {
	norm, err := ref.Normalize()
	if err != nil {
		return domain.ResourceProfile{}, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}
	var p domain.ResourceProfile
	var kindStr, updatedStr string
	err = s.db.QueryRowContext(ctx, `
		SELECT resource_kind, namespace, resource_name, display_name, description, updated_at
		FROM resource_profiles
		WHERE resource_kind = ? AND namespace = ? AND resource_name = ?
	`, string(norm.Kind), norm.Namespace, norm.Name).Scan(
		&kindStr, &p.Namespace, &p.ResourceName, &p.DisplayName, &p.Description, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ResourceProfile{}, store.ErrNotFound
	}
	if err != nil {
		return domain.ResourceProfile{}, err
	}
	p.ResourceKind = domain.ResourceKind(kindStr)
	p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return p, nil
}

func (s *Store) UpsertProfile(ctx context.Context, p domain.ResourceProfile) (domain.ResourceProfile, error) {
	norm, err := p.Ref().Normalize()
	if err != nil {
		return domain.ResourceProfile{}, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
	}
	display := strings.TrimSpace(p.DisplayName)
	desc := strings.TrimSpace(p.Description)
	if len(display) > 80 {
		display = display[:80]
	}
	if len(desc) > 240 {
		desc = desc[:240]
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO resource_profiles (resource_kind, namespace, resource_name, display_name, description, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(resource_kind, namespace, resource_name)
		DO UPDATE SET display_name = excluded.display_name, description = excluded.description, updated_at = excluded.updated_at
	`, string(norm.Kind), norm.Namespace, norm.Name, display, desc, nowStr)
	if err != nil {
		return domain.ResourceProfile{}, err
	}
	return s.GetProfile(ctx, norm)
}

func (s *Store) ListProfiles(ctx context.Context) (map[string]domain.ResourceProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT resource_kind, namespace, resource_name, display_name, description, updated_at
		FROM resource_profiles
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]domain.ResourceProfile)
	for rows.Next() {
		var p domain.ResourceProfile
		var kindStr, updatedStr string
		if err := rows.Scan(&kindStr, &p.Namespace, &p.ResourceName, &p.DisplayName, &p.Description, &updatedStr); err != nil {
			return nil, err
		}
		p.ResourceKind = domain.ResourceKind(kindStr)
		p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
		out[p.Ref().Key()] = p
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanNote(sc rowScanner) (domain.Note, error) {
	var n domain.Note
	var kindStr, ownerKindStr, sevStr, statusStr, tagsJSON, createdStr, updatedStr string
	var pinnedInt int
	if err := sc.Scan(
		&n.ID,
		&kindStr,
		&n.Namespace,
		&n.ResourceName,
		&ownerKindStr,
		&n.OwnerName,
		&n.Author,
		&sevStr,
		&statusStr,
		&n.SupportMessage,
		&pinnedInt,
		&tagsJSON,
		&n.Body,
		&createdStr,
		&updatedStr,
	); err != nil {
		return domain.Note{}, err
	}
	n.ResourceKind = domain.ResourceKind(kindStr)
	n.OwnerKind = domain.ResourceKind(ownerKindStr)
	n.Severity = domain.ParseSeverity(sevStr)
	n.Status = domain.ParseNoteStatus(statusStr)
	n.Pinned = pinnedInt != 0
	if tagsJSON != "" {
		_ = json.Unmarshal([]byte(tagsJSON), &n.Tags)
	}
	n.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdStr)
	n.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	return n, nil
}

func scanNotes(rows *sql.Rows) ([]domain.Note, error) {
	var out []domain.Note
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func marshalTags(tags []string) (string, error) {
	clean := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		v := strings.ToLower(strings.TrimSpace(t))
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		clean = append(clean, v)
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return "[]", err
	}
	return string(b), nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
