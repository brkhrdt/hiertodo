package cli_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"todo/internal/cli"
)

var todoIDPattern = regexp.MustCompile(`#(\d+)`)

func extractRenderedIDs(output string) []int64 {
	var ids []int64
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" || line == "No todos found." {
			continue
		}
		m := todoIDPattern.FindStringSubmatch(line)
		if len(m) == 2 {
			if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func assertInt64Slice(t *testing.T, label string, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got IDs %v, want %v", label, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: got IDs %v, want %v", label, got, want)
		}
	}
}

func setupDepthTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "depth.db")

	// Tree 1 (4 levels, mixed list/set):
	// #1 Project Alpha [list]
	//   1. #3 Phase One [list] (pos 1)
	//        1. #4 Task 1A [set] (pos 1)
	//             - #6 Subtask 1A-i (done, desc="deep-needle")
	//        2. #5 Task 1B [set] (pos 2, overdue, desc="mid-needle")
	//   2. #2 Phase Two [set] (pos 2, done, desc="phase-needle")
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
	assertInt64Slice(t, "list unbounded", extractRenderedIDs(unbounded), []int64{1, 3, 4, 6, 5, 2, 7, 8, 9})

	// Omitting --depth with --parent 3 preserves old parent-rooted rendering (#3 included).
	p3Unbounded := mustRunCLI(t, dbPath, "list", "--parent", "3")
	assertInt64Slice(t, "list --parent 3 (no depth)", extractRenderedIDs(p3Unbounded), []int64{3, 4, 6, 5})

	// Without --parent, --depth 1 shows only top-level items.
	d1 := mustRunCLI(t, dbPath, "list", "--depth", "1")
	assertInt64Slice(t, "list --depth 1", extractRenderedIDs(d1), []int64{1, 8})

	// Alias and --depth=N form work identically.
	d1Alias := mustRunCLI(t, dbPath, "ls", "--depth=1")
	if d1Alias != d1 {
		t.Errorf("ls --depth=1 differed from list --depth 1:\ngot:\n%s\nwant:\n%s", d1Alias, d1)
	}

	// Without --parent, --depth 2 shows top-level items and their direct children (preserving list order).
	d2 := mustRunCLI(t, dbPath, "list", "--depth", "2")
	assertInt64Slice(t, "list --depth 2", extractRenderedIDs(d2), []int64{1, 3, 2, 8, 9})

	// Without --parent, --depth 3 includes grandchildren but omits great-grandchildren (#6).
	d3 := mustRunCLI(t, dbPath, "list", "--depth", "3")
	assertInt64Slice(t, "list --depth 3", extractRenderedIDs(d3), []int64{1, 3, 4, 5, 2, 7, 8, 9})

	// Depth larger than tree depth equals unbounded output.
	d10 := mustRunCLI(t, dbPath, "list", "--depth", "10")
	if d10 != unbounded {
		t.Errorf("list --depth 10 should match unbounded output:\ngot:\n%s\nwant:\n%s", d10, unbounded)
	}

	// With --parent 3 --depth 1: #3 is a depth-0 anchor only; ONLY direct children (#4, #5) are emitted, re-rooted without #3 or grandchild #6.
	p3d1 := mustRunCLI(t, dbPath, "list", "--parent", "3", "--depth", "1")
	assertInt64Slice(t, "list --parent 3 --depth 1", extractRenderedIDs(p3d1), []int64{4, 5})
	if strings.Contains(p3d1, "#3 Phase One") || strings.Contains(p3d1, "#6 Subtask 1A-i") {
		t.Errorf("list --parent 3 --depth 1 must not emit #3 or #6:\n%s", p3d1)
	}

	// With --parent 3 --depth 2: direct children (#4, #5) re-rooted + grandchild (#6), omitting #3.
	p3d2 := mustRunCLI(t, dbPath, "list", "--parent", "3", "--depth", "2")
	assertInt64Slice(t, "list --parent 3 --depth 2", extractRenderedIDs(p3d2), []int64{4, 6, 5})
	if strings.Contains(p3d2, "#3 Phase One") {
		t.Errorf("list --parent 3 --depth 2 must not emit #3:\n%s", p3d2)
	}

	// With --parent 1 --depth 1: ONLY direct children (#3 pos 1, #2 pos 2 in list order), omitting #1 and grandchildren.
	p1d1 := mustRunCLI(t, dbPath, "list", "--parent", "1", "--depth", "1")
	assertInt64Slice(t, "list --parent 1 --depth 1", extractRenderedIDs(p1d1), []int64{3, 2})

	// With --parent 1 --depth 2: direct children + grandchildren (#3 -> #4, #5; #2 -> #7), omitting #1 and great-grandchild #6.
	p1d2 := mustRunCLI(t, dbPath, "list", "--parent", "1", "--depth", "2")
	assertInt64Slice(t, "list --parent 1 --depth 2", extractRenderedIDs(p1d2), []int64{3, 4, 5, 2, 7})

	// With --parent on a leaf (#6) and --depth 1: no descendants -> "No todos found.", must NOT fall back to printing #6.
	p6d1 := mustRunCLI(t, dbPath, "list", "--parent", "6", "--depth", "1")
	if strings.TrimSpace(p6d1) != "No todos found." {
		t.Errorf("list --parent 6 --depth 1 should print No todos found., got:\n%s", p6d1)
	}
}

