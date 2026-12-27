package cli_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"todo/internal/cli"
)

func setupDepthTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "depth.db")

	// Tree 1 (4 levels, mixed list/set):
	// #1 Project Alpha [list]
	//   1. #2 Phase One [list] (pos 1)
	//        1. #4 Task 1A [set] (pos 1)
	//             - #6 Subtask 1A-i (done, desc="deep-needle")
	//        2. #5 Task 1B [set] (pos 2, overdue, desc="mid-needle")
	//   2. #3 Phase Two [set] (pos 2, done, desc="phase-needle")
	//        - #7 Task 2A (overdue)
	// Tree 2:
	// #8 Standalone Root [set] (done)
	//   - #9 Standalone Child
	mustRunCLI(t, dbPath, "add", "Project Alpha", "--mode", "list")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Phase Two", "--mode", "set", "-d", "phase-needle")
	// Insert Phase One at position 1 so ID order (#3) differs from list position order (pos 1).
	mustRunCLI(t, dbPath, "add", "-p", "1", "--pos", "1", "Phase One", "--mode", "list")
	// Note: IDs are: #1 Project Alpha, #2 Phase Two (pos 2), #3 Phase One (pos 1)
	mustRunCLI(t, dbPath, "add", "-p", "3", "Task 1A", "--mode", "set")
	mustRunCLI(t, dbPath, "add", "-p", "3", "Task 1B", "--mode", "set", "--deadline", "2020-01-01", "-d", "mid-needle")
	mustRunCLI(t, dbPath, "add", "-p", "4", "Subtask 1A-i", "-d", "deep-needle")
	mustRunCLI(t, dbPath, "add", "-p", "2", "Task 2A", "--deadline", "2020-01-01")
	mustRunCLI(t, dbPath, "add", "Standalone Root", "--mode", "set")
	mustRunCLI(t, dbPath, "add", "-p", "8", "Standalone Child")

	mustRunCLI(t, dbPath, "done", "2")
	mustRunCLI(t, dbPath, "done", "6")
	mustRunCLI(t, dbPath, "done", "8")

	return dbPath
}

