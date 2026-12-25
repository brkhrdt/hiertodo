package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"todo/internal/cli"
)

func setupSubtreeDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "subtree.db")

	// Tree 1:
	// #1 Ancestor Root [list]
	//   1. #2 Sibling One
	//   2. #3 Scoped Root [list]
	//        1. #5 Scoped Child A [set]
	//             - #7 Scoped Grandchild
	//        2. #6 Scoped Child B [list]
	//   3. #4 Sibling Two
	// Tree 2 (disjoint):
	// #8 Disjoint Root [set]
	//   - #9 Disjoint Child
	mustRunCLI(t, dbPath, "add", "Ancestor Root", "--mode", "list", "-d", "secret-token ancestor")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Sibling One", "-d", "secret-token sib1")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Scoped Root", "--mode", "list", "-d", "secret-token scoped-root")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Sibling Two", "-d", "secret-token sib2")
	mustRunCLI(t, dbPath, "add", "-p", "3", "Scoped Child A", "--mode", "set", "-d", "secret-token child-a")
	mustRunCLI(t, dbPath, "add", "-p", "3", "Scoped Child B", "--mode", "list", "-d", "child-b")
	mustRunCLI(t, dbPath, "add", "-p", "5", "Scoped Grandchild", "-d", "grandchild")
	mustRunCLI(t, dbPath, "add", "Disjoint Root", "--mode", "set", "-d", "secret-token disjoint")
	mustRunCLI(t, dbPath, "add", "-p", "8", "Disjoint Child", "-d", "secret-token disj-child")

	mustRunCLI(t, dbPath, "note", "1", "secret-token ancestor note")
	mustRunCLI(t, dbPath, "note", "2", "secret-token sibling note")
	mustRunCLI(t, dbPath, "note", "6", "secret-token childB note")
	mustRunCLI(t, dbPath, "note", "8", "secret-token disjoint note")

	return dbPath
}

func TestCLISubtreeReadsNoLeakage(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// list under --subtree 3 must show only #3, #5, #6, #7.
	listOut := mustRunCLI(t, dbPath, "--subtree", "3", "list")
	for _, want := range []string{"#3 Scoped Root", "#5 Scoped Child A", "#6 Scoped Child B", "#7 Scoped Grandchild"} {
		if !strings.Contains(listOut, want) {
			t.Errorf("scoped list missing %q:\n%s", want, listOut)
		}
	}
	for _, forbidden := range []string{"#1", "Ancestor Root", "#2", "Sibling One", "#4", "Sibling Two", "#8", "Disjoint Root", "#9", "Disjoint Child"} {
		if strings.Contains(listOut, forbidden) {
			t.Errorf("scoped list leaked %q:\n%s", forbidden, listOut)
		}
	}

	// search under --subtree 3 must not leak matches from ancestors, siblings, or disjoint trees.
	searchOut := mustRunCLI(t, dbPath, "--subtree", "3", "search", "secret-token")
	for _, want := range []string{"#3 Scoped Root", "#5 Scoped Child A", "#6 Scoped Child B", "childB note"} {
		if !strings.Contains(searchOut, want) {
			t.Errorf("scoped search missing %q:\n%s", want, searchOut)
		}
	}
	for _, forbidden := range []string{"Ancestor", "Sibling", "Disjoint", "sib1", "sib2", "ancestor note", "sibling note", "disjoint note"} {
		if strings.Contains(searchOut, forbidden) {
			t.Errorf("scoped search leaked %q:\n%s", forbidden, searchOut)
		}
	}

	// list --search under --subtree 3 must also stay strictly within subtree.
	listSearchOut := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--search", "secret-token")
	if !strings.Contains(listSearchOut, "#3 Scoped Root") || strings.Contains(listSearchOut, "Ancestor") || strings.Contains(listSearchOut, "Disjoint") {
		t.Errorf("scoped list --search leaked or missed items:\n%s", listSearchOut)
	}

	// show on subtree root (#3) must NOT reveal parent (#1 / Ancestor Root) or Position.
	showRoot := mustRunCLI(t, dbPath, "--subtree", "3", "show", "3")
	if !strings.Contains(showRoot, "Parent:      none (subtree root)") {
		t.Errorf("scoped show on root should display subtree root parent:\n%s", showRoot)
	}
	for _, forbidden := range []string{"#1", "Ancestor Root", "Position:"} {
		if strings.Contains(showRoot, forbidden) {
			t.Errorf("scoped show on root leaked %q:\n%s", forbidden, showRoot)
		}
	}

	// show on descendant (#5) shows its in-scope parent (#3) and position.
	showChild := mustRunCLI(t, dbPath, "--subtree", "3", "show", "5")
	if !strings.Contains(showChild, "Parent:      #3 (Scoped Root)") || !strings.Contains(showChild, "Position:    1") {
		t.Errorf("scoped show on descendant missing in-scope parent/position:\n%s", showChild)
	}

	// Out-of-scope and nonexistent reads fail with ExitCodeOutOfScope (3) and stable prefix.
	for _, args := range [][]string{
		{"--subtree", "3", "show", "1"},
		{"--subtree", "3", "show", "2"},
		{"--subtree", "3", "show", "8"},
		{"--subtree", "3", "show", "999"},
		{"--subtree", "3", "list", "--parent", "1"},
		{"--subtree", "3", "list", "--parent", "8"},
		{"--subtree", "3", "list", "--parent", "999"},
		{"--subtree", "3", "search", "--parent", "1", "secret-token"},
	} {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeOutOfScope {
			t.Errorf("cli %v: exit code = %d, want %d (stderr=%q stdout=%q)", args, code, cli.ExitCodeOutOfScope, errOut, out)
		}
		if !strings.HasPrefix(errOut, "error: out of scope:") {
			t.Errorf("cli %v: stderr = %q, want prefix %q", args, errOut, "error: out of scope:")
		}
		if strings.Contains(errOut, "Ancestor") || strings.Contains(errOut, "Disjoint") {
			t.Errorf("cli %v: stderr leaked out-of-scope details: %q", args, errOut)
		}
	}
}