func TestCLIListDepthWithFiltersAndSearch(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	// --status done --depth 1: only #8 is done at depth 1; #1 (open) must NOT be leaked by done descendants #2/#6.
	doneD1 := mustRunCLI(t, dbPath, "list", "--status", "done", "--depth", "1")
	assertInt64Slice(t, "list --status done --depth 1", extractRenderedIDs(doneD1), []int64{8})

	// --status done --depth 2: #2 is done at depth 2, so #1 is kept as ancestor context; #3/#6 omitted.
	doneD2 := mustRunCLI(t, dbPath, "list", "--status", "done", "--depth", "2")
	assertInt64Slice(t, "list --status done --depth 2", extractRenderedIDs(doneD2), []int64{1, 2, 8})

	// --parent 2 --depth 1 --status done: #2 itself is done, but its only child #7 is open -> must NOT fall back to #2.
	p2DoneD1 := mustRunCLI(t, dbPath, "list", "--parent", "2", "--depth", "1", "--status", "done")
	if strings.TrimSpace(p2DoneD1) != "No todos found." {
		t.Errorf("list --parent 2 --depth 1 --status done should not fall back to parent #2, got:\n%s", p2DoneD1)
	}

	// --parent 3 --depth 1 --search deep-needle: #6 is at depth 2 -> omitted at depth 1 -> No todos found.
	p3SearchD1 := mustRunCLI(t, dbPath, "list", "--parent", "3", "--depth", "1", "--search", "deep-needle")
	if strings.TrimSpace(p3SearchD1) != "No todos found." {
		t.Errorf("list --parent 3 --depth 1 --search deep-needle should be empty, got:\n%s", p3SearchD1)
	}

	// --parent 3 --depth 2 --search deep-needle: #6 matches at depth 2, so #4 is kept as ancestor context among permitted descendants, without #3.
	p3SearchD2 := mustRunCLI(t, dbPath, "list", "--parent", "3", "--depth", "2", "--search", "deep-needle")
	assertInt64Slice(t, "list --parent 3 --depth 2 --search deep-needle", extractRenderedIDs(p3SearchD2), []int64{4, 6})

	// --search without --parent: ancestor context within depth vs excluded deeper matches.
	searchMidD2 := mustRunCLI(t, dbPath, "list", "--search", "mid-needle", "--depth", "2")
	if strings.TrimSpace(searchMidD2) != "No todos found." {
		t.Errorf("mid-needle is at depth 3; --depth 2 should return No todos found., got:\n%s", searchMidD2)
	}
	searchMidD3 := mustRunCLI(t, dbPath, "list", "--search", "mid-needle", "--depth", "3")
	assertInt64Slice(t, "list --search mid-needle --depth 3", extractRenderedIDs(searchMidD3), []int64{1, 3, 5})

	// --overdue with --depth: #5 and #7 are overdue at depth 3.
	overdueD2 := mustRunCLI(t, dbPath, "list", "--overdue", "--depth", "2")
	if strings.TrimSpace(overdueD2) != "No todos found." {
		t.Errorf("overdue items are at depth 3; --depth 2 should return No todos found., got:\n%s", overdueD2)
	}
	overdueD3 := mustRunCLI(t, dbPath, "list", "--overdue", "--depth", "3")
	assertInt64Slice(t, "list --overdue --depth 3", extractRenderedIDs(overdueD3), []int64{1, 3, 5, 2, 7})

	// Soft-deleted subtree with --only-deleted --depth 1 counts from visible deleted root (#3).
	mustRunCLI(t, dbPath, "remove", "3")
	onlyDelD1 := mustRunCLI(t, dbPath, "list", "--only-deleted", "--depth", "1")
	assertInt64Slice(t, "list --only-deleted --depth 1", extractRenderedIDs(onlyDelD1), []int64{3})
	// With --only-deleted --parent 3 --depth 1: direct deleted children (#4, #5) without #3 or #6.
	onlyDelP3D1 := mustRunCLI(t, dbPath, "list", "--only-deleted", "--parent", "3", "--depth", "1")
	assertInt64Slice(t, "list --only-deleted --parent 3 --depth 1", extractRenderedIDs(onlyDelP3D1), []int64{4, 5})
}

