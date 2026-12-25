package store_test

import (
	"errors"
	"testing"

	"todo/internal/model"
	"todo/internal/store"
)

type fixture struct {
	ancestor   *model.Todo // #1 list
	sibBefore  *model.Todo // #2 child of #1 (pos 1)
	scopeRoot  *model.Todo // #3 child of #1 (pos 2), list
	sibAfter   *model.Todo // #4 child of #1 (pos 3)
	childA     *model.Todo // #5 child of #3 (pos 1), set
	childB     *model.Todo // #6 child of #3 (pos 2), list
	grandchild *model.Todo // #7 child of #5
	disjoint   *model.Todo // #8 top-level set
	disjChild  *model.Todo // #9 child of #8
}

func buildSubtreeFixture(t *testing.T, st *store.Store) fixture {
	t.Helper()
	mustCreate := func(in model.CreateInput) *model.Todo {
		td, err := st.Create(in)
		if err != nil {
			t.Fatalf("create %q: %v", in.Topic, err)
		}
		return td
	}

	var f fixture
	f.ancestor = mustCreate(model.CreateInput{Topic: "Secret Ancestor", Description: "shared-keyword ancestor-only", ChildMode: model.ChildModeList})
	f.sibBefore = mustCreate(model.CreateInput{Topic: "Sibling Before", Description: "shared-keyword sibling-before", ParentID: &f.ancestor.ID})
	f.scopeRoot = mustCreate(model.CreateInput{Topic: "Scoped Project", Description: "shared-keyword scoped-root", ParentID: &f.ancestor.ID, ChildMode: model.ChildModeList})
	f.sibAfter = mustCreate(model.CreateInput{Topic: "Sibling After", Description: "shared-keyword sibling-after", ParentID: &f.ancestor.ID})
	f.childA = mustCreate(model.CreateInput{Topic: "Scoped Child A", Description: "shared-keyword child-a", ParentID: &f.scopeRoot.ID, ChildMode: model.ChildModeSet})
	f.childB = mustCreate(model.CreateInput{Topic: "Scoped Child B", Description: "child-b", ParentID: &f.scopeRoot.ID, ChildMode: model.ChildModeList})
	f.grandchild = mustCreate(model.CreateInput{Topic: "Scoped Grandchild", Description: "grandchild", ParentID: &f.childA.ID})
	f.disjoint = mustCreate(model.CreateInput{Topic: "Disjoint Root", Description: "shared-keyword disjoint", ChildMode: model.ChildModeSet})
	f.disjChild = mustCreate(model.CreateInput{Topic: "Disjoint Child", Description: "disjoint-child", ParentID: &f.disjoint.ID})

	if _, err := st.AddNote(f.ancestor.ID, "shared-keyword note on ancestor"); err != nil {
		t.Fatalf("add ancestor note: %v", err)
	}
	if _, err := st.AddNote(f.sibBefore.ID, "shared-keyword note on sibling"); err != nil {
		t.Fatalf("add sibling note: %v", err)
	}
	if _, err := st.AddNote(f.disjoint.ID, "shared-keyword note on disjoint"); err != nil {
		t.Fatalf("add disjoint note: %v", err)
	}
	if _, err := st.AddNote(f.childB.ID, "shared-keyword note on childB"); err != nil {
		t.Fatalf("add childB note: %v", err)
	}
	return f
}

