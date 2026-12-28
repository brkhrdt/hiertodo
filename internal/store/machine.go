package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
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

var validSidecarNamespaceRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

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

// MachineGenerationCheck verifies a caller-owned integer generation counter in <Namespace>_meta
// inside the same SQLite transaction as the operation, avoiding reuse of SQLite's global user_version.
type MachineGenerationCheck struct {
	Namespace string
	Key       string
	Value     int64
}

// MachineCreatorSidecar records creation provenance in <Namespace>_creators atomically with add.
type MachineCreatorSidecar struct {
	Kind string // "client" | "agent" | "server"
	ID   string
}

// MachineActivitySidecar records actor mutation activity in <Namespace>_activity (with monotonic
// sequence in <Namespace>_meta) atomically with qualifying mutations.
type MachineActivitySidecar struct {
	ActorID string
	Action  string
}

// MachineSidecars holds declarative, non-SQL sidecar writes executed inside the same BEGIN IMMEDIATE
// transaction as the todo mutation so todo state and caller metadata never diverge.
type MachineSidecars struct {
	Namespace      string
	RecordCreator  *MachineCreatorSidecar
	RecordActivity *MachineActivitySidecar
}

// MachineGuard defines transactional preconditions enforced inside the SQLite transaction.
type MachineGuard struct {
	ExpectedGeneration *MachineGenerationCheck
	ProtectedRootIDs   []int64
	EnforceEditableIDs bool
	EditableIDs        []int64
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

type connQuerier struct {
	ctx  context.Context
	conn *sql.Conn
}

func (c connQuerier) Exec(query string, args ...any) (sql.Result, error) {
	return c.conn.ExecContext(c.ctx, query, args...)
}

func (c connQuerier) Query(query string, args ...any) (*sql.Rows, error) {
	return c.conn.QueryContext(c.ctx, query, args...)
}

func (c connQuerier) QueryRow(query string, args ...any) *sql.Row {
	return c.conn.QueryRowContext(c.ctx, query, args...)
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

func validateSidecarNamespace(ns string) error {
	if !validSidecarNamespaceRe.MatchString(ns) {
		return machineErr(CodeInvalidParams, "invalid sidecar namespace %q", ns)
	}
	return nil
}

func (s *Store) withConnTx(immediate bool, fn func(q sqlQuerier) error) error {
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

	if err := fn(connQuerier{ctx: ctx, conn: conn}); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func checkGenerationTx(q sqlQuerier, gen *MachineGenerationCheck) error {
	if gen == nil {
		return nil
	}
	if err := validateSidecarNamespace(gen.Namespace); err != nil {
		return err
	}
	key := strings.TrimSpace(gen.Key)
	if key == "" || len(key) > 64 {
		return machineErr(CodeInvalidParams, "invalid generation key %q", gen.Key)
	}
	metaTable := gen.Namespace + "_meta"
	var actual int64
	err := q.QueryRow(`SELECT COALESCE((SELECT value FROM `+metaTable+` WHERE key = ?), 0)`, key).Scan(&actual)
	if err != nil {
		return err
	}
	if actual != gen.Value {
		return machineErr(CodePreconditionFailed, "policy generation %q changed (expected %d, got %d)", key, gen.Value, actual)
	}
	return nil
}

func applyCreatorSidecarTx(q sqlQuerier, sc *MachineSidecars, todoID int64, timestamp string) error {
	if sc == nil || sc.RecordCreator == nil {
		return nil
	}
	if err := validateSidecarNamespace(sc.Namespace); err != nil {
		return err
	}
	c := sc.RecordCreator
	switch c.Kind {
	case "client", "agent", "server":
	default:
		return machineErr(CodeInvalidParams, "invalid creator kind %q", c.Kind)
	}
	if strings.TrimSpace(c.ID) == "" {
		return machineErr(CodeInvalidParams, "creator id cannot be empty")
	}
	creatorsTable := sc.Namespace + "_creators"
	_, err := q.Exec(
		`INSERT INTO `+creatorsTable+` (todo_id, creator_kind, creator_id, created_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(todo_id) DO NOTHING`,
		todoID, c.Kind, c.ID, timestamp,
	)
	return err
}

func applyActivitySidecarTx(q sqlQuerier, sc *MachineSidecars, todoID int64, timestamp string) error {
	if sc == nil || sc.RecordActivity == nil {
		return nil
	}
	if err := validateSidecarNamespace(sc.Namespace); err != nil {
		return err
	}
	a := sc.RecordActivity
	if strings.TrimSpace(a.ActorID) == "" {
		return machineErr(CodeInvalidParams, "activity actorId cannot be empty")
	}
	if strings.TrimSpace(a.Action) == "" {
		return machineErr(CodeInvalidParams, "activity action cannot be empty")
	}
	metaTable := sc.Namespace + "_meta"
	activityTable := sc.Namespace + "_activity"
	if _, err := q.Exec(
		`INSERT INTO `+metaTable+` (key, value) VALUES ('activity_seq', 1)
		 ON CONFLICT(key) DO UPDATE SET value = value + 1`,
	); err != nil {
		return err
	}
	var seq int64
	if err := q.QueryRow(`SELECT value FROM ` + metaTable + ` WHERE key = 'activity_seq'`).Scan(&seq); err != nil {
		return err
	}
	_, err := q.Exec(
		`INSERT INTO `+activityTable+` (agent_id, todo_id, last_seq, last_action, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(agent_id, todo_id) DO UPDATE SET
		   last_seq = excluded.last_seq,
		   last_action = excluded.last_action,
		   updated_at = excluded.updated_at`,
		a.ActorID, todoID, seq, a.Action, timestamp,
	)
	return err
}

func resolveMachineScopeTx(q sqlQuerier, scope MachineScope, guard MachineGuard) (*resolvedMachineScope, error) {
	if err := checkGenerationTx(q, guard.ExpectedGeneration); err != nil {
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

	existingRoots := make([]int64, 0, len(scope.RootIDs))
	rootSet := make(map[int64]bool, len(scope.RootIDs))
	for _, rid := range scope.RootIDs {
		if rid <= 0 || rootSet[rid] {
			continue
		}
		var one int
		err := q.QueryRow(`SELECT 1 FROM todos WHERE id = ?`, rid).Scan(&one)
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

	allowed, err := collectSubtreeIDsMultiTx(q, existingRoots)
	if err != nil {
		return nil, err
	}
	rs.allowedIDs = allowed

	for _, rid := range existingRoots {
		hasAnc, err := hasAncestorInSetTx(q, rid, rootSet)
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

func collectSubtreeIDsMultiTx(q sqlQuerier, rootIDs []int64) (map[int64]bool, error) {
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

	ids, err := queryIDsTx(q, query, args...)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func hasAncestorInSetTx(q sqlQuerier, todoID int64, set map[int64]bool) (bool, error) {
	cur := todoID
	visited := make(map[int64]bool)
	for !visited[cur] {
		visited[cur] = true
		var parentID sql.NullInt64
		err := q.QueryRow(`SELECT parent_id FROM todos WHERE id = ?`, cur).Scan(&parentID)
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

func getMachineTodoTx(q sqlQuerier, id int64) (*model.Todo, error) {
	t, err := getTodoTx(q, id)
	if errors.Is(err, ErrNotFound) {
		return nil, machineErr(CodeNotFound, "todo #%d not found", id)
	}
	return t, err
}

func assertCanShiftListSiblingsTx(q sqlQuerier, rs *resolvedMachineScope, parentID int64, minPos int, excludeID int64, action string) error {
	if !rs.enforceEditable {
		return nil
	}
	ids, err := queryIDsTx(
		q,
		`SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL AND position >= ? AND id != ? ORDER BY position ASC, id ASC`,
		parentID, minPos, excludeID,
	)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := rs.assertEditable(id, action); err != nil {
			return err
		}
	}
	return nil
}

// MachineList lists todos within the given multi-subtree scope, optionally rooted at parentID
// and bounded by positive depth.
func (s *Store) MachineList(scope MachineScope, guard MachineGuard, parentID *int64, depth *int, filter model.ListFilter) ([]*model.Todo, error) {
	if depth != nil && *depth <= 0 {
		return nil, machineErr(CodeInvalidParams, "depth must be a positive integer")
	}
	var out []*model.Todo
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}

		var subIDs map[int64]bool
		if parentID != nil {
			if err := rs.assertInScope(*parentID); err != nil {
				return err
			}
			target, err := getMachineTodoTx(q, *parentID)
			if err != nil {
				return err
			}
			if filter.OnlyDeleted && target.DeletedAt == nil {
				return machineErr(CodeNotFound, "todo #%d is not visible with the current delete filter", *parentID)
			}
			if !filter.IncludeDeleted && !filter.OnlyDeleted && target.DeletedAt != nil {
				return machineErr(CodeNotFound, "todo #%d is not visible with the current delete filter", *parentID)
			}
			subIDs, err = collectSubtreeIDsMultiTx(q, []int64{*parentID})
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

		rows, err := q.Query(query)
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

		if depth != nil && len(out) > 0 {
			out = filterMachineTodosByDepth(out, parentID, *depth)
		}
		return nil
	})
	return out, err
}

func filterMachineTodosByDepth(todos []*model.Todo, parentID *int64, depth int) []*model.Todo {
	byID := make(map[int64]*model.Todo, len(todos))
	for _, t := range todos {
		byID[t.ID] = t
	}
	childrenByParent := make(map[int64][]*model.Todo)
	var startRoots []*model.Todo
	for _, t := range todos {
		if t.ParentID != nil {
			if _, ok := byID[*t.ParentID]; ok {
				childrenByParent[*t.ParentID] = append(childrenByParent[*t.ParentID], t)
				continue
			}
		}
		if parentID == nil {
			startRoots = append(startRoots, t)
		}
	}

	maxChildLevels := depth - 1
	if parentID != nil {
		startRoots = childrenByParent[*parentID]
	}

	keepIDs := make(map[int64]bool, len(todos))
	var visit func(node *model.Todo, level int)
	visit = func(node *model.Todo, level int) {
		if keepIDs[node.ID] {
			return
		}
		keepIDs[node.ID] = true
		if level >= maxChildLevels {
			return
		}
		for _, c := range childrenByParent[node.ID] {
			visit(c, level+1)
		}
	}
	for _, r := range startRoots {
		visit(r, 0)
	}

	filtered := make([]*model.Todo, 0, len(keepIDs))
	for _, t := range todos {
		if keepIDs[t.ID] {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// MachineNoteSummaries returns note counts and latest timestamps for all in-scope todos.
func (s *Store) MachineNoteSummaries(scope MachineScope, guard MachineGuard) (map[int64]model.NoteSummary, error) {
	var out map[int64]model.NoteSummary
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		rows, err := q.Query(`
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
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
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
		rows, err := q.Query(todoSQL, pattern, pattern)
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
		noteRows, err := q.Query(noteSQL, pattern)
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
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		rawTodo, err := getMachineTodoTx(q, id)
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
				err := q.QueryRow(`SELECT id, topic, child_mode FROM todos WHERE id = ?`, *rawTodo.ParentID).Scan(&pid, &ptopic, &pmode)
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
		cRows, err := q.Query(childSQL, id)
		if err != nil {
			return err
		}
		children, err := scanTodoRows(cRows)
		if err != nil {
			return err
		}

		nRows, err := q.Query(`SELECT id, todo_id, content, created_at FROM notes WHERE todo_id = ? ORDER BY id ASC`, id)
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

// MachineCreate creates a new todo and atomically records creator/activity sidecars inside one BEGIN IMMEDIATE transaction.
func (s *Store) MachineCreate(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, in model.CreateInput) (*model.Todo, error) {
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
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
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
			parent, err = getMachineTodoTx(q, *in.ParentID)
			if err != nil {
				return err
			}
			if parent.DeletedAt != nil {
				return machineErr(CodeInvalidParams, "parent #%d is soft-deleted", *in.ParentID)
			}
		}

		pos := 0
		if parent != nil && parent.ChildMode == model.ChildModeList {
			cnt, err := countActiveChildrenTx(q, parent.ID)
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
				if err := assertCanShiftListSiblingsTx(q, rs, parent.ID, pos, 0, "reordered"); err != nil {
					return err
				}
				if _, err := q.Exec(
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

		res, err := q.Exec(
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
		if err := applyCreatorSidecarTx(q, sidecars, createdID, nowStr); err != nil {
			return err
		}
		if err := applyActivitySidecarTx(q, sidecars, createdID, nowStr); err != nil {
			return err
		}
		created, err = getMachineTodoTx(q, createdID)
		if err != nil {
			return err
		}
		return recordCreateHistoryTx(q, s.cfg, created, actorFromSidecars(sidecars), nowStr)
	})
	return created, err
}

// MachineUpdate updates a todo and atomically records activity sidecars inside one BEGIN IMMEDIATE transaction.
func (s *Store) MachineUpdate(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, id int64, in model.UpdateInput) (*model.Todo, error) {
	var updated *model.Todo
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", id)
		}
		before := *todo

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
				newParent, err := getMachineTodoTx(q, *targetParentID)
				if err != nil {
					return err
				}
				if newParent.DeletedAt != nil {
					return machineErr(CodeInvalidParams, "parent #%d is soft-deleted", *targetParentID)
				}
				if err := checkNoCycleTx(q, id, *targetParentID); err != nil {
					if errors.Is(err, ErrCycle) {
						return machineErr(CodeInvalidParams, "parent assignment would create a cycle")
					}
					return err
				}
			}
		}

		if parentChanged {
			oldParentID := todo.ParentID
			oldPosition := todo.Position
			todo.ParentID = targetParentID

			if oldParentID != nil {
				oldParent, err := getMachineTodoTx(q, *oldParentID)
				if err != nil {
					return err
				}
				if oldParent.ChildMode == model.ChildModeList {
					if err := assertCanShiftListSiblingsTx(q, rs, *oldParentID, oldPosition+1, id, "reordered"); err != nil {
						return err
					}
					if err := compactListChildrenTx(q, *oldParentID, id); err != nil {
						return err
					}
				}
			}

			if targetParentID != nil {
				newParent, err := getMachineTodoTx(q, *targetParentID)
				if err != nil {
					return err
				}
				if newParent.ChildMode == model.ChildModeList {
					cnt, err := countActiveChildrenTx(q, newParent.ID)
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
						if err := assertCanShiftListSiblingsTx(q, rs, newParent.ID, pos, id, "reordered"); err != nil {
							return err
						}
						if _, err := q.Exec(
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
			parent, err := getMachineTodoTx(q, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode != model.ChildModeList {
				return machineErr(CodeInvalidParams, "position is only valid when parent has child mode 'list'")
			}
			if *in.Position < 1 {
				return machineErr(CodeInvalidParams, "position must be >= 1")
			}
			newPos, err := reorderSiblingMachineTx(q, rs, parent.ID, id, *in.Position)
			if err != nil {
				return err
			}
			todo.Position = newPos
		}

		if in.ChildMode != nil && oldMode != todo.ChildMode {
			if rs.enforceEditable {
				childIDs, err := queryIDsTx(q, `SELECT id FROM todos WHERE parent_id = ? AND deleted_at IS NULL`, id)
				if err != nil {
					return err
				}
				for _, cid := range childIDs {
					if err := rs.assertEditable(cid, "reordered"); err != nil {
						return err
					}
				}
			}
			if todo.ChildMode == model.ChildModeList {
				if err := assignListPositionsByCreatedTx(q, id); err != nil {
					return err
				}
			} else {
				if _, err := q.Exec(`UPDATE todos SET position = 0 WHERE parent_id = ? AND deleted_at IS NULL`, id); err != nil {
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

		if _, err := q.Exec(
			`UPDATE todos
			 SET topic = ?, description = ?, parent_id = ?, child_mode = ?, position = ?, priority = ?, status = ?, deadline = ?, completed_at = ?, updated_at = ?
			 WHERE id = ?`,
			todo.Topic, todo.Description, parentArg, todo.ChildMode, todo.Position, todo.Priority, todo.Status, deadlineArg, completedArg, nowStr, id,
		); err != nil {
			return err
		}
		if err := applyActivitySidecarTx(q, sidecars, id, nowStr); err != nil {
			return err
		}

		refreshed, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if err := recordUpdateHistoryTx(q, s.cfg, &before, refreshed, actorFromSidecars(sidecars), nowStr); err != nil {
			return err
		}
		updated = rs.projectTodo(refreshed)
		return nil
	})
	return updated, err
}

func reorderSiblingMachineTx(q sqlQuerier, rs *resolvedMachineScope, parentID, targetID int64, desiredPos int) (int, error) {
	type sib struct {
		id      int64
		prevPos int
	}
	rows, err := q.Query(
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
	orderedIDs := make([]int64, 0, total)
	inserted := false
	for i, o := range others {
		if i+1 == pos {
			ordered = append(ordered, entry{id: targetID, isSelf: true})
			orderedIDs = append(orderedIDs, targetID)
			inserted = true
		}
		ordered = append(ordered, entry{id: o.id, prevPos: o.prevPos})
		orderedIDs = append(orderedIDs, o.id)
	}
	if !inserted {
		ordered = append(ordered, entry{id: targetID, isSelf: true})
		orderedIDs = append(orderedIDs, targetID)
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
	if err := assignSequentialPositionsTx(q, orderedIDs); err != nil {
		return 0, err
	}
	return pos, nil
}

// MachineMarkDone marks an active in-scope todo as done and records activity atomically if changed.
func (s *Store) MachineMarkDone(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, id int64) (*model.Todo, bool, error) {
	var out *model.Todo
	var changed bool
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getMachineTodoTx(q, id)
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
		oldStatus := todo.Status
		nowStr := formatTime(time.Now().UTC())
		if _, err := q.Exec(
			`UPDATE todos SET status = ?, completed_at = ?, updated_at = ? WHERE id = ?`,
			s.cfg.DoneStatus(), nowStr, nowStr, id,
		); err != nil {
			return err
		}
		if err := applyActivitySidecarTx(q, sidecars, id, nowStr); err != nil {
			return err
		}
		refreshed, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if err := recordStatusHistoryTx(q, refreshed, oldStatus, refreshed.Status, actorFromSidecars(sidecars), nowStr); err != nil {
			return err
		}
		out = rs.projectTodo(refreshed)
		changed = true
		return nil
	})
	return out, changed, err
}

// MachineReopen reopens a done or non-default-status todo and records activity atomically if changed.
func (s *Store) MachineReopen(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, id int64) (*model.Todo, bool, error) {
	var out *model.Todo
	var changed bool
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		todo, err := getMachineTodoTx(q, id)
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
		oldStatus := todo.Status
		nowStr := formatTime(time.Now().UTC())
		if _, err := q.Exec(
			`UPDATE todos SET status = ?, completed_at = NULL, updated_at = ? WHERE id = ?`,
			targetStatus, nowStr, id,
		); err != nil {
			return err
		}
		if err := applyActivitySidecarTx(q, sidecars, id, nowStr); err != nil {
			return err
		}
		refreshed, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if err := recordStatusHistoryTx(q, refreshed, oldStatus, refreshed.Status, actorFromSidecars(sidecars), nowStr); err != nil {
			return err
		}
		out = rs.projectTodo(refreshed)
		changed = true
		return nil
	})
	return out, changed, err
}

// MachineAddNote appends a timestamped note and records activity atomically inside one BEGIN IMMEDIATE transaction.
func (s *Store) MachineAddNote(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, todoID int64, content string, maxNoteBytes int) (*model.Note, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil, machineErr(CodeInvalidParams, "note content cannot be empty")
	}
	if maxNoteBytes > 0 && len(trimmed) > maxNoteBytes {
		return nil, machineErr(CodeInvalidParams, "note content exceeds maximum size of %d bytes", maxNoteBytes)
	}

	var note *model.Note
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		todo, err := getMachineTodoTx(q, todoID)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", todoID)
		}
		now := time.Now().UTC()
		nowStr := formatTime(now)
		res, err := q.Exec(`INSERT INTO notes (todo_id, content, created_at) VALUES (?, ?, ?)`, todoID, trimmed, nowStr)
		if err != nil {
			return err
		}
		noteID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := q.Exec(`UPDATE todos SET updated_at = ? WHERE id = ?`, nowStr, todoID); err != nil {
			return err
		}
		if err := applyActivitySidecarTx(q, sidecars, todoID, nowStr); err != nil {
			return err
		}
		if err := recordNoteHistoryTx(q, todo, trimmed, actorFromSidecars(sidecars), nowStr); err != nil {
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
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		if !rs.fullAccess && rs.protectedSet[id] {
			return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be removed", id)
		}
		todo, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt != nil {
			return machineErr(CodeInvalidParams, "todo #%d is already soft-deleted", id)
		}

		ids, err := collectActiveSubtreeIDsTx(q, id)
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
			parent, err := getMachineTodoTx(q, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode == model.ChildModeList {
				if err := assertCanShiftListSiblingsTx(q, rs, parent.ID, todo.Position+1, id, "reordered"); err != nil {
					return err
				}
			}
		}

		todos, err := fetchTodosByIDsTx(q, ids)
		if err != nil {
			return err
		}

		nowStr := formatTime(time.Now().UTC())
		for _, targetID := range ids {
			if _, err := q.Exec(`UPDATE todos SET deleted_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, targetID); err != nil {
				return err
			}
		}
		if todo.ParentID != nil {
			parent, err := getMachineTodoTx(q, *todo.ParentID)
			if err != nil {
				return err
			}
			if parent.ChildMode == model.ChildModeList {
				if err := compactListChildrenTx(q, parent.ID, 0); err != nil {
					return err
				}
			}
		}
		if err := recordBatchLifecycleHistoryTx(q, todos, model.HistoryEventDelete, "soft-deleted", defaultActor(), nowStr); err != nil {
			return err
		}
		affected = len(ids)
		return nil
	})
	return affected, err
}

// MachinePurge permanently deletes a todo and its descendants atomically with provenance & protected-root guards.
func (s *Store) MachinePurge(scope MachineScope, guard MachineGuard, id int64) error {
	return s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		subSet, err := collectSubtreeIDsMultiTx(q, []int64{id})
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
		todo, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt == nil && todo.ParentID != nil {
			var pid int64
			var pmode string
			err := q.QueryRow(`SELECT id, child_mode FROM todos WHERE id = ?`, *todo.ParentID).Scan(&pid, &pmode)
			if err == nil && pmode == model.ChildModeList {
				if err := assertCanShiftListSiblingsTx(q, rs, pid, todo.Position+1, id, "reordered"); err != nil {
					return err
				}
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := recordPurgeHistoryAndAncestorsTx(q, todo, defaultActor(), formatTime(time.Now().UTC())); err != nil {
			return err
		}
		if _, err := q.Exec(`DELETE FROM todos WHERE id = ?`, id); err != nil {
			return err
		}
		if todo.DeletedAt == nil && todo.ParentID != nil {
			var pid int64
			var pmode string
			err := q.QueryRow(`SELECT id, child_mode FROM todos WHERE id = ?`, *todo.ParentID).Scan(&pid, &pmode)
			if err == nil && pmode == model.ChildModeList {
				if err := compactListChildrenTx(q, pid, 0); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// MachineRestore restores a soft-deleted todo and its batch-deleted descendants and records activity atomically.
func (s *Store) MachineRestore(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, id int64) (int, error) {
	var affected int
	err := s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(id); err != nil {
			return err
		}
		if !rs.fullAccess && rs.protectedSet[id] {
			return machineErr(CodeForbidden, "todo #%d is assigned to this agent and cannot be restored by it", id)
		}
		todo, err := getMachineTodoTx(q, id)
		if err != nil {
			return err
		}
		if todo.DeletedAt == nil {
			return machineErr(CodeInvalidParams, "todo #%d is not soft-deleted", id)
		}

		var rawDeletedAt sql.NullString
		if err := q.QueryRow(`SELECT deleted_at FROM todos WHERE id = ?`, id).Scan(&rawDeletedAt); err != nil {
			return err
		}

		var parent *model.Todo
		if todo.ParentID != nil {
			parent, err = getMachineTodoTx(q, *todo.ParentID)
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

		ids, err := collectDeletedBatchSubtreeIDsTx(q, id, rawDeletedAt.String)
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

		todos, err := fetchTodosByIDsTx(q, ids)
		if err != nil {
			return err
		}

		nowStr := formatTime(time.Now().UTC())
		for _, targetID := range ids {
			if _, err := q.Exec(`UPDATE todos SET deleted_at = NULL, updated_at = ? WHERE id = ?`, nowStr, targetID); err != nil {
				return err
			}
		}
		if parent != nil && parent.ChildMode == model.ChildModeList {
			maxPos, err := maxActiveChildPositionTx(q, parent.ID, id)
			if err != nil {
				return err
			}
			if _, err := q.Exec(`UPDATE todos SET position = ? WHERE id = ?`, maxPos+1, id); err != nil {
				return err
			}
			if err := compactListChildrenTx(q, parent.ID, 0); err != nil {
				return err
			}
		}
		if err := applyActivitySidecarTx(q, sidecars, id, nowStr); err != nil {
			return err
		}
		if err := recordBatchLifecycleHistoryTx(q, todos, model.HistoryEventRestore, "restored", actorFromSidecars(sidecars), nowStr); err != nil {
			return err
		}
		affected = len(ids)
		return nil
	})
	return affected, err
}

func mapMetadataMachineErr(err error, todoID int64) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrInvalidInput):
		return machineErr(CodeInvalidParams, "%s", err.Error())
	case errors.Is(err, ErrDeleted):
		return machineErr(CodeInvalidParams, "todo #%d is soft-deleted", todoID)
	case errors.Is(err, ErrNotFound):
		return machineErr(CodeNotFound, "todo #%d not found", todoID)
	case errors.Is(err, ErrMetadataNotFound):
		return machineErr(CodeNotFound, "%s", err.Error())
	default:
		return err
	}
}

// MachineMetaSet sets or replaces a case-sensitive metadata key on an active in-scope todo
// inside an immediate transaction with scope/generation guards and optional activity sidecar.
func (s *Store) MachineMetaSet(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, todoID int64, key, value string) error {
	return s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		if err := setMetadataTx(q, todoID, key, value); err != nil {
			return mapMetadataMachineErr(err, todoID)
		}
		if err := applyActivitySidecarTx(q, sidecars, todoID, formatTime(time.Now().UTC())); err != nil {
			return err
		}
		return nil
	})
}

// MachineMetaGet reads a single metadata key from an in-scope todo (including soft-deleted todos).
func (s *Store) MachineMetaGet(scope MachineScope, guard MachineGuard, todoID int64, key string) (string, error) {
	var value string
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		v, err := getMetadataTx(q, todoID, key)
		if err != nil {
			return mapMetadataMachineErr(err, todoID)
		}
		value = v
		return nil
	})
	return value, err
}

// MachineMetaList lists all metadata entries for an in-scope todo (including soft-deleted todos)
// in deterministic binary/UTF-8 key order.
func (s *Store) MachineMetaList(scope MachineScope, guard MachineGuard, todoID int64) ([]model.MetadataEntry, error) {
	var entries []model.MetadataEntry
	err := s.withConnTx(false, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		list, err := listMetadataTx(q, todoID)
		if err != nil {
			return mapMetadataMachineErr(err, todoID)
		}
		entries = list
		return nil
	})
	return entries, err
}

// MachineMetaRemove removes a single metadata key from an active in-scope todo
// inside an immediate transaction with scope/generation guards and optional activity sidecar.
func (s *Store) MachineMetaRemove(scope MachineScope, guard MachineGuard, sidecars *MachineSidecars, todoID int64, key string) error {
	return s.withConnTx(true, func(q sqlQuerier) error {
		rs, err := resolveMachineScopeTx(q, scope, guard)
		if err != nil {
			return err
		}
		if err := rs.assertInScope(todoID); err != nil {
			return err
		}
		if err := removeMetadataTx(q, todoID, key); err != nil {
			return mapMetadataMachineErr(err, todoID)
		}
		if err := applyActivitySidecarTx(q, sidecars, todoID, formatTime(time.Now().UTC())); err != nil {
			return err
		}
		return nil
	})
}
