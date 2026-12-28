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
- **Per-item key/value metadata (`todo meta`):** Attach arbitrary case-sensitive string keys and string values to individual todos in SQLite, with deterministic listing, `--json` output for scripting/plugins, soft-delete preservation, cascade deletion on purge, and `--subtree` enforcement.
- **Optional CLI color (`--color auto|always|never`):** Highlights genuine todo IDs (`#<id>`) and actual search matches in human-readable output when writing to a terminal (`auto`, respecting `NO_COLOR` and `TERM=dumb`), forced on with `--color always`, or forced plain with `--color never`. Redirected/piped output is plain by default, and structured JSON/machine interfaces never emit ANSI escapes.
- **Recent change history (`todo history`):** Append-only SQLite change log (`todo_history`) recorded atomically with every successful mutation (`add`, `status`, `edit`, `note`, `move`, `delete`, `restore`, `purge`), with newest-first one-line summaries, `--parent`/`--todo`/`--type`/`--limit`/`--since`/`--actor` filters, bounded `--verbose` details (`--detail-lines`), `--json`/`--jsonl` output, and `--subtree` scoping.
- **Subtree scoping (`--subtree <id>`):** Restrict a CLI invocation to a single todo and its descendants, preventing reads or writes from revealing or mutating ancestors, siblings, or disjoint trees.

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

# View hierarchy, limit depth, filter overdue items, or search across topics/descriptions/notes
todo list
todo list --color always
todo list --depth 1
todo list -p 1 -d 1
todo list -p 1 -s open
todo list -o
todo list -q "TLS"
todo search -p 1 "TLS"
todo --color never search "TLS"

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

# Manage per-todo key/value metadata (plain or --json)
todo meta set 1 assigned_agent "agent-1"
todo meta get 1 assigned_agent
todo meta list --json 1
todo meta remove 1 assigned_agent
```

### Short Flag Aliases
| Subcommand(s) | Long Flag | Short Alias |
| --- | --- | --- |
| Global | `--interactive` | `-i` |
| `add`, `update`, `list`, `search`, `history` | `--parent` | `-p` |
| `add`, `update`, `list`, `search` | `--status` | `-s` |
| `add`, `update` | `--topic` | `-t` |
| `add`, `update` | `--desc` | `-d` |
| `add`, `update` | `--mode` | `-m` |
| `add`, `update` | `--priority` | `-P` |
| `list` (`ls`, `tree`) | `--depth` | `-d` |
| `list` (`ls`, `tree`) | `--search` | `-q` |
| `list` (`ls`, `tree`) | `--overdue` | `-o` |
| `note` | `--message` | `-m` |
| `history` (`hist`, `log`) | `--type` | `-t` |
| `history` (`hist`, `log`) | `--limit` | `-n` |
| `history` (`hist`, `log`) | `--verbose` | `-v` |

## Change History (`todo history`)

Inspect recent recorded changes across todos, newest first (aliases: `hist`, `log`):

```bash
# Show recent activity across all recorded event types (one summary line per event)
todo history

# Limit to a todo and its descendants, filter by event types, and cap the result count
todo history --parent 1 --type status,note --limit 10
todo history -p 1 -t status -t edit -n 5

# Inspect a single todo or recent time window (relative duration or UTC timestamp)
todo history --todo 42
todo history --since 24h
todo history --since 7d
todo history --since 2026-12-01

# Show indented multi-line details with a per-event line cap
todo history --verbose --detail-lines 3 --limit 5

# Filter by recorded actor (populated from machine sidecars or $TODO_ACTOR)
todo history --actor worker-1

# Machine-readable structured output (never emits ANSI escapes)
todo history --json --limit 20
todo history --jsonl --since 2h
```

### History Options & Semantics
- **Recorded event types (`--type` / `-t`):** `add`, `status`, `edit`, `note`, `move`, `delete`, `restore`, `purge`. Defaults to all types. Pass `--type` repeatedly or as a comma-separated list.
- **Ordering & filtering before limiting:** Events are ordered newest first (`created_at DESC`, tie-broken deterministically by `id DESC`). All filters (`--subtree`, `--parent`, `--todo`, `--type`, `--since`, `--actor`) are applied before `--limit` / `-n`.
- **One-line summaries & bounded verbose details:** Default output prints strictly one line per event (timestamp, event type, `#id`, single-line topic, single-line summary, and optional actor), collapsing newlines from multiline topics, descriptions, or notes. `--verbose` / `-v` adds 4-space indented detail lines below each summary, capped per event by `--detail-lines <n>` (default `5`) with a `... (N more line(s) truncated)` indicator when truncated.
- **Time window (`--since`):** Accepts UTC timestamps (`RFC3339`, `YYYY-MM-DD HH:MM:SS`, `YYYY-MM-DD HH:MM`, `YYYY-MM-DD`) or positive relative durations (`30m`, `2h`, `7d`, `2w`, `1d12h`).
- **Atomicity & append-only log:** History entries are written inside the same SQLite transaction as each successful mutation (no phantom events on failed or no-op mutations) and guarded by a `BEFORE UPDATE` trigger.
- **Subtree scoping & lifecycle:** `todo --subtree <id> history` restricts visibility to the subtree root, its current descendants, and descendants purged from within the subtree. Items moved out of the subtree are no longer visible; out-of-scope parent references on items moved into the subtree are masked as `(outside scope)` (and omitted from `old_parent_id`/`new_parent_id` in JSON/JSONL). Out-of-scope `--parent` or `--todo` targets fail with exit code `3`.
- **Legacy database compatibility:** Opening an older database automatically creates `todo_history` and `todo_purged_parents` with an empty log. Past events prior to upgrade are never invented or guessed from existing `created_at`/`updated_at` timestamps; only subsequent mutations are recorded.