func TestSubtreeScopeReadsIsolation(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	scoped := st.WithSubtree(f.scopeRoot.ID)

	if err := scoped.ValidateScope(); err != nil {
		t.Fatalf("ValidateScope failed: %v", err)
	}

	// List returns only scopeRoot and its descendants.
	todos, err := scoped.List(model.ListFilter{})
	if err != nil {
		t.Fatalf("scoped List: %v", err)
	}
	gotIDs := make(map[int64]bool, len(todos))
	for _, td := range todos {
		gotIDs[td.ID] = true
	}
	wantIn := []int64{f.scopeRoot.ID, f.childA.ID, f.childB.ID, f.grandchild.ID}
	if len(gotIDs) != len(wantIn) {
		t.Fatalf("scoped List returned %d items, want %d: %v", len(gotIDs), len(wantIn), gotIDs)
	}
	for _, id := range wantIn {
		if !gotIDs[id] {
			t.Errorf("scoped List missing in-scope id #%d", id)
		}
	}

	// Get succeeds for in-scope IDs and returns ErrOutOfScope for outside AND nonexistent IDs.
	for _, id := range wantIn {
		if _, err := scoped.Get(id); err != nil {
			t.Errorf("scoped Get(#%d) failed: %v", id, err)
		}
	}
	for _, id := range []int64{f.ancestor.ID, f.sibBefore.ID, f.sibAfter.ID, f.disjoint.ID, f.disjChild.ID, 99999} {
		if _, err := scoped.Get(id); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped Get(#%d) = %v, want ErrOutOfScope", id, err)
		}
		if _, err := scoped.ListChildren(id, true); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped ListChildren(#%d) = %v, want ErrOutOfScope", id, err)
		}
		if _, err := scoped.ListNotes(id); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("scoped ListNotes(#%d) = %v, want ErrOutOfScope", id, err)
		}
	}

	// Search only returns in-scope matches.
	matches, err := scoped.Search("shared-keyword", model.ListFilter{})
	if err != nil {
		t.Fatalf("scoped Search: %v", err)
	}
	for id := range matches {
		if !gotIDs[id] {
			t.Errorf("scoped Search leaked out-of-scope id #%d", id)
		}
	}
	if matches[f.scopeRoot.ID] == nil || matches[f.childA.ID] == nil || matches[f.childB.ID] == nil {
		t.Errorf("scoped Search missing expected in-scope matches: %+v", matches)
	}

	// NoteSummaries only returns in-scope notes.
	summaries, err := scoped.NoteSummaries()
	if err != nil {
		t.Fatalf("scoped NoteSummaries: %v", err)
	}
	if len(summaries) != 1 || summaries[f.childB.ID].Count != 1 {
		t.Errorf("scoped NoteSummaries leaked or missed notes: %+v", summaries)
	}
}

