package cli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"todo/internal/cli"
)

func TestCLIMetaCRUDAndJSON(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "meta_cli.db")
	mustRunCLI(t, dbPath, "add", "Task One", "-d", "Original desc")
	mustRunCLI(t, dbPath, "add", "Task Two")

	beforeShow := mustRunCLI(t, dbPath, "show", "1")

	// Empty metadata list (plain and JSON).
	emptyPlain := mustRunCLI(t, dbPath, "meta", "list", "1")
	if strings.TrimSpace(emptyPlain) != "No metadata for todo #1." {
		t.Fatalf("empty plain list = %q", emptyPlain)
	}
	emptyJSON := mustRunCLI(t, dbPath, "meta", "list", "--json", "1")
	if strings.TrimSpace(emptyJSON) != `{"todo_id":1,"metadata":{}}` {
		t.Fatalf("empty json list = %q", emptyJSON)
	}

	// Set values including Unicode, empty string, whitespace/newlines, JSON-encoded string, and leading '-'.
	setJSON := mustRunCLI(t, dbPath, "meta", "set", "--json", "1", "assigned_agent", "agent-1")
	var setResp struct {
		TodoID int64  `json:"todo_id"`
		Key    string `json:"key"`
		Value  string `json:"value"`
	}
	if err := json.Unmarshal([]byte(setJSON), &setResp); err != nil {
		t.Fatalf("unmarshal set json %q: %v", setJSON, err)
	}
	if setResp.TodoID != 1 || setResp.Key != "assigned_agent" || setResp.Value != "agent-1" {
		t.Fatalf("unexpected set json: %+v", setResp)
	}

	mustRunCLI(t, dbPath, "meta", "set", "1", "Assigned_Agent", "agent-case")
	mustRunCLI(t, dbPath, "meta", "set", "1", "empty", "")
	mustRunCLI(t, dbPath, "meta", "set", "1", "unicode_🚀", "日本語 — café\n  indented  ")
	mustRunCLI(t, dbPath, "meta", "set", "1", "payload", `{"role":"dev","tags":["a","b"]}`)
	mustRunCLI(t, dbPath, "meta", "set", "1", "--", "dash_val", "-123")
	mustRunCLI(t, dbPath, "meta", "set", "2", "assigned_agent", "agent-2")

	// Replace existing key.
	mustRunCLI(t, dbPath, "meta", "set", "1", "assigned_agent", "agent-1-updated")

	// Plain get.
	gotPlain := mustRunCLI(t, dbPath, "meta", "get", "1", "assigned_agent")
	if gotPlain != "agent-1-updated\n" {
		t.Fatalf("plain get = %q, want %q", gotPlain, "agent-1-updated\n")
	}

	// JSON get preserves Unicode, newlines, whitespace, and HTML chars losslessly.
	gotUniJSON := mustRunCLI(t, dbPath, "meta", "get", "1", "unicode_🚀", "--json")
	var getResp struct {
		TodoID int64  `json:"todo_id"`
		Key    string `json:"key"`
		Value  string `json:"value"`
	}
	if err := json.Unmarshal([]byte(gotUniJSON), &getResp); err != nil {
		t.Fatalf("unmarshal get json %q: %v", gotUniJSON, err)
	}
	if getResp.Value != "日本語 — café\n  indented  " {
		t.Fatalf("unicode get value = %q", getResp.Value)
	}

	// JSON list returns deterministic sorted map and isolates todo #1 from todo #2.
	listJSON := mustRunCLI(t, dbPath, "meta", "list", "1", "--json")
	var listResp struct {
		TodoID   int64             `json:"todo_id"`
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(listJSON), &listResp); err != nil {
		t.Fatalf("unmarshal list json %q: %v", listJSON, err)
	}
	if listResp.TodoID != 1 || len(listResp.Metadata) != 6 {
		t.Fatalf("unexpected list json: %+v", listResp)
	}
	if listResp.Metadata["assigned_agent"] != "agent-1-updated" ||
		listResp.Metadata["Assigned_Agent"] != "agent-case" ||
		listResp.Metadata["empty"] != "" ||
		listResp.Metadata["dash_val"] != "-123" ||
		listResp.Metadata["payload"] != `{"role":"dev","tags":["a","b"]}` {
		t.Fatalf("unexpected metadata values: %+v", listResp.Metadata)
	}

	// Plain list is deterministically sorted (Assigned_Agent before assigned_agent).
	listPlain := mustRunCLI(t, dbPath, "meta", "ls", "2")
	if listPlain != "assigned_agent=agent-2\n" {
		t.Fatalf("plain list #2 = %q", listPlain)
	}
	listPlain1 := mustRunCLI(t, dbPath, "meta", "list", "1")
	idxUpper := strings.Index(listPlain1, "Assigned_Agent=agent-case\n")
	idxLower := strings.Index(listPlain1, "assigned_agent=agent-1-updated\n")
	if idxUpper < 0 || idxLower < 0 || idxUpper >= idxLower {
		t.Fatalf("expected deterministic binary ordering in plain list:\n%s", listPlain1)
	}

	// Remove key in JSON mode; verify other keys and todo #2 are unaffected.
	rmJSON := mustRunCLI(t, dbPath, "meta", "remove", "--json", "1", "assigned_agent")
	if strings.TrimSpace(rmJSON) != `{"todo_id":1,"key":"assigned_agent","removed":true}` {
		t.Fatalf("remove json = %q", rmJSON)
	}
	if code, _, errOut := runCLI(t, dbPath, "meta", "get", "1", "assigned_agent"); code != cli.ExitCodeError || !strings.Contains(errOut, "metadata key not found") {
		t.Fatalf("get after remove = (%d, %q), want exit 1 metadata key not found", code, errOut)
	}
	if got2 := mustRunCLI(t, dbPath, "meta", "get", "2", "assigned_agent"); got2 != "agent-2\n" {
		t.Fatalf("todo #2 metadata affected by #1 remove: %q", got2)
	}

	// Todo fields (including Updated timestamp and show output) must be completely unchanged.
	afterShow := mustRunCLI(t, dbPath, "show", "1")
	if afterShow != beforeShow {
		t.Fatalf("todo show changed after metadata operations:\nbefore:\n%s\nafter:\n%s", beforeShow, afterShow)
	}
}