func TestCLISubtreeAddImplicitParentAndWrites(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// add without -p attaches implicitly under subtree root #3 (including --pos on list root).
	addOut := mustRunCLI(t, dbPath, "--subtree", "3", "add", "Implicit Child", "--pos", "1")
	if !strings.Contains(addOut, "parent: #3") || !strings.Contains(addOut, "pos: 1") {
		t.Fatalf("expected implicit parent #3 at pos 1, got: %s", addOut)
	}

	// add with explicit in-scope parent works.
	addDesc := mustRunCLI(t, dbPath, "--subtree", "3", "add", "-p", "5", "Another Grandchild")
	if !strings.Contains(addDesc, "parent: #5") {
		t.Fatalf("expected parent #5, got: %s", addDesc)
	}

	// Non-structural writes on subtree root work.
	mustRunCLI(t, dbPath, "--subtree", "3", "update", "3", "--topic", "Scoped Root Updated", "--priority", "high")
	mustRunCLI(t, dbPath, "--subtree", "3", "done", "3")
	mustRunCLI(t, dbPath, "--subtree", "3", "reopen", "3")
	mustRunCLI(t, dbPath, "--subtree", "3", "status", "3", "done")
	mustRunCLI(t, dbPath, "--subtree", "3", "status", "3", "open")
	mustRunCLI(t, dbPath, "--subtree", "3", "note", "3", "root progress note")

	// Descendant reparenting, reordering, soft-delete, restore, purge all work within subtree.
	mustRunCLI(t, dbPath, "--subtree", "3", "update", "6", "--pos", "1")
	mustRunCLI(t, dbPath, "--subtree", "3", "update", "7", "--parent", "6")
	mustRunCLI(t, dbPath, "--subtree", "3", "remove", "6")
	onlyDel := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--only-deleted")
	if !strings.Contains(onlyDel, "#6 Scoped Child B") || !strings.Contains(onlyDel, "#7 Scoped Grandchild") {
		t.Errorf("scoped --only-deleted missing deleted descendants:\n%s", onlyDel)
	}
	mustRunCLI(t, dbPath, "--subtree", "3", "restore", "6")
	mustRunCLI(t, dbPath, "--subtree", "3", "remove", "--permanent", "7")

	// Verify outside trees were untouched.
	unscoped := mustRunCLI(t, dbPath, "list")
	for _, want := range []string{
		"#1 Ancestor Root [list]",
		"1. [ ] #2 Sibling One",
		"2. [ ] #3 Scoped Root Updated [list] (high)",
		"3. [ ] #4 Sibling Two",
		"#8 Disjoint Root [set]",
		"#9 Disjoint Child",
	} {
		if !strings.Contains(unscoped, want) {
			t.Errorf("unscoped tree missing expected intact item %q:\n%s", want, unscoped)
		}
	}
}

