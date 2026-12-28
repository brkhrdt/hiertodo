package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"todo/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestHistoryAllEventsAndDeterministicOrdering(t *testing.T) {
	st := openTestStore(t)

	root, err := st.Create(model.CreateInput{
		Topic:       "Project Alpha",
		Description: "Line 1\nLine 2",
		ChildMode:   model.ChildModeList,
	})
	if err != nil {
		t.Fatalf("Create root: %v", err)
	}
	other, err := st.Create(model.CreateInput{
		Topic:     "Project Beta",
		ChildMode: model.ChildModeSet,
	})
	if err != nil {
		t.Fatalf("Create other: %v", err)
	}
	child, err := st.Create(model.CreateInput{
		Topic:    "Task 1",
		ParentID: &root.ID,
	})
	if err != nil {
		t.Fatalf("Create child: %v", err)
	}

	// Edit + status + move in one Update call (atomically produces move, status, edit).
	newTopic := "Task 1 Renamed"
	newPrio := model.PriorityHigh
	newStatus := model.StatusDone
	if _, err := st.Update(child.ID, model.UpdateInput{
		Topic:     &newTopic,
		Priority:  &newPrio,
		Status:    &newStatus,
		SetParent: true,
		ParentID:  &other.ID,
	}); err != nil {
		t.Fatalf("Update child: %v", err)
	}

	// Reopen, then MarkDone again.
	if _, changed, err := st.Reopen(child.ID); err != nil || !changed {
		t.Fatalf("Reopen child: changed=%v err=%v", changed, err)
	}
	if _, changed, err := st.MarkDone(child.ID); err != nil || !changed {
		t.Fatalf("MarkDone child: changed=%v err=%v", changed, err)
	}

	// Add note.
	if _, err := st.AddNote(child.ID, "First line\nSecond line\nThird line"); err != nil {
		t.Fatalf("AddNote: %v", err)
	}

	// Soft-delete, restore, purge.
	if _, err := st.SoftDelete(child.ID); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if _, err := st.Restore(child.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if err := st.Purge(child.ID); err != nil {
		t.Fatalf("Purge: %v", err)
	}

	events, err := st.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("History: %v", err)
	}

	// Expected sequence from oldest to newest:
	// 1: add root
	// 2: add other
	// 3: add child
	// 4: move child (root -> other)
	// 5: status child (open -> done)
	// 6: edit child (topic, priority)
	// 7: status child (done -> open)
	// 8: status child (open -> done)
	// 9: note child
	// 10: delete child
	// 11: restore child
	// 12: purge child
	if len(events) != 12 {
		t.Fatalf("expected 12 history events, got %d", len(events))
	}

	// Verify newest-first ordering (non-increasing CreatedAt, strictly decreasing ID when equal).
	for i := 1; i < len(events); i++ {
		prev, cur := events[i-1], events[i]
		if prev.CreatedAt.Before(cur.CreatedAt) {
			t.Fatalf("events not sorted newest-first at index %d: %v < %v", i, prev.CreatedAt, cur.CreatedAt)
		}
		if prev.CreatedAt.Equal(cur.CreatedAt) && prev.ID <= cur.ID {
			t.Fatalf("tie-breaker not deterministic at index %d: id %d <= %d", i, prev.ID, cur.ID)
		}
	}

	expectedTypes := []string{
		model.HistoryEventPurge,
		model.HistoryEventRestore,
		model.HistoryEventDelete,
		model.HistoryEventNote,
		model.HistoryEventStatus,
		model.HistoryEventStatus,
		model.HistoryEventEdit,
		model.HistoryEventStatus,
		model.HistoryEventMove,
		model.HistoryEventAdd,
		model.HistoryEventAdd,
		model.HistoryEventAdd,
	}
	for i, want := range expectedTypes {
		if events[i].EventType != want {
			t.Errorf("event[%d]: got type %q, want %q (summary=%q)", i, events[i].EventType, want, events[i].Summary)
		}
	}

	// Verify append-only trigger prevents UPDATE on todo_history.
	if _, err := st.DB().Exec(`UPDATE todo_history SET summary = 'tampered' WHERE id = ?`, events[0].ID); err == nil {
		t.Fatalf("expected UPDATE on todo_history to fail due to append-only trigger")
	}
}