func TestCLIListDepthImplicitAndExplicitRoots(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	// Omitting --depth preserves full unbounded output and list ordering (#3 pos 1 before #2 pos 2).
	unbounded := mustRunCLI(t, dbPath, "list")
	for _, want := range []string{
		"#1 Project Alpha",
		"#3 Phase One",
		"#4 Task 1A",
		"#6 Subtask 1A-i",
		"#5 Task 1B",
		"#2 Phase Two",
		"#7 Task 2A",
		"#8 Standalone Root",
		"#9 Standalone Child",
	} {
		if !strings.Contains(unbounded, want) {
			t.Fatalf("unbounded list missing %q:\n%s", want, unbounded)
		}
	}
	if strings.Index(unbounded, "#3 Phase One") > strings.Index(unbounded, "#2 Phase Two") {
		t.Fatalf("expected list-ordered #3 before #2:\n%s", unbounded)
	}

	// Without --parent, --depth 1 shows only top-level items.
	d1 := mustRunCLI(t, dbPath, "list", "--depth", "1")
	for _, want := range []string{"#1 Project Alpha", "#8 Standalone Root"} {
		if !strings.Contains(d1, want) {
			t.Errorf("list --depth 1 missing %q:\n%s", want, d1)
		}
	}
	for _, forbidden := range []string{"#2 Phase Two", "#3 Phase One", "#4 Task 1A", "#5 Task 1B", "#6 Subtask 1A-i", "#7 Task 2A", "#9 Standalone Child"} {
		if strings.Contains(d1, forbidden) {
			t.Errorf("list --depth 1 should omit %q:\n%s", forbidden, d1)
		}
	}

	// Alias and --depth=N form work identically.
	d1Alias := mustRunCLI(t, dbPath, "ls", "--depth=1")
	if d1Alias != d1 {
		t.Errorf("ls --depth=1 differed from list --depth 1:\ngot:\n%s\nwant:\n%s", d1Alias, d1)
	}

	// Without --parent, --depth 2 shows top-level items and their direct children (preserving list order).
	d2 := mustRunCLI(t, dbPath, "list", "--depth", "2")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#2 Phase Two", "#8 Standalone Root", "#9 Standalone Child"} {
		if !strings.Contains(d2, want) {
			t.Errorf("list --depth 2 missing %q:\n%s", want, d2)
		}
	}
	for _, forbidden := range []string{"#4 Task 1A", "#5 Task 1B", "#6 Subtask 1A-i", "#7 Task 2A"} {
		if strings.Contains(d2, forbidden) {
			t.Errorf("list --depth 2 should omit %q:\n%s", forbidden, d2)
		}
	}
	if strings.Index(d2, "#3 Phase One") > strings.Index(d2, "#2 Phase Two") {
		t.Errorf("list --depth 2 lost list position order:\n%s", d2)
	}

	// Without --parent, --depth 3 includes grandchildren but omits great-grandchildren (#6).
	d3 := mustRunCLI(t, dbPath, "list", "--depth", "3")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#4 Task 1A", "#5 Task 1B", "#2 Phase Two", "#7 Task 2A"} {
		if !strings.Contains(d3, want) {
			t.Errorf("list --depth 3 missing %q:\n%s", want, d3)
		}
	}
	if strings.Contains(d3, "#6 Subtask 1A-i") {
		t.Errorf("list --depth 3 should omit great-grandchild #6:\n%s", d3)
	}

	// Depth larger than tree depth equals unbounded output.
	d10 := mustRunCLI(t, dbPath, "list", "--depth", "10")
	if d10 != unbounded {
		t.Errorf("list --depth 10 should match unbounded output:\ngot:\n%s\nwant:\n%s", d10, unbounded)
	}

	// With --parent 3 --depth 1: shows #3 and direct children (#4, #5) without grandchild #6.
	p3d1 := mustRunCLI(t, dbPath, "list", "--parent", "3", "--depth", "1")
	for _, want := range []string{"#3 Phase One", "#4 Task 1A", "#5 Task 1B"} {
		if !strings.Contains(p3d1, want) {
			t.Errorf("list --parent 3 --depth 1 missing %q:\n%s", want, p3d1)
		}
	}
	for _, forbidden := range []string{"#1 Project Alpha", "#6 Subtask 1A-i", "#2 Phase Two", "#8 Standalone Root"} {
		if strings.Contains(p3d1, forbidden) {
			t.Errorf("list --parent 3 --depth 1 should omit %q:\n%s", forbidden, p3d1)
		}
	}

	// With --parent 1 --depth 1: shows #1 and direct children (#3, #2 in list order) without grandchildren.
	p1d1 := mustRunCLI(t, dbPath, "list", "--parent", "1", "--depth", "1")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#2 Phase Two"} {
		if !strings.Contains(p1d1, want) {
			t.Errorf("list --parent 1 --depth 1 missing %q:\n%s", want, p1d1)
		}
	}
	for _, forbidden := range []string{"#4 Task 1A", "#5 Task 1B", "#6 Subtask 1A-i", "#7 Task 2A", "#8 Standalone Root"} {
		if strings.Contains(p1d1, forbidden) {
			t.Errorf("list --parent 1 --depth 1 should omit %q:\n%s", forbidden, p1d1)
		}
	}
	if strings.Index(p1d1, "#3 Phase One") > strings.Index(p1d1, "#2 Phase Two") {
		t.Errorf("list --parent 1 --depth 1 lost list position order:\n%s", p1d1)
	}

	// With --parent 1 --depth 2: includes grandchildren (#4, #5, #7) but omits great-grandchild (#6).
	p1d2 := mustRunCLI(t, dbPath, "list", "--parent", "1", "--depth", "2")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#4 Task 1A", "#5 Task 1B", "#2 Phase Two", "#7 Task 2A"} {
		if !strings.Contains(p1d2, want) {
			t.Errorf("list --parent 1 --depth 2 missing %q:\n%s", want, p1d2)
		}
	}
	if strings.Contains(p1d2, "#6 Subtask 1A-i") {
		t.Errorf("list --parent 1 --depth 2 should omit #6:\n%s", p1d2)
	}

	// With --parent on a leaf (#6) and --depth 1: shows #6 cleanly.
	p6d1 := mustRunCLI(t, dbPath, "list", "--parent", "6", "--depth", "1")
	if !strings.Contains(p6d1, "#6 Subtask 1A-i") || strings.Contains(p6d1, "#4 Task 1A") {
		t.Errorf("unexpected list --parent 6 --depth 1 output:\n%s", p6d1)
	}
}

