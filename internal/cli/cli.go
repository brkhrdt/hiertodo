package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"todo/internal/config"
	"todo/internal/model"
	"todo/internal/store"
)

const (
	ExitCodeOK         = 0
	ExitCodeError      = 1
	ExitCodeUsage      = 2
	ExitCodeOutOfScope = 3
)

type subtreeFlag struct {
	seen bool
	id   int64
	raw  string
}

func (f *subtreeFlag) String() string {
	return f.raw
}

func (f *subtreeFlag) Set(val string) error {
	if f.seen {
		return fmt.Errorf("duplicate --subtree flag")
	}
	f.seen = true
	f.raw = val
	id, err := parseID(val)
	if err != nil {
		return fmt.Errorf("invalid --subtree value: %w", err)
	}
	f.id = id
	return nil
}

// Run executes the CLI in non-interactive mode with the given arguments and output writers.
func Run(args []string, stdout, stderr io.Writer) int {
	return RunWithIO(args, strings.NewReader(""), stdout, stderr, false)
}

// RunWithIO executes the CLI with explicit I/O streams and interactive mode flag.
func RunWithIO(args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	var dbPath string
	var configPath string
	var forceInteractive bool
	var showVersion bool
	var subtree subtreeFlag
	colorOpt := colorModeFlag{mode: colorAuto}
	globalFS := flag.NewFlagSet("todo", flag.ContinueOnError)
	globalFS.SetOutput(stderr)
	globalFS.StringVar(&dbPath, "db", "", "path to SQLite database file")
	globalFS.StringVar(&configPath, "config", "", "path to XDG config JSON file")
	globalFS.BoolVar(&forceInteractive, "interactive", false, "enable interactive guided prompts")
	globalFS.BoolVar(&forceInteractive, "i", false, "enable interactive guided prompts (shorthand)")
	globalFS.BoolVar(&showVersion, "version", false, "print version and exit")
	globalFS.Var(&subtree, "subtree", "restrict invocation to subtree rooted at todo ID")
	globalFS.Var(&colorOpt, "color", "colorize human-readable output: auto, always, or never")
	globalFS.Usage = func() {
		printMainUsage(stderr)
	}

	if err := globalFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitCodeOK
		}
		return ExitCodeUsage
	}

	if showVersion {
		return runVersion(nil, stdout, stderr)
	}

	if forceInteractive {
		interactive = true
	}

	rest := globalFS.Args()
	if len(rest) == 0 {
		printMainUsage(stdout)
		return ExitCodeOK
	}

	cmd := rest[0]
	cmdArgs := rest[1:]

	if cmd == "version" {
		return runVersion(cmdArgs, stdout, stderr)
	}

	if cmd == "machine" {
		return runMachine(dbPath, configPath, subtree.seen, forceInteractive, cmdArgs, stdin, stdout, stderr)
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "error loading config: %v\n", err)
		return ExitCodeError
	}

	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		if len(cmdArgs) > 0 {
			return printCommandHelp(cmdArgs[0], cfg, stdout, stderr)
		}
		printMainUsage(stdout)
		return ExitCodeOK
	}

	resolvedDB := resolveDBPath(dbPath, cfg)

	if cmd == "config" {
		if subtree.seen {
			fmt.Fprintln(stderr, `error: --subtree is not supported with command "config"`)
			return ExitCodeError
		}
		if err := runConfig(cfg, resolvedDB, cmdArgs, stdout, stderr); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return ExitCodeOK
			}
			fmt.Fprintf(stderr, "error: %v\n", err)
			return ExitCodeError
		}
		return ExitCodeOK
	}

	st, err := store.OpenWithConfig(resolvedDB, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error opening database %q: %v\n", resolvedDB, err)
		return ExitCodeError
	}
	defer func() { _ = st.Close() }()

	if subtree.seen {
		st = st.WithSubtree(subtree.id)
	}

	var p *prompter
	if interactive {
		p = newPrompter(stdin, stderr)
	}

	sty := newStyler(colorOpt.mode, stdout)

	switch cmd {
	case "add":
		err = runAdd(st, cfg, p, sty, cmdArgs, stdout, stderr)
	case "list", "ls", "tree":
		err = runList(st, cfg, colorOpt.mode, cmdArgs, stdout, stderr)
	case "search", "find":
		err = runSearch(st, cfg, colorOpt.mode, cmdArgs, stdout, stderr)
	case "history", "hist", "log":
		err = runHistory(st, colorOpt.mode, cmdArgs, stdout, stderr)
	case "show", "inspect", "get":
		err = runShow(st, cfg, p, colorOpt.mode, cmdArgs, stdout, stderr)
	case "update", "edit":
		err = runUpdate(st, cfg, p, cmdArgs, stdout, stderr)
	case "status":
		err = runStatus(st, cfg, p, cmdArgs, stdout, stderr)
	case "done", "complete":
		err = runDone(st, cfg, p, cmdArgs, stdout, stderr)
	case "reopen":
		err = runReopen(st, cfg, p, cmdArgs, stdout, stderr)
	case "note":
		err = runNote(st, cfg, p, stdin, cmdArgs, stdout, stderr)
	case "meta", "metadata":
		err = runMeta(st, cmdArgs, stdout, stderr)
	case "remove", "rm", "delete":
		err = runRemove(st, cfg, p, cmdArgs, stdout, stderr)
	case "restore":
		err = runRestore(st, cfg, p, cmdArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		printMainUsage(stderr)
		return ExitCodeUsage
	}

	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitCodeOK
		}
		if errors.Is(err, errCancelled) {
			fmt.Fprintln(stderr, "Cancelled.")
			return ExitCodeOK
		}
		fmt.Fprintf(stderr, "error: %v\n", err)
		if errors.Is(err, store.ErrOutOfScope) {
			return ExitCodeOutOfScope
		}
		return ExitCodeError
	}
	return ExitCodeOK
}

func resolveDBPath(explicit string, cfg *config.Config) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if env := os.Getenv("TODO_DB"); env != "" {
		return env
	}
	if cfg != nil && strings.TrimSpace(cfg.DBPath) != "" {
		return cfg.DBPath
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".todo.db")
	}
	return "./todos.db"
}

func printMainUsage(w io.Writer) {
	fmt.Fprint(w, `Hierarchical Todo Tracker (Go + SQLite)

Usage:
  todo [--db PATH] [--config PATH] [--subtree ID] [--color MODE] [-i|--interactive] <command> [options] [arguments]

Commands:
  add         Create a new todo (root or child under a parent)
  list        Display todos as a hierarchy (aliases: ls, tree)
  search      Search todos across topics, descriptions, and notes (alias: find)
  history     Show recent recorded todo changes, newest first (aliases: hist, log)
  show        Inspect full details, children, and notes of a todo (aliases: inspect, get)
  update      Update topic, description, child mode, parent, order, priority, status, or deadline (alias: edit)
  status      Set a todo's status directly
  done        Mark a todo as done (alias: complete)
  reopen      Reopen a completed todo
  note        Append a timestamped note to a todo
  meta        Manage per-todo key/value metadata (set, get, list, remove)
  remove      Soft-delete a todo, or permanently purge with --permanent/--purge (aliases: rm, delete)
  restore     Restore a soft-deleted todo
  config      Display resolved configuration path and active settings
  version     Display version and machine API capabilities
  machine     Versioned JSON machine interface (capabilities, exec)
  help        Show help for a command

Global Options:
  --db PATH       SQLite database path (default: $TODO_DB, config db_path, or ~/.todo.db)
  --config PATH   XDG config file path (default: $TODO_CONFIG, $XDG_CONFIG_HOME/todo/config.json, or ~/.config/todo/config.json)
  --subtree ID    Restrict this invocation to the subtree rooted at todo ID (root and descendants)
  --color MODE    Colorize human-readable output: auto, always, or never (default: auto)
  --version       Print version and exit
  -i, --interactive
                  Force interactive guided prompts (also auto-enabled on a TTY when args are omitted)

Run 'todo help <command>' or 'todo <command> --help' for command options.
`)
}