func TestHistoryNoPhantomEventsOnNoOpOrFailure(t *testing.T) {
	st := openTestStore(t)

	todo, err := st.Create(model.CreateInput{Topic: "Stable Task"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// No-op Reopen (already open) should not log.
	if _, changed, err := st.Reopen(todo.ID); err != nil || changed {
		t.Fatalf("Reopen on open todo: changed=%v err=%v", changed, err)
	}

	// No-op Update (same topic) should not log.
	sameTopic := "Stable Task"
	if _, err := st.Update(todo.ID, model.UpdateInput{Topic: &sameTopic}); err != nil {
		t.Fatalf("no-op Update: %v", err)
	}

	// MarkDone, then duplicate MarkDone (no-op).
	if _, changed, err := st.MarkDone(todo.ID); err != nil || !changed {
		t.Fatalf("MarkDone: changed=%v err=%v", changed, err)
	}
	if _, changed, err := st.MarkDone(todo.ID); err != nil || changed {
		t.Fatalf("duplicate MarkDone: changed=%v err=%v", changed, err)
	}

	// Failed mutations should not log.
	empty := "   "
	if _, err := st.Update(todo.ID, model.UpdateInput{Topic: &empty}); err == nil {
		t.Fatalf("expected error on empty topic update")
	}
	if _, err := st.AddNote(todo.ID, "   "); err == nil {
		t.Fatalf("expected error on empty note")
	}
	if _, err := st.Update(todo.ID, model.UpdateInput{SetParent: true, ParentID: &todo.ID}); !errors.Is(err, ErrCycle) {
		t.Fatalf("expected ErrCycle on self-parent, got %v", err)
	}

	events, err := st.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected exactly 2 events (add + status), got %d", len(events))
	}
	if events[0].EventType != model.HistoryEventStatus || events[1].EventType != model.HistoryEventAdd {
		t.Fatalf("unexpected events: %q, %q", events[0].EventType, events[1].EventType)
	}
}

func TestHistoryFilteringBeforeLimiting(t *testing.T) {
	st := openTestStore(t)

	a, _ := st.Create(model.CreateInput{Topic: "Task A"})
	b, _ := st.Create(model.CreateInput{Topic: "Task B"})

	// Interleave status and note events so notes are newest.
	_, _, _ = st.MarkDone(a.ID)
	_, _, _ = st.Reopen(a.ID)
	_, _, _ = st.MarkDone(b.ID)
	_, _ = st.AddNote(a.ID, "Note 1")
	_, _ = st.AddNote(a.ID, "Note 2")
	_, _ = st.AddNote(b.ID, "Note 3")

	// Filter to status events with Limit=2: must return the 2 newest status events,
	// not slice the top 2 overall events (which are notes).
	events, err := st.History(model.HistoryFilter{
		EventTypes: []string{model.HistoryEventStatus},
		Limit:      2,
	})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 status events, got %d", len(events))
	}
	if events[0].TodoID != b.ID || events[1].TodoID != a.ID {
		t.Fatalf("unexpected status events: todo #%d then #%d", events[0].TodoID, events[1].TodoID)
	}
}

