# Hierarchical Todo Tracker (Go + SQLite)

A lightweight CLI hierarchical todo tracker written in backwards-compatible Go and backed by SQLite.

## Features
- **Arbitrary-depth hierarchy:** Todos can have child todos nested to any depth via `parent_id`.
- **Ordered `list` vs unordered `set` children:** Each todo declares whether its children are an ordered sequence (`list`, numbered `1.`, `2.`, ...) or an unordered collection (`set`, bulleted `-`).
- **Append-only notes:** Timestamped progress notes are stored in an append-only SQLite table guarded by a `BEFORE UPDATE` trigger.
- **Soft-delete & permanent purge:** `remove` soft-deletes items (preserving history and hiding them from default views), `restore` recovers them, and `remove --permanent` (or `--purge`) permanently removes them from SQLite.
- **Priorities & status:** Track `open` / `done` status with `completed_at` timestamps and optional priority (`none`, `low`, `medium`, `high`).

## Build & Install

```bash
go build -o todo ./cmd/todo
```

## Database Location
By default, `todo` stores data at:
1. `--db <path>` if provided before the subcommand,
2. `$TODO_DB` environment variable if set,
3. `~/.todo.db` otherwise.

## CLI Usage

```bash
# Create an ordered list project
todo add "Ship Release v1.0" --mode list --priority high -d "Launch checklist"

# Add ordered steps under #1 (and insert a step at position 1)
todo add -p 1 "Implement core"
todo add -p 1 "Deploy" --mode set
todo add -p 1 --pos 1 "Design schema"

# Add unordered items under #3 (set mode)
todo add -p 3 "Verify TLS"
todo add -p 3 "Check DNS"

# View hierarchy
todo list
todo list --parent 1 --status open

# Inspect details, children, and notes
todo show 1

# Append notes (append-only)
todo note 1 "Schema reviewed and approved"

# Update fields, reorder within a list, or change parent/mode
todo update 4 --pos 2
todo update 1 --topic "Ship Release v1.1" --priority medium
todo update 5 --root

# Mark done / reopen
todo done 2
todo reopen 2

# Soft-delete, inspect deleted, restore, or permanently purge
todo remove 3
todo list --deleted
todo list --only-deleted
todo restore 3
todo remove 3 --permanent
```

## Project Layout
- `cmd/todo/main.go` — CLI entrypoint
- `internal/model/todo.go` — Domain structs, constants, and validation helpers
- `internal/store/store.go` — SQLite schema, migrations, and transactional CRUD/hierarchy operations
- `internal/cli/cli.go` — Command parsing, tree rendering, and subcommands