func printCommandHelp(cmd string, cfg *config.Config, stdout, stderr io.Writer) int {
	switch cmd {
	case "add":
		_ = newAddFlagSet(stdout, cfg, nil, nil, nil, nil, nil, nil, nil, nil).Parse([]string{"--help"})
	case "list", "ls", "tree":
		_ = newListFlagSet(stdout, cfg, nil, nil, nil, nil, nil, nil, nil, nil).Parse([]string{"--help"})
	case "search", "find":
		_ = newSearchFlagSet(stdout, cfg, nil, nil, nil, nil, nil).Parse([]string{"--help"})
	case "history", "hist", "log":
		_ = newHistoryFlagSet(stdout, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).Parse([]string{"--help"})
	case "show", "inspect", "get":
		_ = newShowFlagSet(stdout, nil, nil).Parse([]string{"--help"})
	case "update", "edit":
		_ = newUpdateFlagSet(stdout, cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil).Parse([]string{"--help"})
	case "status":
		fmt.Fprintln(stdout, "Usage: todo status <id> <status>\n\nSet a todo's status.")
	case "done", "complete":
		fmt.Fprintln(stdout, "Usage: todo done <id>\n\nMark an active todo as completed.")
	case "reopen":
		fmt.Fprintln(stdout, "Usage: todo reopen <id>\n\nReopen a completed todo.")
	case "note":
		_ = newNoteFlagSet(stdout, nil).Parse([]string{"--help"})
	case "meta", "metadata":
		printMetaUsage(stdout)
	case "remove", "rm", "delete":
		_ = newRemoveFlagSet(stdout, nil, nil).Parse([]string{"--help"})
	case "restore":
		fmt.Fprintln(stdout, "Usage: todo restore <id>\n\nRestore a soft-deleted todo and its batch-deleted descendants.")
	case "config":
		fmt.Fprintln(stdout, "Usage: todo config\n\nDisplay resolved XDG config path and active statuses, priorities, and defaults.")
	case "version":
		fmt.Fprintln(stdout, "Usage: todo version [--json]\n\nPrint version and machine API capabilities.")
	case "machine":
		fmt.Fprintln(stdout, "Usage: todo [--db PATH] machine <capabilities|exec>\n\nVersioned JSON machine interface for programmatic integrations.")
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", cmd)
		return 2
	}
	return 0
}

func newFlagSet(name string, out io.Writer, usageText string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() {
		fmt.Fprintln(out, usageText)
		fs.PrintDefaults()
	}
	return fs
}

// reorderFlags moves flags before positional arguments so flags can appear anywhere on the command line.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags []string
	var pos []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			raw := strings.TrimPrefix(arg, "--")
			if raw == arg {
				raw = strings.TrimPrefix(arg, "-")
			}
			flagName := raw
			hasEq := false
			if eqIdx := strings.IndexByte(raw, '='); eqIdx >= 0 {
				flagName = raw[:eqIdx]
				hasEq = true
			}

			flags = append(flags, arg)
			f := fs.Lookup(flagName)
			if f != nil && !hasEq {
				isBool := false
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok {
					isBool = bf.IsBoolFlag()
				}
				if !isBool && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		} else {
			pos = append(pos, arg)
		}
	}

	out := make([]string, 0, len(flags)+len(pos))
	out = append(out, flags...)
	out = append(out, pos...)
	return out
}

func parseFlags(fs *flag.FlagSet, args []string) (map[string]bool, error) {
	reordered := reorderFlags(fs, args)
	if err := fs.Parse(reordered); err != nil {
		return nil, err
	}
	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited, nil
}

func parseID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid todo id %q (must be a positive integer)", raw)
	}
	return id, nil
}

func parsePositiveDepth(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("invalid depth %q (must be a positive integer)", raw)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return 0, fmt.Errorf("invalid depth %q (must be a positive integer)", raw)
		}
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return 0, fmt.Errorf("invalid depth %q (value out of range)", raw)
		}
		return 0, fmt.Errorf("invalid depth %q (must be a positive integer)", raw)
	}
	if n <= 0 {
		return 0, fmt.Errorf("invalid depth %q (must be a positive integer)", raw)
	}
	return n, nil
}

func newAddFlagSet(out io.Writer, cfg *config.Config, topic, desc, mode, priority, status, deadline *string, parentID *int64, pos *int) *flag.FlagSet {
	if cfg == nil {
		cfg = config.Default()
	}
	fs := newFlagSet("add", out, "Usage: todo add [options] [topic]")
	if topic == nil {
		topic = new(string)
	}
	if desc == nil {
		desc = new(string)
	}
	if mode == nil {
		mode = new(string)
	}
	if priority == nil {
		priority = new(string)
	}
	if status == nil {
		status = new(string)
	}
	if deadline == nil {
		deadline = new(string)
	}
	if parentID == nil {
		parentID = new(int64)
	}
	if pos == nil {
		pos = new(int)
	}
	fs.StringVar(topic, "topic", "", "todo topic/headline")
	fs.StringVar(topic, "t", "", "todo topic/headline (shorthand)")
	fs.StringVar(desc, "desc", "", "detailed description")
	fs.StringVar(desc, "d", "", "detailed description (shorthand)")
	fs.Int64Var(parentID, "parent", 0, "parent todo ID")
	fs.Int64Var(parentID, "p", 0, "parent todo ID (shorthand)")
	fs.StringVar(mode, "mode", cfg.DefaultChildMode(), "child ordering mode: 'list' or 'set'")
	fs.StringVar(mode, "m", cfg.DefaultChildMode(), "child ordering mode (shorthand)")
	fs.IntVar(pos, "pos", 0, "1-based position (only valid under a 'list' parent)")
	fs.StringVar(priority, "priority", cfg.DefaultPriority(), "priority: "+strings.Join(cfg.PriorityNames(), ", "))
	fs.StringVar(priority, "P", cfg.DefaultPriority(), "priority (shorthand)")
	fs.StringVar(status, "status", cfg.DefaultStatus(), "initial status: "+strings.Join(cfg.StatusNames(), ", "))
	fs.StringVar(status, "s", cfg.DefaultStatus(), "initial status (shorthand)")
	fs.StringVar(deadline, "deadline", "", "optional deadline (YYYY-MM-DD, YYYY-MM-DD HH:MM, or RFC3339)")
	fs.StringVar(deadline, "due", "", "optional deadline (alias for --deadline)")
	return fs
}

func runAdd(st *store.Store, cfg *config.Config, p *prompter, sty styler, args []string, stdout, stderr io.Writer) error {
	if p != nil && len(args) == 0 {
		return runAddInteractive(st, cfg, p, sty, stdout)
	}

	var topic, desc, mode, priority, status, deadline string
	var parentID int64
	var pos int
	fs := newAddFlagSet(stderr, cfg, &topic, &desc, &mode, &priority, &status, &deadline, &parentID, &pos)

	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	if !visited["topic"] && !visited["t"] {
		if fs.NArg() > 0 {
			topic = strings.Join(fs.Args(), " ")
		}
	} else if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}

	prio, err := cfg.ParsePriority(priority)
	if err != nil {
		return err
	}

	var parsedDeadline *time.Time
	if visited["deadline"] || visited["due"] {
		parsedDeadline, err = model.ParseDeadline(deadline)
		if err != nil {
			return err
		}
	}

	in := model.CreateInput{
		Topic:       topic,
		Description: desc,
		ChildMode:   mode,
		Priority:    prio,
		Status:      status,
		Deadline:    parsedDeadline,
	}
	if visited["parent"] || visited["p"] {
		if parentID <= 0 {
			return fmt.Errorf("parent id must be a positive integer")
		}
		in.ParentID = &parentID
	} else if rootID, scoped := st.SubtreeRoot(); scoped {
		r := rootID
		in.ParentID = &r
	}
	if visited["pos"] {
		in.Position = &pos
	}

	return createAndPrintTodo(st, cfg, sty, in, stdout)
}

