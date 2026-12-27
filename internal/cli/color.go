package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
)

type colorMode string

const (
	colorAuto   colorMode = "auto"
	colorAlways colorMode = "always"
	colorNever  colorMode = "never"

	ansiTodoID = "\x1b[36m"
	ansiMatch  = "\x1b[1;33m"
)

func parseColorMode(raw string) (colorMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(colorAuto):
		return colorAuto, nil
	case string(colorAlways):
		return colorAlways, nil
	case string(colorNever):
		return colorNever, nil
	default:
		return "", fmt.Errorf("invalid --color value %q (must be auto, always, or never)", raw)
	}
}

type colorModeFlag struct {
	mode colorMode
	seen bool
}

func (f *colorModeFlag) String() string {
	if f.mode == "" {
		return string(colorAuto)
	}
	return string(f.mode)
}

func (f *colorModeFlag) Set(val string) error {
	m, err := parseColorMode(val)
	if err != nil {
		return err
	}
	f.mode = m
	f.seen = true
	return nil
}

var isTerminalWriter = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func resolveColorEnabled(mode colorMode, stdout io.Writer) bool {
	switch mode {
	case colorAlways:
		return true
	case colorNever:
		return false
	default:
		if os.Getenv("NO_COLOR") != "" {
			return false
		}
		if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
			return false
		}
		return isTerminalWriter(stdout)
	}
}

type styler struct {
	enabled bool
}

func newStyler(mode colorMode, stdout io.Writer) styler {
	return styler{enabled: resolveColorEnabled(mode, stdout)}
}

func (s styler) todoID(id int64) string {
	raw := fmt.Sprintf("#%d", id)
	if !s.enabled {
		return raw
	}
	return ansiTodoID + raw + ansiReset
}

func (s styler) highlightMatches(text, query string) string {
	if !s.enabled {
		return text
	}
	q := strings.TrimSpace(query)
	if q == "" || text == "" {
		return text
	}
	textRunes := []rune(text)
	qRunes := []rune(q)
	qLen := len(qRunes)
	if qLen == 0 || len(textRunes) < qLen {
		return text
	}

	var b strings.Builder
	i := 0
	for i <= len(textRunes)-qLen {
		window := string(textRunes[i : i+qLen])
		if strings.EqualFold(window, q) {
			b.WriteString(ansiMatch)
			b.WriteString(window)
			b.WriteString(ansiReset)
			i += qLen
			continue
		}
		b.WriteRune(textRunes[i])
		i++
	}
	if i < len(textRunes) {
		b.WriteString(string(textRunes[i:]))
	}
	return b.String()
}
