package cli

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"todo/internal/model"
)

var errCancelled = errors.New("cancelled")

// openTTY opens the controlling terminal for interactive prompts when stdin is piped or redirected.
// Tests may override this function to simulate a TTY.
var openTTY = func() (io.ReadCloser, error) {
	return os.Open("/dev/tty")
}

// PickerOption represents a selectable item in an interactive picker.
type PickerOption struct {
	ID      int64
	Label   string
	Preview string
}

type fzfRequest struct {
	Prompt     string
	Header     string
	Options    []PickerOption
	ExpectKeys []string
	Height     string
}

type fzfResult struct {
	Key       string
	OptionIdx int
	Used      bool
	Cancelled bool
}

// runFzf executes a single fzf selection step. Tests may override this hook.
var runFzf = runFzfExec

type prompter struct {
	reader *bufio.Reader
	out    io.Writer
	useFzf bool
}

func newPrompter(stdin io.Reader, out io.Writer) *prompter {
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	useFzf := false
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			if os.Getenv("TODO_NO_FZF") != "1" {
				if _, err := exec.LookPath("fzf"); err == nil {
					useFzf = true
				}
			}
		}
	}
	return &prompter{
		reader: bufio.NewReader(stdin),
		out:    out,
		useFzf: useFzf,
	}
}