## Item Metadata (`todo meta`)

Attach arbitrary custom key/value metadata to individual todos without modifying any other todo fields:

```bash
# Set or replace a metadata key (use '--' before keys or values starting with '-')
todo meta set 1 assigned_agent "agent-1"
todo meta set 1 payload '{"role":"worker","attempt":2}'
todo meta set 1 empty_flag ""
todo meta set 1 -- offset -5

# Read a single key or list all metadata on a todo (sorted by key)
todo meta get 1 assigned_agent
todo meta get --json 1 assigned_agent
todo meta list 1
todo meta list --json 1

# Remove a single key
todo meta remove 1 assigned_agent
```

### Metadata Format & Semantics
- **Keys:** Case-sensitive, nonempty UTF-8 strings (preserved verbatim, never trimmed). Empty keys are rejected.
- **Values:** Arbitrary UTF-8 strings, including empty strings (`""`), leading/trailing whitespace, newlines, Unicode, and JSON-encoded strings for structured data.
- **Deterministic output & JSON mode:** `todo meta list` returns keys in ascending UTF-8 binary order. Pass `--json` to `set`, `get`, `list`, or `remove` for lossless machine-readable output:
  - `set` / `get`: `{"todo_id":1,"key":"assigned_agent","value":"agent-1"}`
  - `list`: `{"todo_id":1,"metadata":{"assigned_agent":"agent-1"}}`
  - `remove`: `{"todo_id":1,"key":"assigned_agent","removed":true}`
- **Isolation & no global lookup:** Every `todo meta` subcommand requires a target `<id>` and only reads or mutates that todo's metadata without touching any other keys or todo fields.
- **Delete lifecycle:** Soft-delete and restore preserve metadata (metadata writes on soft-deleted todos are rejected, while reads remain allowed). Permanent purge (`remove --permanent` / `--purge`) cascades and deletes metadata for the purged todo and its descendants.
- **Subtree scoping:** All `todo meta` operations respect `--subtree <id>` transactionally. Metadata on the subtree root and its descendants is accessible; out-of-scope or nonexistent targets fail with exit code `3` (`error: out of scope: ...`) and no side effects.

## Subtree Scoping (`--subtree <id>`)

Pass `--subtree <id>` as a global option before the subcommand to restrict the invocation to todo `#<id>` and its descendants:

```bash
# List, search, and inspect within subtree #3
todo --subtree 3 list
todo --subtree 3 search "TLS"
todo --subtree 3 show 3

# Add implicitly attaches under the subtree root (#3) when --parent/-p is omitted
todo --subtree 3 add "Subtask under #3"
todo --subtree 3 add -p 5 "Subtask under descendant #5"
```

### Scoping Rules
- **Isolation:** `list`, `search`, `show`, and interactive pickers only expose the subtree root and its descendants. `show <root>` masks the root's external parent (`Parent: none (subtree root)`) and omits its sibling position.
- **Depth counting (`list --depth <n>`):** `--depth` accepts a positive integer (`>= 1`) and omits deeper descendants; omitting `--depth` preserves unbounded traversal.
  - **Without `--parent`:** Depth is counted from the top-level items in the applicable scope (`--depth 1` shows only top-level roots, or only the subtree root under `--subtree <id>`; `--depth 2` also includes their direct children).
  - **With `--parent <id>`:** `--parent <id>` acts as a depth-0 anchor and is omitted when `--depth` is set; its direct children are re-rooted at depth 1 (`--parent 3 --depth 1` shows only direct children of `#3` without `#3` or grandchildren; `--depth 2` adds grandchildren). If no descendants exist or match filters, `list` prints `No todos found.` instead of falling back to `#3`. Omitting `--depth` preserves the existing parent-rooted rendering. Out-of-scope `--parent` targets still fail with exit code `3`.
  - **Filters:** Depth pruning applies to the visible tree before `--status`, `--search`, and `--overdue` filtering, so ancestor context is preserved among permitted descendant rows within the depth limit and deeper hidden items never leak matching ancestors.