func TestCLIListDepthWithFiltersAndSearch(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	// --status done --depth 1: only #8 is done at depth 1; #1 (open) must NOT be leaked by done descendants #2/#6.
	doneD1 := mustRunCLI(t, dbPath, "list", "--status", "done", "--depth", "1")
	if !strings.Contains(doneD1, "#8 Standalone Root") || strings.Contains(doneD1, "#1 Project Alpha") {
		t.Errorf("list --status done --depth 1 unexpected:\n%s", doneD1)
	}

	// --status done --depth 2: #2 is done at depth 2, so #1 is kept as ancestor context; #3/#6 omitted.
	doneD2 := mustRunCLI(t, dbPath, "list", "--status", "done", "--depth", "2")
	for _, want := range []string{"#1 Project Alpha", "#2 Phase Two", "#8 Standalone Root"} {
		if !strings.Contains(doneD2, want) {
			t.Errorf("list --status done --depth 2 missing %q:\n%s", want, doneD2)
		}
	}
	for _, forbidden := range []string{"#3 Phase One", "#6 Subtask 1A-i"} {
		if strings.Contains(doneD2, forbidden) {
			t.Errorf("list --status done --depth 2 should omit %q:\n%s", forbidden, doneD2)
		}
	}

	// --search with ancestor context within depth vs excluded deeper matches.
	searchMidD2 := mustRunCLI(t, dbPath, "list", "--search", "mid-needle", "--depth", "2")
	if !strings.Contains(searchMidD2, "No todos found.") {
		t.Errorf("mid-needle is at depth 3; --depth 2 should return No todos found, got:\n%s", searchMidD2)
	}
	searchMidD3 := mustRunCLI(t, dbPath, "list", "--search", "mid-needle", "--depth", "3")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#5 Task 1B"} {
		if !strings.Contains(searchMidD3, want) {
			t.Errorf("list --search mid-needle --depth 3 missing ancestor/match %q:\n%s", want, searchMidD3)
		}
	}
	if strings.Contains(searchMidD3, "#4 Task 1A") || strings.Contains(searchMidD3, "#2 Phase Two") {
		t.Errorf("list --search mid-needle --depth 3 included non-matching siblings:\n%s", searchMidD3)
	}

	// --overdue with --depth: #5 and #7 are overdue at depth 3.
	overdueD2 := mustRunCLI(t, dbPath, "list", "--overdue", "--depth", "2")
	if !strings.Contains(overdueD2, "No todos found.") {
		t.Errorf("overdue items are at depth 3; --depth 2 should return No todos found, got:\n%s", overdueD2)
	}
	overdueD3 := mustRunCLI(t, dbPath, "list", "--overdue", "--depth", "3")
	for _, want := range []string{"#1 Project Alpha", "#3 Phase One", "#5 Task 1B", "#2 Phase Two", "#7 Task 2A"} {
		if !strings.Contains(overdueD3, want) {
			t.Errorf("list --overdue --depth 3 missing %q:\n%s", want, overdueD3)
		}
	}

	// Soft-deleted subtree with --only-deleted --depth 1 counts from visible deleted root (#3).
	mustRunCLI(t, dbPath, "remove", "3")
	onlyDelD1 := mustRunCLI(t, dbPath, "list", "--only-deleted", "--depth", "1")
	if !strings.Contains(onlyDelD1, "#3 Phase One") {
		t.Errorf("list --only-deleted --depth 1 missing #3:\n%s", onlyDelD1)
	}
	for _, forbidden := range []string{"#4 Task 1A", "#5 Task 1B", "#6 Subtask 1A-i"} {
		if strings.Contains(onlyDelD1, forbidden) {
			t.Errorf("list --only-deleted --depth 1 should omit %q:\n%s", forbidden, onlyDelD1)
		}
	}
}

func TestCLIListDepthUnderSubtreeScope(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	// Under --subtree 3 (where #3 -> #4 -> #6, #3 -> #5):
	// Without --parent, --depth 1 shows only top-level item in scope (#3).
	subD1 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--depth", "1")
	if !strings.Contains(subD1, "#3 Phase One") {
		t.Errorf("scoped list --depth 1 missing #3:\n%s", subD1)
	}
	for _, forbidden := range []string{"#1 Project Alpha", "#4 Task 1A", "#5 Task 1B", "#6 Subtask 1A-i", "#8 Standalone Root"} {
		if strings.Contains(subD1, forbidden) {
			t.Errorf("scoped list --depth 1 should omit %q:\n%s", forbidden, subD1)
		}
	}

	// Without --parent, --depth 2 shows #3 and its direct children (#4, #5), omitting #6.
	subD2 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--depth", "2")
	for _, want := range []string{"#3 Phase One", "#4 Task 1A", "#5 Task 1B"} {
		if !strings.Contains(subD2, want) {
			t.Errorf("scoped list --depth 2 missing %q:\n%s", want, subD2)
		}
	}
	if strings.Contains(subD2, "#6 Subtask 1A-i") || strings.Contains(subD2, "#1 Project Alpha") {
		t.Errorf("scoped list --depth 2 leaked deeper or out-of-scope item:\n%s", subD2)
	}

	// With --parent 3 --depth 1 under --subtree 3: shows #3 and direct children (#4, #5), omitting #6.
	subP3D1 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--parent", "3", "--depth", "1")
	for _, want := range []string{"#3 Phase One", "#4 Task 1A", "#5 Task 1B"} {
		if !strings.Contains(subP3D1, want) {
			t.Errorf("scoped list --parent 3 --depth 1 missing %q:\n%s", want, subP3D1)
		}
	}
	if strings.Contains(subP3D1, "#6 Subtask 1A-i") || strings.Contains(subP3D1, "#1 Project Alpha") {
		t.Errorf("scoped list --parent 3 --depth 1 leaked item:\n%s", subP3D1)
	}

	// Out-of-scope --parent with --depth 1 must still fail with ExitCodeOutOfScope (3) and no leakage.
	for _, parent := range []string{"1", "2", "8", "999"} {
		code, out, errOut := runCLI(t, dbPath, "--subtree", "3", "list", "--parent", parent, "--depth", "1")
		if code != cli.ExitCodeOutOfScope {
			t.Errorf("--subtree 3 list --parent %s --depth 1: code=%d want %d (stderr=%q stdout=%q)", parent, code, cli.ExitCodeOutOfScope, errOut, out)
		}
		if !strings.HasPrefix(errOut, "error: out of scope:") {
			t.Errorf("--subtree 3 list --parent %s --depth 1: stderr=%q", parent, errOut)
		}
		if strings.Contains(errOut, "Project Alpha") || strings.Contains(errOut, "Standalone") {
			t.Errorf("out-of-scope error leaked details: %q", errOut)
		}
	}
}

