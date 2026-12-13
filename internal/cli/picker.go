package cli

import (
	"fmt"
	"strings"

	"todo/internal/config"
	"todo/internal/model"
)

const (
	ansiBold  = "\033[1m"
	ansiDim   = "\033[2m"
	ansiReset = "\033[0m"
)

type todoPickerConfig struct {
	IncludeRootOption bool
	ShowNewChildHint  bool
	ShowModeInRow     bool
	DefaultRoot       bool
	Selectable        func(*model.Todo) bool
}

// pickTodoFromSlice runs the interactive todo picker over todos.
// When fzf is active, it defaults to top-level tree navigation (Enter to select,
// Tab to see children, Shift-Tab to go up, Ctrl-A to toggle flat all-todos mode)
// with a full-width hierarchy preview pane on top.
// When fzf is unavailable or disabled, it falls back to the pure-Go filter picker.
func pickTodoFromSlice(p *prompter, cfg *config.Config, title string, todos []*model.Todo, conf todoPickerConfig) (*model.Todo, error) {
	byID, childrenMap, roots := buildTodoTree(todos)

	// Determine which nodes are selectable and which ancestors have selectable descendants.
	selectableSet := make(map[int64]bool, len(todos))
	for _, t := range todos {
		if conf.Selectable == nil || conf.Selectable(t) {
			selectableSet[t.ID] = true
		}
	}

	hasSelectableDesc := make(map[int64]bool, len(todos))
	var computeDesc func(id int64) bool
	computeDesc = func(id int64) bool {
		if v, ok := hasSelectableDesc[id]; ok {
			return v
		}
		found := false
		for _, ch := range childrenMap[id] {
			if selectableSet[ch.ID] || computeDesc(ch.ID) {
				found = true
			}
		}
		hasSelectableDesc[id] = found
		return found
	}
	for _, r := range roots {
		computeDesc(r.ID)
	}

	visibleSlice := func(items []*model.Todo) []*model.Todo {
		if conf.Selectable == nil {
			return items
		}
		var out []*model.Todo
		for _, t := range items {
			if selectableSet[t.ID] || hasSelectableDesc[t.ID] {
				out = append(out, t)
			}
		}
		return out
	}

	visibleRoots := visibleSlice(roots)
	visibleChildren := func(id int64) []*model.Todo {
		return visibleSlice(childrenMap[id])
	}

	// Build flat sorted list (used both for Ctrl-A "all todos" mode and for non-fzf fallback).
	flatTodos := make([]*model.Todo, 0, len(todos))
	for _, t := range todos {
		if selectableSet[t.ID] {
			flatTodos = append(flatTodos, t)
		}
	}
	sortTodoSlice(flatTodos, model.ChildModeSet)

	if len(flatTodos) == 0 && !conf.IncludeRootOption {
		return nil, fmt.Errorf("no matching todos available")
	}

	formatRowLabel := func(t *model.Todo, childCount int) string {
		var base string
		if conf.ShowModeInRow {
			base = fmt.Sprintf("#%d %s [%s]", t.ID, t.Topic, t.ChildMode)
		} else {
			base = fmt.Sprintf("#%d %s %s", t.ID, cfg.StatusSymbol(t.Status), t.Topic)
			if t.DeletedAt != nil {
				base += " [deleted]"
			}
		}
		if childCount > 0 {
			base += fmt.Sprintf("  %s▸ %d%s", ansiDim, childCount, ansiReset)
		}
		return base
	}

	buildFlatOptions := func(withPreview bool) []PickerOption {
		capHint := len(flatTodos)
		if conf.IncludeRootOption {
			capHint++
		}
		opts := make([]PickerOption, 0, capHint)
		if conf.IncludeRootOption {
			opt := PickerOption{ID: 0, Label: "(none - top-level root)"}
			if withPreview {
				opt.Preview = formatRootHierarchyPreview(roots, childrenMap, cfg, conf.ShowNewChildHint)
			}
			opts = append(opts, opt)
		}
		for _, t := range flatTodos {
			opt := PickerOption{
				ID:    t.ID,
				Label: formatRowLabel(t, 0),
			}
			if withPreview {
				opt.Preview = formatTodoHierarchyPreview(t, byID, childrenMap, cfg, conf.ShowNewChildHint)
			}
			opts = append(opts, opt)
		}
		return opts
	}

	defaultIdx := -1
	if conf.DefaultRoot && conf.IncludeRootOption {
		defaultIdx = 0
	}

	if !p.useFzf {
		chosen, err := p.pickWithFilter(title, buildFlatOptions(false), defaultIdx)
		if err != nil {
			return nil, err
		}
		if chosen.ID == 0 {
			return nil, nil
		}
		return byID[chosen.ID], nil
	}

	flatMode := false
	var path []*model.Todo
	notice := ""

	for {
		var options []PickerOption
		var prompt string
		var header string

		if flatMode {
			options = buildFlatOptions(true)
			prompt = fmt.Sprintf("%s [all]: ", title)
			header = "Enter: select │ Ctrl-A: tree mode"
		} else {
			var levelItems []*model.Todo
			if len(path) == 0 {
				levelItems = visibleRoots
				prompt = fmt.Sprintf("%s [root]: ", title)
				header = "Enter: select │ Tab: see children │ Ctrl-A: all todos"
			} else {
				current := path[len(path)-1]
				levelItems = visibleChildren(current.ID)
				prompt = fmt.Sprintf("%s [%s]: ", title, formatBreadcrumb(path))
				header = "Enter: select │ Tab: see children │ Shift-Tab: up │ Ctrl-A: all todos"
			}

			capHint := len(levelItems)
			if len(path) == 0 && conf.IncludeRootOption {
				capHint++
			}
			options = make([]PickerOption, 0, capHint)
			if len(path) == 0 && conf.IncludeRootOption {
				options = append(options, PickerOption{
					ID:      0,
					Label:   "(none - top-level root)",
					Preview: formatRootHierarchyPreview(roots, childrenMap, cfg, conf.ShowNewChildHint),
				})
			}
			for _, t := range levelItems {
				cc := len(visibleChildren(t.ID))
				options = append(options, PickerOption{
					ID:      t.ID,
					Label:   formatRowLabel(t, cc),
					Preview: formatTodoHierarchyPreview(t, byID, childrenMap, cfg, conf.ShowNewChildHint),
				})
			}
		}

		if notice != "" {
			header += " │ " + notice
			notice = ""
		}

		res := runFzf(fzfRequest{
			Prompt:     prompt,
			Header:     header,
			Options:    options,
			ExpectKeys: []string{"tab", "btab", "ctrl-a"},
			Height:     "70%",
		})
		if !res.Used {
			// fzf failed to launch cleanly; fall back to pure Go filter-and-pick.
			chosen, err := p.pickWithFilter(title, buildFlatOptions(false), defaultIdx)
			if err != nil {
				return nil, err
			}
			if chosen.ID == 0 {
				return nil, nil
			}
			return byID[chosen.ID], nil
		}
		if res.Cancelled {
			return nil, errCancelled
		}

		switch res.Key {
		case "ctrl-a":
			flatMode = !flatMode
		case "btab":
			if !flatMode && len(path) > 0 {
				path = path[:len(path)-1]
			}
		case "tab":
			if flatMode || res.OptionIdx < 0 || res.OptionIdx >= len(options) {
				continue
			}
			opt := options[res.OptionIdx]
			if opt.ID == 0 {
				notice = "(top-level root has no children)"
				continue
			}
			selected := byID[opt.ID]
			if selected == nil || len(visibleChildren(selected.ID)) == 0 {
				notice = fmt.Sprintf("(#%d has no children)", opt.ID)
				continue
			}
			path = append(path, selected)
		case "":
			if res.OptionIdx < 0 || res.OptionIdx >= len(options) {
				return nil, errCancelled
			}
			opt := options[res.OptionIdx]
			if opt.ID == 0 {
				return nil, nil
			}
			selected := byID[opt.ID]
			if selected == nil {
				return nil, errCancelled
			}
			if !selectableSet[selected.ID] {
				if len(visibleChildren(selected.ID)) > 0 {
					path = append(path, selected)
					notice = fmt.Sprintf("(#%d cannot be selected — showing children)", selected.ID)
				} else {
					notice = fmt.Sprintf("(#%d cannot be selected)", selected.ID)
				}
				continue
			}
			return selected, nil
		}
	}
}

