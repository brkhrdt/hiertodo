package store_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"todo/internal/config"
	"todo/internal/model"
	"todo/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func int64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func TestCreateHierarchyAndListOrdering(t *testing.T) {
	st := openTestStore(t)

	root, err := st.Create(model.CreateInput{
		Topic:       "Release v1.0",
		Description: "Top-level project",
		ChildMode:   model.ChildModeList,
		Priority:    model.PriorityHigh,
	})
	if err != nil {
		t.Fatalf("create root: %v", err)
	}
	if root.ID == 0 || root.Status != model.StatusOpen || root.ChildMode != model.ChildModeList {
		t.Fatalf("unexpected root: %+v", root)
	}

	step1, err := st.Create(model.CreateInput{
		Topic:    "Write code",
		ParentID: &root.ID,
	})
	if err != nil {
		t.Fatalf("create step1: %v", err)
	}
	step3, err := st.Create(model.CreateInput{
		Topic:     "Deploy",
		ParentID:  &root.ID,
		ChildMode: model.ChildModeSet,
	})
	if err != nil {
		t.Fatalf("create step3: %v", err)
	}
	// Insert step2 at position 2 (between step1 and step3).
	step2, err := st.Create(model.CreateInput{
		Topic:    "Run tests",
		ParentID: &root.ID,
		Position: intPtr(2),
	})
	if err != nil {
		t.Fatalf("create step2: %v", err)
	}
	// Insert step0 at position 1.
	step0, err := st.Create(model.CreateInput{
		Topic:    "Design schema",
		ParentID: &root.ID,
		Position: intPtr(1),
	})
	if err != nil {
		t.Fatalf("create step0: %v", err)
	}

	// 3rd level nested child under step3 (set mode).
	subSet, err := st.Create(model.CreateInput{
		Topic:     "Verify prod",
		ParentID:  &step3.ID,
		ChildMode: model.ChildModeList,
	})
	if err != nil {
		t.Fatalf("create level 3: %v", err)
	}
	// 4th level nested child under subSet (list mode).
	subList, err := st.Create(model.CreateInput{
		Topic:    "Check health endpoint",
		ParentID: &subSet.ID,
	})
	if err != nil {
		t.Fatalf("create level 4: %v", err)
	}
	if subList.Position != 1 {
		t.Fatalf("expected level 4 position 1, got %d", subList.Position)
	}

	children, err := st.ListChildren(root.ID, false)
	if err != nil {
		t.Fatalf("list children: %v", err)
	}
	wantIDs := []int64{step0.ID, step1.ID, step2.ID, step3.ID}
	if len(children) != len(wantIDs) {
		t.Fatalf("got %d children, want %d", len(children), len(wantIDs))
	}
	for i, wantID := range wantIDs {
		if children[i].ID != wantID || children[i].Position != i+1 {
			t.Errorf("child[%d] = (id=%d, pos=%d), want (id=%d, pos=%d)",
				i, children[i].ID, children[i].Position, wantID, i+1)
		}
	}
}

func TestValidationErrors(t *testing.T) {
	st := openTestStore(t)

	if _, err := st.Create(model.CreateInput{Topic: "   "}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("empty topic: got %v, want ErrInvalidInput", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "x", ChildMode: "bag"}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("invalid mode: got %v, want ErrInvalidInput", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "x", Priority: 9}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("invalid priority: got %v, want ErrInvalidInput", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "x", Position: intPtr(1)}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("pos on root: got %v, want ErrInvalidInput", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "x", ParentID: int64Ptr(999)}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing parent: got %v, want ErrNotFound", err)
	}

	setParent, err := st.Create(model.CreateInput{Topic: "Set parent", ChildMode: model.ChildModeSet})
	if err != nil {
		t.Fatalf("create set parent: %v", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "c", ParentID: &setParent.ID, Position: intPtr(1)}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("pos on set parent: got %v, want ErrInvalidInput", err)
	}

	listParent, err := st.Create(model.CreateInput{Topic: "List parent", ChildMode: model.ChildModeList})
	if err != nil {
		t.Fatalf("create list parent: %v", err)
	}
	if _, err := st.Create(model.CreateInput{Topic: "c", ParentID: &listParent.ID, Position: intPtr(0)}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("pos 0: got %v, want ErrInvalidInput", err)
	}
}