func createAndPrintTodo(st *store.Store, cfg *config.Config, sty styler, in model.CreateInput, stdout io.Writer) error {
	created, err := st.Create(in)
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Created %s: %s (mode: %s", sty.todoID(created.ID), created.Topic, created.ChildMode)
	if created.Status != cfg.DefaultStatus() {
		fmt.Fprintf(stdout, ", status: %s", created.Status)
	}
	if created.ParentID != nil {
		fmt.Fprintf(stdout, ", parent: %s", sty.todoID(*created.ParentID))
	}
	if created.Position > 0 {
		fmt.Fprintf(stdout, ", pos: %d", created.Position)
	}
	if created.Deadline != nil {
		fmt.Fprintf(stdout, ", due: %s", model.FormatDeadline(*created.Deadline))
	}
	fmt.Fprintln(stdout, ")")
	return nil
}

func runAddInteractive(st *store.Store, cfg *config.Config, p *prompter, sty styler, stdout io.Writer) error {
	rootID, scoped := st.SubtreeRoot()
	todos, err := st.List(model.ListFilter{})
	if err != nil {
		return err
	}

	var parentID *int64
	var selectedParent *model.Todo
	if len(todos) > 0 {
		chosen, err := pickTodoFromSlice(p, cfg, "Select parent todo", todos, todoPickerConfig{
			IncludeRootOption: !scoped,
			ShowNewChildHint:  true,
			ShowModeInRow:     true,
			DefaultRoot:       !scoped,
		})
		if err != nil {
			return err
		}
		if chosen != nil {
			pid := chosen.ID
			parentID = &pid
			selectedParent = chosen
		}
		if p.useFzf {
			if selectedParent == nil {
				fmt.Fprintln(p.out, "Parent: (top-level root)")
			} else {
				byID, _, _ := buildTodoTree(todos)
				fmt.Fprintf(p.out, "Parent: %s [%s]\n", formatAncestorPath(selectedParent, byID), selectedParent.ChildMode)
			}
		}
	} else if scoped {
		r := rootID
		parentID = &r
	}

	topic, err := p.promptString("Topic", "", true)
	if err != nil {
		return err
	}
	desc, _, err := p.promptDescription("", false)
	if err != nil {
		return err
	}
	mode, err := p.promptChoice("Child mode", []string{model.ChildModeSet, model.ChildModeList}, cfg.DefaultChildMode())
	if err != nil {
		return err
	}
	prioName, err := p.promptChoice("Priority", cfg.PriorityNames(), cfg.DefaultPriority())
	if err != nil {
		return err
	}
	prioVal, err := cfg.ParsePriority(prioName)
	if err != nil {
		return err
	}

	status := cfg.DefaultStatus()
	if len(cfg.Statuses) > 2 {
		status, err = p.promptChoice("Status", cfg.StatusNames(), cfg.DefaultStatus())
		if err != nil {
			return err
		}
	}

	deadline, _, err := p.promptDeadline("")
	if err != nil {
		return err
	}

	var posPtr *int
	if selectedParent != nil && selectedParent.ChildMode == model.ChildModeList {
		children, err := st.ListChildren(selectedParent.ID, false)
		if err != nil {
			return err
		}
		maxPos := len(children) + 1
		pos, err := p.promptPosition("Position", maxPos, maxPos)
		if err != nil {
			return err
		}
		posPtr = &pos
	}

	in := model.CreateInput{
		Topic:       topic,
		Description: desc,
		ParentID:    parentID,
		ChildMode:   mode,
		Position:    posPtr,
		Priority:    prioVal,
		Status:      status,
		Deadline:    deadline,
	}
	return createAndPrintTodo(st, cfg, sty, in, stdout)
}

func pickTodo(st *store.Store, cfg *config.Config, p *prompter, title string, filter model.ListFilter, pred func(*model.Todo) bool) (*model.Todo, error) {
	todos, err := st.List(filter)
	if err != nil {
		return nil, err
	}
	return pickTodoFromSlice(p, cfg, title, todos, todoPickerConfig{
		Selectable: pred,
	})
}

func newListFlagSet(out io.Writer, cfg *config.Config, parentID *int64, depth, status, search, color *string, includeDeleted, onlyDeleted, overdue *bool) *flag.FlagSet {
	if cfg == nil {
		cfg = config.Default()
	}
	fs := newFlagSet("list", out, "Usage: todo list [options]")
	if parentID == nil {
		parentID = new(int64)
	}
	if depth == nil {
		depth = new(string)
	}
	if status == nil {
		status = new(string)
	}
	if search == nil {
		search = new(string)
	}
	if color == nil {
		color = new(string)
	}
	if includeDeleted == nil {
		includeDeleted = new(bool)
	}
	if onlyDeleted == nil {
		onlyDeleted = new(bool)
	}
	if overdue == nil {
		overdue = new(bool)
	}
	fs.Int64Var(parentID, "parent", 0, "show subtree rooted at parent ID")
	fs.Int64Var(parentID, "p", 0, "show subtree rooted at parent ID (shorthand)")
	fs.StringVar(depth, "depth", "", "maximum hierarchy depth to display (positive integer; with --parent shows descendants up to N levels below parent, without --parent depth 1 shows top-level items)")
	fs.StringVar(depth, "d", "", "maximum hierarchy depth to display (shorthand)")
	fs.StringVar(status, "status", "all", "filter by status: all, "+strings.Join(cfg.StatusNames(), ", "))
	fs.StringVar(status, "s", "all", "filter by status (shorthand)")
	fs.StringVar(search, "search", "", "filter by query across topics, descriptions, and notes")
	fs.StringVar(search, "q", "", "filter by query across topics, descriptions, and notes (shorthand)")
	fs.StringVar(color, "color", string(colorAuto), "colorize output: auto, always, or never")
	fs.BoolVar(includeDeleted, "deleted", false, "include soft-deleted todos")
	fs.BoolVar(onlyDeleted, "only-deleted", false, "show only soft-deleted todos")
	fs.BoolVar(overdue, "overdue", false, "show only open todos past their deadline")
	fs.BoolVar(overdue, "o", false, "show only open todos past their deadline (shorthand)")
	return fs
}

func newSearchFlagSet(out io.Writer, cfg *config.Config, parentID *int64, status, color *string, includeDeleted, onlyDeleted *bool) *flag.FlagSet {
	if cfg == nil {
		cfg = config.Default()
	}
	fs := newFlagSet("search", out, "Usage: todo search [options] <query...>")
	if parentID == nil {
		parentID = new(int64)
	}
	if status == nil {
		status = new(string)
	}
	if color == nil {
		color = new(string)
	}
	if includeDeleted == nil {
		includeDeleted = new(bool)
	}
	if onlyDeleted == nil {
		onlyDeleted = new(bool)
	}
	fs.Int64Var(parentID, "parent", 0, "search within subtree rooted at parent ID")
	fs.Int64Var(parentID, "p", 0, "search within subtree rooted at parent ID (shorthand)")
	fs.StringVar(status, "status", "all", "filter by status: all, "+strings.Join(cfg.StatusNames(), ", "))
	fs.StringVar(status, "s", "all", "filter by status (shorthand)")
	fs.StringVar(color, "color", string(colorAuto), "colorize output: auto, always, or never")
	fs.BoolVar(includeDeleted, "deleted", false, "include soft-deleted todos")
	fs.BoolVar(onlyDeleted, "only-deleted", false, "show only soft-deleted todos")
	return fs
}

func buildTodoTree(todos []*model.Todo) (map[int64]*model.Todo, map[int64][]*model.Todo, []*model.Todo) {
	byID := make(map[int64]*model.Todo, len(todos))
	for _, t := range todos {
		byID[t.ID] = t
	}

	childrenMap := make(map[int64][]*model.Todo)
	var roots []*model.Todo
	for _, t := range todos {
		if t.ParentID != nil {
			if _, ok := byID[*t.ParentID]; ok {
				childrenMap[*t.ParentID] = append(childrenMap[*t.ParentID], t)
				continue
			}
		}
		roots = append(roots, t)
	}

	sortTodoSlice(roots, model.ChildModeSet)
	for pid, children := range childrenMap {
		parentMode := model.ChildModeSet
		if p, ok := byID[pid]; ok {
			parentMode = p.ChildMode
		}
		sortTodoSlice(children, parentMode)
		childrenMap[pid] = children
	}
	return byID, childrenMap, roots
}

func runList(st *store.Store, cfg *config.Config, globalColor colorMode, args []string, stdout, stderr io.Writer) error {
	var parentID int64
	var depthRaw, status, searchQuery, colorRaw string
	var includeDeleted, onlyDeleted, overdueOnly bool
	fs := newListFlagSet(stderr, cfg, &parentID, &depthRaw, &status, &searchQuery, &colorRaw, &includeDeleted, &onlyDeleted, &overdueOnly)

	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	effectiveColor := globalColor
	if visited["color"] {
		effectiveColor, err = parseColorMode(colorRaw)
		if err != nil {
			return err
		}
	}
	sty := newStyler(effectiveColor, stdout)

	var maxDepth int
	hasDepth := visited["depth"] || visited["d"]
	if hasDepth {
		maxDepth, err = parsePositiveDepth(depthRaw)
		if err != nil {
			return err
		}
	}

	status = strings.ToLower(strings.TrimSpace(status))
	if status != "all" {
		if err := cfg.ValidateStatus(status); err != nil {
			return fmt.Errorf("invalid status filter %q (must be all, %s)", status, strings.Join(cfg.StatusNames(), ", "))
		}
	}

	filter := model.ListFilter{
		IncludeDeleted: includeDeleted,
		OnlyDeleted:    onlyDeleted,
	}
	todos, err := st.List(filter)
	if err != nil {
		return err
	}

	byID, childrenMap, roots := buildTodoTree(todos)

	if visited["parent"] || visited["p"] {
		if parentID <= 0 {
			return fmt.Errorf("parent id must be a positive integer")
		}
		root, ok := byID[parentID]
		if !ok {
			if _, err := st.Get(parentID); err != nil {
				return err
			}
			return fmt.Errorf("todo #%d is not visible with the current delete filter", parentID)
		}
		if hasDepth {
			roots = childrenMap[parentID]
		} else {
			roots = []*model.Todo{root}
		}
	}

	if hasDepth {
		limitTreeDepth(roots, childrenMap, maxDepth-1)
	}

	if (visited["search"] || visited["q"]) && strings.TrimSpace(searchQuery) == "" {
		return fmt.Errorf("search query cannot be empty")
	}
	var searchMatches map[int64]*model.SearchMatch
	trimmedQuery := strings.TrimSpace(searchQuery)
	if trimmedQuery != "" {
		searchMatches, err = st.Search(trimmedQuery, filter)
		if err != nil {
			return err
		}
		roots = filterTreeByPredicate(roots, childrenMap, func(t *model.Todo) bool {
			return searchMatches[t.ID] != nil
		})
	}

	if status != "all" {
		roots = filterTreeByPredicate(roots, childrenMap, func(t *model.Todo) bool {
			return t.Status == status
		})
	}

	if overdueOnly {
		now := time.Now()
		roots = filterTreeByPredicate(roots, childrenMap, func(t *model.Todo) bool {
			return !cfg.IsDoneStatus(t.Status) && t.Deadline != nil && model.IsOverdue(*t.Deadline, now)
		})
	}

	if len(roots) == 0 {
		fmt.Fprintln(stdout, "No todos found.")
		return nil
	}

	noteSummaries, err := st.NoteSummaries()
	if err != nil {
		return err
	}

	for _, r := range roots {
		var ns *model.NoteSummary
		if summary, ok := noteSummaries[r.ID]; ok {
			s := summary
			ns = &s
		}
		topicQuery := ""
		if searchMatches != nil && searchMatches[r.ID] != nil && searchMatches[r.ID].MatchedTopic {
			topicQuery = trimmedQuery
		}
		line := formatTodoLineWithStyle(r, cfg, "", len(childrenMap[r.ID]) > 0, ns, sty, topicQuery)
		fmt.Fprintln(stdout, line)
		renderChildren(stdout, r, cfg, childrenMap, noteSummaries, searchMatches, false, trimmedQuery, "", sty)
	}
	return nil
}

func runSearch(st *store.Store, cfg *config.Config, globalColor colorMode, args []string, stdout, stderr io.Writer) error {
	var parentID int64
	var status, colorRaw string
	var includeDeleted, onlyDeleted bool
	fs := newSearchFlagSet(stderr, cfg, &parentID, &status, &colorRaw, &includeDeleted, &onlyDeleted)

	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	effectiveColor := globalColor
	if visited["color"] {
		effectiveColor, err = parseColorMode(colorRaw)
		if err != nil {
			return err
		}
	}
	sty := newStyler(effectiveColor, stdout)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return fmt.Errorf("usage: todo search [options] <query...>")
	}

	status = strings.ToLower(strings.TrimSpace(status))
	if status != "all" {
		if err := cfg.ValidateStatus(status); err != nil {
			return fmt.Errorf("invalid status filter %q (must be all, %s)", status, strings.Join(cfg.StatusNames(), ", "))
		}
	}

	filter := model.ListFilter{
		IncludeDeleted: includeDeleted,
		OnlyDeleted:    onlyDeleted,
	}
	matches, err := st.Search(query, filter)
	if err != nil {
		return err
	}

	todos, err := st.List(filter)
	if err != nil {
		return err
	}
	byID, childrenMap, roots := buildTodoTree(todos)

	if visited["parent"] || visited["p"] {
		if parentID <= 0 {
			return fmt.Errorf("parent id must be a positive integer")
		}
		root, ok := byID[parentID]
		if !ok {
			if _, err := st.Get(parentID); err != nil {
				return err
			}
			return fmt.Errorf("todo #%d is not visible with the current delete filter", parentID)
		}
		roots = []*model.Todo{root}
	}

	roots = filterTreeByPredicate(roots, childrenMap, func(t *model.Todo) bool {
		if matches[t.ID] == nil {
			return false
		}
		return status == "all" || t.Status == status
	})

	if len(roots) == 0 {
		fmt.Fprintln(stdout, "No matching todos found.")
		return nil
	}

	noteSummaries, err := st.NoteSummaries()
	if err != nil {
		return err
	}

	for _, r := range roots {
		var ns *model.NoteSummary
		if summary, ok := noteSummaries[r.ID]; ok {
			s := summary
			ns = &s
		}
		topicQuery := ""
		if matches[r.ID] != nil && matches[r.ID].MatchedTopic {
			topicQuery = query
		}
		line := formatTodoLineWithStyle(r, cfg, "", len(childrenMap[r.ID]) > 0, ns, sty, topicQuery)
		fmt.Fprintln(stdout, line)
		printMatchContext(stdout, r, matches[r.ID], query, "  ", sty)
		renderChildren(stdout, r, cfg, childrenMap, noteSummaries, matches, true, query, "", sty)
	}
	return nil
}