func formatBreadcrumb(path []*model.Todo) string {
	parts := make([]string, len(path))
	for i, t := range path {
		parts[i] = t.Topic
	}
	joined := strings.Join(parts, " › ")
	runes := []rune(joined)
	if len(runes) > 48 {
		return "…" + string(runes[len(runes)-47:])
	}
	return joined
}

func formatAncestorPath(t *model.Todo, byID map[int64]*model.Todo) string {
	chain := collectAncestors(t, byID)
	parts := make([]string, len(chain))
	for i, item := range chain {
		if i == len(chain)-1 {
			parts[i] = fmt.Sprintf("#%d %s", item.ID, item.Topic)
		} else {
			parts[i] = item.Topic
		}
	}
	return strings.Join(parts, " › ")
}

func collectAncestors(t *model.Todo, byID map[int64]*model.Todo) []*model.Todo {
	var rev []*model.Todo
	seen := make(map[int64]bool)
	cur := t
	for cur != nil && !seen[cur.ID] {
		seen[cur.ID] = true
		rev = append(rev, cur)
		if cur.ParentID == nil {
			break
		}
		cur = byID[*cur.ParentID]
	}
	chain := make([]*model.Todo, len(rev))
	for i := range rev {
		chain[i] = rev[len(rev)-1-i]
	}
	return chain
}

func formatChildCountSuffix(n int) string {
	if n == 1 {
		return " (1 child)"
	}
	if n > 1 {
		return fmt.Sprintf(" (%d children)", n)
	}
	return ""
}

