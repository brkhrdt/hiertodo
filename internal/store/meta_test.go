package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"todo/internal/model"
	"todo/internal/store"
)

func TestMetadataCRUDPersistenceAndIsolation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "meta.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	todoA, err := st.Create(model.CreateInput{
		Topic:       "Item A",
		Description: "Desc A",
		Priority:    model.PriorityMedium,
	})
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	todoB, err := st.Create(model.CreateInput{
		Topic: "Item B",
	})
	if err != nil {
		t.Fatalf("create B: %v", err)
	}

	// New todos start with no metadata.
	entries, err := st.ListMetadata(todoA.ID)
	if err != nil {
		t.Fatalf("list empty metadata: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 initial metadata entries, got %+v", entries)
	}
	if _, err := st.GetMetadata(todoA.ID, "assigned_agent"); !errors.Is(err, store.ErrMetadataNotFound) {
		t.Fatalf("get missing key = %v, want ErrMetadataNotFound", err)
	}

	// Set multiple keys on A and B; verify deterministic binary key ordering.
	if err := st.SetMetadata(todoA.ID, "z_key", "last"); err != nil {
		t.Fatalf("set z_key: %v", err)
	}
	if err := st.SetMetadata(todoA.ID, "a_key", "first"); err != nil {
		t.Fatalf("set a_key: %v", err)
	}
	if err := st.SetMetadata(todoA.ID, "B_key", "upper"); err != nil {
		t.Fatalf("set B_key: %v", err)
	}
	if err := st.SetMetadata(todoB.ID, "a_key", "other-todo"); err != nil {
		t.Fatalf("set B a_key: %v", err)
	}

	// Replace existing key without affecting other keys or todo fields.
	if err := st.SetMetadata(todoA.ID, "a_key", "updated"); err != nil {
		t.Fatalf("replace a_key: %v", err)
	}

	afterA, err := st.Get(todoA.ID)
	if err != nil {
		t.Fatalf("get A after SetMetadata: %v", err)
	}
	if afterA.Topic != todoA.Topic ||
		afterA.Description != todoA.Description ||
		afterA.Status != todoA.Status ||
		afterA.Priority != todoA.Priority ||
		afterA.ChildMode != todoA.ChildMode ||
		afterA.Position != todoA.Position ||
		!afterA.CreatedAt.Equal(todoA.CreatedAt) ||
		!afterA.UpdatedAt.Equal(todoA.UpdatedAt) {
		t.Fatalf("SetMetadata mutated todo fields: before=%+v after=%+v", todoA, afterA)
	}

	// Close and reopen DB to verify persistence.
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	st, err = store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = st.Close() }()

	entriesA, err := st.ListMetadata(todoA.ID)
	if err != nil {
		t.Fatalf("list A after reopen: %v", err)
	}
	wantA := []model.MetadataEntry{
		{Key: "B_key", Value: "upper"},
		{Key: "a_key", Value: "updated"},
		{Key: "z_key", Value: "last"},
	}
	if len(entriesA) != len(wantA) {
		t.Fatalf("list A len = %d, want %d (%+v)", len(entriesA), len(wantA), entriesA)
	}
	for i := range wantA {
		if entriesA[i] != wantA[i] {
			t.Errorf("entriesA[%d] = %+v, want %+v", i, entriesA[i], wantA[i])
		}
	}

	// Verify isolation on B.
	valB, err := st.GetMetadata(todoB.ID, "a_key")
	if err != nil || valB != "other-todo" {
		t.Fatalf("get B a_key = (%q, %v), want (%q, nil)", valB, err, "other-todo")
	}

	// Remove one key from A; B and remaining keys on A must be untouched, and todo fields unchanged.
	if err := st.RemoveMetadata(todoA.ID, "a_key"); err != nil {
		t.Fatalf("remove a_key on A: %v", err)
	}
	if _, err := st.GetMetadata(todoA.ID, "a_key"); !errors.Is(err, store.ErrMetadataNotFound) {
		t.Fatalf("get removed key = %v, want ErrMetadataNotFound", err)
	}
	if err := st.RemoveMetadata(todoA.ID, "a_key"); !errors.Is(err, store.ErrMetadataNotFound) {
		t.Fatalf("double remove key = %v, want ErrMetadataNotFound", err)
	}
	if v, err := st.GetMetadata(todoA.ID, "z_key"); err != nil || v != "last" {
		t.Fatalf("remaining key z_key = (%q, %v), want (%q, nil)", v, err, "last")
	}
	if v, err := st.GetMetadata(todoB.ID, "a_key"); err != nil || v != "other-todo" {
		t.Fatalf("isolated B a_key = (%q, %v), want (%q, nil)", v, err, "other-todo")
	}
	afterRemoveA, err := st.Get(todoA.ID)
	if err != nil {
		t.Fatalf("get A after RemoveMetadata: %v", err)
	}
	if !afterRemoveA.UpdatedAt.Equal(todoA.UpdatedAt) {
		t.Fatalf("RemoveMetadata changed updated_at: before=%v after=%v", todoA.UpdatedAt, afterRemoveA.UpdatedAt)
	}
}