func sortTodoSlice(items []*model.Todo, parentMode string) {
	sort.Slice(items, func(i, j int) bool {
		if parentMode == model.ChildModeList {
			if items[i].Position != items[j].Position {
				return items[i].Position < items[j].Position
			}
		}
		return items[i].ID < items[j].ID
	})
}

func limitTreeDepth(roots []*model.Todo, childrenMap map[int64][]*model.Todo, maxChildLevels int) {
	if maxChildLevels < 0 {
		return
	}
	seen := make(map[int64]bool)
	var prune func(node *model.Todo, level int)
	prune = func(node *model.Todo, level int) {
		if seen[node.ID] {
			return
		}
		seen[node.ID] = true
		if level >= maxChildLevels {
			childrenMap[node.ID] = nil
			return
		}
		for _, child := range childrenMap[node.ID] {
			prune(child, level+1)
		}
	}
	for _, r := range roots {
		prune(r, 0)
	}
}

func filterTreeByPredicate(roots []*model.Todo, childrenMap map[int64][]*model.Todo, pred func(*model.Todo) bool) []*model.Todo {
	var keepSubtree func(node *model.Todo) bool
	keepSubtree = func(node *model.Todo) bool {
		children := childrenMap[node.ID]
		var kept []*model.Todo
		for _, c := range children {
			if keepSubtree(c) {
				kept = append(kept, c)
			}
		}
		childrenMap[node.ID] = kept
		return pred(node) || len(kept) > 0
	}

	var keptRoots []*model.Todo
	for _, r := range roots {
		if keepSubtree(r) {
			keptRoots = append(keptRoots, r)
		}
	}
	return keptRoots
}