func TestHistoryScopingMovedRemovedRestoredPurged(t *testing.T) {
	st := openTestStore(t)

	tree1, _ := st.Create(model.CreateInput{Topic: "Secret Tree 1"})
	tree2, _ := st.Create(model.CreateInput{Topic: "Allowed Tree 2"})

	// Create item under tree1, then move it into tree2.
	movedIn, _ := st.Create(model.CreateInput{Topic: "Moved In Item", ParentID: &tree1.ID})
	if _, err := st.Update(movedIn.ID, model.UpdateInput{SetParent: true, ParentID: &tree2.ID}); err != nil {
		t.Fatalf("move into tree2: %v", err)
	}

	// Create item under tree2, edit it, then move it OUT to tree1.
	movedOut, _ := st.Create(model.CreateInput{Topic: "Moved Out Item", ParentID: &tree2.ID})
	if _, err := st.AddNote(movedOut.ID, "Note while in tree2"); err != nil {
		t.Fatalf("note movedOut: %v", err)
	}
	if _, err := st.Update(movedOut.ID, model.UpdateInput{SetParent: true, ParentID: &tree1.ID}); err != nil {
		t.Fatalf("move out to tree1: %v", err)
	}

	// Soft-delete and restore an item under tree2.
	delRestored, _ := st.Create(model.CreateInput{Topic: "Soft Deleted Item", ParentID: &tree2.ID})
	if _, err := st.SoftDelete(delRestored.ID); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if _, err := st.Restore(delRestored.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	// Purge a parent and child under tree2, and purge an item under tree1.
	purgedParent, _ := st.Create(model.CreateInput{Topic: "Purged Parent", ParentID: &tree2.ID})
	purgedChild, _ := st.Create(model.CreateInput{Topic: "Purged Child", ParentID: &purgedParent.ID})
	if err := st.Purge(purgedParent.ID); err != nil {
		t.Fatalf("Purge under tree2: %v", err)
	}
	secretPurged, _ := st.Create(model.CreateInput{Topic: "Secret Purged", ParentID: &tree1.ID})
	if err := st.Purge(secretPurged.ID); err != nil {
		t.Fatalf("Purge under tree1: %v", err)
	}

	scoped2 := st.WithSubtree(tree2.ID)
	events, err := scoped2.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("scoped2 History: %v", err)
	}

	seenMovedInMove := false
	seenMovedInAdd := false
	seenPurgedParent := false
	seenPurgedChild := false

	for _, ev := range events {
		// Must never see tree1, movedOut, or secretPurged.
		if ev.TodoID == tree1.ID || ev.TodoID == movedOut.ID || ev.TodoID == secretPurged.ID {
			t.Fatalf("scoped2 leaked out-of-scope event for todo #%d (%s)", ev.TodoID, ev.TodoTopic)
		}
		// Must never leak tree1's ID in OldParentID, NewParentID, Summary, or Detail.
		if ev.OldParentID != nil && *ev.OldParentID == tree1.ID {
			t.Fatalf("scoped2 leaked out-of-scope OldParentID #%d", tree1.ID)
		}
		if ev.NewParentID != nil && *ev.NewParentID == tree1.ID {
			t.Fatalf("scoped2 leaked out-of-scope NewParentID #%d", tree1.ID)
		}
		if ev.TodoID == movedIn.ID && ev.EventType == model.HistoryEventMove {
			seenMovedInMove = true
			if !strings.Contains(ev.Summary, "(outside scope)") {
				t.Errorf("expected masked move summary, got %q", ev.Summary)
			}
			if strings.Contains(ev.Summary, "#1") || strings.Contains(ev.Detail, "#1") {
				t.Errorf("move event leaked out-of-scope parent #1: summary=%q detail=%q", ev.Summary, ev.Detail)
			}
		}
		if ev.TodoID == movedIn.ID && ev.EventType == model.HistoryEventAdd {
			seenMovedInAdd = true
			if strings.Contains(ev.Summary, "#1") {
				t.Errorf("add event leaked out-of-scope parent #1: summary=%q", ev.Summary)
			}
		}
		if ev.TodoID == purgedParent.ID && ev.EventType == model.HistoryEventPurge {
			seenPurgedParent = true
		}
		if ev.TodoID == purgedChild.ID && ev.EventType == model.HistoryEventPurge {
			seenPurgedChild = true
		}
	}

	if !seenMovedInMove || !seenMovedInAdd {
		t.Fatalf("expected movedIn move (%v) and add (%v) events in scoped2", seenMovedInMove, seenMovedInAdd)
	}
	if !seenPurgedParent || !seenPurgedChild {
		t.Fatalf("expected purgedParent (%v) and purgedChild (%v) purge events in scoped2", seenPurgedParent, seenPurgedChild)
	}

	// Out-of-scope --parent and --todo must fail with ErrOutOfScope.
	if _, err := scoped2.History(model.HistoryFilter{ParentID: &tree1.ID}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("expected ErrOutOfScope for parent tree1, got %v", err)
	}
	if _, err := scoped2.History(model.HistoryFilter{TodoID: &secretPurged.ID}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("expected ErrOutOfScope for secretPurged, got %v", err)
	}
	if _, err := scoped2.History(model.HistoryFilter{TodoID: &movedOut.ID}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("expected ErrOutOfScope for movedOut, got %v", err)
	}

	// In-scope purged todo query must succeed.
	purgedEvents, err := scoped2.History(model.HistoryFilter{TodoID: &purgedChild.ID})
	if err != nil {
		t.Fatalf("scoped2 History for purgedChild: %v", err)
	}
	if len(purgedEvents) < 2 {
		t.Fatalf("expected at least 2 events (add + purge) for purgedChild, got %d", len(purgedEvents))
	}
}

