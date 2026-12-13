package cli

import (
	"bytes"
	"strings"
	"testing"

	"todo/internal/config"
	"todo/internal/model"
)

func int64Ptr(v int64) *int64 { return &v }

func sampleHierarchyTodos() []*model.Todo {
	return []*model.Todo{
		{ID: 1, Topic: "Release v1.0", ChildMode: model.ChildModeSet, Priority: 2, Status: "open"},
		{ID: 2, ParentID: int64Ptr(1), Topic: "Frontend", ChildMode: model.ChildModeSet, Priority: 1, Status: "open"},
		{ID: 3, ParentID: int64Ptr(1), Topic: "Backend", ChildMode: model.ChildModeSet, Priority: 2, Status: "open"},
		{ID: 4, ParentID: int64Ptr(3), Topic: "API docs", ChildMode: model.ChildModeSet, Priority: 1, Status: "open"},
		{ID: 5, ParentID: int64Ptr(2), Topic: "Update login form", ChildMode: model.ChildModeSet, Priority: 1, Status: "open"},
		{ID: 6, ParentID: int64Ptr(3), Topic: "Write migrations", ChildMode: model.ChildModeList, Priority: 2, Status: "open"},
		{ID: 7, ParentID: int64Ptr(6), Topic: "Schema diff", ChildMode: model.ChildModeSet, Position: 1, Priority: 1, Status: "done"},
		{ID: 8, ParentID: int64Ptr(6), Topic: "Rollback script", ChildMode: model.ChildModeSet, Position: 2, Priority: 1, Status: "open"},
		{ID: 10, Topic: "Personal errands", ChildMode: model.ChildModeSet, Priority: 1, Status: "open"},
	}
}

func TestPickTodoTreeNavigationAndPreview(t *testing.T) {
	cfg := config.Default()
	todos := sampleHierarchyTodos()

	origRunFzf := runFzf
	t.Cleanup(func() { runFzf = origRunFzf })

	var seenRequests []fzfRequest
	step := 0
	runFzf = func(req fzfRequest) fzfResult {
		seenRequests = append(seenRequests, req)
		step++
		switch step {
		case 1:
			// At root: options are (none - top-level root), #1 Release v1.0, #10 Personal errands.
			// Hit Tab on #1 (index 1) to see its children.
			return fzfResult{Used: true, Key: "tab", OptionIdx: 1}
		case 2:
			// Inside Release v1.0: children are #2 Frontend (index 0), #3 Backend (index 1).
			// Hit Tab on #3 Backend (index 1) to see its children.
			return fzfResult{Used: true, Key: "tab", OptionIdx: 1}
		case 3:
			// Inside Release v1.0 › Backend: children are #4 API docs (index 0), #6 Write migrations (index 1).
			// Hit Tab on #4 API docs (index 0, leaf node) -> stays at same level with notice.
			return fzfResult{Used: true, Key: "tab", OptionIdx: 0}
		case 4:
			// Hit Shift-Tab (btab) to go back up to Release v1.0.
			return fzfResult{Used: true, Key: "btab", OptionIdx: 0}
		case 5:
			// Go back into Backend (#3, index 1).
			return fzfResult{Used: true, Key: "tab", OptionIdx: 1}
		case 6:
			// Select #6 Write migrations (index 1) with Enter.
			return fzfResult{Used: true, Key: "", OptionIdx: 1}
		default:
			t.Fatalf("unexpected fzf call #%d", step)
			return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
		}
	}

	var out bytes.Buffer
	p := &prompter{out: &out, useFzf: true}
	chosen, err := pickTodoFromSlice(p, cfg, "Select parent todo", todos, todoPickerConfig{
		IncludeRootOption: true,
		ShowNewChildHint:  true,
		ShowModeInRow:     true,
		DefaultRoot:       true,
	})
	if err != nil {
		t.Fatalf("pickTodoFromSlice failed: %v", err)
	}
	if chosen == nil || chosen.ID != 6 {
		t.Fatalf("expected todo #6, got %#v", chosen)
	}
	if len(seenRequests) != 6 {
		t.Fatalf("expected 6 fzf calls, got %d", len(seenRequests))
	}

	// Step 1: root level only (root option + 2 root todos).
	req1 := seenRequests[0]
	if req1.Prompt != "Select parent todo [root]: " {
		t.Errorf("unexpected step 1 prompt: %q", req1.Prompt)
	}
	if !strings.Contains(req1.Header, "Tab: see children") {
		t.Errorf("expected 'Tab: see children' in header, got %q", req1.Header)
	}
	if strings.Contains(req1.Header, "drill") {
		t.Errorf("header should not say 'drill': %q", req1.Header)
	}
	if len(req1.Options) != 3 {
		t.Fatalf("expected 3 options at root, got %d", len(req1.Options))
	}
	if req1.Options[0].ID != 0 || req1.Options[1].ID != 1 || req1.Options[2].ID != 10 {
		t.Errorf("unexpected root option IDs: %d, %d, %d", req1.Options[0].ID, req1.Options[1].ID, req1.Options[2].ID)
	}
	if !strings.Contains(req1.Options[1].Label, "▸ 2") {
		t.Errorf("expected child count indicator on #1, got %q", req1.Options[1].Label)
	}

	// Step 3: inside Release v1.0 › Backend.
	req3 := seenRequests[2]
	if req3.Prompt != "Select parent todo [Release v1.0 › Backend]: " {
		t.Errorf("unexpected step 3 prompt: %q", req3.Prompt)
	}
	if !strings.Contains(req3.Header, "Shift-Tab: up") {
		t.Errorf("expected Shift-Tab hint when drilled in, got %q", req3.Header)
	}
	// Preview for #6 Write migrations (index 1) should show full ancestor chain + numbered children + new todo hint.
	preview6 := req3.Options[1].Preview
	for _, want := range []string{"Hierarchy (#6, level 2)", "Release v1.0", "Backend", "Write migrations", "1. #7", "2. #8", "3. ", "+ (new todo here)"} {
		if !strings.Contains(preview6, want) {
			t.Errorf("expected preview for #6 to contain %q, got:\n%s", want, preview6)
		}
	}

	// Step 4: after Tab on leaf #4, notice should appear in header.
	req4 := seenRequests[3]
	if !strings.Contains(req4.Header, "(#4 has no children)") {
		t.Errorf("expected no-children notice in step 4 header, got %q", req4.Header)
	}

	// Step 5: after Shift-Tab, back at Release v1.0.
	req5 := seenRequests[4]
	if req5.Prompt != "Select parent todo [Release v1.0]: " {
		t.Errorf("unexpected step 5 prompt after Shift-Tab: %q", req5.Prompt)
	}
}