func renderChildren(w io.Writer, parent *model.Todo, cfg *config.Config, childrenMap map[int64][]*model.Todo, noteSummaries map[int64]model.NoteSummary, matches map[int64]*model.SearchMatch, showMatchContext bool, query, prefix string, sty styler) {
	children := childrenMap[parent.ID]
	for i, child := range children {
		isFirst := i == 0
		isLast := i == len(children)-1

		var connector, nextPrefix, itemPrefix string
		if parent.ChildMode == model.ChildModeList {
			if len(children) == 1 {
				connector = "└── "
				nextPrefix = prefix + "    "
			} else if isFirst {
				connector = "└─┬ "
				nextPrefix = prefix + "  │ "
			} else if isLast {
				connector = "  └ "
				nextPrefix = prefix + "    "
			} else {
				connector = "  │ "
				nextPrefix = prefix + "  │ "
			}

			pos := child.Position
			if pos <= 0 {
				pos = i + 1
			}
			itemPrefix = fmt.Sprintf("%d. ", pos)
		} else {
			connector = "├── "
			nextPrefix = prefix + "│   "
			if isLast {
				connector = "└── "
				nextPrefix = prefix + "    "
			}
			itemPrefix = "- "
		}

		hasGrandchildren := len(childrenMap[child.ID]) > 0
		var ns *model.NoteSummary
		if summary, ok := noteSummaries[child.ID]; ok {
			s := summary
			ns = &s
		}
		topicQuery := ""
		if matches != nil && matches[child.ID] != nil && matches[child.ID].MatchedTopic {
			topicQuery = query
		}
		line := formatTodoLineWithStyle(child, cfg, itemPrefix, hasGrandchildren, ns, sty, topicQuery)
		fmt.Fprintf(w, "%s%s%s\n", prefix, connector, line)
		if showMatchContext && matches != nil {
			printMatchContext(w, child, matches[child.ID], query, nextPrefix+"  ", sty)
		}
		renderChildren(w, child, cfg, childrenMap, noteSummaries, matches, showMatchContext, query, nextPrefix, sty)
	}
}

func printMatchContext(w io.Writer, todo *model.Todo, match *model.SearchMatch, query, indent string, sty styler) {
	if match == nil {
		return
	}
	if match.MatchedDescription {
		fmt.Fprintf(w, "%smatch (desc): %s\n", indent, sty.highlightMatches(snippetAround(todo.Description, query, 72), query))
	}
	for _, n := range match.MatchedNotes {
		fmt.Fprintf(w, "%smatch (note %s): %s\n", indent, n.CreatedAt.UTC().Format("2006-01-02"), sty.highlightMatches(snippetAround(n.Content, query, 72), query))
	}
}

func snippetAround(text, query string, maxLen int) string {
	clean := strings.Join(strings.Fields(text), " ")
	runes := []rune(clean)
	if len(runes) <= maxLen {
		return clean
	}

	lowerClean := strings.ToLower(clean)
	lowerQuery := strings.ToLower(strings.TrimSpace(query))
	byteIdx := strings.Index(lowerClean, lowerQuery)
	runeIdx := 0
	if byteIdx > 0 {
		runeIdx = len([]rune(lowerClean[:byteIdx]))
	}

	queryRunes := len([]rune(lowerQuery))
	start := runeIdx - (maxLen-queryRunes)/2
	if start < 0 {
		start = 0
	}
	end := start + maxLen
	if end > len(runes) {
		end = len(runes)
		if end-maxLen > 0 {
			start = end - maxLen
		} else {
			start = 0
		}
	}

	var b strings.Builder
	if start > 0 {
		b.WriteString("...")
	}
	b.WriteString(string(runes[start:end]))
	if end < len(runes) {
		b.WriteString("...")
	}
	return b.String()
}

func formatTodoLine(t *model.Todo, cfg *config.Config, itemPrefix string, hasChildren bool, noteSummary *model.NoteSummary) string {
	return formatTodoLineWithStyle(t, cfg, itemPrefix, hasChildren, noteSummary, styler{}, "")
}

func formatTodoLineWithStyle(t *model.Todo, cfg *config.Config, itemPrefix string, hasChildren bool, noteSummary *model.NoteSummary, sty styler, highlightQuery string) string {
	if cfg == nil {
		cfg = config.Default()
	}
	box := cfg.StatusSymbol(t.Status)

	var b strings.Builder
	b.WriteString(itemPrefix)
	b.WriteString(box)
	topicText := t.Topic
	if highlightQuery != "" {
		topicText = sty.highlightMatches(topicText, highlightQuery)
	}
	fmt.Fprintf(&b, " %s %s", sty.todoID(t.ID), topicText)

	if t.Status != cfg.DefaultStatus() && t.Status != cfg.DoneStatus() {
		fmt.Fprintf(&b, " (%s)", t.Status)
	}
	if hasChildren || t.ChildMode == model.ChildModeList {
		fmt.Fprintf(&b, " [%s]", t.ChildMode)
	}
	if label := cfg.PriorityLabel(t.Priority); label != "" {
		fmt.Fprintf(&b, " (%s)", label)
	}
	if t.Deadline != nil {
		dueStr := model.FormatDeadline(*t.Deadline)
		if !cfg.IsDoneStatus(t.Status) && model.IsOverdue(*t.Deadline, time.Now()) {
			fmt.Fprintf(&b, " [due %s OVERDUE]", dueStr)
		} else {
			fmt.Fprintf(&b, " [due %s]", dueStr)
		}
	}
	if noteSummary != nil && noteSummary.Count > 0 {
		noun := "notes"
		if noteSummary.Count == 1 {
			noun = "note"
		}
		fmt.Fprintf(&b, " [%d %s, last %s]", noteSummary.Count, noun, noteSummary.LastNoteAt.UTC().Format("2006-01-02"))
	}
	if t.DeletedAt != nil {
		b.WriteString(" [deleted]")
	}
	return b.String()
}

func newShowFlagSet(out io.Writer, color *string, includeDeleted *bool) *flag.FlagSet {
	fs := newFlagSet("show", out, "Usage: todo show [options] <id>")
	if color == nil {
		color = new(string)
	}
	if includeDeleted == nil {
		includeDeleted = new(bool)
	}
	fs.StringVar(color, "color", string(colorAuto), "colorize output: auto, always, or never")
	fs.BoolVar(includeDeleted, "deleted", false, "allow inspecting a soft-deleted todo")
	return fs
}