func (p *prompter) readLine() (string, error) {
	line, err := p.reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if errors.Is(err, io.EOF) && len(line) == 0 {
		return "", errCancelled
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (p *prompter) promptString(label, defaultVal string, required bool) (string, error) {
	for {
		if defaultVal != "" {
			fmt.Fprintf(p.out, "%s [%s]: ", label, defaultVal)
		} else {
			fmt.Fprintf(p.out, "%s: ", label)
		}
		line, err := p.readLine()
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if defaultVal != "" {
				return defaultVal, nil
			}
			if required {
				fmt.Fprintln(p.out, "Value is required.")
				continue
			}
			return "", nil
		}
		return trimmed, nil
	}
}

func (p *prompter) promptDescription(current string, isUpdate bool) (string, bool, error) {
	if !isUpdate {
		val, err := p.promptString("Description (optional)", "", false)
		return val, err == nil && val != "", err
	}
	if current == "" {
		val, err := p.promptString("Description (optional)", "", false)
		if err != nil {
			return "", false, err
		}
		return val, val != "", nil
	}
	fmt.Fprintf(p.out, "Description [%s] (Enter to keep, '-' to clear): ", current)
	line, err := p.readLine()
	if err != nil {
		return "", false, err
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return current, false, nil
	}
	if trimmed == "-" {
		return "", true, nil
	}
	return trimmed, trimmed != current, nil
}

func (p *prompter) promptChoice(label string, choices []string, defaultVal string) (string, error) {
	for {
		fmt.Fprintf(p.out, "%s (%s) [%s]: ", label, strings.Join(choices, "/"), defaultVal)
		line, err := p.readLine()
		if err != nil {
			return "", err
		}
		val := strings.ToLower(strings.TrimSpace(line))
		if val == "" {
			return defaultVal, nil
		}
		for _, c := range choices {
			if strings.ToLower(c) == val {
				return c, nil
			}
		}
		fmt.Fprintf(p.out, "Invalid choice %q (allowed: %s).\n", line, strings.Join(choices, ", "))
	}
}

func (p *prompter) promptConfirm(label string, defaultYes bool) (bool, error) {
	hint := "y/N"
	if defaultYes {
		hint = "Y/n"
	}
	for {
		fmt.Fprintf(p.out, "%s [%s]: ", label, hint)
		line, err := p.readLine()
		if err != nil {
			return false, err
		}
		val := strings.ToLower(strings.TrimSpace(line))
		if val == "" {
			return defaultYes, nil
		}
		if val == "y" || val == "yes" {
			return true, nil
		}
		if val == "n" || val == "no" {
			return false, nil
		}
		fmt.Fprintln(p.out, "Please answer y or n.")
	}
}

func (p *prompter) promptDeadline(current string) (*time.Time, bool, error) {
	for {
		if current == "" {
			fmt.Fprint(p.out, "Deadline (YYYY-MM-DD, YYYY-MM-DD HH:MM, optional): ")
		} else {
			fmt.Fprintf(p.out, "Deadline [%s] (Enter to keep, 'none' to clear): ", current)
		}
		line, err := p.readLine()
		if err != nil {
			return nil, false, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return nil, false, nil
		}
		parsed, err := model.ParseDeadline(trimmed)
		if err != nil {
			fmt.Fprintf(p.out, "%v\n", err)
			continue
		}
		return parsed, true, nil
	}
}

func (p *prompter) promptPosition(label string, maxPos, defaultPos int) (int, error) {
	for {
		fmt.Fprintf(p.out, "%s (1-%d) [%d]: ", label, maxPos, defaultPos)
		line, err := p.readLine()
		if err != nil {
			return 0, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return defaultPos, nil
		}
		pos, err := strconv.Atoi(trimmed)
		if err != nil || pos < 1 || pos > maxPos {
			fmt.Fprintf(p.out, "Please enter a number between 1 and %d.\n", maxPos)
			continue
		}
		return pos, nil
	}
}

func (p *prompter) pickOption(title string, options []PickerOption, defaultIdx int) (PickerOption, error) {
	if len(options) == 0 {
		return PickerOption{}, fmt.Errorf("no items available to select")
	}
	if p.useFzf {
		if opt, used, err := p.pickWithFzf(title, options); used {
			return opt, err
		}
	}
	return p.pickWithFilter(title, options, defaultIdx)
}

func (p *prompter) pickWithFzf(title string, options []PickerOption) (PickerOption, bool, error) {
	res := runFzf(fzfRequest{
		Prompt:  title + ": ",
		Options: options,
		Height:  "40%",
	})
	if !res.Used {
		return PickerOption{}, false, nil
	}
	if res.Cancelled || res.OptionIdx < 0 || res.OptionIdx >= len(options) {
		return PickerOption{}, true, errCancelled
	}
	return options[res.OptionIdx], true, nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func runFzfExec(req fzfRequest) fzfResult {
	if len(req.Options) == 0 {
		return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
	}

	var input bytes.Buffer
	hasPreview := false
	for i, opt := range req.Options {
		cleanLabel := strings.ReplaceAll(opt.Label, "\t", " ")
		cleanLabel = strings.ReplaceAll(cleanLabel, "\n", " ")
		fmt.Fprintf(&input, "%d\t%s\n", i, cleanLabel)
		if opt.Preview != "" {
			hasPreview = true
		}
	}

	var previewDir string
	if hasPreview {
		dir, err := os.MkdirTemp("", "todo-fzf-preview-*")
		if err == nil {
			previewDir = dir
			defer os.RemoveAll(previewDir)
			for i, opt := range req.Options {
				previewPath := filepath.Join(previewDir, strconv.Itoa(i))
				_ = os.WriteFile(previewPath, []byte(opt.Preview), 0o600)
			}
		} else {
			hasPreview = false
		}
	}

	height := req.Height
	if height == "" {
		height = "70%"
	}
	args := []string{
		"--prompt=" + req.Prompt,
		"--height=" + height,
		"--layout=reverse",
		"--border",
		"--delimiter=\t",
		"--with-nth=2..",
		"--ansi",
	}
	if req.Header != "" {
		args = append(args, "--header="+req.Header)
	}
	if len(req.ExpectKeys) > 0 {
		args = append(args, "--expect="+strings.Join(req.ExpectKeys, ","))
	}
	if hasPreview {
		args = append(args,
			"--preview=cat "+shellSingleQuote(previewDir)+"/{1}",
			"--preview-window=top:45%:wrap:border-bottom",
		)
	}

	cmd := exec.Command("fzf", args...)
	cmd.Stdin = &input
	cmd.Stderr = os.Stderr

	var out bytes.Buffer
	cmd.Stdout = &out

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && (exitErr.ExitCode() == 130 || exitErr.ExitCode() == 1) {
			return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
		}
		// Could not execute fzf cleanly; fall back to pure Go filter-and-pick.
		return fzfResult{Used: false, OptionIdx: -1}
	}

	raw := strings.TrimRight(out.String(), "\r\n")
	if len(req.ExpectKeys) > 0 {
		lines := strings.Split(raw, "\n")
		key := strings.TrimSpace(lines[0])
		if len(lines) < 2 || strings.TrimSpace(lines[1]) == "" {
			if key == "" {
				return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
			}
			return fzfResult{Used: true, Key: key, OptionIdx: -1}
		}
		idx, ok := parseFzfIndex(lines[1], len(req.Options))
		if !ok {
			return fzfResult{Used: false, OptionIdx: -1}
		}
		return fzfResult{Used: true, Key: key, OptionIdx: idx}
	}

	selected := strings.TrimSpace(raw)
	if selected == "" {
		return fzfResult{Used: true, Cancelled: true, OptionIdx: -1}
	}
	idx, ok := parseFzfIndex(selected, len(req.Options))
	if !ok {
		return fzfResult{Used: false, OptionIdx: -1}
	}
	return fzfResult{Used: true, OptionIdx: idx}
}

func parseFzfIndex(line string, total int) (int, bool) {
	tabIdx := strings.IndexByte(line, '\t')
	idxStr := line
	if tabIdx >= 0 {
		idxStr = line[:tabIdx]
	}
	idx, err := strconv.Atoi(strings.TrimSpace(idxStr))
	if err != nil || idx < 0 || idx >= total {
		return -1, false
	}
	return idx, true
}

func (p *prompter) pickWithFilter(title string, options []PickerOption, defaultIdx int) (PickerOption, error) {
	filtered := options
	filterQuery := ""

	for {
		if filterQuery != "" {
			fmt.Fprintf(p.out, "%s (filter: %q, * to reset):\n", title, filterQuery)
		} else {
			fmt.Fprintf(p.out, "%s:\n", title)
		}
		for i, opt := range filtered {
			suffix := ""
			if filterQuery == "" && i == defaultIdx {
				suffix = " (default)"
			}
			fmt.Fprintf(p.out, "  %d) %s%s\n", i+1, opt.Label, suffix)
		}

		if filterQuery == "" && defaultIdx >= 0 && defaultIdx < len(filtered) {
			fmt.Fprintf(p.out, "Select # or filter text (Enter=%d, q=cancel): ", defaultIdx+1)
		} else if filterQuery != "" {
			fmt.Fprint(p.out, "Select # or refine filter (Enter=1, *=all, q=cancel): ")
		} else {
			fmt.Fprint(p.out, "Select # or filter text (q=cancel): ")
		}

		line, err := p.readLine()
		if err != nil {
			return PickerOption{}, err
		}
		trimmed := strings.TrimSpace(line)

		switch {
		case trimmed == "":
			if filterQuery == "" && defaultIdx >= 0 && defaultIdx < len(filtered) {
				return filtered[defaultIdx], nil
			}
			if filterQuery != "" && len(filtered) > 0 {
				return filtered[0], nil
			}
			fmt.Fprintln(p.out, "Please enter a selection number or filter text.")
		case strings.EqualFold(trimmed, "q") || strings.EqualFold(trimmed, "quit"):
			return PickerOption{}, errCancelled
		case trimmed == "*" || strings.EqualFold(trimmed, "all"):
			filtered = options
			filterQuery = ""
		case strings.HasPrefix(trimmed, "#"):
			idStr := strings.TrimPrefix(trimmed, "#")
			id, convErr := strconv.ParseInt(idStr, 10, 64)
			if convErr != nil {
				fmt.Fprintf(p.out, "Invalid ID %q.\n", trimmed)
				continue
			}
			found := false
			for _, opt := range options {
				if opt.ID == id {
					return opt, nil
				}
			}
			if !found {
				fmt.Fprintf(p.out, "No item with ID #%d.\n", id)
			}
		default:
			if idx, convErr := strconv.Atoi(trimmed); convErr == nil {
				if idx >= 1 && idx <= len(filtered) {
					return filtered[idx-1], nil
				}
				fmt.Fprintf(p.out, "Selection %d out of range (1-%d).\n", idx, len(filtered))
				continue
			}

			next := filterPickerOptions(options, trimmed)
			if len(next) == 0 {
				fmt.Fprintf(p.out, "No matches for %q; showing all items.\n", trimmed)
				filtered = options
				filterQuery = ""
				continue
			}
			filtered = next
			filterQuery = trimmed
		}
	}
}

func filterPickerOptions(options []PickerOption, query string) []PickerOption {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return options
	}

	var subMatches []PickerOption
	for _, opt := range options {
		labelLower := strings.ToLower(opt.Label)
		if strings.Contains(labelLower, q) {
			subMatches = append(subMatches, opt)
		}
	}
	if len(subMatches) > 0 {
		return subMatches
	}

	var fuzzyMatches []PickerOption
	for _, opt := range options {
		if fuzzySubsequenceMatch(opt.Label, q) {
			fuzzyMatches = append(fuzzyMatches, opt)
		}
	}
	return fuzzyMatches
}

func fuzzySubsequenceMatch(text, lowerQuery string) bool {
	qRunes := []rune(lowerQuery)
	if len(qRunes) == 0 {
		return true
	}
	qi := 0
	for _, r := range text {
		if unicode.ToLower(r) == qRunes[qi] {
			qi++
			if qi == len(qRunes) {
				return true
			}
		}
	}
	return false
}