func TestUpdateOrderingModeSwitchReparentAndCycles(t *testing.T) {
	st := openTestStore(t)

	listP, _ := st.Create(model.CreateInput{Topic: "ListP", ChildMode: model.ChildModeList})
	setP, _ := st.Create(model.CreateInput{Topic: "SetP", ChildMode: model.ChildModeSet})

	a, _ := st.Create(model.CreateInput{Topic: "A", ParentID: &listP.ID})
	b, _ := st.Create(model.CreateInput{Topic: "B", ParentID: &listP.ID})
	c, _ := st.Create(model.CreateInput{Topic: "C", ParentID: &listP.ID})

	// Move C up to pos 1 -> order C, A, B
	if _, err := st.Update(c.ID, model.UpdateInput{Position: intPtr(1)}); err != nil {
		t.Fatalf("move C to 1: %v", err)
	}
	got, _ := st.ListChildren(listP.ID, false)
	if got[0].ID != c.ID || got[1].ID != a.ID || got[2].ID != b.ID {
		t.Fatalf("expected order C,A,B; got %d,%d,%d", got[0].ID, got[1].ID, got[2].ID)
	}

	// Move C down to pos 3 -> order A, B, C
	if _, err := st.Update(c.ID, model.UpdateInput{Position: intPtr(3)}); err != nil {
		t.Fatalf("move C to 3: %v", err)
	}
	got, _ = st.ListChildren(listP.ID, false)
	if got[0].ID != a.ID || got[1].ID != b.ID || got[2].ID != c.ID {
		t.Fatalf("expected order A,B,C; got %d,%d,%d", got[0].ID, got[1].ID, got[2].ID)
	}

	// Add two children to setP, then switch setP to list mode.
	s1, _ := st.Create(model.CreateInput{Topic: "S1", ParentID: &setP.ID})
	s2, _ := st.Create(model.CreateInput{Topic: "S2", ParentID: &setP.ID})
	if _, err := st.Update(setP.ID, model.UpdateInput{ChildMode: strPtr(model.ChildModeList)}); err != nil {
		t.Fatalf("switch setP to list: %v", err)
	}
	setKids, _ := st.ListChildren(setP.ID, false)
	if len(setKids) != 2 || setKids[0].ID != s1.ID || setKids[0].Position != 1 || setKids[1].ID != s2.ID || setKids[1].Position != 2 {
		t.Fatalf("unexpected positions after set->list switch: %+v, %+v", setKids[0], setKids[1])
	}

	// Reparent B from listP to setP at position 1; verify listP compacts and setP shifts.
	if _, err := st.Update(b.ID, model.UpdateInput{SetParent: true, ParentID: &setP.ID, Position: intPtr(1)}); err != nil {
		t.Fatalf("reparent B to setP pos 1: %v", err)
	}
	listKids, _ := st.ListChildren(listP.ID, false)
	if len(listKids) != 2 || listKids[0].ID != a.ID || listKids[0].Position != 1 || listKids[1].ID != c.ID || listKids[1].Position != 2 {
		t.Fatalf("listP did not compact properly: %+v", listKids)
	}
	setKids, _ = st.ListChildren(setP.ID, false)
	if len(setKids) != 3 || setKids[0].ID != b.ID || setKids[0].Position != 1 || setKids[1].ID != s1.ID || setKids[1].Position != 2 || setKids[2].ID != s2.ID || setKids[2].Position != 3 {
		t.Fatalf("setP did not insert properly: %+v", setKids)
	}

	// Cycle checks: self-parent and moving parent under grandchild.
	if _, err := st.Update(setP.ID, model.UpdateInput{SetParent: true, ParentID: &setP.ID}); !errors.Is(err, store.ErrCycle) {
		t.Errorf("self-parent: got %v, want ErrCycle", err)
	}
	grand, _ := st.Create(model.CreateInput{Topic: "Grand", ParentID: &b.ID})
	if _, err := st.Update(setP.ID, model.UpdateInput{SetParent: true, ParentID: &grand.ID}); !errors.Is(err, store.ErrCycle) {
		t.Errorf("descendant cycle: got %v, want ErrCycle", err)
	}
}

