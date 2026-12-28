package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"todo/internal/config"
	"todo/internal/model"
)

var (
	ErrNotFound          = errors.New("todo not found")
	ErrMetadataNotFound  = errors.New("metadata key not found")
	ErrDeleted           = errors.New("todo is soft-deleted")
	ErrNotDeleted        = errors.New("todo is not soft-deleted")
	ErrInvalidInput      = errors.New("invalid input")
	ErrCycle             = errors.New("parent assignment would create a cycle")
	ErrOutOfScope        = errors.New("out of scope")
	ErrScopeRootNotFound = errors.New("subtree root not found")
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS todos (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	topic TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	parent_id INTEGER NULL REFERENCES todos(id) ON DELETE CASCADE,
	child_mode TEXT NOT NULL DEFAULT 'set' CHECK (child_mode IN ('list', 'set')),
	position INTEGER NOT NULL DEFAULT 0,
	priority INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'open',
	deadline TEXT NULL,
	completed_at TEXT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	deleted_at TEXT NULL
);
CREATE INDEX IF NOT EXISTS idx_todos_parent_id ON todos(parent_id);
CREATE INDEX IF NOT EXISTS idx_todos_deleted_at ON todos(deleted_at);

CREATE TABLE IF NOT EXISTS notes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	todo_id INTEGER NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
	content TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notes_todo_id ON notes(todo_id);

CREATE TRIGGER IF NOT EXISTS prevent_notes_update
BEFORE UPDATE ON notes
BEGIN
	SELECT RAISE(ABORT, 'notes are append-only and cannot be updated');
END;

CREATE TABLE IF NOT EXISTS todo_metadata (
	todo_id INTEGER NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
	key TEXT NOT NULL CHECK (length(key) > 0),
	value TEXT NOT NULL,
	PRIMARY KEY (todo_id, key)
);

CREATE TABLE IF NOT EXISTS todo_history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	todo_id INTEGER NOT NULL,
	todo_topic TEXT NOT NULL DEFAULT '',
	event_type TEXT NOT NULL CHECK (event_type IN ('add', 'status', 'edit', 'note', 'move', 'delete', 'restore', 'purge')),
	summary TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL DEFAULT '',
	old_parent_id INTEGER NULL,
	new_parent_id INTEGER NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_todo_history_todo_id ON todo_history(todo_id);
CREATE INDEX IF NOT EXISTS idx_todo_history_created_at ON todo_history(created_at);
CREATE INDEX IF NOT EXISTS idx_todo_history_event_type ON todo_history(event_type);

CREATE TRIGGER IF NOT EXISTS prevent_todo_history_update
BEFORE UPDATE ON todo_history
BEGIN
	SELECT RAISE(ABORT, 'todo history is append-only and cannot be updated');
END;

CREATE TABLE IF NOT EXISTS todo_purged_parents (
	todo_id INTEGER PRIMARY KEY,
	surviving_parent_id INTEGER NULL REFERENCES todos(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_todo_purged_parents_surviving ON todo_purged_parents(surviving_parent_id);
`

// Store manages persistence of todos and notes in SQLite.
type Store struct {
	db        *sql.DB
	cfg       *config.Config
	scopeRoot *int64
}

// WithSubtree returns a view of the store restricted to the subtree rooted at rootID
// (including rootID and all of its descendants). The returned Store shares the underlying
// database connection and must not be closed separately if the original Store is closed.
func (s *Store) WithSubtree(rootID int64) *Store {
	r := rootID
	return &Store{
		db:        s.db,
		cfg:       s.cfg,
		scopeRoot: &r,
	}
}

// SubtreeRoot returns the active subtree scope root ID, if any.
func (s *Store) SubtreeRoot() (int64, bool) {
	if s.scopeRoot == nil {
		return 0, false
	}
	return *s.scopeRoot, true
}

// ValidateScope verifies that the configured subtree root exists in the database.
// For unscoped stores, it returns nil.
func (s *Store) ValidateScope() error {
	if s.scopeRoot == nil {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return requireScopeRootTx(tx, *s.scopeRoot)
}

// Open opens (or creates) a SQLite database at dbPath using default configuration.
func Open(dbPath string) (*Store, error) {
	return OpenWithConfig(dbPath, nil)
}

// OpenWithConfig opens (or creates) a SQLite database at dbPath with the given config.
func OpenWithConfig(dbPath string, cfg *config.Config) (*Store, error) {
	if cfg == nil {
		cfg = config.Default()
	}
	isMemory := dbPath == ":memory:" || strings.HasPrefix(dbPath, "file:")
	if !isMemory {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Keep a single connection so connection-scoped PRAGMAs and :memory: DBs remain consistent.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	}
	if dbPath != ":memory:" && !strings.Contains(dbPath, "mode=memory") {
		pragmas = append(pragmas, "PRAGMA journal_mode = WAL;")
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &Store{db: db, cfg: cfg}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the underlying *sql.DB (primarily for testing).
func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	hasDeadline, err := s.hasColumn("todos", "deadline")
	if err != nil {
		return fmt.Errorf("inspect todos columns: %w", err)
	}
	if !hasDeadline {
		if _, err := s.db.Exec(`ALTER TABLE todos ADD COLUMN deadline TEXT NULL`); err != nil {
			return fmt.Errorf("add deadline column: %w", err)
		}
	}
	if err := s.dropStatusCheckConstraintIfNeeded(); err != nil {
		return err
	}
	return nil
}

func (s *Store) dropStatusCheckConstraintIfNeeded() error {
	var tableSQL string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'todos'`).Scan(&tableSQL)
	if err != nil {
		return fmt.Errorf("inspect todos schema: %w", err)
	}
	upper := strings.ToUpper(tableSQL)
	if !strings.Contains(upper, "CHECK (STATUS IN") && !strings.Contains(upper, "CHECK(STATUS IN") {
		return nil
	}

	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF;`); err != nil {
		return fmt.Errorf("disable foreign keys for migration: %w", err)
	}
	defer func() {
		_, _ = s.db.Exec(`PRAGMA foreign_keys = ON;`)
	}()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmts := []string{
		`CREATE TABLE todos_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			topic TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			parent_id INTEGER NULL REFERENCES todos(id) ON DELETE CASCADE,
			child_mode TEXT NOT NULL DEFAULT 'set' CHECK (child_mode IN ('list', 'set')),
			position INTEGER NOT NULL DEFAULT 0,
			priority INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'open',
			deadline TEXT NULL,
			completed_at TEXT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			deleted_at TEXT NULL
		)`,
		`INSERT INTO todos_new (id, topic, description, parent_id, child_mode, position, priority, status, deadline, completed_at, created_at, updated_at, deleted_at)
		 SELECT id, topic, description, parent_id, child_mode, position, priority, status, deadline, completed_at, created_at, updated_at, deleted_at FROM todos`,
		`DROP TABLE todos`,
		`ALTER TABLE todos_new RENAME TO todos`,
		`CREATE INDEX IF NOT EXISTS idx_todos_parent_id ON todos(parent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_todos_deleted_at ON todos(deleted_at)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("rebuild todos table: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit todos table migration: %w", err)
	}

	if _, err := s.db.Exec(`PRAGMA foreign_keys = ON;`); err != nil {
		return fmt.Errorf("re-enable foreign keys: %w", err)
	}
	rows, err := s.db.Query(`PRAGMA foreign_key_check;`)
	if err != nil {
		return fmt.Errorf("foreign_key_check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		return fmt.Errorf("foreign key check failed after todos table migration")
	}
	return rows.Err()
}

func (s *Store) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dfltValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Parse(time.RFC3339Nano, raw)
	}
	return t, nil
}

func parseNullableTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

type rowScanner interface {
	Scan(dest ...interface{}) error
}

type sqlQuerier interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

const todoSelectCols = `id, topic, description, parent_id, child_mode, position, priority, status, deadline, completed_at, created_at, updated_at, deleted_at`

func scanTodo(sc rowScanner) (*model.Todo, error) {
	var t model.Todo
	var parentID sql.NullInt64
	var deadline, completedAt, deletedAt sql.NullString
	var createdAtStr, updatedAtStr string

	err := sc.Scan(
		&t.ID,
		&t.Topic,
		&t.Description,
		&parentID,
		&t.ChildMode,
		&t.Position,
		&t.Priority,
		&t.Status,
		&deadline,
		&completedAt,
		&createdAtStr,
		&updatedAtStr,
		&deletedAt,
	)
	if err != nil {
		return nil, err
	}

	if parentID.Valid {
		v := parentID.Int64
		t.ParentID = &v
	}
	if t.Deadline, err = parseNullableTime(deadline); err != nil {
		return nil, fmt.Errorf("parse deadline: %w", err)
	}
	if t.CompletedAt, err = parseNullableTime(completedAt); err != nil {
		return nil, fmt.Errorf("parse completed_at: %w", err)
	}
	if t.CreatedAt, err = parseTime(createdAtStr); err != nil {
		return nil, fmt.Errorf("parse created_at: %w", err)
	}
	if t.UpdatedAt, err = parseTime(updatedAtStr); err != nil {
		return nil, fmt.Errorf("parse updated_at: %w", err)
	}
	if t.DeletedAt, err = parseNullableTime(deletedAt); err != nil {
		return nil, fmt.Errorf("parse deleted_at: %w", err)
	}
	return &t, nil
}