func TestMetadataKeysAndValuesEdgeCases(t *testing.T) {
	st := openTestStore(t)
	td, err := st.Create(model.CreateInput{Topic: "Edge cases"})
	if err != nil {
		t.Fatalf("create todo: %v", err)
	}

	// Empty key rejected everywhere.
	if err := st.SetMetadata(td.ID, "", "v"); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("SetMetadata empty key = %v, want ErrInvalidInput", err)
	}
	if _, err := st.GetMetadata(td.ID, ""); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("GetMetadata empty key = %v, want ErrInvalidInput", err)
	}
	if err := st.RemoveMetadata(td.ID, ""); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("RemoveMetadata empty key = %v, want ErrInvalidInput", err)
	}

	// Nonexistent todo rejected with ErrNotFound.
	if err := st.SetMetadata(99999, "k", "v"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetMetadata missing todo = %v, want ErrNotFound", err)
	}
	if _, err := st.GetMetadata(99999, "k"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetMetadata missing todo = %v, want ErrNotFound", err)
	}
	if _, err := st.ListMetadata(99999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ListMetadata missing todo = %v, want ErrNotFound", err)
	}
	if err := st.RemoveMetadata(99999, "k"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RemoveMetadata missing todo = %v, want ErrNotFound", err)
	}

	// Case-sensitive keys, empty value, whitespace/newlines, Unicode, JSON string.
	cases := []model.MetadataEntry{
		{Key: "assigned_agent", Value: "agent-lower"},
		{Key: "Assigned_Agent", Value: "agent-title"},
		{Key: "empty", Value: ""},
		{Key: "whitespace", Value: "  \t leading and trailing \n line2  "},
		{Key: " spaced key ", Value: "exact key preserved"},
		{Key: "担当_🚀", Value: "日本語 — café 🎉"},
		{Key: "json_blob", Value: `{"nested":[1,2,3],"ok":true,"html":"<a>&</a>"}`},
	}
	for _, tc := range cases {
		if err := st.SetMetadata(td.ID, tc.Key, tc.Value); err != nil {
			t.Fatalf("SetMetadata(%q): %v", tc.Key, err)
		}
		got, err := st.GetMetadata(td.ID, tc.Key)
		if err != nil {
			t.Fatalf("GetMetadata(%q): %v", tc.Key, err)
		}
		if got != tc.Value {
			t.Errorf("GetMetadata(%q) = %q, want %q", tc.Key, got, tc.Value)
		}
	}

	entries, err := st.ListMetadata(td.ID)
	if err != nil {
		t.Fatalf("ListMetadata: %v", err)
	}
	if len(entries) != len(cases) {
		t.Fatalf("ListMetadata count = %d, want %d", len(entries), len(cases))
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Key >= entries[i].Key {
			t.Errorf("ListMetadata not strictly sorted at %d: %q >= %q", i, entries[i-1].Key, entries[i].Key)
		}
	}
}