func TestPickTodoFlatAllModeToggle(t *testing.T) {
	cfg := config.Default()
	todos := sampleHierarchyTodos()

	origRunFzf := runFzf
	t.Cleanup(func() { runFzf = origRunFzf })

	var seenRequests []fzfRequest
	step := 0
	runFzf = func(req fzfRequest) fzfResult {
		seenRequests = append(seenRequests, req)
		step++
		switch step {
		case 1:
			// Start in tree mode at root; press Ctrl-A to switch to flat all-todos mode.
			return fzfResult{Used: true, Key: "ctrl-a", OptionIdx: 0}
		case 2:
			// In flat mode: verify we can toggle back to tree mode, then back to flat, or select directly.
			// Let's toggle back to tree mode first.
			return fzfResult{Used: true, Key: "ctrl-a", OptionIdx: -1}
		case 3:
			// Back in tree mode; press Ctrl-A again to enter flat mode.
			return fzfResult{Used: true, Key: "ctrl-a", OptionIdx: 0}
		case 4:
			// Select #8 Rollback script from flat list.
			for i, opt := range req.Options {
				if opt.ID == 8 {
					return fzfResult{Used: true, Key: "", OptionIdx: i}
				}
			}
			t.Fatalf("todo #8 not found in flat mode options")
			return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
		default:
			t.Fatalf("unexpected fzf call #%d", step)
			return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
		}
	}

	var out bytes.Buffer
	p := &prompter{out: &out, useFzf: true}
	chosen, err := pickTodoFromSlice(p, cfg, "Select todo for note", todos, todoPickerConfig{})
	if err != nil {
		t.Fatalf("pickTodoFromSlice failed: %v", err)
	}
	if chosen == nil || chosen.ID != 8 {
		t.Fatalf("expected todo #8, got %#v", chosen)
	}

	// Step 2: flat all-todos mode should contain all 9 todos without parent prefixes or child indicators.
	flatReq := seenRequests[1]
	if flatReq.Prompt != "Select todo for note [all]: " {
		t.Errorf("unexpected flat mode prompt: %q", flatReq.Prompt)
	}
	if !strings.Contains(flatReq.Header, "Ctrl-A: tree mode") {
		t.Errorf("expected tree mode toggle hint in flat header, got %q", flatReq.Header)
	}
	if len(flatReq.Options) != len(todos) {
		t.Fatalf("expected all %d todos in flat mode, got %d", len(todos), len(flatReq.Options))
	}
	for _, opt := range flatReq.Options {
		if strings.Contains(opt.Label, "▸") || strings.Contains(opt.Label, "›") {
			t.Errorf("flat mode label should not have hierarchy/child decoration: %q", opt.Label)
		}
		if opt.ID == 8 {
			// Preview in flat mode must still show full hierarchy.
			for _, want := range []string{"Hierarchy (#8, level 3)", "Release v1.0", "Backend", "Write migrations", "Rollback script"} {
				if !strings.Contains(opt.Preview, want) {
					t.Errorf("expected flat mode preview for #8 to contain %q, got:\n%s", want, opt.Preview)
				}
			}
		}
	}

	// Step 3: back in tree mode at root (only 2 root todos).
	treeAgain := seenRequests[2]
	if treeAgain.Prompt != "Select todo for note [root]: " {
		t.Errorf("expected return to tree mode root prompt, got %q", treeAgain.Prompt)
	}
	if len(treeAgain.Options) != 2 {
		t.Errorf("expected 2 root todos back in tree mode, got %d", len(treeAgain.Options))
	}
}