func getTodoTx(tx sqlQuerier, id int64) (*model.Todo, error) {
	row := tx.QueryRow(`SELECT `+todoSelectCols+` FROM todos WHERE id = ?`, id)
	t, err := scanTodo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

const subtreeCTESQL = `WITH RECURSIVE subtree(id) AS (
	SELECT id FROM todos WHERE id = ?
	UNION ALL
	SELECT t.id FROM todos t JOIN subtree s ON t.parent_id = s.id
) `

func requireScopeRootTx(tx *sql.Tx, rootID int64) error {
	if rootID <= 0 {
		return fmt.Errorf("%w: invalid subtree root #%d", ErrScopeRootNotFound, rootID)
	}
	var exists int
	err := tx.QueryRow(`SELECT 1 FROM todos WHERE id = ?`, rootID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: todo #%d", ErrScopeRootNotFound, rootID)
	}
	if err != nil {
		return err
	}
	return nil
}

func isInSubtreeTx(tx *sql.Tx, rootID, targetID int64) (bool, error) {
	if targetID <= 0 {
		return false, nil
	}
	seen := make(map[int64]bool)
	cur := targetID
	for {
		if seen[cur] {
			return false, nil
		}
		seen[cur] = true

		var parentID sql.NullInt64
		err := tx.QueryRow(`SELECT parent_id FROM todos WHERE id = ?`, cur).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if cur == rootID {
			return true, nil
		}
		if !parentID.Valid {
			return false, nil
		}
		cur = parentID.Int64
	}
}

func requireInSubtreeTx(tx *sql.Tx, rootID, targetID int64) error {
	if err := requireScopeRootTx(tx, rootID); err != nil {
		return err
	}
	ok, err := isInSubtreeTx(tx, rootID, targetID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: todo #%d is outside subtree #%d", ErrOutOfScope, targetID, rootID)
	}
	return nil
}

// Create inserts a new todo item into the database.
func (s *Store) Create(in model.CreateInput) (*model.Todo, error) {
	topic := strings.TrimSpace(in.Topic)
	if topic == "" {
		return nil, fmt.Errorf("%w: topic cannot be empty", ErrInvalidInput)
	}
	mode := strings.TrimSpace(in.ChildMode)
	if mode == "" {
		mode = s.cfg.DefaultChildMode()
	}
	if err := model.ValidateChildMode(mode); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
	}
	if !s.cfg.ValidPriorityValue(in.Priority) {
		return nil, fmt.Errorf("%w: invalid priority %d", ErrInvalidInput, in.Priority)
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = s.cfg.DefaultStatus()
	}
	if err := s.cfg.ValidateStatus(status); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireScopeRootTx(tx, rootID); err != nil {
			return nil, err
		}
		if in.ParentID == nil {
			return nil, fmt.Errorf("%w: cannot create top-level todo outside subtree #%d", ErrOutOfScope, rootID)
		}
		if err := requireInSubtreeTx(tx, rootID, *in.ParentID); err != nil {
			return nil, err
		}
	}

	var parent *model.Todo
	if in.ParentID != nil {
		parent, err = getTodoTx(tx, *in.ParentID)
		if err != nil {
			return nil, fmt.Errorf("parent %d: %w", *in.ParentID, err)
		}
		if parent.DeletedAt != nil {
			return nil, fmt.Errorf("parent %d: %w", *in.ParentID, ErrDeleted)
		}
	}

	pos := 0
	if parent != nil && parent.ChildMode == model.ChildModeList {
		count, err := countActiveChildrenTx(tx, parent.ID)
		if err != nil {
			return nil, err
		}
		if in.Position == nil {
			pos = count + 1
		} else {
			if *in.Position < 1 {
				return nil, fmt.Errorf("%w: position must be >= 1", ErrInvalidInput)
			}
			pos = *in.Position
			if pos > count+1 {
				pos = count + 1
			}
			if _, err := tx.Exec(
				`UPDATE todos SET position = position + 1 WHERE parent_id = ? AND deleted_at IS NULL AND position >= ?`,
				parent.ID, pos,
			); err != nil {
				return nil, err
			}
		}
	} else if in.Position != nil {
		return nil, fmt.Errorf("%w: position is only valid when parent has child mode 'list'", ErrInvalidInput)
	}

	nowStr := formatTime(time.Now().UTC())
	var parentVal interface{}
	if in.ParentID != nil {
		parentVal = *in.ParentID
	}
	var deadlineVal interface{}
	if in.Deadline != nil {
		deadlineVal = formatTime(*in.Deadline)
	}
	var completedVal interface{}
	if s.cfg.IsDoneStatus(status) {
		completedVal = nowStr
	}

	res, err := tx.Exec(
		`INSERT INTO todos (topic, description, parent_id, child_mode, position, priority, status, deadline, completed_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		topic, in.Description, parentVal, mode, pos, in.Priority, status, deadlineVal, completedVal, nowStr, nowStr,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	created, err := getTodoTx(tx, id)
	if err != nil {
		return nil, err
	}
	if err := recordCreateHistoryTx(tx, s.cfg, created, defaultActor(), nowStr); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

// Get retrieves a todo by ID (including soft-deleted todos).
func (s *Store) Get(id int64) (*model.Todo, error) {
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireInSubtreeTx(tx, *s.scopeRoot, id); err != nil {
			return nil, err
		}
		return getTodoTx(tx, id)
	}

	row := s.db.QueryRow(`SELECT `+todoSelectCols+` FROM todos WHERE id = ?`, id)
	t, err := scanTodo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// List returns todos matching the filter, ordered deterministically by position then ID.
func (s *Store) List(filter model.ListFilter) ([]*model.Todo, error) {
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireScopeRootTx(tx, *s.scopeRoot); err != nil {
			return nil, err
		}

		query := subtreeCTESQL + `SELECT ` + todoSelectCols + ` FROM todos WHERE id IN (SELECT id FROM subtree)`
		if clause := deleteFilterClause("", filter); clause != "" {
			query += ` AND ` + clause
		}
		query += ` ORDER BY position ASC, id ASC`

		rows, err := tx.Query(query, *s.scopeRoot)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()

		return scanTodoRows(rows)
	}

	query := `SELECT ` + todoSelectCols + ` FROM todos`
	if filter.OnlyDeleted {
		query += ` WHERE deleted_at IS NOT NULL`
	} else if !filter.IncludeDeleted {
		query += ` WHERE deleted_at IS NULL`
	}
	query += ` ORDER BY position ASC, id ASC`

	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanTodoRows(rows)
}

// ListChildren returns direct children of parentID ordered by position then ID.
func (s *Store) ListChildren(parentID int64, includeDeleted bool) ([]*model.Todo, error) {
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireInSubtreeTx(tx, *s.scopeRoot, parentID); err != nil {
			return nil, err
		}

		query := `SELECT ` + todoSelectCols + ` FROM todos WHERE parent_id = ?`
		if !includeDeleted {
			query += ` AND deleted_at IS NULL`
		}
		query += ` ORDER BY position ASC, id ASC`

		rows, err := tx.Query(query, parentID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()

		return scanTodoRows(rows)
	}

	query := `SELECT ` + todoSelectCols + ` FROM todos WHERE parent_id = ?`
	if !includeDeleted {
		query += ` AND deleted_at IS NULL`
	}
	query += ` ORDER BY position ASC, id ASC`

	rows, err := s.db.Query(query, parentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanTodoRows(rows)
}

func scanTodoRows(rows *sql.Rows) ([]*model.Todo, error) {
	var out []*model.Todo
	for rows.Next() {
		t, err := scanTodo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Update modifies fields of an active todo, maintaining hierarchy and list ordering invariants.
func (s *Store) Update(id int64, in model.UpdateInput) (*model.Todo, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireInSubtreeTx(tx, rootID, id); err != nil {
			return nil, err
		}
		if id == rootID {
			if in.SetParent {
				return nil, fmt.Errorf("%w: cannot reparent subtree root #%d", ErrOutOfScope, rootID)
			}
			if in.Position != nil {
				return nil, fmt.Errorf("%w: cannot reorder subtree root #%d within its parent", ErrOutOfScope, rootID)
			}
		} else if in.SetParent {
			if in.ParentID == nil {
				return nil, fmt.Errorf("%w: cannot move todo #%d outside subtree #%d", ErrOutOfScope, id, rootID)
			}
			if err := requireInSubtreeTx(tx, rootID, *in.ParentID); err != nil {
				return nil, err
			}
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return nil, err
	}
	if todo.DeletedAt != nil {
		return nil, ErrDeleted
	}
	before := *todo

	if in.Topic != nil {
		trimmed := strings.TrimSpace(*in.Topic)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: topic cannot be empty", ErrInvalidInput)
		}
		todo.Topic = trimmed
	}
	if in.Description != nil {
		todo.Description = *in.Description
	}
	if in.Priority != nil {
		if !s.cfg.ValidPriorityValue(*in.Priority) {
			return nil, fmt.Errorf("%w: invalid priority %d", ErrInvalidInput, *in.Priority)
		}
		todo.Priority = *in.Priority
	}
	if in.Status != nil {
		status := strings.ToLower(strings.TrimSpace(*in.Status))
		if err := s.cfg.ValidateStatus(status); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
		}
		todo.Status = status
		if s.cfg.IsDoneStatus(status) {
			if todo.CompletedAt == nil {
				now := time.Now().UTC()
				todo.CompletedAt = &now
			}
		} else {
			todo.CompletedAt = nil
		}
	}
	if in.SetDeadline {
		todo.Deadline = in.Deadline
	}

	var oldMode string
	oldMode = todo.ChildMode
	if in.ChildMode != nil {
		mode := strings.TrimSpace(*in.ChildMode)
		if err := model.ValidateChildMode(mode); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
		}
		todo.ChildMode = mode
	}

	parentChanged := in.SetParent && !equalInt64Ptr(todo.ParentID, in.ParentID)
	if in.SetParent && in.ParentID != nil {
		if *in.ParentID == id {
			return nil, ErrCycle
		}
		newParent, err := getTodoTx(tx, *in.ParentID)
		if err != nil {
			return nil, fmt.Errorf("parent %d: %w", *in.ParentID, err)
		}
		if newParent.DeletedAt != nil {
			return nil, fmt.Errorf("parent %d: %w", *in.ParentID, ErrDeleted)
		}
		if err := checkNoCycleTx(tx, id, *in.ParentID); err != nil {
			return nil, err
		}
	}

	if parentChanged {
		oldParentID := todo.ParentID
		todo.ParentID = in.ParentID

		if oldParentID != nil {
			oldParent, err := getTodoTx(tx, *oldParentID)
			if err != nil {
				return nil, err
			}
			if oldParent.ChildMode == model.ChildModeList {
				if err := compactListChildrenTx(tx, *oldParentID, id); err != nil {
					return nil, err
				}
			}
		}

		if in.ParentID != nil {
			newParent, err := getTodoTx(tx, *in.ParentID)
			if err != nil {
				return nil, err
			}
			if newParent.ChildMode == model.ChildModeList {
				count, err := countActiveChildrenTx(tx, newParent.ID)
				if err != nil {
					return nil, err
				}
				pos := count + 1
				if in.Position != nil {
					if *in.Position < 1 {
						return nil, fmt.Errorf("%w: position must be >= 1", ErrInvalidInput)
					}
					pos = *in.Position
					if pos > count+1 {
						pos = count + 1
					}
					if _, err := tx.Exec(
						`UPDATE todos SET position = position + 1 WHERE parent_id = ? AND deleted_at IS NULL AND position >= ?`,
						newParent.ID, pos,
					); err != nil {
						return nil, err
					}
				}
				todo.Position = pos
			} else {
				if in.Position != nil {
					return nil, fmt.Errorf("%w: position is only valid when parent has child mode 'list'", ErrInvalidInput)
				}
				todo.Position = 0
			}
		} else {
			if in.Position != nil {
				return nil, fmt.Errorf("%w: position is only valid when parent has child mode 'list'", ErrInvalidInput)
			}
			todo.Position = 0
		}
	} else if in.Position != nil {
		if todo.ParentID == nil {
			return nil, fmt.Errorf("%w: position is only valid when parent has child mode 'list'", ErrInvalidInput)
		}
		parent, err := getTodoTx(tx, *todo.ParentID)
		if err != nil {
			return nil, err
		}
		if parent.ChildMode != model.ChildModeList {
			return nil, fmt.Errorf("%w: position is only valid when parent has child mode 'list'", ErrInvalidInput)
		}
		if *in.Position < 1 {
			return nil, fmt.Errorf("%w: position must be >= 1", ErrInvalidInput)
		}
		newPos, err := reorderSiblingTx(tx, parent.ID, id, *in.Position)
		if err != nil {
			return nil, err
		}
		todo.Position = newPos
	}

	if in.ChildMode != nil && oldMode != todo.ChildMode {
		if todo.ChildMode == model.ChildModeList {
			if err := assignListPositionsByCreatedTx(tx, id); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(`UPDATE todos SET position = 0 WHERE parent_id = ? AND deleted_at IS NULL`, id); err != nil {
				return nil, err
			}
		}
	}

	nowStr := formatTime(time.Now().UTC())
	var parentVal interface{}
	if todo.ParentID != nil {
		parentVal = *todo.ParentID
	}
	var deadlineVal interface{}
	if todo.Deadline != nil {
		deadlineVal = formatTime(*todo.Deadline)
	}
	var completedVal interface{}
	if todo.CompletedAt != nil {
		completedVal = formatTime(*todo.CompletedAt)
	}
	if _, err := tx.Exec(
		`UPDATE todos SET topic = ?, description = ?, parent_id = ?, child_mode = ?, position = ?, priority = ?, status = ?, deadline = ?, completed_at = ?, updated_at = ? WHERE id = ?`,
		todo.Topic, todo.Description, parentVal, todo.ChildMode, todo.Position, todo.Priority, todo.Status, deadlineVal, completedVal, nowStr, id,
	); err != nil {
		return nil, err
	}

	updated, err := getTodoTx(tx, id)
	if err != nil {
		return nil, err
	}
	if err := recordUpdateHistoryTx(tx, s.cfg, &before, updated, defaultActor(), nowStr); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// MarkDone marks an active todo as done. Returns (todo, changed, err).
func (s *Store) MarkDone(id int64) (*model.Todo, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, id); err != nil {
			return nil, false, err
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return nil, false, err
	}
	if todo.DeletedAt != nil {
		return nil, false, ErrDeleted
	}
	if s.cfg.IsDoneStatus(todo.Status) {
		return todo, false, nil
	}

	oldStatus := todo.Status
	nowStr := formatTime(time.Now().UTC())
	if _, err := tx.Exec(
		`UPDATE todos SET status = ?, completed_at = ?, updated_at = ? WHERE id = ?`,
		s.cfg.DoneStatus(), nowStr, nowStr, id,
	); err != nil {
		return nil, false, err
	}

	updated, err := getTodoTx(tx, id)
	if err != nil {
		return nil, false, err
	}
	if err := recordStatusHistoryTx(tx, updated, oldStatus, updated.Status, defaultActor(), nowStr); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return updated, true, nil
}

// Reopen reopens a completed todo. Returns (todo, changed, err).
func (s *Store) Reopen(id int64) (*model.Todo, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, id); err != nil {
			return nil, false, err
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return nil, false, err
	}
	if todo.DeletedAt != nil {
		return nil, false, ErrDeleted
	}
	targetStatus := s.cfg.DefaultStatus()
	if !s.cfg.IsDoneStatus(todo.Status) && todo.Status == targetStatus {
		return todo, false, nil
	}

	oldStatus := todo.Status
	nowStr := formatTime(time.Now().UTC())
	if _, err := tx.Exec(
		`UPDATE todos SET status = ?, completed_at = NULL, updated_at = ? WHERE id = ?`,
		targetStatus, nowStr, id,
	); err != nil {
		return nil, false, err
	}

	updated, err := getTodoTx(tx, id)
	if err != nil {
		return nil, false, err
	}
	if err := recordStatusHistoryTx(tx, updated, oldStatus, updated.Status, defaultActor(), nowStr); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return updated, true, nil
}

// AddNote appends a timestamped note to an active todo.
func (s *Store) AddNote(todoID int64, content string) (*model.Note, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: note content cannot be empty", ErrInvalidInput)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return nil, err
		}
	}

	todo, err := getTodoTx(tx, todoID)
	if err != nil {
		return nil, err
	}
	if todo.DeletedAt != nil {
		return nil, ErrDeleted
	}

	now := time.Now().UTC()
	nowStr := formatTime(now)
	res, err := tx.Exec(
		`INSERT INTO notes (todo_id, content, created_at) VALUES (?, ?, ?)`,
		todoID, trimmed, nowStr,
	)
	if err != nil {
		return nil, err
	}
	noteID, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE todos SET updated_at = ? WHERE id = ?`, nowStr, todoID); err != nil {
		return nil, err
	}
	if err := recordNoteHistoryTx(tx, todo, trimmed, defaultActor(), nowStr); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	createdAt, _ := parseTime(nowStr)
	return &model.Note{
		ID:        noteID,
		TodoID:    todoID,
		Content:   trimmed,
		CreatedAt: createdAt,
	}, nil
}

