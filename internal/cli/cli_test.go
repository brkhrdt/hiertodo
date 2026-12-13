package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"todo/internal/cli"
)

func runCLI(t *testing.T, dbPath string, args ...string) (int, string, string) {
	t.Helper()
	fullArgs := append([]string{"--db", dbPath}, args...)
	var out, errOut bytes.Buffer
	code := cli.Run(fullArgs, &out, &errOut)
	return code, out.String(), errOut.String()
}

func mustRunCLI(t *testing.T, dbPath string, args ...string) string {
	t.Helper()
	code, out, errOut := runCLI(t, dbPath, args...)
	if code != 0 {
		t.Fatalf("cli %v failed (code=%d): stderr=%s stdout=%s", args, code, errOut, out)
	}
	return out
}

func TestCLIFullWorkflow(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli.db")

	// Add root list and root set, testing flexible flag placement.
	out := mustRunCLI(t, dbPath, "add", "Launch App", "--mode", "list", "--priority", "high", "-d", "Ship v1")
	if !strings.Contains(out, "Created #1: Launch App (mode: list)") {
		t.Fatalf("unexpected add output: %s", out)
	}

	mustRunCLI(t, dbPath, "add", "-p", "1", "Write specs")
	mustRunCLI(t, dbPath, "add", "--parent", "1", "Deploy", "--mode", "set")
	mustRunCLI(t, dbPath, "add", "--parent", "1", "--pos", "2", "Run tests")

	// Add unordered children under #3 (Deploy [set]).
	mustRunCLI(t, dbPath, "add", "-p", "3", "Check DNS")
	mustRunCLI(t, dbPath, "add", "-p", "3", "Verify TLS")

	// Mark #2 done and add append-only notes to #1.
	mustRunCLI(t, dbPath, "done", "2")
	mustRunCLI(t, dbPath, "note", "1", "Started", "planning", "phase")
	mustRunCLI(t, dbPath, "note", "1", "--message", "Schema approved")

	treeOut := mustRunCLI(t, dbPath, "list")
	for _, want := range []string{
		"[ ] #1 Launch App [list] (high)",
		"└─┬ 1. [x] #2 Write specs",
		"  │ 2. [ ] #4 Run tests",
		"  └ 3. [ ] #3 Deploy [set]",
		"    ├── - [ ] #5 Check DNS",
		"    └── - [ ] #6 Verify TLS",
	} {
		if !strings.Contains(treeOut, want) {
			t.Errorf("tree output missing %q\nFull output:\n%s", want, treeOut)
		}
	}

	// Status filters.
	doneOut := mustRunCLI(t, dbPath, "list", "--status", "done")
	if !strings.Contains(doneOut, "#2 Write specs") || strings.Contains(doneOut, "#4 Run tests") {
		t.Errorf("unexpected --status done output:\n%s", doneOut)
	}
	openOut := mustRunCLI(t, dbPath, "list", "--status", "open")
	if strings.Contains(openOut, "#2 Write specs") || !strings.Contains(openOut, "#4 Run tests") {
		t.Errorf("unexpected --status open output:\n%s", openOut)
	}

	// Reopen #2.
	mustRunCLI(t, dbPath, "reopen", "2")

	// Show #1 details + notes + children.
	showOut := mustRunCLI(t, dbPath, "show", "1")
	for _, want := range []string{
		"ID:          #1",
		"Topic:       Launch App",
		"Priority:    high",
		"Child Mode:  list",
		"Ship v1",
		"1. [ ] #2 Write specs",
		"Started planning phase",
		"Schema approved",
	} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show output missing %q\nFull output:\n%s", want, showOut)
		}
	}

	// Update topic, clear description with --desc "", move #5 to root.
	mustRunCLI(t, dbPath, "update", "1", "--topic", "Launch App v2", "--desc", "")
	showUpdated := mustRunCLI(t, dbPath, "show", "1")
	if !strings.Contains(showUpdated, "Topic:       Launch App v2") || !strings.Contains(showUpdated, "Description: (none)") {
		t.Errorf("update did not apply cleanly:\n%s", showUpdated)
	}
	mustRunCLI(t, dbPath, "update", "5", "--root")
	show5 := mustRunCLI(t, dbPath, "show", "5")
	if !strings.Contains(show5, "Parent:      none (root)") {
		t.Errorf("expected #5 to be root:\n%s", show5)
	}

	// Soft delete #3 (and its remaining child #6).
	rmOut := mustRunCLI(t, dbPath, "remove", "3")
	if !strings.Contains(rmOut, "2 item(s) affected") {
		t.Errorf("unexpected remove output: %s", rmOut)
	}
	afterRM := mustRunCLI(t, dbPath, "list")
	if strings.Contains(afterRM, "#3 Deploy") || strings.Contains(afterRM, "#6 Verify TLS") {
		t.Errorf("soft-deleted items should be hidden from default list:\n%s", afterRM)
	}
	onlyDel := mustRunCLI(t, dbPath, "list", "--only-deleted")
	if !strings.Contains(onlyDel, "#3 Deploy [set] [deleted]") || !strings.Contains(onlyDel, "#6 Verify TLS [deleted]") {
		t.Errorf("unexpected --only-deleted output:\n%s", onlyDel)
	}

	// Restore #3.
	mustRunCLI(t, dbPath, "restore", "3")
	afterRestore := mustRunCLI(t, dbPath, "list")
	if !strings.Contains(afterRestore, "#3 Deploy") || !strings.Contains(afterRestore, "#6 Verify TLS") {
		t.Errorf("restored items missing from list:\n%s", afterRestore)
	}

	// Permanent purge with --permanent (flags after positional arg).
	purgeOut := mustRunCLI(t, dbPath, "remove", "3", "--permanent")
	if !strings.Contains(purgeOut, "Permanently purged todo #3") {
		t.Errorf("unexpected purge output: %s", purgeOut)
	}
	allAfterPurge := mustRunCLI(t, dbPath, "list", "--deleted")
	if strings.Contains(allAfterPurge, "#3 Deploy") || strings.Contains(allAfterPurge, "#6 Verify TLS") {
		t.Errorf("purged items should not appear even with --deleted:\n%s", allAfterPurge)
	}
}

func TestCLIErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "err.db")

	if code, _, errOut := runCLI(t, dbPath, "unknowncmd"); code == 0 || !strings.Contains(errOut, "unknown command") {
		t.Errorf("expected non-zero for unknown command, code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI(t, dbPath, "add"); code == 0 || !strings.Contains(errOut, "topic cannot be empty") {
		t.Errorf("expected error for empty add, code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI(t, dbPath, "show", "999"); code == 0 || !strings.Contains(errOut, "not found") {
		t.Errorf("expected error for missing show, code=%d err=%s", code, errOut)
	}
	mustRunCLI(t, dbPath, "add", "Only item")
	if code, _, errOut := runCLI(t, dbPath, "update", "1"); code == 0 || !strings.Contains(errOut, "no update flags") {
		t.Errorf("expected error for update with no flags, code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI(t, dbPath, "remove", "1"); code != 0 {
		t.Fatalf("soft delete failed: %s", errOut)
	}
	if code, _, errOut := runCLI(t, dbPath, "show", "1"); code == 0 || !strings.Contains(errOut, "soft-deleted") {
		t.Errorf("expected error inspecting soft-deleted item without --deleted, code=%d err=%s", code, errOut)
	}
}

func TestListVsSetTreeConnectors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tree.db")

	// Single-item list: #1 -> #2
	mustRunCLI(t, dbPath, "add", "Single List", "--mode", "list")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Only Step")

	// Multi-item list with nested set under first, middle, and last items,
	// plus nested list inside list and set.
	mustRunCLI(t, dbPath, "add", "Multi List", "--mode", "list") // #3
	mustRunCLI(t, dbPath, "add", "-p", "3", "Step One", "--mode", "set")    // #4
	mustRunCLI(t, dbPath, "add", "-p", "3", "Step Two", "--mode", "list")   // #5
	mustRunCLI(t, dbPath, "add", "-p", "3", "Step Three", "--mode", "set")  // #6
	mustRunCLI(t, dbPath, "add", "-p", "4", "Sub A")                        // #7
	mustRunCLI(t, dbPath, "add", "-p", "4", "Sub B")                        // #8
	mustRunCLI(t, dbPath, "add", "-p", "5", "Substep 1")                    // #9
	mustRunCLI(t, dbPath, "add", "-p", "5", "Substep 2")                    // #10
	mustRunCLI(t, dbPath, "add", "-p", "6", "Tail Sub")                     // #11

	// Set parent containing a nested list
	mustRunCLI(t, dbPath, "add", "Set Root", "--mode", "set")               // #12
	mustRunCLI(t, dbPath, "add", "-p", "12", "Nested List", "--mode", "list") // #13
	mustRunCLI(t, dbPath, "add", "-p", "13", "Item A")                        // #14
	mustRunCLI(t, dbPath, "add", "-p", "13", "Item B")                        // #15
	mustRunCLI(t, dbPath, "add", "-p", "12", "Sibling Set Item")              // #16

	got := mustRunCLI(t, dbPath, "list")
	want := strings.Join([]string{
		"[ ] #1 Single List [list]",
		"└── 1. [ ] #2 Only Step",
		"[ ] #3 Multi List [list]",
		"└─┬ 1. [ ] #4 Step One [set]",
		"  │ ├── - [ ] #7 Sub A",
		"  │ └── - [ ] #8 Sub B",
		"  │ 2. [ ] #5 Step Two [list]",
		"  │ └─┬ 1. [ ] #9 Substep 1",
		"  │   └ 2. [ ] #10 Substep 2",
		"  └ 3. [ ] #6 Step Three [set]",
		"    └── - [ ] #11 Tail Sub",
		"[ ] #12 Set Root [set]",
		"├── - [ ] #13 Nested List [list]",
		"│   └─┬ 1. [ ] #14 Item A",
		"│     └ 2. [ ] #15 Item B",
		"└── - [ ] #16 Sibling Set Item",
	}, "\n") + "\n"

	if got != want {
		t.Fatalf("tree output mismatch.\nGot:\n%s\nWant:\n%s", got, want)
	}
}

func TestNotesSummaryAndShowLayout(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "notes.db")

	mustRunCLI(t, dbPath, "add", "Parent Project", "--mode", "list", "-d", "Project description")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Child One")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Child Two")

	mustRunCLI(t, dbPath, "note", "1", "First parent note")
	mustRunCLI(t, dbPath, "note", "1", "Second\nmultiline note")
	mustRunCLI(t, dbPath, "note", "2", "Single child note")

	listOut := mustRunCLI(t, dbPath, "list")
	if !strings.Contains(listOut, "#1 Parent Project [list] [2 notes, last ") {
		t.Errorf("expected 2-note summary on #1 in list:\n%s", listOut)
	}
	if !strings.Contains(listOut, "1. [ ] #2 Child One [1 note, last ") {
		t.Errorf("expected 1-note summary on #2 in list:\n%s", listOut)
	}
	if strings.Contains(listOut, "#3 Child Two [") {
		t.Errorf("did not expect note summary on #3 without notes:\n%s", listOut)
	}

	showOut := mustRunCLI(t, dbPath, "show", "1")
	noteCountIdx := strings.Index(showOut, "Note Count:  2 (last ")
	descIdx := strings.Index(showOut, "Description:\n  Project description")
	childrenIdx := strings.Index(showOut, "Children (list):")
	notesIdx := strings.Index(showOut, "\nNotes (2):\n")
	if noteCountIdx < 0 || descIdx < 0 || childrenIdx < 0 || notesIdx < 0 {
		t.Fatalf("show output missing expected sections:\n%s", showOut)
	}
	if !(noteCountIdx < descIdx && descIdx < childrenIdx && childrenIdx < notesIdx) {
		t.Errorf("expected metadata -> description -> children -> Notes (N) order:\n%s", showOut)
	}
	if !strings.Contains(showOut, "First parent note") || !strings.Contains(showOut, "Second\n    multiline note") {
		t.Errorf("expected indented multiline note content at end:\n%s", showOut)
	}
}

func TestSearchCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "search.db")

	mustRunCLI(t, dbPath, "add", "Backend Service", "--mode", "list")                      // #1
	mustRunCLI(t, dbPath, "add", "-p", "1", "Auth flow", "-d", "Use OAuth2 tokens")         // #2
	mustRunCLI(t, dbPath, "add", "-p", "1", "Metrics", "-d", "Prometheus scrape endpoint")  // #3
	mustRunCLI(t, dbPath, "add", "Frontend App", "--mode", "set")                           // #4
	mustRunCLI(t, dbPath, "add", "-p", "4", "Login form")                                   // #5
	mustRunCLI(t, dbPath, "note", "5", "Needs OAuth2 redirect handling")
	mustRunCLI(t, dbPath, "done", "5")

	// Multi-word query in search command preserves ancestor context and shows match snippets.
	searchOut := mustRunCLI(t, dbPath, "search", "OAuth2")
	for _, want := range []string{
		"#1 Backend Service [list]",
		"1. [ ] #2 Auth flow",
		"match (desc): Use OAuth2 tokens",
		"#4 Frontend App [set]",
		"- [x] #5 Login form",
		"match (note ",
		"Needs OAuth2 redirect handling",
	} {
		if !strings.Contains(searchOut, want) {
			t.Errorf("search output missing %q\nFull output:\n%s", want, searchOut)
		}
	}
	if strings.Contains(searchOut, "#3 Metrics") {
		t.Errorf("unexpected non-matching sibling #3 in search output:\n%s", searchOut)
	}

	// list --search combined with --status and --parent.
	listSearchOut := mustRunCLI(t, dbPath, "list", "--search", "OAuth2", "--status", "done")
	if !strings.Contains(listSearchOut, "#5 Login form") || strings.Contains(listSearchOut, "#2 Auth flow") {
		t.Errorf("unexpected list --search --status output:\n%s", listSearchOut)
	}

	parentSearchOut := mustRunCLI(t, dbPath, "search", "--parent", "1", "OAuth2")
	if !strings.Contains(parentSearchOut, "#2 Auth flow") || strings.Contains(parentSearchOut, "#5 Login form") {
		t.Errorf("unexpected search --parent output:\n%s", parentSearchOut)
	}

	noMatchOut := mustRunCLI(t, dbPath, "search", "nonexistent-xyz")
	if !strings.Contains(noMatchOut, "No matching todos found.") {
		t.Errorf("expected no matching todos message, got:\n%s", noMatchOut)
	}
}

func TestDeadlinesCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "deadlines.db")

	addOut := mustRunCLI(t, dbPath, "add", "Past task", "--deadline", "2020-01-15")
	if !strings.Contains(addOut, "due: 2020-01-15") {
		t.Errorf("expected due date in add output: %s", addOut)
	}
	mustRunCLI(t, dbPath, "add", "Future task", "--due", "2099-12-31 18:30")
	mustRunCLI(t, dbPath, "add", "Done past task", "--deadline", "2020-01-10")
	mustRunCLI(t, dbPath, "done", "3")

	listOut := mustRunCLI(t, dbPath, "list")
	if !strings.Contains(listOut, "#1 Past task [due 2020-01-15 OVERDUE]") {
		t.Errorf("expected OVERDUE marker on #1:\n%s", listOut)
	}
	if !strings.Contains(listOut, "#2 Future task [due 2099-12-31T18:30:00Z]") {
		t.Errorf("expected future deadline on #2:\n%s", listOut)
	}
	if !strings.Contains(listOut, "#3 Done past task [due 2020-01-10]") || strings.Contains(listOut, "#3 Done past task [due 2020-01-10 OVERDUE]") {
		t.Errorf("done task should not be marked OVERDUE:\n%s", listOut)
	}

	overdueOut := mustRunCLI(t, dbPath, "list", "--overdue")
	if !strings.Contains(overdueOut, "#1 Past task") || strings.Contains(overdueOut, "#2 Future task") || strings.Contains(overdueOut, "#3 Done past task") {
		t.Errorf("unexpected --overdue output:\n%s", overdueOut)
	}

	showPast := mustRunCLI(t, dbPath, "show", "1")
	if !strings.Contains(showPast, "Deadline:    2020-01-15 (overdue)") {
		t.Errorf("expected overdue deadline in show:\n%s", showPast)
	}

	mustRunCLI(t, dbPath, "update", "1", "--clear-deadline")
	showCleared := mustRunCLI(t, dbPath, "show", "1")
	if !strings.Contains(showCleared, "Deadline:    none") {
		t.Errorf("expected cleared deadline in show:\n%s", showCleared)
	}

	if code, _, errOut := runCLI(t, dbPath, "update", "2", "--deadline", "2026-01-01", "--clear-deadline"); code == 0 || !strings.Contains(errOut, "cannot specify both") {
		t.Errorf("expected conflict error for --deadline and --clear-deadline, code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI(t, dbPath, "add", "Bad due", "--deadline", "not-a-date"); code == 0 || !strings.Contains(errOut, "invalid deadline") {
		t.Errorf("expected invalid deadline error, code=%d err=%s", code, errOut)
	}
}