func TestCLIMetaErrorsAndNoGlobalLookup(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "meta_err.db")
	mustRunCLI(t, dbPath, "add", "Task One")
	mustRunCLI(t, dbPath, "meta", "set", "1", "k", "v")

	// Help commands succeed with exit 0.
	for _, args := range [][]string{
		{"help", "meta"},
		{"meta", "--help"},
		{"meta", "help"},
		{"meta", "help", "set"},
		{"meta", "help", "get"},
		{"meta", "help", "list"},
		{"meta", "help", "remove"},
	} {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeOK || out == "" {
			t.Errorf("help %v: code=%d stdout=%q stderr=%q", args, code, out, errOut)
		}
	}

	// Missing <id> or invalid invocations fail cleanly and never perform global lookup.
	errCases := [][]string{
		{"meta"},
		{"meta", "bogus"},
		{"meta", "list"},
		{"meta", "list", "1", "2"},
		{"meta", "get"},
		{"meta", "get", "1"},
		{"meta", "set", "1", "k"},
		{"meta", "set", "1", "", "v"},
		{"meta", "get", "1", ""},
		{"meta", "remove", "1"},
		{"meta", "remove", "1", ""},
		{"meta", "remove", "1", "missing"},
		{"meta", "get", "999", "k"},
		{"meta", "list", "999"},
		{"meta", "set", "999", "k", "v"},
		{"meta", "list", "not-an-id"},
	}
	for _, args := range errCases {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeError {
			t.Errorf("cli %v: code=%d, want %d (stdout=%q stderr=%q)", args, code, cli.ExitCodeError, out, errOut)
		}
		if out != "" {
			t.Errorf("cli %v: expected empty stdout on error, got %q", args, out)
		}
		if !strings.HasPrefix(errOut, "error:") {
			t.Errorf("cli %v: expected error prefix on stderr, got %q", args, errOut)
		}
	}
}

func TestCLIMetaDeleteLifecycle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "meta_del.db")
	mustRunCLI(t, dbPath, "add", "Parent")
	mustRunCLI(t, dbPath, "add", "-p", "1", "Child")
	mustRunCLI(t, dbPath, "meta", "set", "1", "k", "parent-v")
	mustRunCLI(t, dbPath, "meta", "set", "2", "k", "child-v")

	// Soft-delete preserves metadata for reads, blocks writes.
	mustRunCLI(t, dbPath, "remove", "1")
	if got := mustRunCLI(t, dbPath, "meta", "get", "1", "k"); got != "parent-v\n" {
		t.Fatalf("get soft-deleted parent meta = %q", got)
	}
	if code, _, errOut := runCLI(t, dbPath, "meta", "set", "1", "k", "new"); code != cli.ExitCodeError || !strings.Contains(errOut, "soft-deleted") {
		t.Fatalf("set on soft-deleted = (%d, %q), want exit 1 soft-deleted", code, errOut)
	}

	// Restore preserves metadata and re-enables writes.
	mustRunCLI(t, dbPath, "restore", "1")
	if got := mustRunCLI(t, dbPath, "meta", "get", "2", "k"); got != "child-v\n" {
		t.Fatalf("get restored child meta = %q", got)
	}
	mustRunCLI(t, dbPath, "meta", "set", "1", "k", "after-restore")

	// Permanent purge removes metadata.
	mustRunCLI(t, dbPath, "remove", "--permanent", "1")
	if code, _, _ := runCLI(t, dbPath, "meta", "list", "1"); code != cli.ExitCodeError {
		t.Fatalf("meta list on purged #1 = %d, want exit 1", code)
	}
	if code, _, _ := runCLI(t, dbPath, "meta", "list", "2"); code != cli.ExitCodeError {
		t.Fatalf("meta list on cascaded purged #2 = %d, want exit 1", code)
	}
}