func TestMetadataDeleteLifecycle(t *testing.T) {
	st := openTestStore(t)

	parent, err := st.Create(model.CreateInput{Topic: "Parent"})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	child, err := st.Create(model.CreateInput{Topic: "Child", ParentID: &parent.ID})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	other, err := st.Create(model.CreateInput{Topic: "Other"})
	if err != nil {
		t.Fatalf("create other: %v", err)
	}

	if err := st.SetMetadata(parent.ID, "owner", "p-val"); err != nil {
		t.Fatalf("set parent meta: %v", err)
	}
	if err := st.SetMetadata(child.ID, "owner", "c-val"); err != nil {
		t.Fatalf("set child meta: %v", err)
	}
	if err := st.SetMetadata(other.ID, "owner", "o-val"); err != nil {
		t.Fatalf("set other meta: %v", err)
	}

	// Soft-delete preserves metadata and blocks mutations while allowing reads.
	if _, err := st.SoftDelete(parent.ID); err != nil {
		t.Fatalf("soft-delete parent: %v", err)
	}
	if v, err := st.GetMetadata(parent.ID, "owner"); err != nil || v != "p-val" {
		t.Fatalf("parent meta after soft-delete = (%q, %v), want (%q, nil)", v, err, "p-val")
	}
	if v, err := st.GetMetadata(child.ID, "owner"); err != nil || v != "c-val" {
		t.Fatalf("child meta after soft-delete = (%q, %v), want (%q, nil)", v, err, "c-val")
	}
	if err := st.SetMetadata(parent.ID, "owner", "blocked"); !errors.Is(err, store.ErrDeleted) {
		t.Fatalf("SetMetadata on soft-deleted parent = %v, want ErrDeleted", err)
	}
	if err := st.RemoveMetadata(child.ID, "owner"); !errors.Is(err, store.ErrDeleted) {
		t.Fatalf("RemoveMetadata on soft-deleted child = %v, want ErrDeleted", err)
	}

	// Restore preserves metadata and re-enables mutations.
	if _, err := st.Restore(parent.ID); err != nil {
		t.Fatalf("restore parent: %v", err)
	}
	if v, err := st.GetMetadata(parent.ID, "owner"); err != nil || v != "p-val" {
		t.Fatalf("parent meta after restore = (%q, %v), want (%q, nil)", v, err, "p-val")
	}
	if v, err := st.GetMetadata(child.ID, "owner"); err != nil || v != "c-val" {
		t.Fatalf("child meta after restore = (%q, %v), want (%q, nil)", v, err, "c-val")
	}
	if err := st.SetMetadata(parent.ID, "restored", "yes"); err != nil {
		t.Fatalf("SetMetadata after restore: %v", err)
	}

	// Permanent purge cascades and deletes metadata on parent and descendants, leaving other intact.
	if err := st.Purge(parent.ID); err != nil {
		t.Fatalf("purge parent: %v", err)
	}
	var remaining int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM todo_metadata WHERE todo_id IN (?, ?)`, parent.ID, child.ID).Scan(&remaining); err != nil {
		t.Fatalf("count purged metadata: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected 0 metadata rows for purged parent/child, got %d", remaining)
	}
	if v, err := st.GetMetadata(other.ID, "owner"); err != nil || v != "o-val" {
		t.Fatalf("other todo meta after purge = (%q, %v), want (%q, nil)", v, err, "o-val")
	}
}

func TestMetadataMigrationAndLegacyStatusRebuild(t *testing.T) {
	t.Run("upgrade pre-metadata database", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "pre_meta.db")
		rawDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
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
			INSERT INTO todos (id, topic, created_at, updated_at) VALUES (1, 'Existing Todo', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		`)
		_ = rawDB.Close()
		if err != nil {
			t.Fatalf("seed pre-meta db: %v", err)
		}

		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatalf("Open upgraded db: %v", err)
		}
		defer func() { _ = st.Close() }()

		entries, err := st.ListMetadata(1)
		if err != nil || len(entries) != 0 {
			t.Fatalf("existing todo initial metadata = (%+v, %v), want empty", entries, err)
		}
		if err := st.SetMetadata(1, "assigned_agent", "agent-7"); err != nil {
			t.Fatalf("set metadata on upgraded db: %v", err)
		}
		if v, err := st.GetMetadata(1, "assigned_agent"); err != nil || v != "agent-7" {
			t.Fatalf("get metadata on upgraded db = (%q, %v), want agent-7", v, err)
		}
	})

	t.Run("legacy status CHECK rebuild preserves metadata and FK cascade", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "legacy_status_with_meta.db")
		rawDB, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			t.Fatalf("open raw sqlite: %v", err)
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
			CREATE TABLE todo_metadata (
				todo_id INTEGER NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
				key TEXT NOT NULL CHECK (length(key) > 0),
				value TEXT NOT NULL,
				PRIMARY KEY (todo_id, key)
			);
			INSERT INTO todos (id, topic, created_at, updated_at) VALUES (1, 'Legacy Parent', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
			INSERT INTO todos (id, topic, parent_id, created_at, updated_at) VALUES (2, 'Legacy Child', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
			INSERT INTO todo_metadata (todo_id, key, value) VALUES (1, 'preserved', 'parent-meta');
			INSERT INTO todo_metadata (todo_id, key, value) VALUES (2, 'preserved', 'child-meta');
		`)
		_ = rawDB.Close()
		if err != nil {
			t.Fatalf("seed legacy db: %v", err)
		}

		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatalf("Open legacy db: %v", err)
		}
		defer func() { _ = st.Close() }()

		if v, err := st.GetMetadata(1, "preserved"); err != nil || v != "parent-meta" {
			t.Fatalf("parent metadata lost after status rebuild: (%q, %v)", v, err)
		}
		if v, err := st.GetMetadata(2, "preserved"); err != nil || v != "child-meta" {
			t.Fatalf("child metadata lost after status rebuild: (%q, %v)", v, err)
		}

		// Verify FK cascade still works after todos table rebuild.
		if err := st.Purge(1); err != nil {
			t.Fatalf("purge rebuilt parent: %v", err)
		}
		var count int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM todo_metadata`).Scan(&count); err != nil {
			t.Fatalf("count metadata after purge: %v", err)
		}
		if count != 0 {
			t.Fatalf("expected 0 metadata rows after purge on rebuilt db, got %d", count)
		}
	})
}

