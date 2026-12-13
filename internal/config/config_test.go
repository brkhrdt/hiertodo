package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"todo/internal/config"
)

func TestResolvePathPrecedence(t *testing.T) {
	t.Setenv("TODO_CONFIG", "/tmp/from-todo-config.json")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg")

	if got := config.ResolvePath("/tmp/explicit.json"); got != "/tmp/explicit.json" {
		t.Errorf("explicit path = %q, want /tmp/explicit.json", got)
	}
	if got := config.ResolvePath(""); got != "/tmp/from-todo-config.json" {
		t.Errorf("TODO_CONFIG path = %q, want /tmp/from-todo-config.json", got)
	}

	t.Setenv("TODO_CONFIG", "")
	wantXDG := filepath.Join("/tmp/xdg", "todo", "config.json")
	if got := config.ResolvePath(""); got != wantXDG {
		t.Errorf("XDG_CONFIG_HOME path = %q, want %q", got, wantXDG)
	}
}

func TestLoadDefaultsWhenMissingAndErrorsWhenExplicitMissing(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("TODO_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", xdgDir)

	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load missing default failed: %v", err)
	}
	if cfg.LoadedFromFile {
		t.Errorf("expected LoadedFromFile=false when file missing")
	}
	if cfg.DefaultStatus() != "open" || cfg.DoneStatus() != "done" {
		t.Errorf("unexpected default statuses: default=%q done=%q", cfg.DefaultStatus(), cfg.DoneStatus())
	}

	if _, err := config.Load(filepath.Join(xdgDir, "does-not-exist.json")); err == nil {
		t.Errorf("expected error when explicit config file does not exist")
	}
}

func TestLoadCustomAndValidationErrors(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	content := `{
		"default_child_mode": "list",
		"default_status": "backlog",
		"done_status": "archived",
		"statuses": [
			{"name": "backlog", "symbol": "[ ]", "done": false},
			{"name": "in_progress", "symbol": "[~]", "done": false},
			{"name": "archived", "symbol": "[A]", "done": true}
		],
		"default_priority": "low",
		"priorities": [
			{"value": 0, "name": "none"},
			{"value": 1, "name": "low"},
			{"value": 4, "name": "critical", "aliases": ["crit"]}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load custom config: %v", err)
	}
	if !cfg.LoadedFromFile {
		t.Errorf("expected LoadedFromFile=true")
	}
	if cfg.DefaultChildMode() != "list" || cfg.DefaultStatus() != "backlog" || cfg.DoneStatus() != "archived" {
		t.Errorf("unexpected defaults: mode=%q status=%q done=%q", cfg.DefaultChildMode(), cfg.DefaultStatus(), cfg.DoneStatus())
	}
	if cfg.StatusSymbol("in_progress") != "[~]" || !cfg.IsDoneStatus("archived") || cfg.IsDoneStatus("in_progress") {
		t.Errorf("unexpected status helpers")
	}
	if v, err := cfg.ParsePriority("crit"); err != nil || v != 4 {
		t.Errorf("ParsePriority(crit) = (%d, %v), want (4, nil)", v, err)
	}

	// Invalid configs should fail clearly.
	badConfigs := []string{
		`{"statuses": [{"name": "all", "done": false}, {"name": "done", "done": true}]}`,
		`{"statuses": [{"name": "open", "done": false}], "done_status": "open"}`,
		`{"priorities": [{"value": -1, "name": "bad"}]}`,
		`{"default_child_mode": "invalid"}`,
	}
	for i, bad := range badConfigs {
		badPath := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(badPath, []byte(bad), 0644); err != nil {
			t.Fatalf("write bad config: %v", err)
		}
		if _, err := config.Load(badPath); err == nil {
			t.Errorf("bad config[%d] unexpectedly succeeded: %s", i, bad)
		}
	}
}