// ListNotes returns all notes for a todo in exact chronological append order.
func (s *Store) ListNotes(todoID int64) ([]*model.Note, error) {
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return nil, err
		}
		rows, err := tx.Query(
			`SELECT id, todo_id, content, created_at FROM notes WHERE todo_id = ? ORDER BY id ASC`,
			todoID,
		)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		return scanNoteRows(rows)
	}

	rows, err := s.db.Query(
		`SELECT id, todo_id, content, created_at FROM notes WHERE todo_id = ? ORDER BY id ASC`,
		todoID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanNoteRows(rows)
}

func scanNoteRows(rows *sql.Rows) ([]*model.Note, error) {
	var notes []*model.Note
	for rows.Next() {
		var n model.Note
		var createdStr string
		if err := rows.Scan(&n.ID, &n.TodoID, &n.Content, &createdStr); err != nil {
			return nil, err
		}
		t, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse note created_at: %w", err)
		}
		n.CreatedAt = t
		notes = append(notes, &n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return notes, nil
}

// NoteSummaries returns per-todo note counts and latest note timestamps.
func (s *Store) NoteSummaries() (map[int64]model.NoteSummary, error) {
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireScopeRootTx(tx, *s.scopeRoot); err != nil {
			return nil, err
		}
		rows, err := tx.Query(subtreeCTESQL+`
			SELECT n.todo_id, agg.cnt, n.created_at
			FROM (
				SELECT todo_id, COUNT(*) AS cnt, MAX(id) AS max_id
				FROM notes
				WHERE todo_id IN (SELECT id FROM subtree)
				GROUP BY todo_id
			) agg
			JOIN notes n ON n.id = agg.max_id
		`, *s.scopeRoot)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		return scanNoteSummaryRows(rows)
	}

	rows, err := s.db.Query(`
		SELECT n.todo_id, agg.cnt, n.created_at
		FROM (SELECT todo_id, COUNT(*) AS cnt, MAX(id) AS max_id FROM notes GROUP BY todo_id) agg
		JOIN notes n ON n.id = agg.max_id
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return scanNoteSummaryRows(rows)
}

func scanNoteSummaryRows(rows *sql.Rows) (map[int64]model.NoteSummary, error) {
	summaries := make(map[int64]model.NoteSummary)
	for rows.Next() {
		var todoID int64
		var cnt int
		var createdStr string
		if err := rows.Scan(&todoID, &cnt, &createdStr); err != nil {
			return nil, err
		}
		lastAt, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse note created_at: %w", err)
		}
		summaries[todoID] = model.NoteSummary{
			Count:      cnt,
			LastNoteAt: lastAt,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return summaries, nil
}

func setMetadataTx(q sqlQuerier, todoID int64, key, value string) error {
	if key == "" {
		return fmt.Errorf("%w: metadata key cannot be empty", ErrInvalidInput)
	}
	todo, err := getTodoTx(q, todoID)
	if err != nil {
		return err
	}
	if todo.DeletedAt != nil {
		return ErrDeleted
	}
	if _, err := q.Exec(
		`INSERT INTO todo_metadata (todo_id, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(todo_id, key) DO UPDATE SET value = excluded.value`,
		todoID, key, value,
	); err != nil {
		return err
	}
	return nil
}

func getMetadataTx(q sqlQuerier, todoID int64, key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("%w: metadata key cannot be empty", ErrInvalidInput)
	}
	if _, err := getTodoTx(q, todoID); err != nil {
		return "", err
	}
	var value string
	err := q.QueryRow(
		`SELECT value FROM todo_metadata WHERE todo_id = ? AND key = ?`,
		todoID, key,
	).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %q on todo #%d", ErrMetadataNotFound, key, todoID)
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func listMetadataTx(q sqlQuerier, todoID int64) ([]model.MetadataEntry, error) {
	if _, err := getTodoTx(q, todoID); err != nil {
		return nil, err
	}
	rows, err := q.Query(
		`SELECT key, value FROM todo_metadata WHERE todo_id = ? ORDER BY key COLLATE BINARY ASC`,
		todoID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	entries := []model.MetadataEntry{}
	for rows.Next() {
		var e model.MetadataEntry
		if err := rows.Scan(&e.Key, &e.Value); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func removeMetadataTx(q sqlQuerier, todoID int64, key string) error {
	if key == "" {
		return fmt.Errorf("%w: metadata key cannot be empty", ErrInvalidInput)
	}
	todo, err := getTodoTx(q, todoID)
	if err != nil {
		return err
	}
	if todo.DeletedAt != nil {
		return ErrDeleted
	}
	res, err := q.Exec(
		`DELETE FROM todo_metadata WHERE todo_id = ? AND key = ?`,
		todoID, key,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("%w: %q on todo #%d", ErrMetadataNotFound, key, todoID)
	}
	return nil
}

// SetMetadata sets or replaces a case-sensitive nonempty metadata key on an active todo
// without modifying any other metadata keys or todo fields.
func (s *Store) SetMetadata(todoID int64, key, value string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return err
		}
	}
	if err := setMetadataTx(tx, todoID, key, value); err != nil {
		return err
	}
	return tx.Commit()
}

// GetMetadata retrieves the value of a single metadata key on a todo (including soft-deleted todos).
func (s *Store) GetMetadata(todoID int64, key string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return "", err
		}
	}
	return getMetadataTx(tx, todoID, key)
}

// ListMetadata returns all metadata entries for a todo ordered deterministically by key (binary/UTF-8 order).
func (s *Store) ListMetadata(todoID int64) ([]model.MetadataEntry, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return nil, err
		}
	}
	return listMetadataTx(tx, todoID)
}

// RemoveMetadata removes a single metadata key from an active todo without modifying other keys or todo fields.
func (s *Store) RemoveMetadata(todoID int64, key string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		if err := requireInSubtreeTx(tx, *s.scopeRoot, todoID); err != nil {
			return err
		}
	}
	if err := removeMetadataTx(tx, todoID, key); err != nil {
		return err
	}
	return tx.Commit()
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func deleteFilterClause(alias string, filter model.ListFilter) string {
	col := "deleted_at"
	if alias != "" {
		col = alias + ".deleted_at"
	}
	if filter.OnlyDeleted {
		return col + " IS NOT NULL"
	}
	if !filter.IncludeDeleted {
		return col + " IS NULL"
	}
	return ""
}

// Search finds todos matching query across topic, description, and notes.
func (s *Store) Search(query string, filter model.ListFilter) (map[int64]*model.SearchMatch, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: search query cannot be empty", ErrInvalidInput)
	}

	pattern := escapeLikePattern(trimmed)
	qLower := strings.ToLower(trimmed)
	matches := make(map[int64]*model.SearchMatch)

	ensureMatch := func(todoID int64) *model.SearchMatch {
		if m, ok := matches[todoID]; ok {
			return m
		}
		m := &model.SearchMatch{TodoID: todoID}
		matches[todoID] = m
		return m
	}

	todoQuery := `SELECT id, topic, description FROM todos WHERE (LOWER(topic) LIKE LOWER(?) ESCAPE '\' OR LOWER(description) LIKE LOWER(?) ESCAPE '\')`
	todoArgs := []interface{}{pattern, pattern}
	if s.scopeRoot != nil {
		tx, err := s.db.Begin()
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		if err := requireScopeRootTx(tx, *s.scopeRoot); err != nil {
			return nil, err
		}

		todoQuery = subtreeCTESQL + `SELECT id, topic, description FROM todos WHERE id IN (SELECT id FROM subtree) AND (LOWER(topic) LIKE LOWER(?) ESCAPE '\' OR LOWER(description) LIKE LOWER(?) ESCAPE '\')`
		todoArgs = []interface{}{*s.scopeRoot, pattern, pattern}
		if clause := deleteFilterClause("", filter); clause != "" {
			todoQuery += " AND " + clause
		}
		rows, err := tx.Query(todoQuery, todoArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var topic, desc string
			if err := rows.Scan(&id, &topic, &desc); err != nil {
				_ = rows.Close()
				return nil, err
			}
			m := ensureMatch(id)
			m.MatchedTopic = strings.Contains(strings.ToLower(topic), qLower)
			m.MatchedDescription = strings.Contains(strings.ToLower(desc), qLower)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()

		noteQuery := subtreeCTESQL + `SELECT n.id, n.todo_id, n.content, n.created_at FROM notes n JOIN todos t ON t.id = n.todo_id WHERE t.id IN (SELECT id FROM subtree) AND LOWER(n.content) LIKE LOWER(?) ESCAPE '\'`
		if clause := deleteFilterClause("t", filter); clause != "" {
			noteQuery += " AND " + clause
		}
		noteQuery += " ORDER BY n.id ASC"

		noteRows, err := tx.Query(noteQuery, *s.scopeRoot, pattern)
		if err != nil {
			return nil, err
		}
		defer func() { _ = noteRows.Close() }()

		for noteRows.Next() {
			var n model.Note
			var createdStr string
			if err := noteRows.Scan(&n.ID, &n.TodoID, &n.Content, &createdStr); err != nil {
				return nil, err
			}
			createdAt, err := parseTime(createdStr)
			if err != nil {
				return nil, fmt.Errorf("parse note created_at: %w", err)
			}
			n.CreatedAt = createdAt
			m := ensureMatch(n.TodoID)
			m.MatchedNotes = append(m.MatchedNotes, &n)
		}
		if err := noteRows.Err(); err != nil {
			return nil, err
		}
		return matches, nil
	}

	if clause := deleteFilterClause("", filter); clause != "" {
		todoQuery += " AND " + clause
	}
	rows, err := s.db.Query(todoQuery, todoArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var topic, desc string
		if err := rows.Scan(&id, &topic, &desc); err != nil {
			_ = rows.Close()
			return nil, err
		}
		m := ensureMatch(id)
		m.MatchedTopic = strings.Contains(strings.ToLower(topic), qLower)
		m.MatchedDescription = strings.Contains(strings.ToLower(desc), qLower)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	noteQuery := `SELECT n.id, n.todo_id, n.content, n.created_at FROM notes n JOIN todos t ON t.id = n.todo_id WHERE LOWER(n.content) LIKE LOWER(?) ESCAPE '\'`
	if clause := deleteFilterClause("t", filter); clause != "" {
		noteQuery += " AND " + clause
	}
	noteQuery += " ORDER BY n.id ASC"

	noteRows, err := s.db.Query(noteQuery, pattern)
	if err != nil {
		return nil, err
	}
	defer func() { _ = noteRows.Close() }()

	for noteRows.Next() {
		var n model.Note
		var createdStr string
		if err := noteRows.Scan(&n.ID, &n.TodoID, &n.Content, &createdStr); err != nil {
			return nil, err
		}
		createdAt, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse note created_at: %w", err)
		}
		n.CreatedAt = createdAt
		m := ensureMatch(n.TodoID)
		m.MatchedNotes = append(m.MatchedNotes, &n)
	}
	if err := noteRows.Err(); err != nil {
		return nil, err
	}

	return matches, nil
}

// SoftDelete marks a todo and all of its active descendants as soft-deleted.
// Returns the total number of items soft-deleted.
func (s *Store) SoftDelete(id int64) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireInSubtreeTx(tx, rootID, id); err != nil {
			return 0, err
		}
		if id == rootID {
			return 0, fmt.Errorf("%w: cannot remove subtree root #%d", ErrOutOfScope, rootID)
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return 0, err
	}
	if todo.DeletedAt != nil {
		return 0, ErrDeleted
	}

	ids, err := collectActiveSubtreeIDsTx(tx, id)
	if err != nil {
		return 0, err
	}

	todos, err := fetchTodosByIDsTx(tx, ids)
	if err != nil {
		return 0, err
	}

	nowStr := formatTime(time.Now().UTC())
	for _, targetID := range ids {
		if _, err := tx.Exec(
			`UPDATE todos SET deleted_at = ?, updated_at = ? WHERE id = ?`,
			nowStr, nowStr, targetID,
		); err != nil {
			return 0, err
		}
	}

	if todo.ParentID != nil {
		parent, err := getTodoTx(tx, *todo.ParentID)
		if err != nil {
			return 0, err
		}
		if parent.ChildMode == model.ChildModeList {
			if err := compactListChildrenTx(tx, parent.ID, 0); err != nil {
				return 0, err
			}
		}
	}

	if err := recordBatchLifecycleHistoryTx(tx, todos, model.HistoryEventDelete, "soft-deleted", defaultActor(), nowStr); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// Restore restores a soft-deleted todo and any descendants deleted in the same batch.
// Returns the total number of items restored.
func (s *Store) Restore(id int64) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireInSubtreeTx(tx, rootID, id); err != nil {
			return 0, err
		}
		if id == rootID {
			return 0, fmt.Errorf("%w: cannot restore subtree root #%d", ErrOutOfScope, rootID)
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return 0, err
	}
	if todo.DeletedAt == nil {
		return 0, ErrNotDeleted
	}

	var parent *model.Todo
	if todo.ParentID != nil {
		parent, err = getTodoTx(tx, *todo.ParentID)
		if err != nil {
			return 0, err
		}
		if parent.DeletedAt != nil {
			return 0, fmt.Errorf("%w: parent %d must be restored first", ErrDeleted, parent.ID)
		}
	}

	batchTs := formatTime(*todo.DeletedAt)
	ids, err := collectDeletedBatchSubtreeIDsTx(tx, id, batchTs)
	if err != nil {
		return 0, err
	}

	todos, err := fetchTodosByIDsTx(tx, ids)
	if err != nil {
		return 0, err
	}

	nowStr := formatTime(time.Now().UTC())
	for _, targetID := range ids {
		if _, err := tx.Exec(
			`UPDATE todos SET deleted_at = NULL, updated_at = ? WHERE id = ?`,
			nowStr, targetID,
		); err != nil {
			return 0, err
		}
	}

	if parent != nil && parent.ChildMode == model.ChildModeList {
		maxPos, err := maxActiveChildPositionTx(tx, parent.ID, id)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE todos SET position = ? WHERE id = ?`, maxPos+1, id); err != nil {
			return 0, err
		}
		if err := compactListChildrenTx(tx, parent.ID, 0); err != nil {
			return 0, err
		}
	}

	if err := recordBatchLifecycleHistoryTx(tx, todos, model.HistoryEventRestore, "restored", defaultActor(), nowStr); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// Purge permanently deletes a todo (active or soft-deleted), cascading to descendants, notes, and metadata.
func (s *Store) Purge(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireInSubtreeTx(tx, rootID, id); err != nil {
			return err
		}
		if id == rootID {
			return fmt.Errorf("%w: cannot purge subtree root #%d", ErrOutOfScope, rootID)
		}
	}

	todo, err := getTodoTx(tx, id)
	if err != nil {
		return err
	}

	if err := recordPurgeHistoryAndAncestorsTx(tx, todo, defaultActor(), formatTime(time.Now().UTC())); err != nil {
		return err
	}

	if _, err := tx.Exec(`DELETE FROM todos WHERE id = ?`, id); err != nil {
		return err
	}

	if todo.DeletedAt == nil && todo.ParentID != nil {
		parent, err := getTodoTx(tx, *todo.ParentID)
		if err == nil && parent.ChildMode == model.ChildModeList {
			if err := compactListChildrenTx(tx, parent.ID, 0); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func checkNoCycleTx(tx sqlQuerier, nodeID, candidateParentID int64) error {
	cur := candidateParentID
	for {
		if cur == nodeID {
			return ErrCycle
		}
		var nextParent sql.NullInt64
		err := tx.QueryRow(`SELECT parent_id FROM todos WHERE id = ?`, cur).Scan(&nextParent)
		if errors.Is(err, sql.ErrNoRows) || !nextParent.Valid {
			return nil
		}
		if err != nil {
			return err
		}
		cur = nextParent.Int64
	}
}

func countActiveChildrenTx(tx sqlQuerier, parentID int64) (int, error) {
	var count int
	err := tx.QueryRow(`SELECT COUNT(*) FROM todos WHERE parent_id = ? AND deleted_at IS NULL`, parentID).Scan(&count)
	return count, err
}

func maxActiveChildPositionTx(tx sqlQuerier, parentID, excludeID int64) (int, error) {
	var maxPos sql.NullInt64
	err := tx.QueryRow(
		`SELECT MAX(position) FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ?`,
		parentID, excludeID,
	).Scan(&maxPos)
	if err != nil {
		return 0, err
	}
	if !maxPos.Valid {
		return 0, nil
	}
	return int(maxPos.Int64), nil
}

func queryIDsTx(tx sqlQuerier, query string, args ...interface{}) ([]int64, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var cid int64
		if err := rows.Scan(&cid); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, cid)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	return ids, nil
}

func assignSequentialPositionsTx(tx sqlQuerier, ids []int64) error {
	for i, cid := range ids {
		if _, err := tx.Exec(`UPDATE todos SET position = ? WHERE id = ?`, i+1, cid); err != nil {
			return err
		}
	}
	return nil
}

func compactListChildrenTx(tx sqlQuerier, parentID, excludeID int64) error {
	ids, err := queryIDsTx(
		tx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ? ORDER BY position ASC, id ASC`,
		parentID, excludeID,
	)
	if err != nil {
		return err
	}
	return assignSequentialPositionsTx(tx, ids)
}

func assignListPositionsByCreatedTx(tx sqlQuerier, parentID int64) error {
	ids, err := queryIDsTx(
		tx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL ORDER BY created_at ASC, id ASC`,
		parentID,
	)
	if err != nil {
		return err
	}
	return assignSequentialPositionsTx(tx, ids)
}

func reorderSiblingTx(tx sqlQuerier, parentID, targetID int64, desiredPos int) (int, error) {
	others, err := queryIDsTx(
		tx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ? ORDER BY position ASC, id ASC`,
		parentID, targetID,
	)
	if err != nil {
		return 0, err
	}

	total := len(others) + 1
	pos := desiredPos
	if pos > total {
		pos = total
	}
	if pos < 1 {
		pos = 1
	}

	ordered := make([]int64, 0, total)
	inserted := false
	for i, cid := range others {
		if i+1 == pos {
			ordered = append(ordered, targetID)
			inserted = true
		}
		ordered = append(ordered, cid)
	}
	if !inserted {
		ordered = append(ordered, targetID)
	}

	if err := assignSequentialPositionsTx(tx, ordered); err != nil {
		return 0, err
	}
	return pos, nil
}

func collectSubtreeIDsTx(tx sqlQuerier, rootID int64, whereClause string, extraArgs ...interface{}) ([]int64, error) {
	result := []int64{rootID}
	queue := []int64{rootID}
	query := `SELECT id FROM todos WHERE parent_id = ? AND ` + whereClause
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		args := make([]interface{}, 0, 1+len(extraArgs))
		args = append(args, cur)
		args = append(args, extraArgs...)
		childIDs, err := queryIDsTx(tx, query, args...)
		if err != nil {
			return nil, err
		}
		result = append(result, childIDs...)
		queue = append(queue, childIDs...)
	}
	return result, nil
}

func collectActiveSubtreeIDsTx(tx sqlQuerier, rootID int64) ([]int64, error) {
	return collectSubtreeIDsTx(tx, rootID, `deleted_at IS NULL`)
}

func collectDeletedBatchSubtreeIDsTx(tx sqlQuerier, rootID int64, batchTs string) ([]int64, error) {
	return collectSubtreeIDsTx(tx, rootID, `deleted_at = ?`, batchTs)
}