func TestHistoryNestedPurgeReanchorsSurvivingParent(t *testing.T) {
	st := openTestStore(t)

	grand, _ := st.Create(model.CreateInput{Topic: "Grandparent"})
	parent, _ := st.Create(model.CreateInput{Topic: "Parent", ParentID: &grand.ID})
	child, _ := st.Create(model.CreateInput{Topic: "Child", ParentID: &parent.ID})

	// Purge child first (surviving_parent = parent), then purge parent (surviving_parent = grand).
	if err := st.Purge(child.ID); err != nil {
		t.Fatalf("Purge child: %v", err)
	}
	if err := st.Purge(parent.ID); err != nil {
		t.Fatalf("Purge parent: %v", err)
	}

	scopedGrand := st.WithSubtree(grand.ID)
	events, err := scopedGrand.History(model.HistoryFilter{TodoID: &child.ID})
	if err != nil {
		t.Fatalf("scopedGrand History for re-anchored child: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events (purge + add) for re-anchored child, got %d", len(events))
	}
}

func TestHistoryOldDatabaseCompatibilityNeverInventsEvents(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	legacySchema := `
CREATE TABLE todos (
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
CREATE TABLE notes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	todo_id INTEGER NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
	content TEXT NOT NULL,
	created_at TEXT NOT NULL
);
INSERT INTO todos (id, topic, created_at, updated_at) VALUES (1, 'Legacy Task', '2025-01-01T00:00:00Z', '2025-01-02T00:00:00Z');
INSERT INTO notes (id, todo_id, content, created_at) VALUES (1, 1, 'Legacy note', '2025-01-02T00:00:00Z');
`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("exec legacy schema: %v", err)
	}
	_ = rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Must return 0 events — never invent past events.
	events, err := st.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("History on legacy db: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 events on legacy db, got %d", len(events))
	}

	// Filtering by existing legacy todo ID must return 0 events (not ErrNotFound).
	legacyID := int64(1)
	events, err = st.History(model.HistoryFilter{TodoID: &legacyID})
	if err != nil {
		t.Fatalf("History --todo 1 on legacy db: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 events for legacy todo #1, got %d", len(events))
	}

	// Subsequent mutations must record history normally.
	if _, _, err := st.MarkDone(1); err != nil {
		t.Fatalf("MarkDone legacy todo: %v", err)
	}
	events, err = st.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("History after mutation on legacy db: %v", err)
	}
	if len(events) != 1 || events[0].EventType != model.HistoryEventStatus {
		t.Fatalf("expected 1 status event after mutating legacy todo, got %d", len(events))
	}
}

