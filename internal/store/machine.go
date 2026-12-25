package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"todo/internal/model"
)

// Machine error codes aligned with structured API consumers.
const (
	CodeInvalidParams      = "INVALID_PARAMS"
	CodeNotFound           = "NOT_FOUND"
	CodeForbidden          = "FORBIDDEN"
	CodePreconditionFailed = "PRECONDITION_FAILED"
	CodeInternal           = "INTERNAL"
)

// MachineError represents a structured error returned by machine operations.
type MachineError struct {
	Code    string
	Message string
}

func (e *MachineError) Error() string {
	return e.Message
}

func machineErr(code, format string, args ...any) error {
	return &MachineError{
		Code:    code,
		Message: fmt.Sprintf(format, args...),
	}
}

// MachineScope defines multi-subtree visibility for a single machine operation.
type MachineScope struct {
	FullAccess bool
	RootIDs    []int64
}

// MachineGuard defines transactional preconditions enforced inside BEGIN IMMEDIATE.
type MachineGuard struct {
	ExpectedUserVersion *int64
	ProtectedRootIDs    []int64
	EnforceEditableIDs  bool
	EditableIDs         []int64
}

// MachineParentSummary is the parent reference returned by MachineShow.
type MachineParentSummary struct {
	ID        int64
	Topic     string
	ChildMode string
}

// MachineShowResult holds the structured output of MachineShow.
type MachineShowResult struct {
	Todo        *model.Todo
	Parent      *MachineParentSummary
	IsScopeRoot bool
	Children    []*model.Todo
	Notes       []*model.Note
}

type resolvedMachineScope struct {
	fullAccess       bool
	effectiveRootIDs []int64
	effectiveRootSet map[int64]bool
	allowedIDs       map[int64]bool
	protectedSet     map[int64]bool
	enforceEditable  bool
	editableSet      map[int64]bool
}

func (s *Store) withConnTx(immediate bool, fn func(ctx context.Context, conn *sql.Conn) error) error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	beginSQL := "BEGIN"
	if immediate {
		beginSQL = "BEGIN IMMEDIATE"
	}
	if _, err := conn.ExecContext(ctx, beginSQL); err != nil {
		return err
	}

	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()

	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func checkUserVersionConn(ctx context.Context, conn *sql.Conn, expected *int64) error {
	if expected == nil {
		return nil
	}
	var actual int64
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&actual); err != nil {
		return err
	}
	if actual != *expected {
		return machineErr(CodePreconditionFailed, "database scope version changed (expected %d, got %d)", *expected, actual)
	}
	return nil
}

