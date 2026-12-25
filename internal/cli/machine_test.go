package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func runMachineReq(t *testing.T, dbPath string, req any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := RunWithIO([]string{"--db", dbPath, "machine", "exec"}, bytes.NewReader(raw), &stdout, &stderr, false)
	if stderr.Len() > 0 {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON response (code=%d): %v\nstdout=%s", code, err, stdout.String())
	}
	return code, resp
}

func TestVersionAndCapabilitiesHandshake(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"--version"}, &stdout, &stderr)
	if code != ExitCodeOK {
		t.Fatalf("--version exit %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "machine-api v1") {
		t.Fatalf("unexpected --version output: %q", stdout.String())
	}

	for _, args := range [][]string{{"version", "--json"}, {"machine", "capabilities"}} {
		stdout.Reset()
		stderr.Reset()
		code = Run(args, &stdout, &stderr)
		if code != ExitCodeOK {
			t.Fatalf("%v exit %d, stderr=%s", args, code, stderr.String())
		}
		var info VersionInfo
		if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
			t.Fatalf("%v invalid JSON: %v", args, err)
		}
		if info.Name != "hiertodo" || info.MachineAPIVersion != 1 {
			t.Fatalf("unexpected version info: %+v", info)
		}
		caps := strings.Join(info.Capabilities, ",")
		for _, want := range []string{"machine.v1", "multi-subtree", "transactional-guards", "inline-vocabulary", "atomic-sidecars"} {
			if !strings.Contains(caps, want) {
				t.Fatalf("missing capability %q in %v", want, info.Capabilities)
			}
		}
	}
}

func TestMachineMultiSubtreeAndRedaction(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "machine.db")

	// Create hierarchy with fullAccess:
	// #1 Root (list) -> #2 BranchA -> #3 LeafA, #4 BranchB -> #5 LeafB
	add := func(topic string, parentID *int64, mode string) int64 {
		params := map[string]any{"topic": topic}
		if parentID != nil {
			params["parentId"] = *parentID
		}
		if mode != "" {
			params["childMode"] = mode
		}
		_, resp := runMachineReq(t, dbPath, map[string]any{
			"apiVersion": 1,
			"op":         "add",
			"scope":      map[string]any{"fullAccess": true},
			"params":     params,
		})
		if resp["ok"] != true {
			t.Fatalf("add %q failed: %+v", topic, resp)
		}
		return int64(resp["data"].(map[string]any)["id"].(float64))
	}

	id1 := add("Root", nil, "list")
	id2 := add("BranchA", &id1, "")
	id3 := add("LeafA", &id2, "")
	id4 := add("BranchB", &id1, "")
	_ = add("LeafB", &id4, "")

	// Empty scope sees nothing and gets NOT_FOUND on show.
	_, emptyList := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{}},
	})
	if len(emptyList["data"].(map[string]any)["todos"].([]any)) != 0 {
		t.Fatalf("expected empty list for empty scope: %+v", emptyList)
	}
	_, emptyShow := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "show",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{}},
		"params":     map[string]any{"id": id1},
	})
	if emptyShow["ok"] != false || emptyShow["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND for empty scope show: %+v", emptyShow)
	}

	// Multi-root scope [id2, id3, id4] deduplicates overlapping root id3 and redacts id2/id4 parentId/position.
	_, multiList := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{id2, id3, id4}},
	})
	todos := multiList["data"].(map[string]any)["todos"].([]any)
	if len(todos) != 4 {
		t.Fatalf("expected 4 todos in multi-root scope, got %d: %+v", len(todos), todos)
	}

	_, show2 := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "show",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{id2, id3, id4}},
		"params":     map[string]any{"id": id2},
	})
	showData := show2["data"].(map[string]any)
	if showData["isScopeRoot"] != true || showData["parent"] != nil {
		t.Fatalf("expected redacted scope root for #2: %+v", showData)
	}
	todo2 := showData["todo"].(map[string]any)
	if todo2["parentId"] != nil || int(todo2["position"].(float64)) != 0 {
		t.Fatalf("expected parentId=nil position=0 on scope root: %+v", todo2)
	}

	// Out-of-scope #1 returns uniform NOT_FOUND.
	_, show1 := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "show",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{id2, id4}},
		"params":     map[string]any{"id": id1},
	})
	if show1["ok"] != false || show1["error"].(map[string]any)["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND for ancestor #1: %+v", show1)
	}
}