func TestHistoryMachineAtomicityAndActorFilter(t *testing.T) {
	st := openTestStore(t)

	// Prepare sidecar tables as machine callers do.
	_, err := st.DB().Exec(`
		CREATE TABLE agentorg_meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
		CREATE TABLE agentorg_creators (todo_id INTEGER PRIMARY KEY, creator_kind TEXT NOT NULL, creator_id TEXT NOT NULL, created_at TEXT NOT NULL);
		CREATE TABLE agentorg_activity (agent_id TEXT NOT NULL, todo_id INTEGER NOT NULL, last_seq INTEGER NOT NULL, last_action TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (agent_id, todo_id));
		INSERT INTO agentorg_meta (key, value) VALUES ('policy_gen', 5);
	`)
	if err != nil {
		t.Fatalf("create sidecar tables: %v", err)
	}

	scope := MachineScope{FullAccess: true}
	goodGuard := MachineGuard{
		ExpectedGeneration: &MachineGenerationCheck{Namespace: "agentorg", Key: "policy_gen", Value: 5},
	}
	badGuard := MachineGuard{
		ExpectedGeneration: &MachineGenerationCheck{Namespace: "agentorg", Key: "policy_gen", Value: 999},
	}
	sidecars := &MachineSidecars{
		Namespace:      "agentorg",
		RecordCreator:  &MachineCreatorSidecar{Kind: "agent", ID: "worker-alpha"},
		RecordActivity: &MachineActivitySidecar{ActorID: "worker-alpha", Action: "add"},
	}

	// Failed guard must roll back and produce ZERO history events.
	if _, err := st.MachineCreate(scope, badGuard, sidecars, model.CreateInput{Topic: "Should Fail"}); err == nil {
		t.Fatalf("expected precondition failure")
	}
	events, err := st.History(model.HistoryFilter{})
	if err != nil {
		t.Fatalf("History after failed MachineCreate: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 events after failed MachineCreate, got %d", len(events))
	}

	// Successful MachineCreate records actor.
	created, err := st.MachineCreate(scope, goodGuard, sidecars, model.CreateInput{Topic: "Machine Task"})
	if err != nil {
		t.Fatalf("MachineCreate: %v", err)
	}
	if _, err := st.AddNote(created.ID, "Human note without actor"); err != nil {
		t.Fatalf("AddNote: %v", err)
	}

	// Filter by actor.
	alphaEvents, err := st.History(model.HistoryFilter{Actor: "worker-alpha"})
	if err != nil {
		t.Fatalf("History actor filter: %v", err)
	}
	if len(alphaEvents) != 1 || alphaEvents[0].TodoID != created.ID || alphaEvents[0].Actor != "worker-alpha" {
		t.Fatalf("unexpected actor-filtered events: %+v", alphaEvents)
	}
}

func TestHistorySinceFilterAndTimestampPrecision(t *testing.T) {
	st := openTestStore(t)

	t1, _ := st.Create(model.CreateInput{Topic: "Old Task"})
	// Insert a backdated event directly to verify timestamp comparison (including Z vs .5Z).
	_, err := st.DB().Exec(
		`INSERT INTO todo_history (todo_id, todo_topic, event_type, summary, detail, actor, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t1.ID, t1.Topic, model.HistoryEventEdit, "backdated exact second", "", "", "2026-01-01T10:00:00Z",
	)
	if err != nil {
		t.Fatalf("insert backdated 1: %v", err)
	}
	_, err = st.DB().Exec(
		`INSERT INTO todo_history (todo_id, todo_topic, event_type, summary, detail, actor, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t1.ID, t1.Topic, model.HistoryEventEdit, "backdated half second", "", "", "2026-01-01T10:00:00.5Z",
	)
	if err != nil {
		t.Fatalf("insert backdated 2: %v", err)
	}

	since := time.Date(2026, 1, 1, 10, 0, 0, 250000000, time.UTC)
	events, err := st.History(model.HistoryFilter{Since: &since})
	if err != nil {
		t.Fatalf("History --since: %v", err)
	}
	// Should include t1's creation (now) and "backdated half second" (10:00:00.5Z),
	// and exclude "backdated exact second" (10:00:00Z).
	if len(events) != 2 {
		t.Fatalf("expected 2 events >= since, got %d", len(events))
	}
	if events[1].Summary != "backdated half second" {
		t.Fatalf("expected second event to be 'backdated half second', got %q", events[1].Summary)
	}
}