func resolveMachineScopeConn(ctx context.Context, conn *sql.Conn, scope MachineScope, guard MachineGuard) (*resolvedMachineScope, error) {
	if err := checkUserVersionConn(ctx, conn, guard.ExpectedUserVersion); err != nil {
		return nil, err
	}

	rs := &resolvedMachineScope{
		fullAccess:       scope.FullAccess,
		effectiveRootSet: make(map[int64]bool),
		protectedSet:     make(map[int64]bool, len(guard.ProtectedRootIDs)),
		enforceEditable:  guard.EnforceEditableIDs,
		editableSet:      make(map[int64]bool, len(guard.EditableIDs)),
	}
	for _, id := range guard.ProtectedRootIDs {
		rs.protectedSet[id] = true
	}
	for _, id := range guard.EditableIDs {
		rs.editableSet[id] = true
	}

	if scope.FullAccess {
		return rs, nil
	}

	rs.allowedIDs = make(map[int64]bool)
	if len(scope.RootIDs) == 0 {
		return rs, nil
	}

	// Verify which requested roots exist and collect their union of subtrees.
	existingRoots := make([]int64, 0, len(scope.RootIDs))
	rootSet := make(map[int64]bool, len(scope.RootIDs))
	for _, rid := range scope.RootIDs {
		if rid <= 0 || rootSet[rid] {
			continue
		}
		var one int
		err := conn.QueryRowContext(ctx, `SELECT 1 FROM todos WHERE id = ?`, rid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rootSet[rid] = true
		existingRoots = append(existingRoots, rid)
	}
	if len(existingRoots) == 0 {
		return rs, nil
	}

	allowed, err := collectSubtreeIDsMultiConn(ctx, conn, existingRoots)
	if err != nil {
		return nil, err
	}
	rs.allowedIDs = allowed

	for _, rid := range existingRoots {
		hasAnc, err := hasAncestorInSetConn(ctx, conn, rid, rootSet)
		if err != nil {
			return nil, err
		}
		if !hasAnc {
			rs.effectiveRootIDs = append(rs.effectiveRootIDs, rid)
			rs.effectiveRootSet[rid] = true
		}
	}
	return rs, nil
}

func collectSubtreeIDsMultiConn(ctx context.Context, conn *sql.Conn, rootIDs []int64) (map[int64]bool, error) {
	out := make(map[int64]bool)
	if len(rootIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(rootIDs))
	args := make([]any, len(rootIDs))
	for i, id := range rootIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(`WITH RECURSIVE sub(id) AS (
		SELECT id FROM todos WHERE id IN (%s)
		UNION ALL
		SELECT t.id FROM todos t JOIN sub s ON t.parent_id = s.id
	) SELECT DISTINCT id FROM sub`, strings.Join(placeholders, ", "))

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func hasAncestorInSetConn(ctx context.Context, conn *sql.Conn, todoID int64, set map[int64]bool) (bool, error) {
	cur := todoID
	visited := make(map[int64]bool)
	for !visited[cur] {
		visited[cur] = true
		var parentID sql.NullInt64
		err := conn.QueryRowContext(ctx, `SELECT parent_id FROM todos WHERE id = ?`, cur).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) || !parentID.Valid {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if set[parentID.Int64] {
			return true, nil
		}
		cur = parentID.Int64
	}
	return false, nil
}

func (rs *resolvedMachineScope) assertInScope(id int64) error {
	if !rs.fullAccess && !rs.allowedIDs[id] {
		return machineErr(CodeNotFound, "todo #%d not found", id)
	}
	return nil
}

func (rs *resolvedMachineScope) assertEditable(id int64, action string) error {
	if !rs.enforceEditable {
		return nil
	}
	if !rs.editableSet[id] {
		return machineErr(
			CodeForbidden,
			"todo #%d was not created by this agent or its subtree and cannot be %s (progress updates, notes, and child todos remain permitted)",
			id,
			action,
		)
	}
	return nil
}

func (rs *resolvedMachineScope) projectTodo(t *model.Todo) *model.Todo {
	if rs.fullAccess {
		return t
	}
	if t.ParentID != nil && !rs.allowedIDs[*t.ParentID] {
		cp := *t
		cp.ParentID = nil
		cp.Position = 0
		return &cp
	}
	return t
}

func getTodoConn(ctx context.Context, conn *sql.Conn, id int64) (*model.Todo, error) {
	row := conn.QueryRowContext(ctx, `SELECT `+todoSelectCols+` FROM todos WHERE id = ?`, id)
	t, err := scanTodo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, machineErr(CodeNotFound, "todo #%d not found", id)
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

func assertCanShiftListSiblingsConn(ctx context.Context, conn *sql.Conn, rs *resolvedMachineScope, parentID int64, minPos int, excludeID int64, action string) error {
	if !rs.enforceEditable {
		return nil
	}
	rows, err := conn.QueryContext(
		ctx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND position >= ? AND id != ? ORDER BY position ASC, id ASC`,
		parentID, minPos, excludeID,
	)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := rs.assertEditable(id, action); err != nil {
			return err
		}
	}
	return nil
}

func countActiveChildrenConn(ctx context.Context, conn *sql.Conn, parentID int64) (int, error) {
	var cnt int
	err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM todos WHERE parent_id = ? AND deleted_at IS NULL`, parentID).Scan(&cnt)
	return cnt, err
}

func maxActiveChildPositionConn(ctx context.Context, conn *sql.Conn, parentID, excludeID int64) (int, error) {
	var maxPos sql.NullInt64
	err := conn.QueryRowContext(ctx, `SELECT MAX(position) FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ?`, parentID, excludeID).Scan(&maxPos)
	if err != nil {
		return 0, err
	}
	if !maxPos.Valid {
		return 0, nil
	}
	return int(maxPos.Int64), nil
}

func compactListChildrenConn(ctx context.Context, conn *sql.Conn, parentID, excludeID int64) error {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ? ORDER BY position ASC, id ASC`,
		parentID, excludeID,
	)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := conn.ExecContext(ctx, `UPDATE todos SET position = ? WHERE id = ?`, i+1, id); err != nil {
			return err
		}
	}
	return nil
}

func assignListPositionsByCreatedConn(ctx context.Context, conn *sql.Conn, parentID int64) error {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL ORDER BY created_at ASC, id ASC`,
		parentID,
	)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := conn.ExecContext(ctx, `UPDATE todos SET position = ? WHERE id = ?`, i+1, id); err != nil {
			return err
		}
	}
	return nil
}

func checkNoCycleConn(ctx context.Context, conn *sql.Conn, nodeID, candidateParentID int64) error {
	cur := candidateParentID
	for {
		if cur == nodeID {
			return machineErr(CodeInvalidParams, "parent assignment would create a cycle")
		}
		var parentID sql.NullInt64
		err := conn.QueryRowContext(ctx, `SELECT parent_id FROM todos WHERE id = ?`, cur).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) || !parentID.Valid {
			return nil
		}
		if err != nil {
			return err
		}
		cur = parentID.Int64
	}
}