func TestSubtreeScopeNonexistentRootFailsClosed(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	missing := st.WithSubtree(99999)

	if err := missing.ValidateScope(); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("ValidateScope = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.List(model.ListFilter{}); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("List = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.Get(f.ancestor.ID); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("Get = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.Search("Scoped", model.ListFilter{}); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("Search = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.NoteSummaries(); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("NoteSummaries = %v, want ErrScopeRootNotFound", err)
	}
	if _, err := missing.Create(model.CreateInput{Topic: "x", ParentID: &f.ancestor.ID}); !errors.Is(err, store.ErrScopeRootNotFound) {
		t.Errorf("Create = %v, want ErrScopeRootNotFound", err)
	}
}

func TestSubtreeScopeWritesAndRootProtection(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	scoped := st.WithSubtree(f.scopeRoot.ID)

	assertOutsideSiblingOrder := func(context string) {
		t.Helper()
		kids, err := st.ListChildren(f.ancestor.ID, false)
		if err != nil {
			t.Fatalf("%s: list ancestor children: %v", context, err)
		}
		if len(kids) != 3 ||
			kids[0].ID != f.sibBefore.ID || kids[0].Position != 1 ||
			kids[1].ID != f.scopeRoot.ID || kids[1].Position != 2 ||
			kids[2].ID != f.sibAfter.ID || kids[2].Position != 3 {
			t.Fatalf("%s: outside sibling order mutated: %+v", context, kids)
		}
	}

	// Forbidden: create without parent or under outside parent.
	if _, err := scoped.Create(model.CreateInput{Topic: "Escape Root"}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Create(nil parent) = %v, want ErrOutOfScope", err)
	}
	for _, badParent := range []int64{f.ancestor.ID, f.sibBefore.ID, f.disjoint.ID, 99999} {
		pid := badParent
		if _, err := scoped.Create(model.CreateInput{Topic: "Escape", ParentID: &pid}); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("Create(parent=%d) = %v, want ErrOutOfScope", badParent, err)
		}
	}

	// Forbidden: structural mutations on scopeRoot (reparent, root, reorder, soft-delete, purge, restore).
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{SetParent: true, ParentID: nil}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(root, --root) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{SetParent: true, ParentID: &f.disjoint.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(root, disjoint parent) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{SetParent: true, ParentID: &f.ancestor.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(root, same outside parent) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{SetParent: true, ParentID: &f.childA.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(root, child parent) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{Position: intPtr(1)}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(root, --pos 1) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.SoftDelete(f.scopeRoot.ID); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("SoftDelete(root) = %v, want ErrOutOfScope", err)
	}
	if err := scoped.Purge(f.scopeRoot.ID); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Purge(root) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Restore(f.scopeRoot.ID); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Restore(root) = %v, want ErrOutOfScope", err)
	}

	// Forbidden: moving descendant outside subtree.
	if _, err := scoped.Update(f.childA.ID, model.UpdateInput{SetParent: true, ParentID: nil}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(childA, --root) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.childA.ID, model.UpdateInput{SetParent: true, ParentID: &f.ancestor.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(childA, ancestor) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Update(f.childA.ID, model.UpdateInput{SetParent: true, ParentID: &f.disjoint.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Update(childA, disjoint) = %v, want ErrOutOfScope", err)
	}

	// Forbidden: writes to out-of-scope targets.
	for _, target := range []int64{f.ancestor.ID, f.sibBefore.ID, f.disjoint.ID, f.disjChild.ID, 99999} {
		if _, err := scoped.Update(target, model.UpdateInput{Topic: strPtr("Hacked")}); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("Update(%d) = %v, want ErrOutOfScope", target, err)
		}
		if _, _, err := scoped.MarkDone(target); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("MarkDone(%d) = %v, want ErrOutOfScope", target, err)
		}
		if _, _, err := scoped.Reopen(target); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("Reopen(%d) = %v, want ErrOutOfScope", target, err)
		}
		if _, err := scoped.AddNote(target, "hijack"); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("AddNote(%d) = %v, want ErrOutOfScope", target, err)
		}
		if _, err := scoped.SoftDelete(target); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("SoftDelete(%d) = %v, want ErrOutOfScope", target, err)
		}
		if _, err := scoped.Restore(target); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("Restore(%d) = %v, want ErrOutOfScope", target, err)
		}
		if err := scoped.Purge(target); !errors.Is(err, store.ErrOutOfScope) {
			t.Errorf("Purge(%d) = %v, want ErrOutOfScope", target, err)
		}
	}

	assertOutsideSiblingOrder("after all forbidden writes")

	// Allowed: non-structural updates, done/reopen, note, child mode change on scopeRoot.
	if _, err := scoped.Update(f.scopeRoot.ID, model.UpdateInput{Topic: strPtr("Scoped Project v2")}); err != nil {
		t.Fatalf("Update root topic failed: %v", err)
	}
	if _, _, err := scoped.MarkDone(f.scopeRoot.ID); err != nil {
		t.Fatalf("MarkDone root failed: %v", err)
	}
	if _, _, err := scoped.Reopen(f.scopeRoot.ID); err != nil {
		t.Fatalf("Reopen root failed: %v", err)
	}
	if _, err := scoped.AddNote(f.scopeRoot.ID, "progress note on root"); err != nil {
		t.Fatalf("AddNote root failed: %v", err)
	}

	// Allowed: reorder and reparent descendants inside subtree.
	if _, err := scoped.Update(f.childB.ID, model.UpdateInput{Position: intPtr(1)}); err != nil {
		t.Fatalf("reorder childB within root failed: %v", err)
	}
	if _, err := scoped.Update(f.grandchild.ID, model.UpdateInput{SetParent: true, ParentID: &f.childB.ID}); err != nil {
		t.Fatalf("reparent grandchild within subtree failed: %v", err)
	}

	// Allowed: soft-delete, restore, and purge descendants.
	if count, err := scoped.SoftDelete(f.childB.ID); err != nil || count != 2 {
		t.Fatalf("SoftDelete(childB) = (%d, %v), want (2, nil)", count, err)
	}
	if count, err := scoped.Restore(f.childB.ID); err != nil || count != 2 {
		t.Fatalf("Restore(childB) = (%d, %v), want (2, nil)", count, err)
	}
	if err := scoped.Purge(f.grandchild.ID); err != nil {
		t.Fatalf("Purge(grandchild) failed: %v", err)
	}

	assertOutsideSiblingOrder("after all allowed writes")
}

