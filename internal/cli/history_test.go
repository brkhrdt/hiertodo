package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"todo/internal/model"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestCLIHistoryOneLineSummariesAndVerboseTruncation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history.db")

	code, _, stderr := runCLI(t, "--db", db, "add", "Release v1.0", "-d", "Desc line 1\nDesc line 2\nDesc line 3")
	if code != 0 {
		t.Fatalf("add failed (%d): %s", code, stderr)
	}
	code, _, stderr = runCLI(t, "--db", db, "note", "1", "Note line 1\nNote line 2\nNote line 3\nNote line 4\nNote line 5\nNote line 6\nNote line 7")
	if code != 0 {
		t.Fatalf("note failed (%d): %s", code, stderr)
	}
	code, _, stderr = runCLI(t, "--db", db, "done", "1")
	if code != 0 {
		t.Fatalf("done failed (%d): %s", code, stderr)
	}

	// Non-verbose: strictly 1 line per event (3 events -> 3 lines).
	code, stdout, stderr := runCLI(t, "--db", db, "history")
	if code != 0 {
		t.Fatalf("history failed (%d): %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 summary lines, got %d:\n%s", len(lines), stdout)
	}
	if !strings.Contains(lines[0], "status") || !strings.Contains(lines[0], "open → done") {
		t.Errorf("expected newest line to be status open → done, got %q", lines[0])
	}
	if !strings.Contains(lines[1], "note") || !strings.Contains(lines[1], "Note line 1 Note line 2") {
		t.Errorf("expected second line to be single-line note summary, got %q", lines[1])
	}
	if !strings.Contains(lines[2], "add") || !strings.Contains(lines[2], "#1 Release v1.0") {
		t.Errorf("expected third line to be add summary, got %q", lines[2])
	}

	// Verbose with default --detail-lines (5): 7-line note shows 5 lines + truncation indicator (2 more lines).
	code, stdout, stderr = runCLI(t, "--db", db, "history", "--type", "note", "--verbose")
	if code != 0 {
		t.Fatalf("history --verbose failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "    Note line 5\n") {
		t.Errorf("expected Note line 5 in verbose output:\n%s", stdout)
	}
	if strings.Contains(stdout, "    Note line 6\n") {
		t.Errorf("did not expect Note line 6 in default 5-line cap:\n%s", stdout)
	}
	if !strings.Contains(stdout, "    ... (2 more lines truncated)\n") {
		t.Errorf("expected truncation indicator for 2 lines:\n%s", stdout)
	}

	// Verbose with custom --detail-lines 6 -> singular "(1 more line truncated)".
	code, stdout, stderr = runCLI(t, "--db", db, "history", "-t", "note", "-v", "--detail-lines", "6")
	if code != 0 {
		t.Fatalf("history --detail-lines 6 failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "    ... (1 more line truncated)\n") {
		t.Errorf("expected singular truncation indicator:\n%s", stdout)
	}

	// Verbose with --detail-lines 7 -> exact fit, no truncation indicator.
	code, stdout, stderr = runCLI(t, "--db", db, "history", "-t", "note", "-v", "--detail-lines", "7")
	if code != 0 {
		t.Fatalf("history --detail-lines 7 failed (%d): %s", code, stderr)
	}
	if strings.Contains(stdout, "truncated") {
		t.Errorf("did not expect truncation indicator on exact fit:\n%s", stdout)
	}
}

func TestCLIHistoryFiltersJSONJSONLAndColor(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history_json.db")

	t.Setenv("TODO_ACTOR", "alice")
	runCLI(t, "--db", db, "add", "Parent Project")
	runCLI(t, "--db", db, "add", "-p", "1", "Child Task")
	runCLI(t, "--db", db, "done", "2")
	t.Setenv("TODO_ACTOR", "bob")
	runCLI(t, "--db", db, "note", "2", "Bob checked this")
	runCLI(t, "--db", db, "add", "Unrelated Root")

	// --parent 1 --type status,note --limit 2 (filtering before limiting)
	code, stdout, stderr := runCLI(t, "--db", db, "history", "--parent", "1", "--type", "status,note", "--limit", "2", "--json")
	if code != 0 {
		t.Fatalf("history --json failed (%d): %s", code, stderr)
	}
	var events []model.HistoryEvent
	if err := json.Unmarshal([]byte(stdout), &events); err != nil {
		t.Fatalf("unmarshal json: %v\noutput: %s", err, stdout)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].EventType != model.HistoryEventNote || events[0].Actor != "bob" {
		t.Errorf("unexpected first event: %+v", events[0])
	}
	if events[1].EventType != model.HistoryEventStatus || events[1].Actor != "alice" {
		t.Errorf("unexpected second event: %+v", events[1])
	}

	// --jsonl with --color always must never emit ANSI escapes.
	code, stdout, stderr = runCLI(t, "--db", db, "--color", "always", "history", "--parent", "1", "--actor", "bob", "--jsonl")
	if code != 0 {
		t.Fatalf("history --jsonl failed (%d): %s", code, stderr)
	}
	if strings.Contains(stdout, "\x1b[") {
		t.Fatalf("jsonl output must not contain ANSI escapes: %q", stdout)
	}
	jsonlLines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(jsonlLines) != 1 {
		t.Fatalf("expected 1 jsonl line for actor bob, got %d:\n%s", len(jsonlLines), stdout)
	}
	var single model.HistoryEvent
	if err := json.Unmarshal([]byte(jsonlLines[0]), &single); err != nil {
		t.Fatalf("unmarshal jsonl line: %v", err)
	}
	if single.Actor != "bob" || single.TodoID != 2 {
		t.Fatalf("unexpected jsonl event: %+v", single)
	}

	// Empty --json must return [].
	code, stdout, stderr = runCLI(t, "--db", db, "history", "--actor", "nobody", "--json")
	if code != 0 {
		t.Fatalf("empty history --json failed (%d): %s", code, stderr)
	}
	if strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("expected [] for empty json history, got %q", stdout)
	}

	// Plain text with --color always highlights #id.
	code, stdout, stderr = runCLI(t, "--db", db, "--color", "always", "history", "--todo", "2", "--limit", "1")
	if code != 0 {
		t.Fatalf("history --color always failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, ansiTodoID+"#2"+ansiReset) {
		t.Errorf("expected colored #2 in output, got %q", stdout)
	}
	if !strings.Contains(stdout, "(by bob)") {
		t.Errorf("expected actor attribution '(by bob)' in output, got %q", stdout)
	}
}

func TestCLIHistorySubtreeScopingAndExitCodes(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history_scope.db")

	runCLI(t, "--db", db, "add", "Outside Tree")     // #1
	runCLI(t, "--db", db, "add", "Inside Tree")      // #2
	runCLI(t, "--db", db, "add", "-p", "1", "Mover") // #3
	runCLI(t, "--db", db, "update", "3", "-p", "2")  // move #3 from #1 to #2

	// --subtree 2 history --json must mask old_parent_id (#1).
	code, stdout, stderr := runCLI(t, "--db", db, "--subtree", "2", "history", "--type", "move", "--json")
	if code != 0 {
		t.Fatalf("scoped history failed (%d): %s", code, stderr)
	}
	if strings.Contains(stdout, "Outside Tree") || strings.Contains(stdout, `"old_parent_id":1`) {
		t.Fatalf("scoped history leaked outside tree: %s", stdout)
	}
	if !strings.Contains(stdout, "(outside scope)") {
		t.Fatalf("expected masked move summary in scoped history: %s", stdout)
	}

	// Out-of-scope --parent and --todo return ExitCodeOutOfScope (3).
	code, _, stderr = runCLI(t, "--db", db, "--subtree", "2", "history", "--parent", "1")
	if code != ExitCodeOutOfScope {
		t.Fatalf("expected ExitCodeOutOfScope (3) for --parent 1, got %d (stderr=%s)", code, stderr)
	}
	code, _, stderr = runCLI(t, "--db", db, "--subtree", "2", "history", "--todo", "1")
	if code != ExitCodeOutOfScope {
		t.Fatalf("expected ExitCodeOutOfScope (3) for --todo 1, got %d (stderr=%s)", code, stderr)
	}

	// Missing subtree root returns ExitCodeError (1).
	code, _, stderr = runCLI(t, "--db", db, "--subtree", "999", "history")
	if code != ExitCodeError {
		t.Fatalf("expected ExitCodeError (1) for missing subtree root, got %d (stderr=%s)", code, stderr)
	}
}

func TestCLIHistorySinceAndFlagValidation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "history_flags.db")
	runCLI(t, "--db", db, "add", "Sample")

	// Relative duration --since 1h should include the just-created event.
	code, stdout, stderr := runCLI(t, "--db", db, "history", "--since", "1h")
	if code != 0 {
		t.Fatalf("history --since 1h failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "Sample") {
		t.Fatalf("expected Sample in --since 1h output:\n%s", stdout)
	}

	// Future absolute --since should return no events.
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	code, stdout, stderr = runCLI(t, "--db", db, "history", "--since", future)
	if code != 0 {
		t.Fatalf("history --since future failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "No history events found.") {
		t.Fatalf("expected empty history for future --since, got:\n%s", stdout)
	}

	// Aliases hist and log work.
	for _, alias := range []string{"hist", "log"} {
		code, stdout, stderr = runCLI(t, "--db", db, alias)
		if code != 0 || !strings.Contains(stdout, "Sample") {
			t.Fatalf("alias %q failed (%d): stdout=%q stderr=%q", alias, code, stdout, stderr)
		}
	}

	// Validation errors.
	badCases := [][]string{
		{"--db", db, "history", "--limit", "0"},
		{"--db", db, "history", "--limit", "-1"},
		{"--db", db, "history", "--detail-lines", "0"},
		{"--db", db, "history", "--type", "invalid"},
		{"--db", db, "history", "--since", "not-a-time"},
		{"--db", db, "history", "--json", "--jsonl"},
		{"--db", db, "history", "extra-arg"},
	}
	for _, tc := range badCases {
		code, _, _ := runCLI(t, tc...)
		if code == 0 {
			t.Errorf("expected non-zero exit for %v, got 0", tc)
		}
	}
}

func TestParseRelativeDuration(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"30m", 30 * time.Minute, true},
		{"2h", 2 * time.Hour, true},
		{"7d", 7 * 24 * time.Hour, true},
		{"2w", 14 * 24 * time.Hour, true},
		{"1d12h", 36 * time.Hour, true},
		{"0d", 0, false},
		{"-2h", -2 * time.Hour, true}, // rejected by parseSinceValue (<= 0)
		{"999999999999999w", 0, false},
		{"bogus", 0, false},
	}
	for _, tc := range tests {
		got, ok := parseRelativeDuration(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseRelativeDuration(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