func runShow(st *store.Store, cfg *config.Config, p *prompter, globalColor colorMode, args []string, stdout, stderr io.Writer) error {
	var colorRaw string
	var includeDeleted bool
	fs := newShowFlagSet(stderr, &colorRaw, &includeDeleted)
	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	effectiveColor := globalColor
	if visited["color"] {
		effectiveColor, err = parseColorMode(colorRaw)
		if err != nil {
			return err
		}
	}
	sty := newStyler(effectiveColor, stdout)
	var id int64
	if fs.NArg() == 0 && p != nil {
		picked, err := pickTodo(st, cfg, p, "Select todo to inspect", model.ListFilter{IncludeDeleted: includeDeleted}, nil)
		if err != nil {
			return err
		}
		id = picked.ID
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo show [--deleted] <id>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	todo, err := st.Get(id)
	if err != nil {
		return err
	}
	if todo.DeletedAt != nil && !includeDeleted {
		return fmt.Errorf("todo #%d is soft-deleted (pass --deleted to inspect)", id)
	}

	rootID, scoped := st.SubtreeRoot()
	isScopeRoot := scoped && todo.ID == rootID

	var parent *model.Todo
	if todo.ParentID != nil && !isScopeRoot {
		parent, err = st.Get(*todo.ParentID)
		if err != nil {
			parent = nil
		}
	}

	children, err := st.ListChildren(id, includeDeleted)
	if err != nil {
		return err
	}
	notes, err := st.ListNotes(id)
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "ID:          %s\n", sty.todoID(todo.ID))
	fmt.Fprintf(stdout, "Topic:       %s\n", todo.Topic)
	if todo.CompletedAt != nil {
		fmt.Fprintf(stdout, "Status:      %s (completed %s)\n", todo.Status, formatDisplayTime(*todo.CompletedAt))
	} else {
		fmt.Fprintf(stdout, "Status:      %s\n", todo.Status)
	}

	prio := cfg.PriorityLabel(todo.Priority)
	if prio == "" {
		prio = "none"
	}
	fmt.Fprintf(stdout, "Priority:    %s\n", prio)

	if isScopeRoot {
		fmt.Fprintln(stdout, "Parent:      none (subtree root)")
	} else if todo.ParentID != nil {
		if parent != nil {
			fmt.Fprintf(stdout, "Parent:      %s (%s)\n", sty.todoID(parent.ID), parent.Topic)
		} else {
			fmt.Fprintf(stdout, "Parent:      %s\n", sty.todoID(*todo.ParentID))
		}
	} else {
		fmt.Fprintln(stdout, "Parent:      none (root)")
	}

	fmt.Fprintf(stdout, "Child Mode:  %s\n", todo.ChildMode)
	if !isScopeRoot && ((parent != nil && parent.ChildMode == model.ChildModeList) || todo.Position > 0) {
		fmt.Fprintf(stdout, "Position:    %d\n", todo.Position)
	}
	if todo.Deadline != nil {
		dueStr := model.FormatDeadline(*todo.Deadline)
		if !cfg.IsDoneStatus(todo.Status) && model.IsOverdue(*todo.Deadline, time.Now()) {
			fmt.Fprintf(stdout, "Deadline:    %s (overdue)\n", dueStr)
		} else {
			fmt.Fprintf(stdout, "Deadline:    %s\n", dueStr)
		}
	} else {
		fmt.Fprintln(stdout, "Deadline:    none")
	}
	fmt.Fprintf(stdout, "Created:     %s\n", formatDisplayTime(todo.CreatedAt))
	fmt.Fprintf(stdout, "Updated:     %s\n", formatDisplayTime(todo.UpdatedAt))
	if todo.DeletedAt != nil {
		fmt.Fprintf(stdout, "Deleted:     %s\n", formatDisplayTime(*todo.DeletedAt))
	}
	if len(notes) > 0 {
		fmt.Fprintf(stdout, "Note Count:  %d (last %s)\n", len(notes), formatDisplayTime(notes[len(notes)-1].CreatedAt))
	} else {
		fmt.Fprintln(stdout, "Note Count:  0")
	}

	if todo.Description != "" {
		fmt.Fprintf(stdout, "Description:\n  %s\n", strings.ReplaceAll(todo.Description, "\n", "\n  "))
	} else {
		fmt.Fprintln(stdout, "Description: (none)")
	}

	fmt.Fprintf(stdout, "Children (%s):\n", todo.ChildMode)
	if len(children) == 0 {
		fmt.Fprintln(stdout, "  (none)")
	} else {
		for i, c := range children {
			prefix := "- "
			if todo.ChildMode == model.ChildModeList {
				pos := c.Position
				if pos <= 0 {
					pos = i + 1
				}
				prefix = fmt.Sprintf("%d. ", pos)
			}
			fmt.Fprintf(stdout, "  %s\n", formatTodoLineWithStyle(c, cfg, prefix, false, nil, sty, ""))
		}
	}

	fmt.Fprintf(stdout, "\nNotes (%d):\n", len(notes))
	if len(notes) == 0 {
		fmt.Fprintln(stdout, "  (none)")
	} else {
		for _, n := range notes {
			content := strings.ReplaceAll(n.Content, "\n", "\n    ")
			fmt.Fprintf(stdout, "  [%s] %s\n", formatDisplayTime(n.CreatedAt), content)
		}
	}

	return nil
}

func formatDisplayTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func newUpdateFlagSet(out io.Writer, cfg *config.Config, topic, desc, mode, priority, status, deadline *string, parentID *int64, root, clearDeadline *bool, pos *int) *flag.FlagSet {
	if cfg == nil {
		cfg = config.Default()
	}
	fs := newFlagSet("update", out, "Usage: todo update <id> [options]")
	if topic == nil {
		topic = new(string)
	}
	if desc == nil {
		desc = new(string)
	}
	if mode == nil {
		mode = new(string)
	}
	if priority == nil {
		priority = new(string)
	}
	if status == nil {
		status = new(string)
	}
	if deadline == nil {
		deadline = new(string)
	}
	if parentID == nil {
		parentID = new(int64)
	}
	if root == nil {
		root = new(bool)
	}
	if clearDeadline == nil {
		clearDeadline = new(bool)
	}
	if pos == nil {
		pos = new(int)
	}
	fs.StringVar(topic, "topic", "", "new topic")
	fs.StringVar(topic, "t", "", "new topic (shorthand)")
	fs.StringVar(desc, "desc", "", "new description (pass \"\" to clear)")
	fs.StringVar(desc, "d", "", "new description (shorthand)")
	fs.StringVar(mode, "mode", "", "new child ordering mode: 'list' or 'set'")
	fs.StringVar(mode, "m", "", "new child ordering mode (shorthand)")
	fs.Int64Var(parentID, "parent", 0, "new parent todo ID")
	fs.Int64Var(parentID, "p", 0, "new parent todo ID (shorthand)")
	fs.BoolVar(root, "root", false, "move todo to top-level (clear parent)")
	fs.IntVar(pos, "pos", 0, "new 1-based position (under a 'list' parent)")
	fs.StringVar(priority, "priority", "", "new priority: "+strings.Join(cfg.PriorityNames(), ", "))
	fs.StringVar(priority, "P", "", "new priority (shorthand)")
	fs.StringVar(status, "status", "", "new status: "+strings.Join(cfg.StatusNames(), ", "))
	fs.StringVar(status, "s", "", "new status (shorthand)")
	fs.StringVar(deadline, "deadline", "", "new deadline (YYYY-MM-DD, YYYY-MM-DD HH:MM, RFC3339, or none)")
	fs.StringVar(deadline, "due", "", "new deadline (alias for --deadline)")
	fs.BoolVar(clearDeadline, "clear-deadline", false, "clear the deadline")
	return fs
}