func TestPickTodoSelectableAncestorStepsIntoChildren(t *testing.T) {
	cfg := config.Default()
	// Root #1 is done (not selectable for "done"), child #2 is open (selectable).
	todos := []*model.Todo{
		{ID: 1, Topic: "Done root", ChildMode: model.ChildModeSet, Priority: 1, Status: "done"},
		{ID: 2, ParentID: int64Ptr(1), Topic: "Open child", ChildMode: model.ChildModeSet, Priority: 1, Status: "open"},
	}

	origRunFzf := runFzf
	t.Cleanup(func() { runFzf = origRunFzf })

	step := 0
	runFzf = func(req fzfRequest) fzfResult {
		step++
		switch step {
		case 1:
			// Pressing Enter on non-selectable root #1 should step into its children.
			return fzfResult{Used: true, Key: "", OptionIdx: 0}
		case 2:
			// Now inside Done root, select Open child (#2).
			return fzfResult{Used: true, Key: "", OptionIdx: 0}
		default:
			t.Fatalf("unexpected fzf call #%d", step)
			return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
		}
	}

	var out bytes.Buffer
	p := &prompter{out: &out, useFzf: true}
	chosen, err := pickTodoFromSlice(p, cfg, "Select todo to mark done", todos, todoPickerConfig{
		Selectable: func(t *model.Todo) bool {
			return !cfg.IsDoneStatus(t.Status)
		},
	})
	if err != nil {
		t.Fatalf("pickTodoFromSlice failed: %v", err)
	}
	if chosen == nil || chosen.ID != 2 {
		t.Fatalf("expected todo #2, got %#v", chosen)
	}
}

func TestPickTodoFallbackWhenFzfFails(t *testing.T) {
	cfg := config.Default()
	todos := sampleHierarchyTodos()

	origRunFzf := runFzf
	t.Cleanup(func() { runFzf = origRunFzf })
	runFzf = func(req fzfRequest) fzfResult {
		return fzfResult{Used: false, OptionIdx: -1}
	}

	var out bytes.Buffer
	p := newPrompter(strings.NewReader("#6\n"), &out)
	p.useFzf = true

	chosen, err := pickTodoFromSlice(p, cfg, "Select parent todo", todos, todoPickerConfig{
		IncludeRootOption: true,
		ShowModeInRow:     true,
		DefaultRoot:       true,
	})
	if err != nil {
		t.Fatalf("fallback pickTodoFromSlice failed: %v", err)
	}
	if chosen == nil || chosen.ID != 6 {
		t.Fatalf("expected todo #6 via fallback, got %#v", chosen)
	}
}