func collectActiveSubtreeIDsConn(ctx context.Context, conn *sql.Conn, rootID int64) ([]int64, error) {
	rows, err := conn.QueryContext(
		ctx,
		`WITH RECURSIVE sub(id) AS (
			SELECT id FROM todos WHERE id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT t.id FROM todos t JOIN sub s ON t.parent_id = s.id WHERE t.deleted_at IS NULL
		) SELECT id FROM sub`,
		rootID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func collectDeletedBatchSubtreeIDsConn(ctx context.Context, conn *sql.Conn, rootID int64, rawDeletedAt string) ([]int64, error) {
	rows, err := conn.QueryContext(
		ctx,
		`WITH RECURSIVE sub(id) AS (
			SELECT id FROM todos WHERE id = ? AND deleted_at = ?
			UNION ALL
			SELECT t.id FROM todos t JOIN sub s ON t.parent_id = s.id WHERE t.deleted_at = ?
		) SELECT id FROM sub`,
		rootID, rawDeletedAt, rawDeletedAt,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// MachineList lists todos within the given multi-subtree scope, optionally rooted at parentID.
func (s *Store) MachineList(scope MachineScope, guard MachineGuard, parentID *int64, filter model.ListFilter) ([]*model.Todo, error) {
	var out []*model.Todo
	err := s.withConnTx(false, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}

		var subIDs map[int64]bool
		if parentID != nil {
			if err := rs.assertInScope(*parentID); err != nil {
				return err
			}
			target, err := getTodoConn(ctx, conn, *parentID)
			if err != nil {
				return err
			}
			if filter.OnlyDeleted && target.DeletedAt == nil {
				return machineErr(CodeNotFound, "todo #%d is not visible with the current delete filter", *parentID)
			}
			if !filter.IncludeDeleted && !filter.OnlyDeleted && target.DeletedAt != nil {
				return machineErr(CodeNotFound, "todo #%d is not visible with the current delete filter", *parentID)
			}
			subIDs, err = collectSubtreeIDsMultiConn(ctx, conn, []int64{*parentID})
			if err != nil {
				return err
			}
		}

		clause := deleteFilterClause("", filter)
		query := `SELECT ` + todoSelectCols + ` FROM todos`
		if clause != "" {
			query += ` WHERE ` + clause
		}
		query += ` ORDER BY position ASC, id ASC`

		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		todos, err := scanTodoRows(rows)
		if err != nil {
			return err
		}

		out = make([]*model.Todo, 0, len(todos))
		for _, t := range todos {
			if subIDs != nil && !subIDs[t.ID] {
				continue
			}
			if !rs.fullAccess && !rs.allowedIDs[t.ID] {
				continue
			}
			if parentID != nil && t.ID == *parentID {
				cp := *t
				cp.ParentID = nil
				cp.Position = 0
				out = append(out, &cp)
			} else {
				out = append(out, rs.projectTodo(t))
			}
		}
		return nil
	})
	return out, err
}

// MachineNoteSummaries returns note counts and latest timestamps for all in-scope todos.
func (s *Store) MachineNoteSummaries(scope MachineScope, guard MachineGuard) (map[int64]model.NoteSummary, error) {
	var out map[int64]model.NoteSummary
	err := s.withConnTx(false, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, `
			SELECT n.todo_id, agg.cnt, n.created_at
			FROM (SELECT todo_id, COUNT(*) AS cnt, MAX(id) AS max_id FROM notes GROUP BY todo_id) agg
			JOIN notes n ON n.id = agg.max_id`)
		if err != nil {
			return err
		}
		all, err := scanNoteSummaryRows(rows)
		if err != nil {
			return err
		}
		out = make(map[int64]model.NoteSummary, len(all))
		for todoID, sum := range all {
			if !rs.fullAccess && !rs.allowedIDs[todoID] {
				continue
			}
			out[todoID] = sum
		}
		return nil
	})
	return out, err
}