func TestXDGConfigCLI(t *testing.T) {
	tmpDir := t.TempDir()
	xdgConfigDir := filepath.Join(tmpDir, "xdg")
	todoCfgDir := filepath.Join(xdgConfigDir, "todo")
	if err := os.MkdirAll(todoCfgDir, 0755); err != nil {
		t.Fatalf("mkdir xdg: %v", err)
	}
	cfgPath := filepath.Join(todoCfgDir, "config.json")
	cfgJSON := `{
		"default_child_mode": "set",
		"default_status": "open",
		"done_status": "archived",
		"statuses": [
			{"name": "open", "symbol": "[ ]", "done": false},
			{"name": "in_progress", "symbol": "[~]", "done": false},
			{"name": "blocked", "symbol": "[!]", "done": false},
			{"name": "archived", "symbol": "[A]", "done": true}
		],
		"default_priority": "none",
		"priorities": [
			{"value": 0, "name": "none"},
			{"value": 1, "name": "low"},
			{"value": 2, "name": "medium", "aliases": ["med"]},
			{"value": 3, "name": "high"},
			{"value": 4, "name": "critical", "aliases": ["crit"]}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0644); err != nil {
		t.Fatalf("write xdg config: %v", err)
	}

	t.Setenv("TODO_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", xdgConfigDir)
	dbPath := filepath.Join(tmpDir, "custom.db")

	cfgOut := mustRunCLI(t, dbPath, "config")
	if !strings.Contains(cfgOut, "loaded from file") || !strings.Contains(cfgOut, "in_progress") || !strings.Contains(cfgOut, "critical") {
		t.Errorf("unexpected todo config output:\n%s", cfgOut)
	}

	mustRunCLI(t, dbPath, "add", "Migrate cluster", "--priority", "crit", "--status", "in_progress")
	mustRunCLI(t, dbPath, "add", "Review PR", "--priority", "high")
	mustRunCLI(t, dbPath, "status", "2", "blocked")
	mustRunCLI(t, dbPath, "update", "2", "--status", "archived")

	listOut := mustRunCLI(t, dbPath, "list")
	if !strings.Contains(listOut, "[~] #1 Migrate cluster (in_progress) (critical)") {
		t.Errorf("expected custom status symbol and priority in list:\n%s", listOut)
	}
	if !strings.Contains(listOut, "[A] #2 Review PR (high)") {
		t.Errorf("expected archived status symbol in list:\n%s", listOut)
	}

	inProgOut := mustRunCLI(t, dbPath, "list", "--status", "in_progress")
	if !strings.Contains(inProgOut, "#1 Migrate cluster") || strings.Contains(inProgOut, "#2 Review PR") {
		t.Errorf("unexpected --status in_progress filter output:\n%s", inProgOut)
	}

	// Explicit --config flag overrides XDG_CONFIG_HOME.
	altCfg := filepath.Join(tmpDir, "alt.json")
	if err := os.WriteFile(altCfg, []byte(`{"default_child_mode": "list"}`), 0644); err != nil {
		t.Fatalf("write alt config: %v", err)
	}
	var out, errOut bytes.Buffer
	code := cli.Run([]string{"--db", dbPath, "--config", altCfg, "add", "Alt Root"}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "(mode: list)") {
		t.Fatalf("explicit --config add failed: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
}

func runCLIInteractive(t *testing.T, dbPath, stdinData string, args ...string) (int, string, string) {
	t.Helper()
	fullArgs := append([]string{"--db", dbPath}, args...)
	var out, errOut bytes.Buffer
	code := cli.RunWithIO(fullArgs, strings.NewReader(stdinData), &out, &errOut, true)
	return code, out.String(), errOut.String()
}

func TestInteractiveGuidedCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "interactive.db")

	// 1. Guided `todo add` for root list project (first item -> no parent picker shown).
	code, out, errOut := runCLIInteractive(t, dbPath, "Launch Plan\nEnd to end launch\nlist\nhigh\n2026-12-31\n", "add")
	if code != 0 || !strings.Contains(out, "Created #1: Launch Plan (mode: list, due: 2026-12-31)") {
		t.Fatalf("guided add root failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 2. Guided `todo add` for child under #1 using filter text ("launch" -> Enter selects filtered #1).
	code, out, errOut = runCLIInteractive(t, dbPath, "launch\n\nDesign API\nAPI spec\nset\nmedium\n\n1\n", "add")
	if code != 0 || !strings.Contains(out, "Created #2: Design API (mode: set, parent: #1, pos: 1)") {
		t.Fatalf("guided add child with filter failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 3. Guided `todo add` using fuzzy subsequence matching ("dapi" matches "Design API" -> #2) and #id direct pick.
	code, out, errOut = runCLIInteractive(t, dbPath, "dapi\n\nWrite OpenAPI\n\nset\nnone\n\n", "add")
	if code != 0 || !strings.Contains(out, "Created #3: Write OpenAPI (mode: set, parent: #2)") {
		t.Fatalf("guided add fuzzy child failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 4. Guided `todo note` picking by #id and entering note text.
	code, out, errOut = runCLIInteractive(t, dbPath, "#2\nDrafted initial endpoints\n", "note")
	if code != 0 || !strings.Contains(out, "Added note #1 to todo #2") {
		t.Fatalf("guided note failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 5. Guided `todo update` picking #1 and changing topic + clearing deadline.
	code, out, errOut = runCLIInteractive(t, dbPath, "#1\nLaunch Plan v2\n\n\n\nnone\n\n\n", "update")
	if code != 0 || !strings.Contains(out, "Updated #1: Launch Plan v2") {
		t.Fatalf("guided update failed: code=%d out=%s err=%s", code, out, errOut)
	}
	show1 := mustRunCLI(t, dbPath, "show", "1")
	if !strings.Contains(show1, "Topic:       Launch Plan v2") || !strings.Contains(show1, "Deadline:    none") {
		t.Errorf("guided update did not persist changes:\n%s", show1)
	}

	// 6. Guided `todo show` using -i flag on RunWithIO(..., false).
	var showOut, showErr bytes.Buffer
	code = cli.RunWithIO([]string{"--db", dbPath, "-i", "show"}, strings.NewReader("#2\n"), &showOut, &showErr, false)
	if code != 0 || !strings.Contains(showOut.String(), "Topic:       Design API") {
		t.Fatalf("interactive -i show failed: code=%d out=%s err=%s", code, showOut.String(), showErr.String())
	}

	// 7. Guided `todo done` and `todo reopen`.
	code, out, errOut = runCLIInteractive(t, dbPath, "#3\n", "done")
	if code != 0 || !strings.Contains(out, "Marked #3 done: Write OpenAPI") {
		t.Fatalf("guided done failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLIInteractive(t, dbPath, "1\n", "reopen")
	if code != 0 || !strings.Contains(out, "Reopened #3: Write OpenAPI") {
		t.Fatalf("guided reopen failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 8. Guided `todo status` with 1 arg (id given, prompt status).
	code, out, errOut = runCLIInteractive(t, dbPath, "done\n", "status", "3")
	if code != 0 || !strings.Contains(out, "Updated #3 status to done") {
		t.Fatalf("guided status failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 9. Guided `todo remove` (soft) and `todo restore`, then cancel via 'q'.
	code, out, errOut = runCLIInteractive(t, dbPath, "#3\nsoft\n", "remove")
	if code != 0 || !strings.Contains(out, "Soft-deleted todo #3") {
		t.Fatalf("guided remove failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLIInteractive(t, dbPath, "1\n", "restore")
	if code != 0 || !strings.Contains(out, "Restored todo #3") {
		t.Fatalf("guided restore failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLIInteractive(t, dbPath, "q\n", "done")
	if code != 0 || !strings.Contains(errOut, "Cancelled.") {
		t.Fatalf("expected clean cancel on 'q', code=%d out=%s err=%s", code, out, errOut)
	}

	// 10. Guided `todo remove` permanent with confirmation.
	code, out, errOut = runCLIInteractive(t, dbPath, "#3\npermanent\ny\n", "remove")
	if code != 0 || !strings.Contains(out, "Permanently purged todo #3") {
		t.Fatalf("guided permanent remove failed: code=%d out=%s err=%s", code, out, errOut)
	}
}