func TestCLIListDepthUnderSubtreeScope(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	// Under --subtree 3 (where #3 -> #4 -> #6, #3 -> #5):
	// Without --parent, --depth 1 shows only top-level item in scope (#3).
	subD1 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--depth", "1")
	assertInt64Slice(t, "--subtree 3 list --depth 1", extractRenderedIDs(subD1), []int64{3})

	// Without --parent, --depth 2 shows #3 and its direct children (#4, #5), omitting #6.
	subD2 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--depth", "2")
	assertInt64Slice(t, "--subtree 3 list --depth 2", extractRenderedIDs(subD2), []int64{3, 4, 5})

	// With --parent 3 --depth 1 under --subtree 3: ONLY direct children (#4, #5), omitting #3 and #6.
	subP3D1 := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--parent", "3", "--depth", "1")
	assertInt64Slice(t, "--subtree 3 list --parent 3 --depth 1", extractRenderedIDs(subP3D1), []int64{4, 5})

	// With --parent 3 WITHOUT --depth under --subtree 3: preserves old parent-rooted rendering (#3 + descendants).
	subP3NoDepth := mustRunCLI(t, dbPath, "--subtree", "3", "list", "--parent", "3")
	assertInt64Slice(t, "--subtree 3 list --parent 3", extractRenderedIDs(subP3NoDepth), []int64{3, 4, 6, 5})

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

	// Unscoped depth 1: top-level roots only (#1, #8).
	assertInt64Slice(t, "full depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"depth": 1},
	})), []int64{1, 8})

	// Explicit parentId=3 WITHOUT depth: preserves old parent-rooted behavior (#3 included, SQL ORDER BY position ASC, id ASC).
	assertInt64Slice(t, "parent=3 no depth", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"parentId": 3},
	})), []int64{6, 3, 4, 5})

	// Explicit parentId=3, depth=1: ONLY direct children (#4, #5), omitting #3 and #6.
	assertInt64Slice(t, "parent=3 depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"parentId": 3, "depth": 1},
	})), []int64{4, 5})

	// Explicit parentId=3, depth=2: direct children (#4, #5) + grandchild (#6), omitting #3.
	assertInt64Slice(t, "parent=3 depth=2", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"parentId": 3, "depth": 2},
	})), []int64{6, 4, 5})

	// Explicit parentId=6 (leaf), depth=1: empty slice, must NOT fall back to #6.
	assertInt64Slice(t, "parent=6 leaf depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"parentId": 6, "depth": 1},
	})), []int64{})

	// Scoped rootIds=[3] without parentId, depth=1: only scope root #3.
	assertInt64Slice(t, "scoped [3] depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{3}},
		"params":     map[string]any{"depth": 1},
	})), []int64{3})

	// Scoped rootIds=[3] with parentId=3, depth=1: ONLY direct children (#4, #5), omitting #3 and #6.
	assertInt64Slice(t, "scoped [3] parent=3 depth=1", idsOf(execMachine(map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{3}},
		"params":     map[string]any{"parentId": 3, "depth": 1},
	})), []int64{4, 5})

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