func TestCLISubtreeUnauthorizedWritesNoSideEffects(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// Capture baseline unscoped state of outside trees.
	beforeList := mustRunCLI(t, dbPath, "list", "--deleted")
	beforeShow1 := mustRunCLI(t, dbPath, "show", "1")
	beforeShow2 := mustRunCLI(t, dbPath, "show", "2")
	beforeShow4 := mustRunCLI(t, dbPath, "show", "4")
	beforeShow8 := mustRunCLI(t, dbPath, "show", "8")

	deniedCmds := [][]string{
		// Add under outside parents
		{"--subtree", "3", "add", "-p", "1", "Escape 1"},
		{"--subtree", "3", "add", "-p", "8", "Escape 8"},
		{"--subtree", "3", "add", "-p", "999", "Escape 999"},
		// Root boundary violations
		{"--subtree", "3", "update", "3", "--root"},
		{"--subtree", "3", "update", "3", "--parent", "1"},
		{"--subtree", "3", "update", "3", "--parent", "8"},
		{"--subtree", "3", "update", "3", "--parent", "5"},
		{"--subtree", "3", "update", "3", "--pos", "1"},
		{"--subtree", "3", "remove", "3"},
		{"--subtree", "3", "remove", "--permanent", "3"},
		{"--subtree", "3", "restore", "3"},
		// Descendant escape attempts
		{"--subtree", "3", "update", "5", "--root"},
		{"--subtree", "3", "update", "5", "--parent", "1"},
		{"--subtree", "3", "update", "5", "--parent", "8"},
		{"--subtree", "3", "update", "5", "--parent", "999"},
		// Direct writes on out-of-scope targets
		{"--subtree", "3", "update", "1", "--topic", "Hacked"},
		{"--subtree", "3", "update", "2", "--pos", "3"},
		{"--subtree", "3", "status", "2", "done"},
		{"--subtree", "3", "done", "4"},
		{"--subtree", "3", "reopen", "4"},
		{"--subtree", "3", "note", "8", "Unauthorized note"},
		{"--subtree", "3", "remove", "2"},
		{"--subtree", "3", "remove", "--purge", "8"},
		{"--subtree", "3", "restore", "9"},
	}

	for _, args := range deniedCmds {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeOutOfScope {
			t.Errorf("cli %v: exit code = %d, want %d (stderr=%q stdout=%q)", args, code, cli.ExitCodeOutOfScope, errOut, out)
		}
		if !strings.HasPrefix(errOut, "error: out of scope:") {
			t.Errorf("cli %v: stderr = %q, want prefix %q", args, errOut, "error: out of scope:")
		}
	}

	// Verify zero side effects across the database.
	if got := mustRunCLI(t, dbPath, "list", "--deleted"); got != beforeList {
		t.Errorf("list changed after denied writes!\nBefore:\n%s\nAfter:\n%s", beforeList, got)
	}
	if got := mustRunCLI(t, dbPath, "show", "1"); got != beforeShow1 {
		t.Errorf("show #1 changed after denied writes")
	}
	if got := mustRunCLI(t, dbPath, "show", "2"); got != beforeShow2 {
		t.Errorf("show #2 changed after denied writes")
	}
	if got := mustRunCLI(t, dbPath, "show", "4"); got != beforeShow4 {
		t.Errorf("show #4 changed after denied writes")
	}
	if got := mustRunCLI(t, dbPath, "show", "8"); got != beforeShow8 {
		t.Errorf("show #8 changed after denied writes")
	}
}