func formatTodoMetaSummary(t *model.Todo, cfg *config.Config) string {
	var parts []string
	if prio := cfg.PriorityLabel(t.Priority); prio != "" {
		parts = append(parts, "priority: "+prio)
	}
	if t.Deadline != nil {
		parts = append(parts, "due: "+model.FormatDeadline(*t.Deadline))
	}
	if t.DeletedAt != nil {
		parts = append(parts, "deleted")
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func formatRootHierarchyPreview(roots []*model.Todo, childrenMap map[int64][]*model.Todo, cfg *config.Config, showNewChildHint bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%sHierarchy (top-level root)%s\n", ansiBold, ansiReset)
	const maxShown = 8
	shown := roots
	extra := 0
	if len(shown) > maxShown {
		extra = len(shown) - maxShown
		shown = shown[:maxShown]
	}
	for i, r := range shown {
		connector := "├─ "
		if i == len(shown)-1 && extra == 0 && !showNewChildHint {
			connector = "└─ "
		}
		fmt.Fprintf(&b, "%s#%d %s %s [%s]%s\n",
			connector, r.ID, cfg.StatusSymbol(r.Status), r.Topic, r.ChildMode, formatChildCountSuffix(len(childrenMap[r.ID])))
	}
	if extra > 0 {
		connector := "├─ "
		if !showNewChildHint {
			connector = "└─ "
		}
		fmt.Fprintf(&b, "%s%s… (+%d more)%s\n", connector, ansiDim, extra, ansiReset)
	}
	if showNewChildHint {
		fmt.Fprintf(&b, "└─ %s+ (new todo here)%s\n", ansiBold, ansiReset)
	}
	return b.String()
}

func formatTodoHierarchyPreview(t *model.Todo, byID map[int64]*model.Todo, childrenMap map[int64][]*model.Todo, cfg *config.Config, showNewChildHint bool) string {
	var b strings.Builder
	chain := collectAncestors(t, byID)
	depth := len(chain) - 1
	fmt.Fprintf(&b, "%sHierarchy (#%d, level %d)%s\n", ansiBold, t.ID, depth, ansiReset)

	for i, node := range chain {
		isTarget := i == len(chain)-1
		indent := ""
		if i > 0 {
			indent = strings.Repeat("   ", i-1) + "└─ "
		}
		if isTarget {
			meta := formatTodoMetaSummary(node, cfg)
			if meta != "" {
				fmt.Fprintf(&b, "%s%s> #%d %s %s [%s]%s  %s%s%s\n",
					indent,
					ansiBold, node.ID, cfg.StatusSymbol(node.Status), node.Topic, node.ChildMode, ansiReset,
					ansiDim, meta, ansiReset,
				)
			} else {
				fmt.Fprintf(&b, "%s%s> #%d %s %s [%s]%s\n",
					indent,
					ansiBold, node.ID, cfg.StatusSymbol(node.Status), node.Topic, node.ChildMode, ansiReset,
				)
			}
		} else {
			fmt.Fprintf(&b, "%s%s#%d %s %s [%s]%s\n",
				indent,
				ansiDim, node.ID, cfg.StatusSymbol(node.Status), node.Topic, node.ChildMode, ansiReset,
			)
		}
	}

	childIndent := strings.Repeat("   ", len(chain)-1) + "   "
	if len(chain) == 1 {
		childIndent = "  "
	} else {
		childIndent = strings.Repeat("   ", len(chain)-1) + "     "
	}

	children := childrenMap[t.ID]
	const maxChildren = 7
	shown := children
	extra := 0
	if len(shown) > maxChildren {
		extra = len(shown) - maxChildren
		shown = shown[:maxChildren]
	}

	for i, ch := range shown {
		var prefix string
		if t.ChildMode == model.ChildModeList {
			prefix = fmt.Sprintf("%d. ", i+1)
		} else {
			if i == len(shown)-1 && extra == 0 && !showNewChildHint {
				prefix = "└─ "
			} else {
				prefix = "├─ "
			}
		}
		fmt.Fprintf(&b, "%s%s#%d %s %s%s\n",
			childIndent, prefix, ch.ID, cfg.StatusSymbol(ch.Status), ch.Topic, formatChildCountSuffix(len(childrenMap[ch.ID])))
	}
	if extra > 0 {
		prefix := "├─ "
		if t.ChildMode == model.ChildModeList {
			prefix = "   "
		} else if !showNewChildHint {
			prefix = "└─ "
		}
		fmt.Fprintf(&b, "%s%s%s… (+%d more)%s\n", childIndent, prefix, ansiDim, extra, ansiReset)
	}
	if showNewChildHint {
		if t.ChildMode == model.ChildModeList {
			fmt.Fprintf(&b, "%s%d. %s+ (new todo here)%s\n", childIndent, len(children)+1, ansiBold, ansiReset)
		} else {
			fmt.Fprintf(&b, "%s└─ %s+ (new todo here)%s\n", childIndent, ansiBold, ansiReset)
		}
	}

	return b.String()
}