// MachineSearch searches topics, descriptions, and notes within the given multi-subtree scope.
func (s *Store) MachineSearch(scope MachineScope, guard MachineGuard, query string, filter model.ListFilter) (map[int64]*model.SearchMatch, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, machineErr(CodeInvalidParams, "search query cannot be empty")
	}

	var matches map[int64]*model.SearchMatch
	err := s.withConnTx(false, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}

		pattern := escapeLikePattern(trimmed)
		qLower := strings.ToLower(trimmed)
		matches = make(map[int64]*model.SearchMatch)
		ensure := func(todoID int64) *model.SearchMatch {
			m, ok := matches[todoID]
			if !ok {
				m = &model.SearchMatch{TodoID: todoID}
				matches[todoID] = m
			}
			return m
		}

		todoDel := deleteFilterClause("", filter)
		todoSQL := `SELECT id, topic, description FROM todos WHERE (LOWER(topic) LIKE LOWER(?) ESCAPE '\' OR LOWER(description) LIKE LOWER(?) ESCAPE '\')`
		if todoDel != "" {
			todoSQL += ` AND ` + todoDel
		}
		rows, err := conn.QueryContext(ctx, todoSQL, pattern, pattern)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var topic, desc string
			if err := rows.Scan(&id, &topic, &desc); err != nil {
				_ = rows.Close()
				return err
			}
			if !rs.fullAccess && !rs.allowedIDs[id] {
				continue
			}
			m := ensure(id)
			m.MatchedTopic = strings.Contains(strings.ToLower(topic), qLower)
			m.MatchedDescription = strings.Contains(strings.ToLower(desc), qLower)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}

		noteDel := deleteFilterClause("t", filter)
		noteSQL := `SELECT n.id, n.todo_id, n.content, n.created_at FROM notes n JOIN todos t ON t.id = n.todo_id WHERE LOWER(n.content) LIKE LOWER(?) ESCAPE '\'`
		if noteDel != "" {
			noteSQL += ` AND ` + noteDel
		}
		noteSQL += ` ORDER BY n.id ASC`
		noteRows, err := conn.QueryContext(ctx, noteSQL, pattern)
		if err != nil {
			return err
		}
		notes, err := scanNoteRows(noteRows)
		if err != nil {
			return err
		}
		for _, n := range notes {
			if !rs.fullAccess && !rs.allowedIDs[n.TodoID] {
				continue
			}
			m := ensure(n.TodoID)
			m.MatchedNotes = append(m.MatchedNotes, n)
		}
		return nil
	})
	return matches, err
}