func TestDoneReopenAndAppendOnlyNotes(t *testing.T) {
	st := openTestStore(t)

	todo, err := st.Create(model.CreateInput{Topic: "Task"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	doneTodo, changed, err := st.MarkDone(todo.ID)
	if err != nil || !changed || doneTodo.Status != model.StatusDone || doneTodo.CompletedAt == nil {
		t.Fatalf("mark done failed: todo=%+v changed=%v err=%v", doneTodo, changed, err)
	}
	againTodo, changed, err := st.MarkDone(todo.ID)
	if err != nil || changed || !againTodo.CompletedAt.Equal(*doneTodo.CompletedAt) {
		t.Fatalf("idempotent mark done failed: changed=%v err=%v", changed, err)
	}

	reopened, changed, err := st.Reopen(todo.ID)
	if err != nil || !changed || reopened.Status != model.StatusOpen || reopened.CompletedAt != nil {
		t.Fatalf("reopen failed: todo=%+v changed=%v err=%v", reopened, changed, err)
	}
	_, changed, err = st.Reopen(todo.ID)
	if err != nil || changed {
		t.Fatalf("idempotent reopen failed: changed=%v err=%v", changed, err)
	}

	n1, err := st.AddNote(todo.ID, "first progress update")
	if err != nil {
		t.Fatalf("add note 1: %v", err)
	}
	n2, err := st.AddNote(todo.ID, "second progress update")
	if err != nil {
		t.Fatalf("add note 2: %v", err)
	}
	notes, err := st.ListNotes(todo.ID)
	if err != nil || len(notes) != 2 {
		t.Fatalf("list notes: len=%d err=%v", len(notes), err)
	}
	if notes[0].ID != n1.ID || notes[1].ID != n2.ID {
		t.Errorf("notes out of order: %+v", notes)
	}

	// Verify DB-level trigger blocks note updates.
	if _, err := st.DB().Exec(`UPDATE notes SET content = 'tampered' WHERE id = ?`, n1.ID); err == nil {
		t.Fatalf("expected SQL UPDATE on notes to fail due to append-only trigger")
	}

	// Soft-deleting todo blocks adding further notes.
	if _, err := st.SoftDelete(todo.ID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if _, err := st.AddNote(todo.ID, "late note"); !errors.Is(err, store.ErrDeleted) {
		t.Errorf("note on deleted todo: got %v, want ErrDeleted", err)
	}
}

func TestNoteSummaries(t *testing.T) {
	st := openTestStore(t)

	noNotes, _ := st.Create(model.CreateInput{Topic: "No notes"})
	oneNote, _ := st.Create(model.CreateInput{Topic: "One note"})
	twoNotes, _ := st.Create(model.CreateInput{Topic: "Two notes"})

	n1, err := st.AddNote(oneNote.ID, "only note")
	if err != nil {
		t.Fatalf("add note: %v", err)
	}
	_, err = st.AddNote(twoNotes.ID, "first")
	if err != nil {
		t.Fatalf("add note 1: %v", err)
	}
	n2b, err := st.AddNote(twoNotes.ID, "second")
	if err != nil {
		t.Fatalf("add note 2: %v", err)
	}

	summaries, err := st.NoteSummaries()
	if err != nil {
		t.Fatalf("NoteSummaries: %v", err)
	}
	if _, exists := summaries[noNotes.ID]; exists {
		t.Errorf("did not expect summary for todo without notes")
	}
	if s := summaries[oneNote.ID]; s.Count != 1 || !s.LastNoteAt.Equal(n1.CreatedAt) {
		t.Errorf("oneNote summary = %+v, want count=1 last=%v", s, n1.CreatedAt)
	}
	if s := summaries[twoNotes.ID]; s.Count != 2 || !s.LastNoteAt.Equal(n2b.CreatedAt) {
		t.Errorf("twoNotes summary = %+v, want count=2 last=%v", s, n2b.CreatedAt)
	}
}

func TestSearch(t *testing.T) {
	st := openTestStore(t)

	if _, err := st.Search("   ", model.ListFilter{}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("empty search: got %v, want ErrInvalidInput", err)
	}

	t1, _ := st.Create(model.CreateInput{Topic: "Deploy API", Description: "Configure TLS certificates"})
	t2, _ := st.Create(model.CreateInput{Topic: "Database migration", Description: "100% tested_script"})
	t3, _ := st.Create(model.CreateInput{Topic: "Write docs"})
	_, _ = st.AddNote(t3.ID, "Remember to document TLS rotation")
	_, _ = st.AddNote(t3.ID, "Second unrelated note")
	tDel, _ := st.Create(model.CreateInput{Topic: "Deleted TLS item"})
	_, _ = st.SoftDelete(tDel.ID)

	// Case-insensitive search across topic, description, and notes (excluding deleted by default).
	res, err := st.Search("tls", model.ListFilter{})
	if err != nil {
		t.Fatalf("search tls: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 active matches for 'tls', got %d: %+v", len(res), res)
	}
	if m1 := res[t1.ID]; m1 == nil || m1.MatchedTopic || !m1.MatchedDescription || len(m1.MatchedNotes) != 0 {
		t.Errorf("unexpected match for t1: %+v", m1)
	}
	if m3 := res[t3.ID]; m3 == nil || m3.MatchedTopic || m3.MatchedDescription || len(m3.MatchedNotes) != 1 {
		t.Errorf("unexpected match for t3: %+v", m3)
	}

	// Escaping LIKE wildcards % and _.
	resPct, err := st.Search("100%", model.ListFilter{})
	if err != nil || len(resPct) != 1 || resPct[t2.ID] == nil {
		t.Fatalf("expected only t2 for '100%%', got %+v (err=%v)", resPct, err)
	}
	resUnder, err := st.Search("_script", model.ListFilter{})
	if err != nil || len(resUnder) != 1 || resUnder[t2.ID] == nil {
		t.Fatalf("expected only t2 for '_script', got %+v (err=%v)", resUnder, err)
	}

	// Delete filter behavior.
	resDel, err := st.Search("tls", model.ListFilter{OnlyDeleted: true})
	if err != nil || len(resDel) != 1 || resDel[tDel.ID] == nil || !resDel[tDel.ID].MatchedTopic {
		t.Fatalf("expected only tDel for OnlyDeleted search, got %+v (err=%v)", resDel, err)
	}
}

func TestSoftDeleteRestoreAndPermanentPurge(t *testing.T) {
	st := openTestStore(t)

	root, _ := st.Create(model.CreateInput{Topic: "Root", ChildMode: model.ChildModeList})
	c1, _ := st.Create(model.CreateInput{Topic: "C1", ParentID: &root.ID})
	c2, _ := st.Create(model.CreateInput{Topic: "C2", ParentID: &root.ID})
	gc, _ := st.Create(model.CreateInput{Topic: "GC", ParentID: &c1.ID})
	if _, err := st.AddNote(c1.ID, "important note"); err != nil {
		t.Fatalf("add note: %v", err)
	}

	// Soft-delete c1 (should delete c1 and gc, compact c2 to pos 1).
	cnt, err := st.SoftDelete(c1.ID)
	if err != nil || cnt != 2 {
		t.Fatalf("soft delete c1: cnt=%d err=%v", cnt, err)
	}

	active, err := st.List(model.ListFilter{})
	if err != nil || len(active) != 2 {
		t.Fatalf("expected 2 active todos (root, c2), got %d (err=%v)", len(active), err)
	}
	c2Refreshed, _ := st.Get(c2.ID)
	if c2Refreshed.Position != 1 {
		t.Errorf("expected c2 compacted to pos 1, got %d", c2Refreshed.Position)
	}

	onlyDel, err := st.List(model.ListFilter{OnlyDeleted: true})
	if err != nil || len(onlyDel) != 2 {
		t.Fatalf("expected 2 deleted todos, got %d (err=%v)", len(onlyDel), err)
	}
	all, err := st.List(model.ListFilter{IncludeDeleted: true})
	if err != nil || len(all) != 4 {
		t.Fatalf("expected 4 total todos, got %d (err=%v)", len(all), err)
	}

	// Cannot restore gc while c1 is deleted; restoring c1 restores both c1 and gc.
	// Soft-delete root as well to verify parent-must-be-restored check.
	if _, err := st.SoftDelete(root.ID); err != nil {
		t.Fatalf("soft delete root: %v", err)
	}
	if _, err := st.Restore(c1.ID); !errors.Is(err, store.ErrDeleted) {
		t.Errorf("restore child while parent deleted: got %v, want ErrDeleted", err)
	}
	restoredRootCnt, err := st.Restore(root.ID)
	if err != nil || restoredRootCnt != 2 {
		// root and c2 were deleted in this batch; c1 and gc had an earlier deleted_at!
		t.Fatalf("restore root: cnt=%d err=%v", restoredRootCnt, err)
	}
	restoredC1Cnt, err := st.Restore(c1.ID)
	if err != nil || restoredC1Cnt != 2 {
		t.Fatalf("restore c1: cnt=%d err=%v", restoredC1Cnt, err)
	}
	if _, err := st.Get(gc.ID); err != nil {
		t.Fatalf("get restored gc: %v", err)
	}

	// Soft-delete c1 again, then permanently purge it.
	if _, err := st.SoftDelete(c1.ID); err != nil {
		t.Fatalf("soft delete c1 again: %v", err)
	}
	if err := st.Purge(c1.ID); err != nil {
		t.Fatalf("purge soft-deleted c1: %v", err)
	}

	var todoCount, noteCount int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM todos WHERE id IN (?, ?)`, c1.ID, gc.ID).Scan(&todoCount); err != nil {
		t.Fatalf("count purged todos: %v", err)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM notes WHERE todo_id = ?`, c1.ID).Scan(&noteCount); err != nil {
		t.Fatalf("count purged notes: %v", err)
	}
	if todoCount != 0 || noteCount != 0 {
		t.Fatalf("expected purged rows=0, notes=0; got rows=%d notes=%d", todoCount, noteCount)
	}

	// Purge active root directly -> removes root and c2.
	if err := st.Purge(root.ID); err != nil {
		t.Fatalf("purge active root: %v", err)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM todos`).Scan(&todoCount); err != nil {
		t.Fatalf("count remaining todos: %v", err)
	}
	if todoCount != 0 {
		t.Fatalf("expected 0 todos remaining, got %d", todoCount)
	}
}

func TestDeadlineAndLegacyMigration(t *testing.T) {
	st := openTestStore(t)

	due := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	created, err := st.Create(model.CreateInput{
		Topic:    "Tax filing",
		Deadline: &due,
	})
	if err != nil {
		t.Fatalf("create with deadline: %v", err)
	}
	if created.Deadline == nil || !created.Deadline.Equal(due) {
		t.Fatalf("created deadline = %v, want %v", created.Deadline, due)
	}

	newDue := time.Date(2026, 12, 25, 14, 30, 0, 0, time.UTC)
	updated, err := st.Update(created.ID, model.UpdateInput{
		SetDeadline: true,
		Deadline:    &newDue,
	})
	if err != nil {
		t.Fatalf("update deadline: %v", err)
	}
	if updated.Deadline == nil || !updated.Deadline.Equal(newDue) {
		t.Fatalf("updated deadline = %v, want %v", updated.Deadline, newDue)
	}

	cleared, err := st.Update(created.ID, model.UpdateInput{
		SetDeadline: true,
		Deadline:    nil,
	})
	if err != nil {
		t.Fatalf("clear deadline: %v", err)
	}
	if cleared.Deadline != nil {
		t.Fatalf("expected cleared deadline to be nil, got %v", cleared.Deadline)
	}

	// Verify migrating a legacy DB table lacking the deadline column.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite3", legacyPath)
	if err != nil {
		t.Fatalf("open raw legacy db: %v", err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE todos (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			topic TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			parent_id INTEGER NULL REFERENCES todos(id) ON DELETE CASCADE,
			child_mode TEXT NOT NULL DEFAULT 'set' CHECK (child_mode IN ('list', 'set')),
			position INTEGER NOT NULL DEFAULT 0,
			priority INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done')),
			completed_at TEXT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			deleted_at TEXT NULL
		);
		INSERT INTO todos (topic, created_at, updated_at) VALUES ('Old item', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
	`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	migrated, err := store.Open(legacyPath)
	if err != nil {
		t.Fatalf("reopen legacy db: %v", err)
	}
	defer func() { _ = migrated.Close() }()

	got, err := migrated.Get(1)
	if err != nil || got.Topic != "Old item" || got.Deadline != nil {
		t.Fatalf("unexpected migrated todo: %+v err=%v", got, err)
	}
	withDue, err := migrated.Update(1, model.UpdateInput{SetDeadline: true, Deadline: &due})
	if err != nil || withDue.Deadline == nil || !withDue.Deadline.Equal(due) {
		t.Fatalf("update deadline after migration: %+v err=%v", withDue, err)
	}
}

func TestConfigIntegrationAndDropStatusCheckMigration(t *testing.T) {
	// Seed a legacy DB that has CHECK (status IN ('open', 'done')) plus parent/child and notes.
	dbPath := filepath.Join(t.TempDir(), "legacy_check.db")
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	_, err = rawDB.Exec(`
		PRAGMA foreign_keys = ON;
		CREATE TABLE todos (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			topic TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			parent_id INTEGER NULL REFERENCES todos(id) ON DELETE CASCADE,
			child_mode TEXT NOT NULL DEFAULT 'set' CHECK (child_mode IN ('list', 'set')),
			position INTEGER NOT NULL DEFAULT 0,
			priority INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done')),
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
		INSERT INTO todos (id, topic, created_at, updated_at) VALUES (1, 'Parent', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO todos (id, topic, parent_id, created_at, updated_at) VALUES (2, 'Child', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO notes (todo_id, content, created_at) VALUES (1, 'Preserved note', '2026-01-01T00:00:00Z');
	`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{
		"default_status": "open",
		"done_status": "archived",
		"statuses": [
			{"name": "open", "symbol": "[ ]", "done": false},
			{"name": "in_progress", "symbol": "[~]", "done": false},
			{"name": "archived", "symbol": "[A]", "done": true}
		],
		"priorities": [
			{"value": 0, "name": "none"},
			{"value": 4, "name": "critical"}
		]
	}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	loadedCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	st, err := store.OpenWithConfig(dbPath, loadedCfg)
	if err != nil {
		t.Fatalf("OpenWithConfig: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Existing rows & notes preserved.
	p, err := st.Get(1)
	if err != nil || p.Topic != "Parent" {
		t.Fatalf("parent lost after migration: %+v err=%v", p, err)
	}
	notes, err := st.ListNotes(1)
	if err != nil || len(notes) != 1 || notes[0].Content != "Preserved note" {
		t.Fatalf("notes lost after migration: %+v err=%v", notes, err)
	}

	// Custom status and custom priority work now that CHECK constraint is removed.
	created, err := st.Create(model.CreateInput{
		Topic:    "Incident",
		Status:   "in_progress",
		Priority: 4,
	})
	if err != nil {
		t.Fatalf("create with custom status/priority: %v", err)
	}
	if created.Status != "in_progress" || created.Priority != 4 || created.CompletedAt != nil {
		t.Fatalf("unexpected created todo: %+v", created)
	}

	doneTodo, changed, err := st.MarkDone(created.ID)
	if err != nil || !changed || doneTodo.Status != "archived" || doneTodo.CompletedAt == nil {
		t.Fatalf("MarkDone with custom done_status: todo=%+v changed=%v err=%v", doneTodo, changed, err)
	}
}