func runUpdate(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	var topic, desc, mode, priority, status, deadline string
	var parentID int64
	var root, clearDeadline bool
	var pos int
	fs := newUpdateFlagSet(stderr, cfg, &topic, &desc, &mode, &priority, &status, &deadline, &parentID, &root, &clearDeadline, &pos)

	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	var id int64
	if fs.NArg() == 0 && p != nil {
		picked, err := pickTodo(st, cfg, p, "Select todo to update", model.ListFilter{}, nil)
		if err != nil {
			return err
		}
		id = picked.ID
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo update <id> [options]")
		}
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	if len(visited) == 0 {
		if p == nil {
			return fmt.Errorf("no update flags provided")
		}
		return runUpdateInteractive(st, cfg, p, id, stdout)
	}
	if (visited["parent"] || visited["p"]) && root {
		return fmt.Errorf("cannot specify both --parent and --root")
	}
	if (visited["deadline"] || visited["due"]) && clearDeadline {
		return fmt.Errorf("cannot specify both --deadline and --clear-deadline")
	}

	var in model.UpdateInput
	if visited["topic"] || visited["t"] {
		in.Topic = &topic
	}
	if visited["desc"] || visited["d"] {
		in.Description = &desc
	}
	if visited["mode"] || visited["m"] {
		in.ChildMode = &mode
	}
	if visited["parent"] || visited["p"] {
		if parentID <= 0 {
			return fmt.Errorf("parent id must be a positive integer")
		}
		in.SetParent = true
		in.ParentID = &parentID
	} else if root {
		in.SetParent = true
		in.ParentID = nil
	}
	if visited["pos"] {
		in.Position = &pos
	}
	if visited["priority"] || visited["P"] {
		pVal, err := cfg.ParsePriority(priority)
		if err != nil {
			return err
		}
		in.Priority = &pVal
	}
	if visited["status"] || visited["s"] {
		if err := cfg.ValidateStatus(status); err != nil {
			return err
		}
		in.Status = &status
	}
	if clearDeadline {
		in.SetDeadline = true
		in.Deadline = nil
	} else if visited["deadline"] || visited["due"] {
		dl, err := model.ParseDeadline(deadline)
		if err != nil {
			return err
		}
		in.SetDeadline = true
		in.Deadline = dl
	}

	updated, err := st.Update(id, in)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Updated #%d: %s\n", updated.ID, updated.Topic)
	return nil
}

func runUpdateInteractive(st *store.Store, cfg *config.Config, p *prompter, id int64, stdout io.Writer) error {
	todo, err := st.Get(id)
	if err != nil {
		return err
	}
	if todo.DeletedAt != nil {
		return store.ErrDeleted
	}

	var in model.UpdateInput

	newTopic, err := p.promptString("Topic", todo.Topic, true)
	if err != nil {
		return err
	}
	if newTopic != todo.Topic {
		in.Topic = &newTopic
	}

	newDesc, descChanged, err := p.promptDescription(todo.Description, true)
	if err != nil {
		return err
	}
	if descChanged {
		in.Description = &newDesc
	}

	newStatus, err := p.promptChoice("Status", cfg.StatusNames(), todo.Status)
	if err != nil {
		return err
	}
	if newStatus != todo.Status {
		in.Status = &newStatus
	}

	curPrio := cfg.PriorityLabel(todo.Priority)
	if curPrio == "" {
		curPrio = cfg.DefaultPriority()
	}
	newPrioName, err := p.promptChoice("Priority", cfg.PriorityNames(), curPrio)
	if err != nil {
		return err
	}
	newPrioVal, err := cfg.ParsePriority(newPrioName)
	if err != nil {
		return err
	}
	if newPrioVal != todo.Priority {
		in.Priority = &newPrioVal
	}

	curDue := ""
	if todo.Deadline != nil {
		curDue = model.FormatDeadline(*todo.Deadline)
	}
	newDue, dueChanged, err := p.promptDeadline(curDue)
	if err != nil {
		return err
	}
	if dueChanged {
		in.SetDeadline = true
		in.Deadline = newDue
	}

	newMode, err := p.promptChoice("Child mode", []string{model.ChildModeSet, model.ChildModeList}, todo.ChildMode)
	if err != nil {
		return err
	}
	if newMode != todo.ChildMode {
		in.ChildMode = &newMode
	}

	rootID, scoped := st.SubtreeRoot()
	isScopeRoot := scoped && todo.ID == rootID

	effParentID := todo.ParentID
	if !isScopeRoot {
		parentChoices := []string{"keep", "pick"}
		if !scoped && todo.ParentID != nil {
			parentChoices = append(parentChoices, "root")
		}
		parentAction, err := p.promptChoice("Parent", parentChoices, "keep")
		if err != nil {
			return err
		}
		switch parentAction {
		case "root":
			in.SetParent = true
			in.ParentID = nil
			effParentID = nil
		case "pick":
			todos, err := st.List(model.ListFilter{})
			if err != nil {
				return err
			}
			chosen, err := pickTodoFromSlice(p, cfg, "Select new parent", todos, todoPickerConfig{
				IncludeRootOption: !scoped,
				ShowNewChildHint:  true,
				ShowModeInRow:     true,
				DefaultRoot:       !scoped,
				Selectable: func(t *model.Todo) bool {
					return t.ID != todo.ID
				},
			})
			if err != nil {
				return err
			}
			in.SetParent = true
			if chosen == nil {
				in.ParentID = nil
				effParentID = nil
			} else {
				pid := chosen.ID
				in.ParentID = &pid
				effParentID = &pid
			}
		}
	}

	if !isScopeRoot && effParentID != nil {
		parent, err := st.Get(*effParentID)
		if err == nil && parent.ChildMode == model.ChildModeList {
			children, err := st.ListChildren(parent.ID, false)
			if err != nil {
				return err
			}
			if in.SetParent {
				maxPos := len(children) + 1
				newPos, err := p.promptPosition("Position", maxPos, maxPos)
				if err != nil {
					return err
				}
				in.Position = &newPos
			} else if len(children) > 1 {
				defaultPos := todo.Position
				if defaultPos < 1 || defaultPos > len(children) {
					defaultPos = len(children)
				}
				newPos, err := p.promptPosition("Position", len(children), defaultPos)
				if err != nil {
					return err
				}
				if newPos != todo.Position {
					in.Position = &newPos
				}
			}
		}
	}

	if in.Topic == nil && in.Description == nil && in.ChildMode == nil && !in.SetParent &&
		in.Position == nil && in.Priority == nil && in.Status == nil && !in.SetDeadline {
		fmt.Fprintln(stdout, "No changes made.")
		return nil
	}

	updated, err := st.Update(id, in)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Updated #%d: %s\n", updated.ID, updated.Topic)
	return nil
}

func runStatus(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("status", stderr, "Usage: todo status <id> <status>")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}

	var id int64
	var newStatus string
	if p != nil && fs.NArg() == 0 {
		picked, err := pickTodo(st, cfg, p, "Select todo to update status", model.ListFilter{}, nil)
		if err != nil {
			return err
		}
		id = picked.ID
		newStatus, err = p.promptChoice("Status", cfg.StatusNames(), picked.Status)
		if err != nil {
			return err
		}
	} else if p != nil && fs.NArg() == 1 {
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
		todo, err := st.Get(id)
		if err != nil {
			return err
		}
		newStatus, err = p.promptChoice("Status", cfg.StatusNames(), todo.Status)
		if err != nil {
			return err
		}
	} else {
		if fs.NArg() != 2 {
			return fmt.Errorf("usage: todo status <id> <status>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
		newStatus = strings.ToLower(strings.TrimSpace(fs.Arg(1)))
		if err := cfg.ValidateStatus(newStatus); err != nil {
			return err
		}
	}

	updated, err := st.Update(id, model.UpdateInput{Status: &newStatus})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Updated #%d status to %s: %s\n", updated.ID, updated.Status, updated.Topic)
	return nil
}

func runConfig(cfg *config.Config, dbPath string, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("config", stderr, "Usage: todo config")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: todo config")
	}

	source := cfg.SourcePath
	if source == "" {
		source = "(none)"
	}
	state := "built-in defaults (file not found)"
	if cfg.LoadedFromFile {
		state = "loaded from file"
	}
	fmt.Fprintf(stdout, "Config File:        %s (%s)\n", source, state)
	fmt.Fprintf(stdout, "Database Path:      %s\n", dbPath)
	fmt.Fprintf(stdout, "Default Child Mode: %s\n", cfg.DefaultChildMode())
	fmt.Fprintf(stdout, "Default Status:     %s\n", cfg.DefaultStatus())
	fmt.Fprintf(stdout, "Done Status:        %s\n", cfg.DoneStatus())
	fmt.Fprintf(stdout, "Default Priority:   %s\n", cfg.DefaultPriority())

	fmt.Fprintln(stdout, "Statuses:")
	for _, s := range cfg.Statuses {
		kind := "open"
		if s.Done {
			kind = "done"
		}
		fmt.Fprintf(stdout, "  %-14s %s (%s)\n", s.Name, s.Symbol, kind)
	}

	fmt.Fprintln(stdout, "Priorities:")
	for _, p := range cfg.Priorities {
		if len(p.Aliases) > 0 {
			fmt.Fprintf(stdout, "  %d: %s (aliases: %s)\n", p.Value, p.Name, strings.Join(p.Aliases, ", "))
		} else {
			fmt.Fprintf(stdout, "  %d: %s\n", p.Value, p.Name)
		}
	}
	return nil
}

