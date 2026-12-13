#!/usr/bin/env bash
set -euo pipefail

AUTO=0
if [[ "${1:-}" == "--auto" || "${1:-}" == "-y" ]]; then
  AUTO=1
fi

TMP_DIR="$(mktemp -d)"
DB_PATH="$TMP_DIR/demo.db"
export XDG_CONFIG_HOME="$TMP_DIR/xdg"
BIN="$TMP_DIR/todo"

cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

todo() {
  "$BIN" --db "$DB_PATH" "$@"
}

if [[ -t 1 ]]; then
  BOLD=$'\033[1m'
  CYAN=$'\033[36m'
  GREEN=$'\033[32m'
  YELLOW=$'\033[33m'
  DIM=$'\033[2m'
  RESET=$'\033[0m'
else
  BOLD=""
  CYAN=""
  GREEN=""
  YELLOW=""
  DIM=""
  RESET=""
fi

echo "${BOLD}Building todo binary into temporary workspace...${RESET}"
go build -o "$BIN" ./cmd/todo
echo "${DIM}Using temporary database: $DB_PATH${RESET}"
echo "${DIM}Using isolated XDG_CONFIG_HOME: $XDG_CONFIG_HOME${RESET}"
echo

STEP_NUM=0

pause_for_user() {
  if [[ "$AUTO" -eq 0 ]]; then
    printf "%sPress Enter to run...%s " "$YELLOW" "$RESET"
    read -r _
  else
    echo "${DIM}[--auto] running...${RESET}"
  fi
}

run_step() {
  local title="$1"
  shift
  STEP_NUM=$((STEP_NUM + 1))

  echo "========================================================================"
  echo "${BOLD}${CYAN}Step $STEP_NUM: $title${RESET}"
  echo "------------------------------------------------------------------------"
  for cmd in "$@"; do
    echo "  ${GREEN}\$ $cmd${RESET}"
  done
  echo
  pause_for_user

  for cmd in "$@"; do
    echo "${DIM}>>> $cmd${RESET}"
    eval "$cmd" 2>&1
    echo
  done
}

run_step \
  "Create a top-level ordered project with a deadline (Layer 1)" \
  'todo add "Launch Product v1.0" --mode list --priority high --deadline 2026-12-31 -d "End-to-end release plan"'

run_step \
  "Add ordered phases with deadlines under #1 and insert at position 1 (Layer 2)" \
  'todo add -p 1 "Design & Architecture" --mode set --due 2026-12-01' \
  'todo add -p 1 "Core Implementation" --mode list --deadline 2026-12-20' \
  'todo add -p 1 "QA & Release" --mode set --deadline 2026-12-28' \
  'todo add -p 1 --pos 1 "Kickoff & Scope"'

run_step \
  "Add tasks under Core Implementation (#3) and subtasks under Build API (#6) (Layers 3 & 4)" \
  'todo add -p 3 "Build API" --mode set --priority high' \
  'todo add -p 3 "Write CLI frontend" --priority medium' \
  'todo add -p 3 "Integration tests"' \
  'todo add -p 6 "Auth middleware" --priority high --due 2026-12-10' \
  'todo add -p 6 "Rate limiter"' \
  'todo add -p 6 "OpenAPI spec" --priority low' \
  'todo add -p 4 "Smoke test staging"' \
  'todo add -p 4 "Tag v1.0.0 release"'

run_step \
  "View the 4-layer hierarchy (distinct list vs set connectors and overdue flags)" \
  'todo list'

run_step \
  "Append notes via -m, pipe (cmd | todo note), and stdin redirect (no -i needed)" \
  'todo note 6 -m "JWT validation implemented"' \
  'echo "Need benchmarks for rate limiter" | todo note 6' \
  'todo note 6 < <(printf "Verified p99 latency < 5ms\n")' \
  'todo show 6'

run_step \
  "Search across topics, descriptions, and notes, and filter overdue items" \
  'todo search "JWT"' \
  'todo list --search "rate limiter"' \
  'todo list --overdue'

run_step \
  "Update, reorder, clear a deadline, mark items done, and view note summaries" \
  'todo update 7 --pos 1' \
  'todo update 11 --priority medium' \
  'todo update 2 --clear-deadline' \
  'todo done 5' \
  'todo done 9' \
  'todo list'

run_step \
  "Reopen a task, filter open items, and view a specific subtree" \
  'todo reopen 9' \
  'todo list --status open' \
  'todo list --parent 3'

run_step \
  "Configure custom statuses and priorities via XDG config" \
  'mkdir -p "$XDG_CONFIG_HOME/todo" && cat <<'\''EOF'\'' > "$XDG_CONFIG_HOME/todo/config.json"
{
  "default_child_mode": "set",
  "default_status": "open",
  "done_status": "done",
  "statuses": [
    {"name": "open", "symbol": "[ ]", "done": false},
    {"name": "in_progress", "symbol": "[/]", "done": false},
    {"name": "blocked", "symbol": "[!]", "done": false},
    {"name": "done", "symbol": "[x]", "done": true}
  ],
  "default_priority": "none",
  "priorities": [
    {"value": 0, "name": "none"},
    {"value": 1, "name": "low"},
    {"value": 2, "name": "medium", "aliases": ["med"]},
    {"value": 3, "name": "high"},
    {"value": 4, "name": "urgent"}
  ]
}
EOF' \
  'todo config' \
  'todo status 7 in_progress' \
  'todo status 10 blocked' \
  'todo add -p 3 "Security audit" --priority urgent' \
  'todo list --parent 3'

run_step \
  "Guided interactive mode with filter-and-pick (note: cmd | todo note & todo note < file auto-pick via /dev/tty)" \
  'printf "core\n\nAdd metrics endpoint\nExpose Prometheus /metrics\nset\nmedium\nopen\n2026-12-22\n\n" | TODO_NO_FZF=1 todo -i add' \
  'printf "#6\n" | TODO_NO_FZF=1 todo -i note -m "Added rate limiter metrics"' \
  'todo list --parent 3'

run_step \
  "Soft-delete, inspect deleted items, restore, and permanently purge" \
  'todo remove 4' \
  'todo list --deleted' \
  'todo list --only-deleted' \
  'todo restore 4' \
  'todo remove 11 --permanent' \
  'todo list'

echo "========================================================================"
echo "${BOLD}Demo complete!${RESET} Temporary database, config, and binary will be cleaned up."