// MachineShow returns full details, children, and notes of a todo with scope-root redaction.
func (s *Store) MachineShow(scope MachineScope, guard MachineGuard, id int64, includeDeleted bool) (*MachineShowResult, error) {
	var res *MachineShowResult
	err := s.withConnTx(false, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		rawTodo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if rawTodo.DeletedAt != nil && !includeDeleted {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted (pass --deleted to inspect)", id)
		}

		isScopeRoot := !rs.fullAccess && rs.effectiveRootSet[id]
		var parent *MachineParentSummary
		if !isScopeRoot && rawTodo.ParentID != nil {
			if rs.fullAccess || rs.allowedIDs[*rawTodo.ParentID] {
				var pid int64
				var ptopic, pmode string
				err := conn.QueryRowContext(ctx, `SELECT id, topic, child_mode FROM todos WHERE id = ?`, *rawTodo.ParentID).Scan(&pid, &ptopic, &pmode)
				if err == nil {
					parent = &MachineParentSummary{ID: pid, Topic: ptopic, ChildMode: pmode}
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
		}

		childSQL := `SELECT ` + todoSelectCols + ` FROM todos WHERE parent_id = ?`
		if !includeDeleted {
			childSQL += ` AND deleted_at IS NULL`
		}
		childSQL += ` ORDER BY position ASC, id ASC`
		cRows, err := conn.QueryContext(ctx, childSQL, id)
		if err != nil {
			return err
		}
		children, err := scanTodoRows(cRows)
		if err != nil {
			return err
		}

		nRows, err := conn.QueryContext(ctx, `SELECT id, todo_id, content, created_at FROM notes WHERE todo_id = ? ORDER BY id ASC`, id)
		if err != nil {
			return err
		}
		notes, err := scanNoteRows(nRows)
		if err != nil {
			return err
		}

		todo := rawTodo
		if isScopeRoot {
			cp := *rawTodo
			cp.ParentID = nil
			cp.Position = 0
			todo = &cp
		}

		res = &MachineShowResult{
			Todo:        todo,
			Parent:      parent,
			IsScopeRoot: isScopeRoot,
			Children:    children,
			Notes:       notes,
		}
		return nil
	})
	return res, err
}

// MachineCreate creates a new todo inside a BEGIN IMMEDIATE transaction with scope and sibling guards.
func (s *Store) MachineCreate(scope MachineScope, guard MachineGuard, in model.CreateInput) (*model.Todo, error) {
	topic := strings.TrimSpace(in.Topic)
	if topic == "" {
		return nil, machineErr(CodeInvalidParams, "topic cannot be empty")
	}

	childMode := in.ChildMode
	if childMode == "" {
		childMode = s.cfg.DefaultChildMode()
	}
	if err := model.ValidateChildMode(childMode); err != nil {
		return nil, machineErr(CodeInvalidParams, "%v", err)
	}

	priority := in.Priority
	if !s.cfg.ValidPriorityValue(priority) {
		return nil, machineErr(CodeInvalidParams, "invalid priority %d", priority)
	}

	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = s.cfg.DefaultStatus()
	}
	if err := s.cfg.ValidateStatus(status); err != nil {
		return nil, machineErr(CodeInvalidParams, "%v", err)
	}

	var created *model.Todo
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}

		if in.ParentID == nil {
			if !rs.fullAccess {
				return machineErr(CodeInvalidParams, "parent todo ID (-p/--parent) is required for scoped agents")
			}
		} else {
			if err := rs.assertInScope(*in.ParentID); err != nil {
				return err
			}
		}

		var parent *model.Todo
		if in.ParentID != nil {
			parent, err = getTodoConn(ctx, conn, *in.ParentID)
			if err != nil {
				return err
			}
			if parent.DeletedAt != nil {
				return machineErr(CodeInvalidParams, "parent #%d is soft-deleted", *in.ParentID)
			}
		}

		pos := 0
		if parent != nil && parent.ChildMode == model.ChildModeList {
			cnt, err := countActiveChildrenConn(ctx, conn, parent.ID)
			if err != nil {
				return err
			}
			if in.Position == nil {
				pos = cnt + 1
			} else {
				if *in.Position < 1 {
					return machineErr(CodeInvalidParams, "position must be >= 1")
				}
				pos = *in.Position
				if pos > cnt+1 {
					pos = cnt + 1
				}
				if err := assertCanShiftListSiblingsConn(ctx, conn, rs, parent.ID, pos, 0, "reordered"); err != nil {
					return err
				}
				if _, err := conn.ExecContext(
					ctx,
					`UPDATE todos SET position = position + 1 WHERE parent_id = ? AND deleted_at IS NULL AND position >= ?`,
					parent.ID, pos,
				); err != nil {
					return err
				}
			}
		} else if in.Position != nil {
			return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
		}

		nowStr := formatTime(time.Now().UTC())
		var completedAt any
		if s.cfg.IsDoneStatus(status) {
			completedAt = nowStr
		}
		var deadline any
		if in.Deadline != nil {
			deadline = formatTime(*in.Deadline)
		}
		var parentArg any
		if parent != nil {
			parentArg = parent.ID
		}

		res, err := conn.ExecContext(
			ctx,
			`INSERT INTO todos (topic, description, parent_id, child_mode, position, priority, status, deadline, completed_at, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			topic, in.Description, parentArg, childMode, pos, priority, status, deadline, completedAt, nowStr, nowStr,
		)
		if err != nil {
			return err
		}
		createdID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		created, err = getTodoConn(ctx, conn, createdID)
		return err
	})
	return created, err
}

// MachineUpdate updates a todo inside a BEGIN IMMEDIATE transaction with scope, protected-root, and provenance guards.
func (s *Store) MachineUpdate(scope MachineScope, guard MachineGuard, id int64, in model.UpdateInput) (*model.Todo, error) {
	var updated *model.Todo
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", id)
		}

		isStructuralOrSpecEdit := in.Topic != nil ||
			in.Description != nil ||
			in.Priority != nil ||
			in.SetDeadline ||
			in.SetParent ||
			in.Position != nil ||
			in.ChildMode != nil

		if !rs.fullAccess && rs.protectedSet[id] && isStructuralOrSpecEdit {
			return machineErr(
				CodeForbidden,
				"todo #%d is assigned to this agent; cannot modify its topic, description, priority, deadline, child mode, parent, or position (add notes, update status, or add child todos instead)",
				id,
			)
		}
		if isStructuralOrSpecEdit {
			if err := rs.assertEditable(id, "modified"); err != nil {
				return err
			}
		}

		if in.Topic != nil {
			trimmed := strings.TrimSpace(*in.Topic)
			if trimmed == "" {
				return machineErr(CodeInvalidParams, "topic cannot be empty")
			}
			todo.Topic = trimmed
		}
		if in.Description != nil {
			todo.Description = *in.Description
		}
		if in.Priority != nil {
			if !s.cfg.ValidPriorityValue(*in.Priority) {
				return machineErr(CodeInvalidParams, "invalid priority %d", *in.Priority)
			}
			todo.Priority = *in.Priority
		}
		if in.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*in.Status))
			if err := s.cfg.ValidateStatus(st); err != nil {
				return machineErr(CodeInvalidParams, "%v", err)
			}
			todo.Status = st
			if s.cfg.IsDoneStatus(st) {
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

		oldMode := todo.ChildMode
		if in.ChildMode != nil {
			if err := model.ValidateChildMode(*in.ChildMode); err != nil {
				return machineErr(CodeInvalidParams, "%v", err)
			}
			todo.ChildMode = *in.ChildMode
		}

		targetParentID := todo.ParentID
		if in.SetParent {
			targetParentID = in.ParentID
		}
		parentChanged := in.SetParent && !equalInt64Ptr(targetParentID, todo.ParentID)

		if in.SetParent {
			if targetParentID == nil {
				if !rs.fullAccess {
					return machineErr(CodeForbidden, "scoped agents cannot move todos to global root")
				}
			} else {
				if err := rs.assertInScope(*targetParentID); err != nil {
					return err
				}
				if *targetParentID == id {
					return machineErr(CodeInvalidParams, "parent assignment would create a cycle")
				}
				newParent, err := getTodoConn(ctx, conn, *targetParentID)
				if err != nil {
					return err
				}
				if newParent.DeletedAt != nil {
					return machineErr(CodeInvalidParams, "parent #%d is soft-deleted", *targetParentID)
				}
				if err := checkNoCycleConn(ctx, conn, id, *targetParentID); err != nil {
					return err
				}
			}
		}

		if parentChanged {
			oldParentID := todo.ParentID
			oldPosition := todo.Position
			todo.ParentID = targetParentID

			if oldParentID != nil {
				oldParent, err := getTodoConn(ctx, conn, *oldParentID)
				if err != nil {
					return err
				}
				if oldParent.ChildMode == model.ChildModeList {
					if err := assertCanShiftListSiblingsConn(ctx, conn, rs, *oldParentID, oldPosition+1, id, "reordered"); err != nil {
						return err
					}
					if err := compactListChildrenConn(ctx, conn, *oldParentID, id); err != nil {
						return err
					}
				}
			}

			if targetParentID != nil {
				newParent, err := getTodoConn(ctx, conn, *targetParentID)
				if err != nil {
					return err
				}
				if newParent.ChildMode == model.ChildModeList {
					cnt, err := countActiveChildrenConn(ctx, conn, newParent.ID)
					if err != nil {
						return err
					}
					pos := cnt + 1
					if in.Position != nil {
						if *in.Position < 1 {
							return machineErr(CodeInvalidParams, "position must be >= 1")
						}
						pos = *in.Position
						if pos > cnt+1 {
							pos = cnt + 1
						}
						if err := assertCanShiftListSiblingsConn(ctx, conn, rs, newParent.ID, pos, id, "reordered"); err != nil {
							return err
						}
						if _, err := conn.ExecContext(
							ctx,
							`UPDATE todos SET position = position + 1 WHERE parent_id = ? AND deleted_at IS NULL AND position >= ?`,
							newParent.ID, pos,
						); err != nil {
							return err
						}
					}
					todo.Position = pos
				} else {
					if in.Position != nil {
						return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
					}
					todo.Position = 0
				}
			} else {
				if in.Position != nil {
					return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
				}
				todo.Position = 0
			}
		} else if in.Position != nil {
			if todo.ParentID == nil {
				return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
			}
			parent, err := getTodoConn(ctx, conn, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode != model.ChildModeList {
				return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
			}
			if *in.Position < 1 {
				return machineErr(CodeInvalidParams, "position must be >= 1")
			}
			newPos, err := reorderSiblingConn(ctx, conn, rs, parent.ID, id, *in.Position)
			if err != nil {
				return err
			}
			todo.Position = newPos
		}

		if in.ChildMode != nil && oldMode != todo.ChildMode {
			if rs.enforceEditable {
				rows, err := conn.QueryContext(ctx, `SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL`, id)
				if err != nil {
					return err
				}
				var childIDs []int64
				for rows.Next() {
					var cid int64
					if err := rows.Scan(&cid); err != nil {
						_ = rows.Close()
						return err
					}
					childIDs = append(childIDs, cid)
				}
				if err := rows.Close(); err != nil {
					return err
				}
				if err := rows.Err(); err != nil {
					return err
				}
				for _, cid := range childIDs {
					if err := rs.assertEditable(cid, "reordered"); err != nil {
						return err
					}
				}
			}
			if todo.ChildMode == model.ChildModeList {
				if err := assignListPositionsByCreatedConn(ctx, conn, id); err != nil {
					return err
				}
			} else {
				if _, err := conn.ExecContext(ctx, `UPDATE todos SET position = 0 WHERE parent_id = ? AND deleted_at IS NULL`, id); err != nil {
					return err
				}
			}
		}

		nowStr := formatTime(time.Now().UTC())
		var parentArg any
		if todo.ParentID != nil {
			parentArg = *todo.ParentID
		}
		var deadlineArg any
		if todo.Deadline != nil {
			deadlineArg = formatTime(*todo.Deadline)
		}
		var completedArg any
		if todo.CompletedAt != nil {
			completedArg = formatTime(*todo.CompletedAt)
		}

		if _, err := conn.ExecContext(
			ctx,
			`UPDATE todos
			 SET topic = ?, description = ?, parent_id = ?, child_mode = ?, position = ?, priority = ?, status = ?, deadline = ?, completed_at = ?, updated_at = ?
			 WHERE id = ?`,
			todo.Topic, todo.Description, parentArg, todo.ChildMode, todo.Position, todo.Priority, todo.Status, deadlineArg, completedArg, nowStr, id,
		); err != nil {
			return err
		}

		refreshed, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		updated = rs.projectTodo(refreshed)
		return nil
	})
	return updated, err
}

func reorderSiblingConn(ctx context.Context, conn *sql.Conn, rs *resolvedMachineScope, parentID, targetID int64, desiredPos int) (int, error) {
	type sib struct {
		id      int64
		prevPos int
	}
	rows, err := conn.QueryContext(
		ctx,
		`SELECT id, position FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND id != ? ORDER BY position ASC, id ASC`,
		parentID, targetID,
	)
	if err != nil {
		return 0, err
	}
	var others []sib
	for rows.Next() {
		var s sib
		if err := rows.Scan(&s.id, &s.prevPos); err != nil {
			_ = rows.Close()
			return 0, err
		}
		others = append(others, s)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	total := len(others) + 1
	pos := desiredPos
	if pos < 1 {
		pos = 1
	}
	if pos > total {
		pos = total
	}

	type entry struct {
		id      int64
		prevPos int
		isSelf  bool
	}
	ordered := make([]entry, 0, total)
	inserted := false
	for i, o := range others {
		if i+1 == pos {
			ordered = append(ordered, entry{id: targetID, isSelf: true})
			inserted = true
		}
		ordered = append(ordered, entry{id: o.id, prevPos: o.prevPos})
	}
	if !inserted {
		ordered = append(ordered, entry{id: targetID, isSelf: true})
	}

	if rs.enforceEditable {
		for i, e := range ordered {
			if !e.isSelf && e.prevPos != i+1 {
				if err := rs.assertEditable(e.id, "reordered"); err != nil {
					return 0, err
				}
			}
		}
	}
	for i, e := range ordered {
		if _, err := conn.ExecContext(ctx, `UPDATE todos SET position = ? WHERE id = ?`, i+1, e.id); err != nil {
			return 0, err
		}
	}
	return pos, nil
}

// MachineMarkDone marks an active in-scope todo as done.
func (s *Store) MachineMarkDone(scope MachineScope, guard MachineGuard, id int64) (*model.Todo, bool, error) {
	var out *model.Todo
	var changed bool
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", id)
		}
		if s.cfg.IsDoneStatus(todo.Status) {
			out = rs.projectTodo(todo)
			changed = false
			return nil
		}
		nowStr := formatTime(time.Now().UTC())
		if _, err := conn.ExecContext(
			ctx,
			`UPDATE todos SET status = ?, completed_at = ?, updated_at = ? WHERE id = ?`,
			s.cfg.DoneStatus(), nowStr, nowStr, id,
		); err != nil {
			return err
		}
		refreshed, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		out = rs.projectTodo(refreshed)
		changed = true
		return nil
	})
	return out, changed, err
}

// MachineReopen reopens a done or non-default-status todo to the configured default status.
func (s *Store) MachineReopen(scope MachineScope, guard MachineGuard, id int64) (*model.Todo, bool, error) {
	var out *model.Todo
	var changed bool
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", id)
		}
		targetStatus := s.cfg.DefaultStatus()
		if !s.cfg.IsDoneStatus(todo.Status) && todo.Status == targetStatus {
			out = rs.projectTodo(todo)
			changed = false
			return nil
		}
		nowStr := formatTime(time.Now().UTC())
		if _, err := conn.ExecContext(
			ctx,
			`UPDATE todos SET status = ?, completed_at = NULL, updated_at = ? WHERE id = ?`,
			targetStatus, nowStr, id,
		); err != nil {
			return err
		}
		refreshed, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		out = rs.projectTodo(refreshed)
		changed = true
		return nil
	})
	return out, changed, err
}

// MachineAddNote appends a timestamped note to an active in-scope todo.
func (s *Store) MachineAddNote(scope MachineScope, guard MachineGuard, todoID int64, content string, maxNoteBytes int) (*model.Note, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil, machineErr(CodeInvalidParams, "note content cannot be empty")
	}
	if maxNoteBytes > 0 && len(trimmed) > maxNoteBytes {
		return nil, machineErr(CodeInvalidParams, "note content exceeds maximum size of %d bytes", maxNoteBytes)
	}

	var note *model.Note
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		todo, err := getTodoConn(ctx, conn, todoID)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", todoID)
		}
		now := time.Now().UTC()
		nowStr := formatTime(now)
		res, err := conn.ExecContext(ctx, `INSERT INTO notes (todo_id, content, created_at) VALUES (?, ?, ?)`, todoID, trimmed, nowStr)
		if err != nil {
			return err
		}
		noteID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE todos SET updated_at = ? WHERE id = ?`, nowStr, todoID); err != nil {
			return err
		}
		note = &model.Note{
			ID:        noteID,
			TodoID:    todoID,
			Content:   trimmed,
			CreatedAt: now,
		}
		return nil
	})
	return note, err
}