func runDone(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("done", stderr, "Usage: todo done <id>")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	var id int64
	if fs.NArg() == 0 && p != nil {
		picked, err := pickTodo(st, cfg, p, "Select todo to mark done", model.ListFilter{}, func(t *model.Todo) bool {
			return !cfg.IsDoneStatus(t.Status)
		})
		if err != nil {
			return err
		}
		id = picked.ID
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo done <id>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	todo, changed, err := st.MarkDone(id)
	if err != nil {
		return err
	}
	if !changed {
		fmt.Fprintf(stdout, "Todo #%d is already done: %s\n", todo.ID, todo.Topic)
		return nil
	}
	fmt.Fprintf(stdout, "Marked #%d done: %s\n", todo.ID, todo.Topic)
	return nil
}

func runReopen(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("reopen", stderr, "Usage: todo reopen <id>")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	var id int64
	if fs.NArg() == 0 && p != nil {
		picked, err := pickTodo(st, cfg, p, "Select completed todo to reopen", model.ListFilter{}, func(t *model.Todo) bool {
			return cfg.IsDoneStatus(t.Status)
		})
		if err != nil {
			return err
		}
		id = picked.ID
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo reopen <id>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	todo, changed, err := st.Reopen(id)
	if err != nil {
		return err
	}
	if !changed {
		fmt.Fprintf(stdout, "Todo #%d is already open: %s\n", todo.ID, todo.Topic)
		return nil
	}
	fmt.Fprintf(stdout, "Reopened #%d: %s\n", todo.ID, todo.Topic)
	return nil
}

func newNoteFlagSet(out io.Writer, msg *string) *flag.FlagSet {
	fs := newFlagSet("note", out, `Usage:
  todo note <id> <text...>
  todo note [id] -m <text>
  command | todo note [id]
  todo note [id] < file`)
	if msg == nil {
		msg = new(string)
	}
	fs.StringVar(msg, "message", "", "note text")
	fs.StringVar(msg, "m", "", "note text (shorthand)")
	return fs
}

func runNote(st *store.Store, cfg *config.Config, p *prompter, stdin io.Reader, args []string, stdout, stderr io.Writer) error {
	var msg string
	fs := newNoteFlagSet(stderr, &msg)
	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}

	hasMsgFlag := visited["message"] || visited["m"]
	if hasMsgFlag && fs.NArg() > 1 {
		return fmt.Errorf("unexpected positional arguments alongside --message")
	}

	var id int64
	hasID := false
	if fs.NArg() >= 1 {
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
		hasID = true
	}

	var content string
	needPromptNote := false
	switch {
	case hasMsgFlag:
		content = msg
	case fs.NArg() >= 2:
		content = strings.Join(fs.Args()[1:], " ")
	case p != nil:
		needPromptNote = true
	default:
		if stdin != nil {
			raw, readErr := io.ReadAll(stdin)
			if readErr != nil {
				return fmt.Errorf("reading note from stdin: %w", readErr)
			}
			content = strings.TrimSpace(string(raw))
		}
		if content == "" {
			if !hasID {
				return fmt.Errorf("usage: todo note <id> <text...> (or pipe note text via stdin)")
			}
			return fmt.Errorf("note text is required")
		}
	}

	if !hasID {
		picker := p
		if picker == nil {
			tty, ttyErr := openTTY()
			if ttyErr != nil {
				return fmt.Errorf("cannot select todo interactively without a terminal (pass a todo ID: todo note <id>): %w", ttyErr)
			}
			defer func() { _ = tty.Close() }()
			picker = newPrompter(tty, stderr)
		}
		picked, err := pickTodo(st, cfg, picker, "Select todo for note", model.ListFilter{}, nil)
		if err != nil {
			return err
		}
		id = picked.ID
	}

	if needPromptNote {
		content, err = p.promptString("Note", "", true)
		if err != nil {
			return err
		}
	}

	note, err := st.AddNote(id, content)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Added note #%d to todo #%d at %s\n", note.ID, note.TodoID, formatDisplayTime(note.CreatedAt))
	return nil
}

func newRemoveFlagSet(out io.Writer, permanent, purge *bool) *flag.FlagSet {
	fs := newFlagSet("remove", out, "Usage: todo remove [options] <id>")
	if permanent == nil {
		permanent = new(bool)
	}
	if purge == nil {
		purge = new(bool)
	}
	fs.BoolVar(permanent, "permanent", false, "permanently delete from database")
	fs.BoolVar(purge, "purge", false, "permanently delete from database (alias for --permanent)")
	return fs
}

func runRemove(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	var permanent, purge bool
	fs := newRemoveFlagSet(stderr, &permanent, &purge)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}

	var id int64
	if fs.NArg() == 0 && p != nil {
		filter := model.ListFilter{IncludeDeleted: permanent || purge}
		var pred func(*model.Todo) bool
		if rootID, scoped := st.SubtreeRoot(); scoped {
			pred = func(t *model.Todo) bool { return t.ID != rootID }
		}
		picked, err := pickTodo(st, cfg, p, "Select todo to remove", filter, pred)
		if err != nil {
			return err
		}
		id = picked.ID
		if !permanent && !purge {
			mode, err := p.promptChoice("Delete mode", []string{"soft", "permanent"}, "soft")
			if err != nil {
				return err
			}
			if mode == "permanent" {
				ok, err := p.promptConfirm(fmt.Sprintf("Permanently purge todo #%d?", id), false)
				if err != nil {
					return err
				}
				if !ok {
					return errCancelled
				}
				permanent = true
			}
		}
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo remove [--permanent|--purge] <id>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	if permanent || purge {
		if err := st.Purge(id); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Permanently purged todo #%d.\n", id)
		return nil
	}

	count, err := st.SoftDelete(id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Soft-deleted todo #%d (%d item(s) affected).\n", id, count)
	return nil
}

func runRestore(st *store.Store, cfg *config.Config, p *prompter, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("restore", stderr, "Usage: todo restore <id>")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	var id int64
	if fs.NArg() == 0 && p != nil {
		var pred func(*model.Todo) bool
		if rootID, scoped := st.SubtreeRoot(); scoped {
			pred = func(t *model.Todo) bool { return t.ID != rootID }
		}
		picked, err := pickTodo(st, cfg, p, "Select soft-deleted todo to restore", model.ListFilter{OnlyDeleted: true}, pred)
		if err != nil {
			return err
		}
		id = picked.ID
	} else {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: todo restore <id>")
		}
		var err error
		id, err = parseID(fs.Arg(0))
		if err != nil {
			return err
		}
	}

	count, err := st.Restore(id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Restored todo #%d (%d item(s) affected).\n", id, count)
	return nil
}
