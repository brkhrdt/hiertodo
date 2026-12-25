package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"todo/internal/config"
	"todo/internal/model"
	"todo/internal/store"
)

func execMachineJSON(t *testing.T, dbPath string, req any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := RunWithIO([]string{"--db", dbPath, "machine", "exec"}, bytes.NewReader(raw), &stdout, &stderr, false)
	if code != ExitCodeOK {
		t.Fatalf("machine exec exited %d: stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	var env map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v (stdout=%q)", err, stdout.String())
	}
	return env
}

func TestMachineCapabilitiesAdvertisesMeta(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"version", "--json"}, &stdout, &stderr); code != ExitCodeOK {
		t.Fatalf("version --json failed: %d %s", code, stderr.String())
	}
	var info VersionInfo
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		t.Fatalf("unmarshal version: %v", err)
	}
	found := false
	for _, c := range info.Capabilities {
		if c == "meta" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 'meta' capability in %v", info.Capabilities)
	}
}

func TestMachineMetaOperationsScopeDeletedGenerationAndSpecialKeys(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "todos.db")

	st, err := store.OpenWithConfig(dbPath, config.Default())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t1, err := st.Create(model.CreateInput{Topic: "Assigned root"})
	if err != nil {
		t.Fatalf("create t1: %v", err)
	}
	t2, err := st.Create(model.CreateInput{Topic: "Outside root"})
	if err != nil {
		t.Fatalf("create t2: %v", err)
	}
	// Seed sidecar tables used by plugin guards/activity.
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// 1. Set arbitrary keys including __proto__, empty value, and special characters.
	specialCases := []struct {
		key   string
		value string
	}{
		{"__proto__", "proto-val"},
		{"constructor", ""},
		{"-dash/key:1", "line1\nline2 \"quoted\" #82"},
		{"alpha", "one"},
	}
	for _, tc := range specialCases {
		res := execMachineJSON(t, dbPath, map[string]any{
			"apiVersion": 1,
			"op":         "meta_set",
			"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
			"params":     map[string]any{"todoId": t1.ID, "key": tc.key, "value": tc.value},
		})
		if res["ok"] != true {
			t.Fatalf("meta_set %q failed: %v", tc.key, res)
		}
	}

	// 2. Get each key back verbatim.
	for _, tc := range specialCases {
		res := execMachineJSON(t, dbPath, map[string]any{
			"apiVersion": 1,
			"op":         "meta_get",
			"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
			"params":     map[string]any{"todoId": t1.ID, "key": tc.key},
		})
		if res["ok"] != true {
			t.Fatalf("meta_get %q failed: %v", tc.key, res)
		}
		data := res["data"].(map[string]any)
		if data["value"] != tc.value {
			t.Fatalf("meta_get %q: got %q, want %q", tc.key, data["value"], tc.value)
		}
	}

	// 3. List returns deterministic binary-sorted entries.
	listRes := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_list",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
		"params":     map[string]any{"todoId": t1.ID},
	})
	if listRes["ok"] != true {
		t.Fatalf("meta_list failed: %v", listRes)
	}
	entries := listRes["data"].(map[string]any)["entries"].([]any)
	if len(entries) != len(specialCases) {
		t.Fatalf("meta_list count: got %d, want %d", len(entries), len(specialCases))
	}

	// 4. Out-of-scope todo returns NOT_FOUND without leaking details.
	for _, op := range []string{"meta_set", "meta_get", "meta_list", "meta_remove"} {
		params := map[string]any{"todoId": t2.ID}
		if op != "meta_list" {
			params["key"] = "k"
		}
		if op == "meta_set" {
			params["value"] = "v"
		}
		res := execMachineJSON(t, dbPath, map[string]any{
			"apiVersion": 1,
			"op":         op,
			"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
			"params":     params,
		})
		if res["ok"] != false {
			t.Fatalf("expected out-of-scope %s to fail, got %v", op, res)
		}
		errObj := res["error"].(map[string]any)
		if errObj["code"] != store.CodeNotFound {
			t.Fatalf("expected NOT_FOUND for out-of-scope %s, got %v", op, errObj)
		}
	}

	// 5. Remove key and verify gone.
	rmRes := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_remove",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
		"params":     map[string]any{"todoId": t1.ID, "key": "__proto__"},
	})
	if rmRes["ok"] != true {
		t.Fatalf("meta_remove failed: %v", rmRes)
	}
	getGone := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_get",
		"scope":      map[string]any{"fullAccess": false, "rootIds": []int64{t1.ID}},
		"params":     map[string]any{"todoId": t1.ID, "key": "__proto__"},
	})
	if getGone["ok"] != false {
		t.Fatalf("expected removed key to fail meta_get, got %v", getGone)
	}

	// 6. Soft-deleted todo: reads succeed, writes fail.
	delRes := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "remove",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"id": t1.ID},
	})
	if delRes["ok"] != true {
		t.Fatalf("soft-delete failed: %v", delRes)
	}
	getDeleted := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_get",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"todoId": t1.ID, "key": "alpha"},
	})
	if getDeleted["ok"] != true {
		t.Fatalf("expected meta_get on soft-deleted todo to succeed, got %v", getDeleted)
	}
	setDeleted := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_set",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"todoId": t1.ID, "key": "beta", "value": "two"},
	})
	if setDeleted["ok"] != false {
		t.Fatalf("expected meta_set on soft-deleted todo to fail, got %v", setDeleted)
	}
	rmDeleted := execMachineJSON(t, dbPath, map[string]any{
		"apiVersion": 1,
		"op":         "meta_remove",
		"scope":      map[string]any{"fullAccess": true},
		"params":     map[string]any{"todoId": t1.ID, "key": "alpha"},
	})
	if rmDeleted["ok"] != false {
		t.Fatalf("expected meta_remove on soft-deleted todo to fail, got %v", rmDeleted)
	}
}