func TestMetadataSubtreeScopeEnforcement(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	scoped := st.WithSubtree(f.scopeRoot.ID)

	// Seed metadata on outside and inside todos via unscoped store.
	if err := st.SetMetadata(f.ancestor.ID, "secret", "ancestor-val"); err != nil {
		t.Fatalf("seed ancestor meta: %v", err)
	}
	if err := st.SetMetadata(f.sibBefore.ID, "secret", "sib-val"); err != nil {
		t.Fatalf("seed sib meta: %v", err)
	}
	if err := st.SetMetadata(f.disjoint.ID, "secret", "disjoint-val"); err != nil {
		t.Fatalf("seed disjoint meta: %v", err)
	}

	// In-scope reads/writes succeed on subtree root and descendants.
	for _, id := range []int64{f.scopeRoot.ID, f.childA.ID, f.childB.ID, f.grandchild.ID} {
		if err := scoped.SetMetadata(id, "assigned_agent", "worker-1"); err != nil {
			t.Fatalf("scoped SetMetadata(#%d): %v", id, err)
		}
		if v, err := scoped.GetMetadata(id, "assigned_agent"); err != nil || v != "worker-1" {
			t.Fatalf("scoped GetMetadata(#%d) = (%q, %v), want worker-1", id, v, err)
		}
		entries, err := scoped.ListMetadata(id)
		if err != nil || len(entries) != 1 || entries[0].Key != "assigned_agent" {
			t.Fatalf("scoped ListMetadata(#%d) = (%+v, %v)", id, entries, err)
		}
		if err := scoped.RemoveMetadata(id, "assigned_agent"); err != nil {
			t.Fatalf("scoped RemoveMetadata(#%d): %v", id, err)
		}
	}

	// Out-of-scope and nonexistent targets fail closed with ErrOutOfScope and no side effects.
	for _, id := range []int64{f.ancestor.ID, f.sibBefore.ID, f.sibAfter.ID, f.disjoint.ID, f.disjChild.ID, 99999} {
		if err := scoped.SetMetadata(id, "secret", "tampered"); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped SetMetadata(#%d) = %v, want ErrOutOfScope", id, err)
		}
		if _, err := scoped.GetMetadata(id, "secret"); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped GetMetadata(#%d) = %v, want ErrOutOfScope", id, err)
		}
		if _, err := scoped.ListMetadata(id); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped ListMetadata(#%d) = %v, want ErrOutOfScope", id, err)
		}
		if err := scoped.RemoveMetadata(id, "secret"); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped RemoveMetadata(#%d) = %v, want ErrOutOfScope", id, err)
		}
	}

	// Verify outside metadata was completely untouched.
	if v, err := st.GetMetadata(f.ancestor.ID, "secret"); err != nil || v != "ancestor-val" {
		t.Errorf("ancestor meta mutated: (%q, %v)", v, err)
	}
	if v, err := st.GetMetadata(f.sibBefore.ID, "secret"); err != nil || v != "sib-val" {
		t.Errorf("sib meta mutated: (%q, %v)", v, err)
	}
	if v, err := st.GetMetadata(f.disjoint.ID, "secret"); err != nil || v != "disjoint-val" {
		t.Errorf("disjoint meta mutated: (%q, %v)", v, err)
	}

	// Nonexistent scope root fails closed with ErrScopeRootNotFound.
	missing := st.WithSubtree(99999)
	if err := missing.SetMetadata(f.scopeRoot.ID, "k", "v"); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("missing root SetMetadata = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.GetMetadata(f.scopeRoot.ID, "k"); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("missing root GetMetadata = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.ListMetadata(f.scopeRoot.ID); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("missing root ListMetadata = %v, want ErrScopeRootNotFound", err)
	}
	if err := missing.RemoveMetadata(f.scopeRoot.ID, "k"); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("missing root RemoveMetadata = %v, want ErrScopeRootNotFound", err)
	}
}