// MachineSoftDelete soft-deletes a todo and its active subtree atomically with provenance & protected-root guards.
func (s *Store) MachineSoftDelete(scope MachineScope, guard MachineGuard, id int64) (int, error) {
	var affected int
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		if !rs.fullAccess && rs.protectedSet[id] {
			return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be removed", id)
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is already soft-deleted", id)
		}

		ids, err := collectActiveSubtreeIDsConn(ctx, conn, id)
		if err != nil {
			return err
		}
		for _, subID := range ids {
			if !rs.fullAccess && rs.protectedSet[subID] {
				return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be removed", subID)
			}
			if err := rs.assertEditable(subID, "removed"); err != nil {
				return err
			}
		}
		if todo.ParentID != nil {
			parent, err := getTodoConn(ctx, conn, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode == model.ChildModeList {
				if err := assertCanShiftListSiblingsConn(ctx, conn, rs, parent.ID, todo.Position+1, id, "reordered"); err != nil {
					return err
				}
			}
		}

		nowStr := formatTime(time.Now().UTC())
		for _, targetID := range ids {
			if _, err := conn.ExecContext(ctx, `UPDATE todos SET deleted_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, targetID); err != nil {
				return err
			}
		}
		if todo.ParentID != nil {
			parent, err := getTodoConn(ctx, conn, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode == model.ChildModeList {
				if err := compactListChildrenConn(ctx, conn, parent.ID, 0); err != nil {
					return err
				}
			}
		}
		affected = len(ids)
		return nil
	})
	return affected, err
}

// MachinePurge permanently deletes a todo and its descendants atomically with provenance & protected-root guards.
func (s *Store) MachinePurge(scope MachineScope, guard MachineGuard, id int64) error {
	return s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		subSet, err := collectSubtreeIDsMultiConn(ctx, conn, []int64{id})
		if err != nil {
			return err
		}
		for subID := range subSet {
			if !rs.fullAccess && rs.protectedSet[subID] {
				return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be purged", subID)
			}
			if err := rs.assertEditable(subID, "purged"); err != nil {
				return err
			}
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt == nil && todo.ParentID != nil {
			var pid int64
			var pmode string
			err := conn.QueryRowContext(ctx, `SELECT id, child_mode FROM todos WHERE id = ?`, *todo.ParentID).Scan(&pid, &pmode)
			if err == nil && pmode == model.ChildModeList {
				if err := assertCanShiftListSiblingsConn(ctx, conn, rs, pid, todo.Position+1, id, "reordered"); err != nil {
					return err
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM todos WHERE id = ?`, id); err != nil {
			return err
		}
		if todo.DeletedAt == nil && todo.ParentID != nil {
			var pid int64
			var pmode string
			err := conn.QueryRowContext(ctx, `SELECT id, child_mode FROM todos WHERE id = ?`, *todo.ParentID).Scan(&pid, &pmode)
			if err == nil && pmode == model.ChildModeList {
				if err := compactListChildrenConn(ctx, conn, pid, 0); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// MachineRestore restores a soft-deleted todo and its batch-deleted descendants atomically.
func (s *Store) MachineRestore(scope MachineScope, guard MachineGuard, id int64) (int, error) {
	var affected int
	err := s.withConnTx(true, func(ctx context.Context, conn *sql.Conn) error {
		rs, err := resolveMachineScopeConn(ctx, conn, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		if !rs.fullAccess && rs.protectedSet[id] {
			return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be restored by it", id)
		}
		todo, err := getTodoConn(ctx, conn, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt == nil {
			return machineErr(CodeInvalidParams, "todo #%d is not soft-deleted", id)
		}

		// Read raw deleted_at string so batch-restore matches legacy millisecond-formatted timestamps too.
		var rawDeletedAt sql.NullString
		if err := conn.QueryRowContext(ctx, `SELECT deleted_at FROM todos WHERE id = ?`, id).Scan(&rawDeletedAt); err != nil {
			return err
		}

		var parent *model.Todo
		if todo.ParentID != nil {
			parent, err = getTodoConn(ctx, conn, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.DeletedAt != nil {
				if !rs.fullAccess && !rs.allowedIDs[parent.ID] {
					return machineErr(CodeForbidden, "cannot restore todo while its parent is soft-deleted")
				}
				return machineErr(CodeInvalidParams, "parent #%d must be restored first", parent.ID)
			}
		}

		ids, err := collectDeletedBatchSubtreeIDsConn(ctx, conn, id, rawDeletedAt.String)
		if err != nil {
			return err
		}
		for _, targetID := range ids {
			if !rs.fullAccess && rs.protectedSet[targetID] {
				return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be restored by it", targetID)
			}
			if err := rs.assertEditable(targetID, "restored"); err != nil {
				return err
			}
		}

		nowStr := formatTime(time.Now().UTC())
		for _, targetID := range ids {
			if _, err := conn.ExecContext(ctx, `UPDATE todos SET deleted_at = NULL, updated_at = ? WHERE id = ?`, nowStr, targetID); err != nil {
				return err
			}
		}
		if parent != nil && parent.ChildMode == model.ChildModeList {
			maxPos, err := maxActiveChildPositionConn(ctx, conn, parent.ID, id)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE todos SET position = ? WHERE id = ?`, maxPos+1, id); err != nil {
				return err
			}
			if err := compactListChildrenConn(ctx, conn, parent.ID, 0); err != nil {
				return err
			}
		}
		affected = len(ids)
		return nil
	})
	return affected, err
}