func TestSubtreeScopeStaleMembershipReevaluatedInTx(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	scoped := st.WithSubtree(f.scopeRoot.ID)

	// Confirm childA is initially in scope.
	if _, err := scoped.Get(f.childA.ID); err != nil {
		t.Fatalf("childA should initially be in scope: %v", err)
	}

	// Another unscoped writer moves childA out of scopeRoot's subtree into disjoint.
	if _, err := st.Update(f.childA.ID, model.UpdateInput{SetParent: true, ParentID: &f.disjoint.ID}); err != nil {
		t.Fatalf("unscoped move childA out of subtree: %v", err)
	}

	// Every scoped write to childA (and its child grandchild) must now fail closed in its transaction.
	if _, err := scoped.Update(f.childA.ID, model.UpdateInput{Topic: strPtr("Stale Write")}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("stale Update(childA) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.AddNote(f.grandchild.ID, "stale note"); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("stale AddNote(grandchild) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Create(model.CreateInput{Topic: "Stale Child", ParentID: &f.childA.ID}); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("stale Create under childA = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.SoftDelete(f.childA.ID); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("stale SoftDelete(childA) = %v, want ErrOutOfScope", err)
	}

	// Verify childA was not modified.
	got, err := st.Get(f.childA.ID)
	if err != nil {
		t.Fatalf("unscoped Get(childA): %v", err)
	}
	if got.Topic != "Scoped Child A" || got.DeletedAt != nil {
		t.Errorf("childA was unexpectedly modified: %+v", got)
	}
}

func TestSubtreeScopeSoftDeletedRoot(t *testing.T) {
	st := openTestStore(t)
	f := buildSubtreeFixture(t, st)
	if _, err := st.SoftDelete(f.scopeRoot.ID); err != nil {
		t.Fatalf("unscoped SoftDelete(scopeRoot): %v", err)
	}

	scoped := st.WithSubtree(f.scopeRoot.ID)

	// Active list is empty, deleted list shows subtree only.
	active, err := scoped.List(model.ListFilter{})
	if err != nil {
		t.Fatalf("scoped active List: %v", err)
	}
	if len(active) != 0 {
		t.Errorf("expected 0 active todos under soft-deleted root, got %d", len(active))
	}
	deleted, err := scoped.List(model.ListFilter{OnlyDeleted: true})
	if err != nil {
		t.Fatalf("scoped OnlyDeleted List: %v", err)
	}
	if len(deleted) != 4 {
		t.Errorf("expected 4 deleted todos in subtree, got %d", len(deleted))
	}

	// Restoring root is forbidden; restoring child fails because in-scope parent (root) is deleted.
	if _, err := scoped.Restore(f.scopeRoot.ID); !errors.Is(err, store.ErrOutOfScope) {
		t.Errorf("Restore(deleted root) = %v, want ErrOutOfScope", err)
	}
	if _, err := scoped.Restore(f.childA.ID); !errors.Is(err, store.ErrDeleted) {
		t.Errorf("Restore(childA under deleted root) = %v, want ErrDeleted", err)
	}
	if _, err := scoped.Create(model.CreateInput{Topic: "Under deleted root", ParentID: &f.scopeRoot.ID}); !errors.Is(err, store.ErrDeleted) {
		t.Errorf("Create(under deleted root) = %v, want ErrDeleted", err)
	}
}