- **Implicit parent for `add`:** Omitting `--parent`/`-p` attaches the new todo under the subtree root. Creating top-level roots or attaching under out-of-scope parents is rejected.
- **Root boundary protection:** Non-structural updates on the subtree root (`update` topic/description/priority/status/deadline/mode, `status`, `done`, `reopen`, `note`, adding children) are permitted. Structural operations that cross or affect the external parent/siblings (`update --parent`, `update --root`, `update --pos`, `remove`, `remove --permanent`/`--purge`, `restore` on the subtree root) are rejected.
- **Descendant hierarchy & lifecycle:** Reordering, reparenting within the subtree, soft-deleting, restoring, and purging descendants are permitted. Moving a descendant to `--root` or to an out-of-scope parent is rejected.
- **Transactional checks:** Membership is re-evaluated inside each write transaction to avoid stale authorization.
- **Fail-closed parsing & unsupported commands:** Missing, empty, non-positive, non-numeric, or repeated `--subtree` flags fail with exit code `2`. Nonexistent subtree roots fail with exit code `1` (`error: subtree root not found: ...`). Commands that cannot honor subtree scoping (`config`) fail with exit code `1`.

### Error Contract
| Exit Code | Meaning | Stderr Format |
| --- | --- | --- |
| `0` | Success (or help/cancelled prompt) | — |
| `1` | Runtime, validation, unsupported command, or missing subtree root error | `error: <details>` (e.g. `error: subtree root not found: todo #<id>`) |
| `2` | CLI flag/usage error (including invalid or duplicate `--subtree`) | flag usage error |
| `3` | Target todo, parent reference, or root-boundary operation is outside `--subtree` | `error: out of scope: <details>` |

> **Security note:** `--subtree` limits only the current CLI invocation. Calling plugins or wrappers must still enforce trusted scope selection rather than relying on untrusted callers to pass `--subtree`.

## Versioned Machine Interface (`v1`)

For programmatic integrations (such as `@agentorg/plugin-todos`) that need typed JSON responses, multi-subtree scoping, inline vocabulary configuration, and atomic transactional preconditions without parsing human-formatted CLI output:

- **Version & Capabilities Handshake**:
  ```bash
  todo --version
  todo version --json
  todo machine capabilities
  ```
  Returns JSON:
  ```json
  {
    "name": "hiertodo",
    "version": "0.2.0",
    "machineApiVersion": 1,
    "capabilities": ["machine.v1", "multi-subtree", "transactional-guards", "inline-vocabulary", "atomic-sidecars"]
  }
  ```
- **Transactional Execution (`todo --db PATH machine exec`)**:
  Reads a single bounded JSON request (`apiVersion: 1`, `op`, optional inline `config`, `scope: { fullAccess, rootIds }`, optional `guard: { expectedGeneration, protectedRootIds, enforceEditableIds, editableIds }`, optional `sidecars: { namespace, recordCreator, recordActivity }`, `params`) from `stdin` and writes a single JSON response (`{ apiVersion: 1, ok, data?, error?: { code, message } }`) to `stdout`.
  - Supported ops: `list`, `note_summaries`, `search`, `show`, `add`, `update`, `done`, `reopen`, `note`, `remove`, `purge`, `restore`.
  - Write operations run inside a single `BEGIN IMMEDIATE` transaction that verifies caller-owned generation state (`<namespace>_meta`), multi-subtree membership, protected roots, and editable-ID provenance guards before mutating any row, and atomically applies any requested creator/activity sidecar writes in the same transaction (rolling back the entire mutation if any sidecar write fails; no arbitrary SQL is accepted).
  - **Response-loss semantics**: If the subprocess commits and then fails to deliver stdout (timeout, output cap, signal, or caller crash), the write and its sidecars are durably committed together. Callers must not blindly retry non-idempotent mutations (`add`, `note`, `update`, `remove`, `restore`) on transport errors without inspecting state first. `PRECONDITION_FAILED` is always checked before any write and is safe to retry after refreshing scope.
  - Rejects `--subtree` and `-i`/`--interactive` flags.

## Project Layout
- `cmd/todo/main.go` — CLI entrypoint and TTY detection
- `internal/config/config.go` — XDG config loading, validation, inline config, and defaults
- `internal/model/todo.go` — Domain structs, constants, and validation/deadline helpers
- `internal/model/history.go` — History event types, filter structs, and single-line sanitization helpers
- `internal/store/store.go` — SQLite schema, migrations, search, and transactional CRUD/hierarchy operations
- `internal/store/history.go` — Atomic history logging, purged-ancestor tracking, and scoped history queries
- `internal/store/machine.go` — Multi-subtree and transactional-guard machine store operations
- `internal/cli/cli.go` — Command parsing, tree rendering, and subcommands
- `internal/cli/history.go` — `todo history` CLI subcommand, verbose detail capping, and JSON/JSONL output
- `internal/cli/machine.go` — Version/capabilities handshake and versioned JSON machine interface (`todo version`, `todo machine`)
- `internal/cli/meta.go` — Per-item metadata CLI subcommands (`todo meta`) and JSON formatting
- `internal/cli/prompt.go` — Guided interactive prompts, pure-Go filter-and-pick, and optional `fzf` integration
