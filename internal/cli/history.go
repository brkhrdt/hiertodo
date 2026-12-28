package cli

import (
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"todo/internal/model"
	"todo/internal/store"
)

const defaultHistoryDetailLines = 5

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		trimmed := strings.ToLower(strings.TrimSpace(part))
		if trimmed == "" {
			return fmt.Errorf("event type cannot be empty")
		}
		if err := model.ValidateHistoryEventType(trimmed); err != nil {
			return err
		}
		*m = append(*m, trimmed)
	}
	return nil
}

func newHistoryFlagSet(
	out io.Writer,
	parentID, todoID *int64,
	eventTypes *multiStringFlag,
	limitRaw, sinceRaw, actor, detailLinesRaw, colorRaw *string,
	verbose, asJSON, asJSONL *bool,
) *flag.FlagSet {
	usage := `Usage: todo history [options]

Show recent recorded todo changes, newest first.
Note: Databases created before history tracking start with an empty history log;
past events are never guessed or synthesized from existing timestamps.

Options:`
	fs := newFlagSet("history", out, usage)
	if parentID == nil {
		parentID = new(int64)
	}
	if todoID == nil {
		todoID = new(int64)
	}
	if eventTypes == nil {
		eventTypes = new(multiStringFlag)
	}
	if limitRaw == nil {
		limitRaw = new(string)
	}
	if sinceRaw == nil {
		sinceRaw = new(string)
	}
	if actor == nil {
		actor = new(string)
	}
	if detailLinesRaw == nil {
		detailLinesRaw = new(string)
	}
	if colorRaw == nil {
		colorRaw = new(string)
	}
	if verbose == nil {
		verbose = new(bool)
	}
	if asJSON == nil {
		asJSON = new(bool)
	}
	if asJSONL == nil {
		asJSONL = new(bool)
	}

	typesHelp := strings.Join(model.AllHistoryEventTypes(), ", ")
	fs.Int64Var(parentID, "parent", 0, "show history for todo ID and its descendants")
	fs.Int64Var(parentID, "p", 0, "show history for todo ID and its descendants (shorthand)")
	fs.Int64Var(todoID, "todo", 0, "show history for a single todo ID")
	fs.Var(eventTypes, "type", "filter by event type (repeatable or comma-separated: "+typesHelp+")")
	fs.Var(eventTypes, "t", "filter by event type (shorthand)")
	fs.StringVar(limitRaw, "limit", "", "maximum number of matching recent events to display (positive integer)")
	fs.StringVar(limitRaw, "n", "", "maximum number of matching recent events to display (shorthand)")
	fs.StringVar(sinceRaw, "since", "", "show events at or after a UTC timestamp (RFC3339, YYYY-MM-DD[ HH:MM[:SS]]) or relative duration (e.g. 30m, 2h, 7d, 2w)")
	fs.StringVar(actor, "actor", "", "filter by recorded actor")
	fs.BoolVar(verbose, "verbose", false, "show indented event details below each summary line")
	fs.BoolVar(verbose, "v", false, "show indented event details below each summary line (shorthand)")
	fs.StringVar(detailLinesRaw, "detail-lines", "", fmt.Sprintf("maximum detail lines per event in --verbose mode (default: %d)", defaultHistoryDetailLines))
	fs.BoolVar(asJSON, "json", false, "output matching events as a JSON array")
	fs.BoolVar(asJSONL, "jsonl", false, "output matching events as newline-delimited JSON (JSONL)")
	fs.StringVar(colorRaw, "color", string(colorAuto), "colorize output: auto, always, or never")
	return fs
}

var historyNow = func() time.Time {
	return time.Now().UTC()
}

var sinceAbsoluteLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02",
}

func parseSinceValue(raw string, now time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, fmt.Errorf("invalid --since value %q: cannot be empty", raw)
	}
	for _, layout := range sinceAbsoluteLayouts {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.UTC(), nil
		}
	}
	if d, ok := parseRelativeDuration(trimmed); ok {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("invalid --since duration %q: must be positive", raw)
		}
		return now.UTC().Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since value %q (expected RFC3339, YYYY-MM-DD[ HH:MM[:SS]], or relative duration such as 30m, 2h, 7d, 2w)", raw)
}

// parseRelativeDuration parses Go durations plus day ('d') and week ('w') suffixes (e.g. "7d", "2w", "1d12h").
func parseRelativeDuration(s string) (time.Duration, bool) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, false
	}
	var total time.Duration
	i := 0
	for i < len(s) {
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start || i >= len(s) {
			return 0, false
		}
		num, err := strconv.ParseInt(s[start:i], 10, 64)
		if err != nil {
			return 0, false
		}
		unitStart := i
		for i < len(s) && (s[i] < '0' || s[i] > '9') {
			i++
		}
		unit := s[unitStart:i]
		var unitDur time.Duration
		switch unit {
		case "w":
			unitDur = 7 * 24 * time.Hour
		case "d":
			unitDur = 24 * time.Hour
		case "h":
			unitDur = time.Hour
		case "m":
			unitDur = time.Minute
		case "s":
			unitDur = time.Second
		default:
			return 0, false
		}
		if num < 0 || num > math.MaxInt64/int64(unitDur) {
			return 0, false
		}
		part := time.Duration(num) * unitDur
		if int64(total) > math.MaxInt64-int64(part) {
			return 0, false
		}
		total += part
	}
	return total, i == len(s) && total > 0
}