func TestMachineTransactionalGuardsAndInlineVocab(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "guards.db")

	wipConfig := map[string]any{
		"defaultChildMode": "set",
		"defaultStatus":    "open",
		"doneStatus":       "done",
		"defaultPriority":  "none",
		"maxNoteBytes":     32,
		"statuses": []map[string]any{
			{"name": "open", "symbol": "[ ]", "done": false},
			{"name": "wip", "symbol": "[*]", "done": false},
			{"name": "done", "symbol": "[x]", "done": true},
		},
	}

	// Create root #1 (list) and children #2, #3.
	_, r1 := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "add", "config": wipConfig,
		"scope":  map[string]any{"fullAccess": true},
		"params": map[string]any{"topic": "Root", "childMode": "list"},
	})
	id1 := int64(r1["data"].(map[string]any)["id"].(float64))

	_, r2 := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "add", "config": wipConfig,
		"scope":  map[string]any{"fullAccess": true},
		"params": map[string]any{"topic": "ParentChild", "parentId": id1, "status": "wip"},
	})
	id2 := int64(r2["data"].(map[string]any)["id"].(float64))
	if r2["data"].(map[string]any)["status"] != "wip" {
		t.Fatalf("expected inline wip status, got %+v", r2)
	}

	// Create plugin-owned meta/creators/activity tables and set scope_generation=7 (without touching PRAGMA user_version).
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE agentorg_todo_meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
		CREATE TABLE agentorg_todo_creators (
			todo_id INTEGER PRIMARY KEY REFERENCES todos(id) ON DELETE CASCADE,
			creator_kind TEXT NOT NULL,
			creator_id TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE TABLE agentorg_todo_activity (
			agent_id TEXT NOT NULL,
			todo_id INTEGER NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
			last_seq INTEGER NOT NULL,
			last_action TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (agent_id, todo_id)
		);
		INSERT INTO agentorg_todo_meta (key, value) VALUES ('scope_generation', 7);
	`); err != nil {
		t.Fatalf("setup plugin tables: %v", err)
	}
	_ = db.Close()

	_, stale := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "done", "config": wipConfig,
		"scope": map[string]any{"fullAccess": true},
		"guard": map[string]any{
			"expectedGeneration": map[string]any{"namespace": "agentorg_todo", "key": "scope_generation", "value": 6},
		},
		"params": map[string]any{"id": id2},
	})
	if stale["ok"] != false || stale["error"].(map[string]any)["code"] != "PRECONDITION_FAILED" {
		t.Fatalf("expected PRECONDITION_FAILED on stale scope_generation: %+v", stale)
	}

	// With enforceEditableIds=true and editableIds=[], inserting at pos=1 under list #1 must fail with FORBIDDEN.
	_, shiftDenied := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "add", "config": wipConfig,
		"scope": map[string]any{"fullAccess": false, "rootIds": []int64{id1}},
		"guard": map[string]any{
			"expectedGeneration": map[string]any{"namespace": "agentorg_todo", "key": "scope_generation", "value": 7},
			"protectedRootIds":   []int64{id1},
			"enforceEditableIds": true,
			"editableIds":        []int64{},
		},
		"params": map[string]any{"topic": "Sneaky", "parentId": id1, "position": 1},
	})
	if shiftDenied["ok"] != false || shiftDenied["error"].(map[string]any)["code"] != "FORBIDDEN" {
		t.Fatalf("expected FORBIDDEN when shifting non-editable sibling: %+v", shiftDenied)
	}

	// Atomic sidecar success: add records both creator and activity in the same transaction.
	_, addedAtomic := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "add", "config": wipConfig,
		"scope": map[string]any{"fullAccess": true},
		"guard": map[string]any{
			"expectedGeneration": map[string]any{"namespace": "agentorg_todo", "key": "scope_generation", "value": 7},
		},
		"sidecars": map[string]any{
			"namespace":      "agentorg_todo",
			"recordCreator":  map[string]any{"kind": "agent", "id": "childA"},
			"recordActivity": map[string]any{"actorId": "childA", "action": "create"},
		},
		"params": map[string]any{"topic": "Atomic Created", "parentId": id1},
	})
	if addedAtomic["ok"] != true {
		t.Fatalf("expected atomic add success: %+v", addedAtomic)
	}
	id3 := int64(addedAtomic["data"].(map[string]any)["id"].(float64))

	// Inject a failing trigger on agentorg_todo_creators and verify add rolls back completely!
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	var creatorID string
	var actAction string
	if err := db.QueryRow(`SELECT creator_id FROM agentorg_todo_creators WHERE todo_id = ?`, id3).Scan(&creatorID); err != nil || creatorID != "childA" {
		t.Fatalf("expected creator_id=childA for #%d, got %q err=%v", id3, creatorID, err)
	}
	if err := db.QueryRow(`SELECT last_action FROM agentorg_todo_activity WHERE agent_id = 'childA' AND todo_id = ?`, id3).Scan(&actAction); err != nil || actAction != "create" {
		t.Fatalf("expected activity action=create for #%d, got %q err=%v", id3, actAction, err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_creator_insert BEFORE INSERT ON agentorg_todo_creators BEGIN SELECT RAISE(ABORT, 'injected creator failure'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	_ = db.Close()

	_, rolledBack := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "add", "config": wipConfig,
		"scope": map[string]any{"fullAccess": true},
		"sidecars": map[string]any{
			"namespace":      "agentorg_todo",
			"recordCreator":  map[string]any{"kind": "agent", "id": "childA"},
			"recordActivity": map[string]any{"actorId": "childA", "action": "create"},
		},
		"params": map[string]any{"topic": "Must Roll Back", "parentId": id1},
	})
	if rolledBack["ok"] != false {
		t.Fatalf("expected rollback failure on injected creator trigger: %+v", rolledBack)
	}
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM todos WHERE topic = 'Must Roll Back'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected rolled-back todo count=0, got %d err=%v", count, err)
	}
	_ = db.Close()

	// Note exceeding maxNoteBytes (32) fails with INVALID_PARAMS.
	_, bigNote := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "note", "config": wipConfig,
		"scope":  map[string]any{"fullAccess": true},
		"params": map[string]any{"todoId": id2, "content": strings.Repeat("a", 40)},
	})
	if bigNote["ok"] != false || bigNote["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS for oversized note: %+v", bigNote)
	}

	// Reopen from wip transitions back to open with changed=true.
	_, reopened := runMachineReq(t, dbPath, map[string]any{
		"apiVersion": 1, "op": "reopen", "config": wipConfig,
		"scope":  map[string]any{"fullAccess": true},
		"params": map[string]any{"id": id2},
	})
	reopenData := reopened["data"].(map[string]any)
	if reopened["ok"] != true || reopenData["changed"] != true || reopenData["todo"].(map[string]any)["status"] != "open" {
		t.Fatalf("expected wip->open reopen: %+v", reopened)
	}
}

func TestMachineRejectsSubtreeAndBadRequests(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reject.db")
	var stdout, stderr bytes.Buffer
	code := RunWithIO([]string{"--db", dbPath, "--subtree", "1", "machine", "exec"}, strings.NewReader(`{"apiVersion":1,"op":"list"}`), &stdout, &stderr, false)
	if code != ExitCodeOK {
		t.Fatalf("expected exit 0 with JSON error envelope, got %d", code)
	}
	var resp map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if resp["ok"] != false || resp["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS when --subtree passed to machine exec: %+v", resp)
	}

	// Unsupported apiVersion
	_, badVer := runMachineReq(t, dbPath, map[string]any{"apiVersion": 99, "op": "list"})
	if badVer["ok"] != false || badVer["error"].(map[string]any)["code"] != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS for unsupported apiVersion: %+v", badVer)
	}
}