func TestCLISubtreeMalformedFlagsAndUnsupportedCommands(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// Malformed / missing / repeated --subtree flags fail closed with ExitCodeUsage (2).
	usageCases := [][]string{
		{"--subtree"},
		{"--subtree="},
		{"--subtree", ""},
		{"--subtree", "0", "list"},
		{"--subtree", "-1", "list"},
		{"--subtree", "abc", "list"},
		{"--subtree", "3", "--subtree", "5", "list"},
		{"--subtree", "3", "--subtree", "3", "list"},
	}
	for _, args := range usageCases {
		code, _, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeUsage {
			t.Errorf("cli %v: exit code = %d, want %d (stderr=%q)", args, code, cli.ExitCodeUsage, errOut)
		}
	}

	// --subtree passed after subcommand fails closed.
	if code, _, _ := runCLI(t, dbPath, "list", "--subtree", "3"); code == 0 {
		t.Errorf("expected non-zero when --subtree passed after subcommand")
	}

	// Nonexistent root fails closed with ExitCodeError (1) and "subtree root not found".
	for _, args := range [][]string{
		{"--subtree", "999", "list"},
		{"--subtree", "999", "show", "1"},
		{"--subtree", "999", "add", "Test"},
		{"--subtree", "999", "search", "Scoped"},
	} {
		code, _, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeError || !strings.Contains(errOut, "subtree root not found") {
			t.Errorf("cli %v: code=%d stderr=%q, want code=1 and 'subtree root not found'", args, code, errOut)
		}
	}

	// Unsupported command: config.
	if code, _, errOut := runCLI(t, dbPath, "--subtree", "3", "config"); code != cli.ExitCodeError || !strings.Contains(errOut, "not supported") {
		t.Errorf("--subtree 3 config: code=%d stderr=%q, want code=1 and 'not supported'", code, errOut)
	}

	// help remains usable with --subtree.
	if code, out, errOut := runCLI(t, dbPath, "--subtree", "3", "help"); code != cli.ExitCodeOK || !strings.Contains(out, "--subtree") {
		t.Errorf("--subtree 3 help: code=%d stderr=%q out=%q", code, errOut, out)
	}
}

func TestCLISubtreeInteractiveScoping(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// Interactive add under --subtree 3: picker should not show top-level root or out-of-scope todos.
	input := strings.Join([]string{
		"1",                // pick #3 Scoped Root
		"Interactive Item", // topic
		"",                 // description
		"",                 // mode default
		"",                 // priority default
		"",                 // deadline none
		"",                 // position default
	}, "\n") + "\n"
	var out, errOut bytes.Buffer
	code := cli.RunWithIO([]string{"--db", dbPath, "--subtree", "3", "-i", "add"}, strings.NewReader(input), &out, &errOut, true)
	if code != cli.ExitCodeOK {
		t.Fatalf("interactive scoped add failed (code=%d): stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if strings.Contains(errOut.String(), "(none - top-level root)") || strings.Contains(errOut.String(), "Ancestor Root") || strings.Contains(errOut.String(), "Disjoint Root") {
		t.Errorf("interactive add picker leaked root option or out-of-scope todos:\n%s", errOut.String())
	}
	if !strings.Contains(out.String(), "Created #") || !strings.Contains(out.String(), "parent: #3") {
		t.Errorf("unexpected interactive add output: %s", out.String())
	}

	// Interactive update on subtree root #3 should not prompt for Parent or Position.
	updateInput := strings.Join([]string{
		"Scoped Root Interactive", // topic
		"",                        // description keep
		"",                        // status keep
		"",                        // priority keep
		"",                        // deadline keep
		"",                        // mode keep
	}, "\n") + "\n"
	out.Reset()
	errOut.Reset()
	code = cli.RunWithIO([]string{"--db", dbPath, "--subtree", "3", "-i", "update", "3"}, strings.NewReader(updateInput), &out, &errOut, true)
	if code != cli.ExitCodeOK {
		t.Fatalf("interactive scoped update root failed (code=%d): stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if strings.Contains(errOut.String(), "Parent (") || strings.Contains(errOut.String(), "Position (") {
		t.Errorf("interactive update on subtree root should not prompt for parent/position:\n%s", errOut.String())
	}

	// Interactive remove under --subtree 3 should not offer root #3 as selectable.
	out.Reset()
	errOut.Reset()
	code = cli.RunWithIO([]string{"--db", dbPath, "--subtree", "3", "-i", "remove"}, strings.NewReader("q\n"), &out, &errOut, true)
	if code != cli.ExitCodeOK {
		t.Fatalf("interactive scoped remove cancel failed (code=%d): stderr=%s", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "#3 ") {
		t.Errorf("interactive remove picker should not list subtree root #3 as selectable:\n%s", errOut.String())
	}
}
