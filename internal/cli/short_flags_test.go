package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"todo/internal/cli"
)

func TestCLIShortFlagParityListAndSearch(t *testing.T) {
	dbPath := setupDepthTestDB(t)

	parityCases := []struct {
		name  string
		long  []string
		short []string
	}{
		{
			name:  "list --parent vs -p (unbounded)",
			long:  []string{"list", "--parent", "3"},
			short: []string{"list", "-p", "3"},
		},
		{
			name:  "list --depth vs -d",
			long:  []string{"list", "--depth", "1"},
			short: []string{"list", "-d", "1"},
		},
		{
			name:  "list --parent --depth vs -p -d",
			long:  []string{"list", "--parent", "3", "--depth", "1"},
			short: []string{"list", "-p", "3", "-d", "1"},
		},
		{
			name:  "list --parent 1 --depth 1 preserves list ordering",
			long:  []string{"list", "--parent", "1", "--depth", "1"},
			short: []string{"list", "-p", "1", "-d", "1"},
		},
		{
			name:  "list --parent 3 --depth 2 --search vs -p -d -q",
			long:  []string{"list", "--parent", "3", "--depth", "2", "--search", "deep-needle"},
			short: []string{"list", "-p", "3", "-d", "2", "-q", "deep-needle"},
		},
		{
			name:  "list --status --depth vs -s -d",
			long:  []string{"list", "--status", "done", "--depth", "2"},
			short: []string{"list", "-s", "done", "-d", "2"},
		},
		{
			name:  "list --overdue --depth vs -o -d",
			long:  []string{"list", "--overdue", "--depth", "3"},
			short: []string{"list", "-o", "-d", "3"},
		},
		{
			name:  "search --parent --status vs -p -s",
			long:  []string{"search", "--parent", "3", "--status", "done", "deep-needle"},
			short: []string{"search", "-p", "3", "-s", "done", "deep-needle"},
		},
		{
			name:  "scoped --subtree 3 list --parent 3 --depth 1 vs -p -d",
			long:  []string{"--subtree", "3", "list", "--parent", "3", "--depth", "1"},
			short: []string{"--subtree", "3", "list", "-p", "3", "-d", "1"},
		},
	}

	for _, tc := range parityCases {
		longOut := mustRunCLI(t, dbPath, tc.long...)
		shortOut := mustRunCLI(t, dbPath, tc.short...)
		if shortOut != longOut {
			t.Errorf("%s: short output differed from long output\nshort (%v):\n%s\nlong (%v):\n%s",
				tc.name, tc.short, shortOut, tc.long, longOut)
		}
	}

	// Verify exact IDs for list -p 3 -d 1 (direct children #4, #5 only) and list -p 3 (#3 + descendants).
	assertInt64Slice(t, "list -p 3 -d 1", extractRenderedIDs(mustRunCLI(t, dbPath, "list", "-p", "3", "-d", "1")), []int64{4, 5})
	assertInt64Slice(t, "list -p 3", extractRenderedIDs(mustRunCLI(t, dbPath, "list", "-p", "3")), []int64{3, 4, 6, 5})
	assertInt64Slice(t, "list -p 1 -d 1", extractRenderedIDs(mustRunCLI(t, dbPath, "list", "-p", "1", "-d", "1")), []int64{3, 2})

	// Out-of-scope -p under --subtree must still fail closed with ExitCodeOutOfScope (3).
	for _, args := range [][]string{
		{"--subtree", "3", "list", "-p", "1"},
		{"--subtree", "3", "list", "-p", "1", "-d", "1"},
		{"--subtree", "3", "search", "-p", "1", "needle"},
	} {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeOutOfScope {
			t.Errorf("cli %v: exit code = %d, want %d (stderr=%q stdout=%q)", args, code, cli.ExitCodeOutOfScope, errOut, out)
		}
		if !strings.HasPrefix(errOut, "error: out of scope:") {
			t.Errorf("cli %v: stderr = %q, want out-of-scope prefix", args, errOut)
		}
	}
}

func TestCLIShortFlagAddUpdatePreserveDescAndErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "short-add-update.db")

	// Existing -t, -d (desc), -p, -m and new -P (priority), -s (status) work together on add.
	mustRunCLI(t, dbPath, "add", "-t", "Parent Task", "-d", "Parent description", "-m", "list", "-P", "high", "-s", "open")
	mustRunCLI(t, dbPath, "add", "-p", "1", "-t", "Child Task", "-d", "Initial desc", "-P", "low", "-s", "done")

	show1 := mustRunCLI(t, dbPath, "show", "1")
	for _, want := range []string{"Topic:       Parent Task", "Priority:    high", "Status:      open", "Child Mode:  list", "Parent description"} {
		if !strings.Contains(show1, want) {
			t.Errorf("show 1 missing %q:\n%s", want, show1)
		}
	}

	show2 := mustRunCLI(t, dbPath, "show", "2")
	for _, want := range []string{"Topic:       Child Task", "Priority:    low", "Status:      done", "Initial desc"} {
		if !strings.Contains(show2, want) {
			t.Errorf("show 2 missing %q:\n%s", want, show2)
		}
	}

	// Update with -d (desc), -P (priority), -s (status).
	mustRunCLI(t, dbPath, "update", "2", "-d", "Updated desc", "-P", "medium", "-s", "open")
	show2After := mustRunCLI(t, dbPath, "show", "2")
	for _, want := range []string{"Priority:    medium", "Status:      open", "Updated desc"} {
		if !strings.Contains(show2After, want) {
			t.Errorf("show 2 after update missing %q:\n%s", want, show2After)
		}
	}

	// Invalid short flag values fail cleanly.
	for _, args := range [][]string{
		{"list", "-p", "0"},
		{"list", "-p", "abc"},
		{"list", "-p"},
		{"list", "-d", "0"},
		{"list", "-d", "-1"},
		{"list", "-d", "abc"},
		{"list", "-d"},
		{"list", "-q", "   "},
		{"list", "-s", "bogus"},
		{"search", "-p", "0", "Task"},
		{"search", "-s", "bogus", "Task"},
		{"add", "Bad Prio", "-P", "bogus"},
		{"update", "1", "-s", "bogus"},
	} {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code == cli.ExitCodeOK {
			t.Errorf("cli %v unexpectedly succeeded (stdout=%q)", args, out)
		}
		if strings.TrimSpace(errOut) == "" {
			t.Errorf("cli %v produced empty stderr", args)
		}
	}

	// Command help documents short aliases.
	listHelp := mustRunCLI(t, dbPath, "help", "list")
	for _, want := range []string{"-p ", "-d ", "-s ", "-q ", "-o"} {
		if !strings.Contains(listHelp, want) {
			t.Errorf("help list missing %q:\n%s", want, listHelp)
		}
	}
	searchHelp := mustRunCLI(t, dbPath, "help", "search")
	for _, want := range []string{"-p ", "-s "} {
		if !strings.Contains(searchHelp, want) {
			t.Errorf("help search missing %q:\n%s", want, searchHelp)
		}
	}
	addHelp := mustRunCLI(t, dbPath, "help", "add")
	for _, want := range []string{"-P ", "-s ", "-d "} {
		if !strings.Contains(addHelp, want) {
			t.Errorf("help add missing %q:\n%s", want, addHelp)
		}
	}
	updateHelp := mustRunCLI(t, dbPath, "help", "update")
	for _, want := range []string{"-P ", "-s ", "-d "} {
		if !strings.Contains(updateHelp, want) {
			t.Errorf("help update missing %q:\n%s", want, updateHelp)
		}
	}
}