func TestCLIListDepthValidationAndHelp(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	invalidCases := [][]string{
		{"list", "--depth", "0"},
		{"list", "--depth", "-1"},
		{"list", "--depth", "+1"},
		{"list", "--depth", "abc"},
		{"list", "--depth", "1.5"},
		{"list", "--depth", "#1"},
		{"list", "--depth="},
		{"list", "--depth", "99999999999999999999999999999"},
		{"list", "--depth"},
	}
	for _, args := range invalidCases {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code == cli.ExitCodeOK {
			t.Errorf("cli %v unexpectedly succeeded (stdout=%q)", args, out)
		}
		if strings.TrimSpace(errOut) == "" {
			t.Errorf("cli %v produced empty stderr", args)
		}
	}

	helpOut := mustRunCLI(t, dbPath, "help", "list")
	if !strings.Contains(helpOut, "-depth") {
		t.Errorf("todo help list should document --depth:\n%s", helpOut)
	}
}

func TestMachineListDepth(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	execMachine := func(req any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var stdout, stderr bytes.Buffer
		code := cli.RunWithIO([]string{"--db", dbPath, "machine", "exec"}, bytes.NewReader(raw), &stdout, &stderr, false)
		if code != cli.ExitCodeOK || stderr.Len() > 0 {
			t.Fatalf("machine exec code=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v\nstdout=%s", err, stdout.String())
		}
		return resp
	}

	idsOf := func(resp map[string]any) []int64 {
		t.Helper()
		if resp["ok"] != true {
			t.Fatalf("expected ok=true, got %+v", resp)
		}
		todos := resp["data"].(map[string]any)["todos"].([]any)
		out := make([]int64, len(todos))
		for i, item := range todos {
			out[i] = int64(item.(map[string]any)["id"].(float64))
		}
		return out
	}

	assertIDs := func(name string, got, want []int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got IDs %v, want %v", name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: got IDs %v, want %v", name, got, want)
			}
		}
	}

	// Unscoped depth 1: top-level roots only (#1, #8).
	assertIDs("full depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"depth": 1},
	})), []int64{1, 8})

	// Explicit parentId=3, depth=1: #3 + direct children (#4, #5), omitting #6.
	assertIDs("parent=3 depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"parentId": 3, "depth": 1},
	})), []int64{3, 4, 5})

	// Scoped rootIds=[3] without parentId, depth=1: only scope root #3.
	assertIDs("scoped [3] depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{3}},
		"params":     map[string]any{"depth": 1},
	})), []int64{3})

	// Scoped rootIds=[3] with parentId=3, depth=1: #3 + direct children (#4, #5).
	assertIDs("scoped [3] parent=3 depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{3}},
		"params":     map[string]any{"parentId": 3, "depth": 1},
	})), []int64{3, 4, 5})

	// Out-of-scope parentId with depth=1 -> NOT_FOUND.
	oos := execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{3}},
		"params":     map[string]any{"parentId": 1, "depth": 1},
	})
	if oos["ok"] != false || oos["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND for out-of-scope parentId, got %+v", oos)
	}

	// Invalid depth values -> INVALID_PARAMS.
	for _, badDepth := range []any{0, -1, 1.5, "1"} {
		bad := execMachine(map[string]any{
			"apiVersion": 1,
			"op":         "list",
			"scope":      map[string]any{"fullAccess": true},
			"params":     map[string]any{"depth": badDepth},
		})
		if bad["ok"] != false || bad["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
			t.Fatalf("depth=%v: expected INVALID_PARAMS, got %+v", badDepth, bad)
		}
	}
}
