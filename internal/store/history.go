package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"todo/internal/config"
	"todo/internal/model"
)

type historyInsert struct {
	todoID      int64
	todoTopic   string
	eventType   string
	summary     string
	detail      string
	actor       string
	oldParentID *int64
	newParentID *int64
	createdAt   string
}

func defaultActor() string {
	return strings.TrimSpace(os.Getenv("TODO_ACTOR"))
}

func actorFromSidecars(sc *MachineSidecars) string {
	if sc != nil {
		if sc.RecordActivity != nil {
			if actor := strings.TrimSpace(sc.RecordActivity.ActorID); actor != "" {
				return actor
			}
		}
		if sc.RecordCreator != nil {
			if actor := strings.TrimSpace(sc.RecordCreator.ID); actor != "" {
				return actor
			}
		}
	}
	return defaultActor()
}

func insertHistoryTx(q sqlQuerier, ev historyInsert) error {
	var oldParentArg any
	if ev.oldParentID != nil {
		oldParentArg = *ev.oldParentID
	}
	var newParentArg any
	if ev.newParentID != nil {
		newParentArg = *ev.newParentID
	}
	_, err := q.Exec(
		`INSERT INTO todo_history (todo_id, todo_topic, event_type, summary, detail, actor, old_parent_id, new_parent_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.todoID,
		ev.todoTopic,
		ev.eventType,
		model.SanitizeSingleLine(ev.summary, 0),
		ev.detail,
		strings.TrimSpace(ev.actor),
		oldParentArg,
		newParentArg,
		ev.createdAt,
	)
	return err
}

func formatParentRef(id *int64, masked bool) string {
	if masked {
		return "(outside scope)"
	}
	if id == nil {
		return "root"
	}
	return fmt.Sprintf("#%d", *id)
}

func formatMoveSummary(oldParent, newParent *int64, oldMasked, newMasked bool) string {
	return fmt.Sprintf("moved from %s to %s", formatParentRef(oldParent, oldMasked), formatParentRef(newParent, newMasked))
}

func formatMoveDetail(oldParent, newParent *int64, oldMasked, newMasked bool) string {
	return fmt.Sprintf("parent: %s → %s", formatParentRef(oldParent, oldMasked), formatParentRef(newParent, newMasked))
}

func formatAddSummary(parentID *int64, parentMasked bool) string {
	if parentMasked {
		return "created"
	}
	if parentID == nil {
		return "created"
	}
	return fmt.Sprintf("created under #%d", *parentID)
}

func recordCreateHistoryTx(q sqlQuerier, cfg *config.Config, todo *model.Todo, actor, nowStr string) error {
	if cfg == nil {
		cfg = config.Default()
	}
	var detailLines []string
	detailLines = append(detailLines, fmt.Sprintf("status: %s", todo.Status))
	detailLines = append(detailLines, fmt.Sprintf("mode: %s", todo.ChildMode))
	if todo.Priority != 0 {
		detailLines = append(detailLines, fmt.Sprintf("priority: %s", cfg.PriorityLabel(todo.Priority)))
	}
	if todo.Deadline != nil {
		detailLines = append(detailLines, fmt.Sprintf("deadline: %s", model.FormatDeadline(*todo.Deadline)))
	}
	if strings.TrimSpace(todo.Description) != "" {
		detailLines = append(detailLines, "description:")
		desc := strings.TrimRight(strings.ReplaceAll(todo.Description, "\r\n", "\n"), "\n")
		for _, line := range strings.Split(desc, "\n") {
			detailLines = append(detailLines, "  "+line)
		}
	}
	return insertHistoryTx(q, historyInsert{
		todoID:      todo.ID,
		todoTopic:   todo.Topic,
		eventType:   model.HistoryEventAdd,
		summary:     formatAddSummary(todo.ParentID, false),
		detail:      strings.Join(detailLines, "\n"),
		actor:       actor,
		newParentID: todo.ParentID,
		createdAt:   nowStr,
	})
}

func recordStatusHistoryTx(q sqlQuerier, todo *model.Todo, oldStatus, newStatus, actor, nowStr string) error {
	if oldStatus == newStatus {
		return nil
	}
	return insertHistoryTx(q, historyInsert{
		todoID:    todo.ID,
		todoTopic: todo.Topic,
		eventType: model.HistoryEventStatus,
		summary:   fmt.Sprintf("status %s → %s", oldStatus, newStatus),
		detail:    fmt.Sprintf("status: %s → %s", oldStatus, newStatus),
		actor:     actor,
		createdAt: nowStr,
	})
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.UTC().Equal(b.UTC())
}

func formatDeadlineValue(t *time.Time) string {
	if t == nil {
		return "none"
	}
	return model.FormatDeadline(*t)
}

func priorityDisplay(cfg *config.Config, p int) string {
	if cfg != nil {
		if label := cfg.PriorityLabel(p); label != "" {
			return label
		}
	}
	if p == 0 {
		return "none"
	}
	return model.PriorityLabel(p)
}

func recordUpdateHistoryTx(q sqlQuerier, cfg *config.Config, before, after *model.Todo, actor, nowStr string) error {
	parentChanged := !equalInt64Ptr(before.ParentID, after.ParentID)
	if parentChanged {
		if err := insertHistoryTx(q, historyInsert{
			todoID:      after.ID,
			todoTopic:   after.Topic,
			eventType:   model.HistoryEventMove,
			summary:     formatMoveSummary(before.ParentID, after.ParentID, false, false),
			detail:      formatMoveDetail(before.ParentID, after.ParentID, false, false),
			actor:       actor,
			oldParentID: before.ParentID,
			newParentID: after.ParentID,
			createdAt:   nowStr,
		}); err != nil {
			return err
		}
	}

	if before.Status != after.Status {
		if err := recordStatusHistoryTx(q, after, before.Status, after.Status, actor, nowStr); err != nil {
			return err
		}
	}

	var summaryParts []string
	var detailLines []string

	if before.Topic != after.Topic {
		summaryParts = append(summaryParts, "topic")
		detailLines = append(detailLines, fmt.Sprintf("topic: %q → %q", model.SanitizeSingleLine(before.Topic, 80), model.SanitizeSingleLine(after.Topic, 80)))
	}
	if before.Description != after.Description {
		summaryParts = append(summaryParts, "description")
		if before.Description == "" {
			detailLines = append(detailLines, "description (set):")
		} else if after.Description == "" {
			detailLines = append(detailLines, "description (cleared)")
		} else {
			detailLines = append(detailLines, "description (updated):")
		}
		if after.Description != "" {
			desc := strings.TrimRight(strings.ReplaceAll(after.Description, "\r\n", "\n"), "\n")
			for _, line := range strings.Split(desc, "\n") {
				detailLines = append(detailLines, "  "+line)
			}
		}
	}
	if before.Priority != after.Priority {
		oldP := priorityDisplay(cfg, before.Priority)
		newP := priorityDisplay(cfg, after.Priority)
		summaryParts = append(summaryParts, fmt.Sprintf("priority (%s → %s)", oldP, newP))
		detailLines = append(detailLines, fmt.Sprintf("priority: %s → %s", oldP, newP))
	}
	if !equalTimePtr(before.Deadline, after.Deadline) {
		oldD := formatDeadlineValue(before.Deadline)
		newD := formatDeadlineValue(after.Deadline)
		summaryParts = append(summaryParts, fmt.Sprintf("deadline (%s → %s)", oldD, newD))
		detailLines = append(detailLines, fmt.Sprintf("deadline: %s → %s", oldD, newD))
	}
	if before.ChildMode != after.ChildMode {
		summaryParts = append(summaryParts, fmt.Sprintf("mode (%s → %s)", before.ChildMode, after.ChildMode))
		detailLines = append(detailLines, fmt.Sprintf("child mode: %s → %s", before.ChildMode, after.ChildMode))
	}
	if !parentChanged && before.Position != after.Position {
		summaryParts = append(summaryParts, fmt.Sprintf("position (%d → %d)", before.Position, after.Position))
		detailLines = append(detailLines, fmt.Sprintf("position: %d → %d", before.Position, after.Position))
	}

	if len(summaryParts) > 0 {
		if err := insertHistoryTx(q, historyInsert{
			todoID:    after.ID,
			todoTopic: after.Topic,
			eventType: model.HistoryEventEdit,
			summary:   "updated " + strings.Join(summaryParts, ", "),
			detail:    strings.Join(detailLines, "\n"),
			actor:     actor,
			createdAt: nowStr,
		}); err != nil {
			return err
		}
	}
	return nil
}

func recordNoteHistoryTx(q sqlQuerier, todo *model.Todo, noteContent, actor, nowStr string) error {
	excerpt := model.SanitizeSingleLine(noteContent, 80)
	return insertHistoryTx(q, historyInsert{
		todoID:    todo.ID,
		todoTopic: todo.Topic,
		eventType: model.HistoryEventNote,
		summary:   fmt.Sprintf("note added: %s", excerpt),
		detail:    noteContent,
		actor:     actor,
		createdAt: nowStr,
	})
}

func fetchTodosByIDsTx(q sqlQuerier, ids []int64) ([]*model.Todo, error) {
	todos := make([]*model.Todo, 0, len(ids))
	for _, id := range ids {
		t, err := getTodoTx(q, id)
		if err != nil {
			return nil, err
		}
		todos = append(todos, t)
	}
	return todos, nil
}

func recordBatchLifecycleHistoryTx(q sqlQuerier, todos []*model.Todo, eventType, verb, actor, nowStr string) error {
	if len(todos) == 0 {
		return nil
	}
	// Insert descendants first and the root last so newest-first shows the root first.
	for i := len(todos) - 1; i >= 0; i-- {
		t := todos[i]
		summary := verb
		detail := ""
		if i == 0 && len(todos) > 1 {
			summary = fmt.Sprintf("%s (%d items)", verb, len(todos))
			detail = fmt.Sprintf("affected items: %d", len(todos))
		}
		if err := insertHistoryTx(q, historyInsert{
			todoID:    t.ID,
			todoTopic: t.Topic,
			eventType: eventType,
			summary:   summary,
			detail:    detail,
			actor:     actor,
			createdAt: nowStr,
		}); err != nil {
			return err
		}
	}
	return nil
}

func collectAllSubtreeIDsOrderedTx(q sqlQuerier, rootID int64) ([]int64, error) {
	result := []int64{rootID}
	queue := []int64{rootID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		childIDs, err := queryIDsTx(q, `SELECT id FROM todos WHERE parent_id = ? ORDER BY position ASC, id ASC`, cur)
		if err != nil {
			return nil, err
		}
		result = append(result, childIDs...)
		queue = append(queue, childIDs...)
	}
	return result, nil
}

func recordPurgeHistoryAndAncestorsTx(q sqlQuerier, rootTodo *model.Todo, actor, nowStr string) error {
	ids, err := collectAllSubtreeIDsOrderedTx(q, rootTodo.ID)
	if err != nil {
		return err
	}
	todos, err := fetchTodosByIDsTx(q, ids)
	if err != nil {
		return err
	}
	if err := recordBatchLifecycleHistoryTx(q, todos, model.HistoryEventPurge, "permanently purged", actor, nowStr); err != nil {
		return err
	}

	var survivingParentArg any
	if rootTodo.ParentID != nil {
		survivingParentArg = *rootTodo.ParentID
	}

	// Re-anchor any previously purged todos whose surviving_parent_id is in the subtree being purged.
	placeholders := make([]string, len(ids))
	updateArgs := make([]any, 0, 1+len(ids))
	updateArgs = append(updateArgs, survivingParentArg)
	for i, id := range ids {
		placeholders[i] = "?"
		updateArgs = append(updateArgs, id)
	}
	if _, err := q.Exec(
		`UPDATE todo_purged_parents SET surviving_parent_id = ? WHERE surviving_parent_id IN (`+strings.Join(placeholders, ", ")+`)`,
		updateArgs...,
	); err != nil {
		return err
	}

	// Record surviving parent for every todo being purged now.
	for _, id := range ids {
		if _, err := q.Exec(
			`INSERT INTO todo_purged_parents (todo_id, surviving_parent_id) VALUES (?, ?)
			 ON CONFLICT(todo_id) DO UPDATE SET surviving_parent_id = excluded.surviving_parent_id`,
			id, survivingParentArg,
		); err != nil {
			return err
		}
	}
	return nil
}

func collectVisibleSubtreeIDsWithPurgedTx(q sqlQuerier, rootID int64) (map[int64]bool, error) {
	aliveIDs, err := collectSubtreeIDsMultiTx(q, []int64{rootID})
	if err != nil {
		return nil, err
	}
	if len(aliveIDs) == 0 {
		// Check if rootID itself is a purged todo.
		var exists int
		err := q.QueryRow(`SELECT 1 FROM todo_purged_parents WHERE todo_id = ?`, rootID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return aliveIDs, nil
		}
		if err != nil {
			return nil, err
		}
		return map[int64]bool{rootID: true}, nil
	}

	visible := make(map[int64]bool, len(aliveIDs))
	placeholders := make([]string, 0, len(aliveIDs))
	args := make([]any, 0, len(aliveIDs))
	for id := range aliveIDs {
		visible[id] = true
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}

	purgedIDs, err := queryIDsTx(
		q,
		`SELECT todo_id FROM todo_purged_parents WHERE surviving_parent_id IN (`+strings.Join(placeholders, ", ")+`)`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	for _, pid := range purgedIDs {
		visible[pid] = true
	}
	return visible, nil
}

func todoOrHistoryExistsTx(q sqlQuerier, id int64) (bool, error) {
	var exists int
	err := q.QueryRow(`SELECT 1 FROM todos WHERE id = ?`, id).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = q.QueryRow(`SELECT 1 FROM todo_purged_parents WHERE todo_id = ?`, id).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = q.QueryRow(`SELECT 1 FROM todo_history WHERE todo_id = ? LIMIT 1`, id).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return false, nil
}

// History returns recorded history events matching filter, ordered newest first
// (CreatedAt DESC, ID DESC). Filtering is always applied before Limit.
func (s *Store) History(filter model.HistoryFilter) ([]*model.HistoryEvent, error) {
	if filter.Limit < 0 {
		return nil, fmt.Errorf("%w: limit must be a positive integer", ErrInvalidInput)
	}
	typeSet := make(map[string]bool, len(filter.EventTypes))
	for _, et := range filter.EventTypes {
		norm := strings.ToLower(strings.TrimSpace(et))
		if err := model.ValidateHistoryEventType(norm); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, err.Error())
		}
		typeSet[norm] = true
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var scopeVisible map[int64]bool
	if s.scopeRoot != nil {
		rootID := *s.scopeRoot
		if err := requireScopeRootTx(tx, rootID); err != nil {
			return nil, err
		}
		scopeVisible, err = collectVisibleSubtreeIDsWithPurgedTx(tx, rootID)
		if err != nil {
			return nil, err
		}
	}

	var parentVisible map[int64]bool
	if filter.ParentID != nil {
		pid := *filter.ParentID
		if pid <= 0 {
			return nil, fmt.Errorf("%w: parent ID must be positive", ErrInvalidInput)
		}
		if s.scopeRoot != nil {
			if !scopeVisible[pid] {
				return nil, fmt.Errorf("%w: todo #%d is outside subtree #%d", ErrOutOfScope, pid, *s.scopeRoot)
			}
		} else {
			exists, err := todoOrHistoryExistsTx(tx, pid)
			if err != nil {
				return nil, err
			}
			if !exists {
				return nil, fmt.Errorf("parent %d: %w", pid, ErrNotFound)
			}
		}
		parentVisible, err = collectVisibleSubtreeIDsWithPurgedTx(tx, pid)
		if err != nil {
			return nil, err
		}
	}

	if filter.TodoID != nil {
		tid := *filter.TodoID
		if tid <= 0 {
			return nil, fmt.Errorf("%w: todo ID must be positive", ErrInvalidInput)
		}
		if s.scopeRoot != nil {
			if !scopeVisible[tid] {
				return nil, fmt.Errorf("%w: todo #%d is outside subtree #%d", ErrOutOfScope, tid, *s.scopeRoot)
			}
		} else {
			exists, err := todoOrHistoryExistsTx(tx, tid)
			if err != nil {
				return nil, err
			}
			if !exists {
				return nil, fmt.Errorf("todo #%d: %w", tid, ErrNotFound)
			}
		}
	}

	var whereClauses []string
	var queryArgs []any

	if filter.TodoID != nil {
		whereClauses = append(whereClauses, "todo_id = ?")
		queryArgs = append(queryArgs, *filter.TodoID)
	}
	if len(typeSet) > 0 {
		types := make([]string, 0, len(typeSet))
		for t := range typeSet {
			types = append(types, t)
		}
		sort.Strings(types)
		ph := make([]string, len(types))
		for i, t := range types {
			ph[i] = "?"
			queryArgs = append(queryArgs, t)
		}
		whereClauses = append(whereClauses, "event_type IN ("+strings.Join(ph, ", ")+")")
	}
	actorFilter := strings.TrimSpace(filter.Actor)
	if actorFilter != "" {
		whereClauses = append(whereClauses, "actor = ?")
		queryArgs = append(queryArgs, actorFilter)
	}

	query := `SELECT id, todo_id, todo_topic, event_type, summary, detail, actor, old_parent_id, new_parent_id, created_at FROM todo_history`
	if len(whereClauses) > 0 {
		query += ` WHERE ` + strings.Join(whereClauses, " AND ")
	}
	query += ` ORDER BY id DESC`

	rows, err := tx.Query(query, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var events []*model.HistoryEvent
	for rows.Next() {
		var ev model.HistoryEvent
		var oldParent, newParent sql.NullInt64
		var createdStr string
		if err := rows.Scan(
			&ev.ID,
			&ev.TodoID,
			&ev.TodoTopic,
			&ev.EventType,
			&ev.Summary,
			&ev.Detail,
			&ev.Actor,
			&oldParent,
			&newParent,
			&createdStr,
		); err != nil {
			return nil, err
		}
		createdAt, err := parseTime(createdStr)
		if err != nil {
			return nil, fmt.Errorf("parse history created_at: %w", err)
		}
		ev.CreatedAt = createdAt.UTC()
		if oldParent.Valid {
			v := oldParent.Int64
			ev.OldParentID = &v
		}
		if newParent.Valid {
			v := newParent.Int64
			ev.NewParentID = &v
		}

		if scopeVisible != nil && !scopeVisible[ev.TodoID] {
			continue
		}
		if parentVisible != nil && !parentVisible[ev.TodoID] {
			continue
		}
		if filter.Since != nil && ev.CreatedAt.Before(filter.Since.UTC()) {
			continue
		}

		if scopeVisible != nil {
			maskOutOfScopeParentRefs(&ev, scopeVisible)
		}

		events = append(events, &ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(events, func(i, j int) bool {
		if !events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].CreatedAt.After(events[j].CreatedAt)
		}
		return events[i].ID > events[j].ID
	})

	if filter.Limit > 0 && len(events) > filter.Limit {
		events = events[:filter.Limit]
	}

	return events, nil
}

func maskOutOfScopeParentRefs(ev *model.HistoryEvent, visible map[int64]bool) {
	oldMasked := false
	newMasked := false
	if ev.OldParentID != nil && !visible[*ev.OldParentID] {
		ev.OldParentID = nil
		oldMasked = true
	}
	if ev.NewParentID != nil && !visible[*ev.NewParentID] {
		ev.NewParentID = nil
		newMasked = true
	}
	if !oldMasked && !newMasked {
		return
	}
	switch ev.EventType {
	case model.HistoryEventMove:
		ev.Summary = formatMoveSummary(ev.OldParentID, ev.NewParentID, oldMasked, newMasked)
		ev.Detail = formatMoveDetail(ev.OldParentID, ev.NewParentID, oldMasked, newMasked)
	case model.HistoryEventAdd:
		if newMasked {
			ev.Summary = formatAddSummary(nil, true)
		}
	}
}
