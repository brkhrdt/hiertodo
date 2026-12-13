# Hierarchical Todo Tracker (Go + SQLite)

A lightweight CLI hierarchical todo tracker written in backwards-compatible Go and backed by SQLite.

## Features
- **Arbitrary-depth hierarchy:** Todos can have child todos nested to any depth via `parent_id`.
- **Ordered `list` vs unordered `set` children:** Each todo declares whether its children are an ordered sequence (`list`, numbered `1.`, `2.`, ...) or an unordered collection (`set`, bulleted `-`), rendered with distinct tree connectors (`└─┬`/`  │`/`  └` for lists, `├──`/`└──` for sets).
- **Append-only notes & summaries:** Timestamped progress notes are stored in an append-only SQLite table guarded by a `BEFORE UPDATE` trigger. `todo list` shows an abridged note summary (`[N notes, last YYYY-MM-DD]`), while `todo show <id>` prints metadata first and full notes at the end for easy piping to a pager.
- **Full-text search:** `todo search <query>` (and `todo list --search <query>`) searches across topics, descriptions, and notes while preserving ancestor context.
- **Optional deadlines:** Attach due dates with `--deadline` / `--due` (`YYYY-MM-DD`, `YYYY-MM-DD HH:MM`, or `RFC3339`), highlight overdue tasks, and filter with `todo list --overdue`.
- **XDG configuration:** Customize statuses (with custom symbols and done flags), priorities, and defaults in `$XDG_CONFIG_HOME/todo/config.json` (or `~/.config/todo/config.json`, `$TODO_CONFIG`, or `--config`).
- **Interactive / guided mode:** Running subcommands like `todo add`, `todo update`, `todo note`, `todo done`, `todo reopen`, `todo remove`, `todo restore`, `todo show`, or `todo status` without required arguments in a TTY (or with `-i`/`--interactive`) launches guided prompts with a pure-Go filter-and-pick selector (or `fzf` when available on `$PATH`, disable with `TODO_NO_FZF=1`).
- **Soft-delete & permanent purge:** `remove` soft-deletes items, `restore` recovers them, and `remove --permanent` (or `--purge`) permanently removes them from SQLite.

## Build & Install

```bash
go build -o todo ./cmd/todo
```

## Database & Config Location
Database path precedence:
1. `--db <path>` before the subcommand,
2. `$TODO_DB` environment variable,
3. `db_path` in the XDG config file,
4. `~/.todo.db` otherwise.

Config file precedence:
1. `--config <path>` before the subcommand,
2. `$TODO_CONFIG`,
3. `$XDG_CONFIG_HOME/todo/config.json`,
4. `~/.config/todo/config.json`.

## CLI Usage

```bash
# Create an ordered list project with a deadline
todo add "Ship Release v1.0" --mode list --priority high --deadline 2026-12-31 -d "Launch checklist"

# Guided interactive creation (no flags needed on a TTY, or pass -i)
todo -i add

# Add ordered steps under #1 (and insert a step at position 1)
todo add -p 1 "Implement core"
todo add -p 1 "Deploy" --mode set
todo add -p 1 --pos 1 "Design schema"

# Add unordered items under #3 (set mode)
todo add -p 3 "Verify TLS"
todo add -p 3 "Check DNS"

# View hierarchy, filter overdue items, or search across topics/descriptions/notes
todo list
todo list --parent 1 --status open
todo list --overdue
todo list --search "TLS"
todo search "TLS"

# Inspect details, children, and full notes at the end
todo show 1

# Append notes (append-only): inline, with -m + picker, or piped/redirected from stdin (no -i needed)
todo note 1 "Schema reviewed and approved"
todo note -m "Pick a todo interactively"
git log -1 --oneline | todo note
todo note 1 < notes.txt

# Update fields, reorder within a list, change status, or clear deadline
todo update 4 --pos 2
todo update 1 --topic "Ship Release v1.1" --priority medium --clear-deadline
todo status 2 done

# Mark done / reopen
todo done 2
todo reopen 2

# Soft-delete, inspect deleted, restore, or permanently purge
todo remove 3
todo list --deleted
todo list --only-deleted
todo restore 3
todo remove 3 --permanent

# Inspect active XDG configuration
todo config
```

## Project Layout
- `cmd/todo/main.go` — CLI entrypoint and TTY detection
- `internal/config/config.go` — XDG config loading, validation, and defaults
- `internal/model/todo.go` — Domain structs, constants, and validation/deadline helpers
- `internal/store/store.go` — SQLite schema, migrations, search, and transactional CRUD/hierarchy operations
- `internal/cli/cli.go` — Command parsing, tree rendering, and subcommands
- `internal/cli/prompt.go` — Guided interactive prompts, pure-Go filter-and-pick, and optional `fzf` integration