func TestCLIMetaSubtreeEnforcement(t *testing.T) {
	dbPath := setupSubtreeDB(t)

	// Seed metadata on outside todos via unscoped CLI.
	mustRunCLI(t, dbPath, "meta", "set", "1", "secret", "ancestor-secret")
	mustRunCLI(t, dbPath, "meta", "set", "2", "secret", "sibling-secret")
	mustRunCLI(t, dbPath, "meta", "set", "8", "secret", "disjoint-secret")

	// Allowed: metadata operations on subtree root (#3) and descendants (#5, #7).
	mustRunCLI(t, dbPath, "--subtree", "3", "meta", "set", "3", "assigned_agent", "agent-root")
	mustRunCLI(t, dbPath, "--subtree", "3", "meta", "set", "5", "assigned_agent", "agent-child")
	mustRunCLI(t, dbPath, "--subtree", "3", "meta", "set", "7", "assigned_agent", "agent-grand")

	if got := mustRunCLI(t, dbPath, "--subtree", "3", "meta", "get", "3", "assigned_agent"); got != "agent-root\n" {
		t.Fatalf("scoped get root = %q", got)
	}
	if got := mustRunCLI(t, dbPath, "--subtree", "3", "meta", "list", "--json", "5"); strings.TrimSpace(got) != `{"todo_id":5,"metadata":{"assigned_agent":"agent-child"}}` {
		t.Fatalf("scoped list json #5 = %q", got)
	}
	mustRunCLI(t, dbPath, "--subtree", "3", "meta", "remove", "7", "assigned_agent")

	// Denied: out-of-scope and nonexistent targets fail with ExitCodeOutOfScope (3), no leakage, no side effects.
	denied := [][]string{
		{"--subtree", "3", "meta", "get", "1", "secret"},
		{"--subtree", "3", "meta", "get", "2", "secret"},
		{"--subtree", "3", "meta", "get", "8", "secret"},
		{"--subtree", "3", "meta", "get", "999", "secret"},
		{"--subtree", "3", "meta", "list", "1"},
		{"--subtree", "3", "meta", "list", "--json", "8"},
		{"--subtree", "3", "meta", "list", "999"},
		{"--subtree", "3", "meta", "set", "1", "secret", "hacked"},
		{"--subtree", "3", "meta", "set", "8", "newkey", "hacked"},
		{"--subtree", "3", "meta", "set", "999", "newkey", "hacked"},
		{"--subtree", "3", "meta", "remove", "1", "secret"},
		{"--subtree", "3", "meta", "remove", "8", "secret"},
		{"--subtree", "3", "meta", "remove", "999", "secret"},
	}
	for _, args := range denied {
		code, out, errOut := runCLI(t, dbPath, args...)
		if code != cli.ExitCodeOutOfScope {
			t.Errorf("cli %v: exit=%d, want %d (stdout=%q stderr=%q)", args, code, cli.ExitCodeOutOfScope, out, errOut)
		}
		if out != "" {
			t.Errorf("cli %v: expected empty stdout, got %q", args, out)
		}
		if !strings.HasPrefix(errOut, "error: out of scope:") {
			t.Errorf("cli %v: stderr=%q, want prefix %q", args, errOut, "error: out of scope:")
		}
		for _, leaked := range []string{"ancestor-secret", "sibling-secret", "disjoint-secret"} {
			if strings.Contains(errOut, leaked) || strings.Contains(out, leaked) {
				t.Errorf("cli %v: leaked %q", args, leaked)
			}
		}
	}

	// Verify outside metadata was completely untouched.
	if got := mustRunCLI(t, dbPath, "meta", "get", "1", "secret"); got != "ancestor-secret\n" {
		t.Fatalf("outside #1 metadata modified: %q", got)
	}
	if got := mustRunCLI(t, dbPath, "meta", "list", "--json", "8"); strings.TrimSpace(got) != `{"todo_id":8,"metadata":{"secret":"disjoint-secret"}}` {
		t.Fatalf("outside #8 metadata modified: %q", got)
	}

	// Nonexistent subtree root fails with ExitCodeError (1).
	code, _, errOut := runCLI(t, dbPath, "--subtree", "999", "meta", "list", "3")
	if code != cli.ExitCodeError || !strings.Contains(errOut, "subtree root not found") {
		t.Fatalf("nonexistent subtree root: code=%d stderr=%q", code, errOut)
	}
}