func parsePositiveIntFlag(flagName, raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer (got %q)", flagName, raw)
	}
	return n, nil
}

func runHistory(st *store.Store, globalColor colorMode, args []string, stdout, stderr io.Writer) error {
	var parentID, todoID int64
	var eventTypes multiStringFlag
	var limitRaw, sinceRaw, actor, detailLinesRaw, colorRaw string
	var verbose, asJSON, asJSONL bool

	fs := newHistoryFlagSet(
		stderr,
		&parentID, &todoID,
		&eventTypes,
		&limitRaw, &sinceRaw, &actor, &detailLinesRaw, &colorRaw,
		&verbose, &asJSON, &asJSONL,
	)

	visited, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if asJSON && asJSONL {
		return fmt.Errorf("cannot combine --json and --jsonl")
	}

	effectiveColor := globalColor
	if visited["color"] {
		effectiveColor, err = parseColorMode(colorRaw)
		if err != nil {
			return err
		}
	}
	sty := newStyler(effectiveColor, stdout)

	filter := model.HistoryFilter{
		EventTypes: []string(eventTypes),
		Actor:      strings.TrimSpace(actor),
	}

	if visited["parent"] || visited["p"] {
		if parentID <= 0 {
			return fmt.Errorf("parent id must be a positive integer")
		}
		p := parentID
		filter.ParentID = &p
	}
	if visited["todo"] {
		if todoID <= 0 {
			return fmt.Errorf("todo id must be a positive integer")
		}
		t := todoID
		filter.TodoID = &t
	}
	if visited["limit"] || visited["n"] {
		limit, err := parsePositiveIntFlag("--limit", limitRaw)
		if err != nil {
			return err
		}
		filter.Limit = limit
	}
	if visited["since"] {
		sinceTime, err := parseSinceValue(sinceRaw, historyNow())
		if err != nil {
			return err
		}
		filter.Since = &sinceTime
	}

	detailLines := defaultHistoryDetailLines
	if visited["detail-lines"] {
		detailLines, err = parsePositiveIntFlag("--detail-lines", detailLinesRaw)
		if err != nil {
			return err
		}
	}

	events, err := st.History(filter)
	if err != nil {
		return err
	}

	if asJSON {
		if events == nil {
			events = []*model.HistoryEvent{}
		}
		return writeJSON(stdout, events)
	}
	if asJSONL {
		for _, ev := range events {
			if err := writeJSON(stdout, ev); err != nil {
				return err
			}
		}
		return nil
	}

	if len(events) == 0 {
		fmt.Fprintln(stdout, "No history events found.")
		return nil
	}

	for _, ev := range events {
		printHistoryEvent(stdout, sty, ev, verbose, detailLines)
	}
	return nil
}

func printHistoryEvent(w io.Writer, sty styler, ev *model.HistoryEvent, verbose bool, maxDetailLines int) {
	ts := ev.CreatedAt.UTC().Format("2006-01-02 15:04:05Z")
	topic := model.SanitizeSingleLine(ev.TodoTopic, 60)
	summary := model.SanitizeSingleLine(ev.Summary, 120)

	var line strings.Builder
	fmt.Fprintf(&line, "%s  %-7s  %s", ts, ev.EventType, sty.todoID(ev.TodoID))
	if topic != "" {
		line.WriteString(" ")
		line.WriteString(topic)
	}
	if summary != "" {
		line.WriteString(" — ")
		line.WriteString(summary)
	}
	if ev.Actor != "" {
		fmt.Fprintf(&line, " (by %s)", model.SanitizeSingleLine(ev.Actor, 40))
	}
	fmt.Fprintln(w, line.String())

	if !verbose || strings.TrimSpace(ev.Detail) == "" {
		return
	}

	normalized := strings.ReplaceAll(ev.Detail, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimRight(normalized, "\n")
	lines := strings.Split(normalized, "\n")

	limit := maxDetailLines
	if limit <= 0 {
		limit = defaultHistoryDetailLines
	}
	truncated := 0
	if len(lines) > limit {
		truncated = len(lines) - limit
		lines = lines[:limit]
	}
	for _, dl := range lines {
		fmt.Fprintf(w, "    %s\n", dl)
	}
	if truncated == 1 {
		fmt.Fprintln(w, "    ... (1 more line truncated)")
	} else if truncated > 1 {
		fmt.Fprintf(w, "    ... (%d more lines truncated)\n", truncated)
	}
}
