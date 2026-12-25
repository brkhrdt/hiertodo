package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"todo/internal/model"
)

// StatusConfig defines a valid todo status and how it renders.
type StatusConfig struct {
	Name   string `json:"name"`
	Symbol string `json:"symbol"`
	Done   bool   `json:"done"`
}

// PriorityConfig defines a valid todo priority level.
type PriorityConfig struct {
	Value   int      `json:"value"`
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
}

// Config holds resolved user configuration and defaults.
type Config struct {
	SourcePath           string
	LoadedFromFile       bool
	Statuses             []StatusConfig
	DefaultStatusName    string
	DoneStatusName       string
	Priorities           []PriorityConfig
	DefaultPriorityName  string
	DefaultChildModeName string
	DBPath               string

	statusByName     map[string]StatusConfig
	priorityByKey    map[string]int
	priorityLabelVal map[int]string
}

type fileConfig struct {
	DBPath           string           `json:"db_path"`
	DefaultChildMode string           `json:"default_child_mode"`
	DefaultStatus    string           `json:"default_status"`
	DoneStatus       string           `json:"done_status"`
	Statuses         []StatusConfig   `json:"statuses"`
	DefaultPriority  string           `json:"default_priority"`
	Priorities       []PriorityConfig `json:"priorities"`
}

// Default returns the built-in default configuration.
func Default() *Config {
	cfg := &Config{
		Statuses: []StatusConfig{
			{Name: model.StatusOpen, Symbol: "[ ]", Done: false},
			{Name: model.StatusDone, Symbol: "[x]", Done: true},
		},
		DefaultStatusName: model.StatusOpen,
		DoneStatusName:    model.StatusDone,
		Priorities: []PriorityConfig{
			{Value: model.PriorityNone, Name: "none"},
			{Value: model.PriorityLow, Name: "low"},
			{Value: model.PriorityMedium, Name: "medium", Aliases: []string{"med"}},
			{Value: model.PriorityHigh, Name: "high"},
		},
		DefaultPriorityName:  "none",
		DefaultChildModeName: model.ChildModeSet,
	}
	_ = cfg.finalize()
	return cfg
}

// ResolvePath resolves the config file path following XDG conventions:
// explicit path > $TODO_CONFIG > $XDG_CONFIG_HOME/todo/config.json > ~/.config/todo/config.json.
func ResolvePath(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if env := strings.TrimSpace(os.Getenv("TODO_CONFIG")); env != "" {
		return env
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "todo", "config.json")
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".config", "todo", "config.json")
	}
	return ""
}

// Load reads and validates configuration from the resolved path.
// If no explicit path was given and the default config file does not exist, Default() is returned.
func Load(explicit string) (*Config, error) {
	path := ResolvePath(explicit)
	cfg := Default()
	cfg.SourcePath = path

	if path == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) && strings.TrimSpace(explicit) == "" {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}

	var fc fileConfig
	if err := json.Unmarshal(data, &fc); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	if len(fc.Statuses) > 0 {
		cfg.Statuses = fc.Statuses
		cfg.DefaultStatusName = fc.DefaultStatus
		cfg.DoneStatusName = fc.DoneStatus
	} else {
		if fc.DefaultStatus != "" {
			cfg.DefaultStatusName = fc.DefaultStatus
		}
		if fc.DoneStatus != "" {
			cfg.DoneStatusName = fc.DoneStatus
		}
	}

	if len(fc.Priorities) > 0 {
		cfg.Priorities = fc.Priorities
		cfg.DefaultPriorityName = fc.DefaultPriority
	} else if fc.DefaultPriority != "" {
		cfg.DefaultPriorityName = fc.DefaultPriority
	}

	if strings.TrimSpace(fc.DefaultChildMode) != "" {
		cfg.DefaultChildModeName = fc.DefaultChildMode
	}
	if strings.TrimSpace(fc.DBPath) != "" {
		cfg.DBPath = expandHome(strings.TrimSpace(fc.DBPath))
	}
	cfg.LoadedFromFile = true

	if err := cfg.finalize(); err != nil {
		return nil, fmt.Errorf("invalid config %q: %w", path, err)
	}
	return cfg, nil
}

// InlineConfig holds programmatic configuration overrides (e.g. from the machine API)
// without reading any files or environment variables.
type InlineConfig struct {
	DefaultChildMode string           `json:"defaultChildMode,omitempty"`
	DefaultStatus    string           `json:"defaultStatus,omitempty"`
	DoneStatus       string           `json:"doneStatus,omitempty"`
	Statuses         []StatusConfig   `json:"statuses,omitempty"`
	DefaultPriority  string           `json:"defaultPriority,omitempty"`
	Priorities       []PriorityConfig `json:"priorities,omitempty"`
}

// FromInline builds and validates a Config from inline settings without touching the filesystem.
func FromInline(ic InlineConfig) (*Config, error) {
	cfg := Default()
	if len(ic.Statuses) > 0 {
		cfg.Statuses = make([]StatusConfig, len(ic.Statuses))
		copy(cfg.Statuses, ic.Statuses)
		cfg.DefaultStatusName = ic.DefaultStatus
		cfg.DoneStatusName = ic.DoneStatus
	} else {
		if ic.DefaultStatus != "" {
			cfg.DefaultStatusName = ic.DefaultStatus
		}
		if ic.DoneStatus != "" {
			cfg.DoneStatusName = ic.DoneStatus
		}
	}
	if len(ic.Priorities) > 0 {
		cfg.Priorities = make([]PriorityConfig, len(ic.Priorities))
		copy(cfg.Priorities, ic.Priorities)
		cfg.DefaultPriorityName = ic.DefaultPriority
	} else if ic.DefaultPriority != "" {
		cfg.DefaultPriorityName = ic.DefaultPriority
	}
	if strings.TrimSpace(ic.DefaultChildMode) != "" {
		cfg.DefaultChildModeName = ic.DefaultChildMode
	}
	if err := cfg.finalize(); err != nil {
		return nil, fmt.Errorf("invalid inline config: %w", err)
	}
	return cfg, nil
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func (c *Config) finalize() error {
	if len(c.Statuses) == 0 {
		return fmt.Errorf("statuses list cannot be empty")
	}
	c.statusByName = make(map[string]StatusConfig, len(c.Statuses))
	firstOpen := ""
	firstDone := ""
	for i := range c.Statuses {
		name := strings.ToLower(strings.TrimSpace(c.Statuses[i].Name))
		if name == "" {
			return fmt.Errorf("status[%d]: name cannot be empty", i)
		}
		if strings.ContainsAny(name, " \t\r\n") {
			return fmt.Errorf("status %q cannot contain whitespace", name)
		}
		if name == "all" {
			return fmt.Errorf("status name %q is reserved", name)
		}
		if _, dup := c.statusByName[name]; dup {
			return fmt.Errorf("duplicate status %q", name)
		}
		sym := strings.TrimSpace(c.Statuses[i].Symbol)
		if sym == "" {
			if c.Statuses[i].Done {
				sym = "[x]"
			} else if name == model.StatusOpen {
				sym = "[ ]"
			} else {
				sym = "[~]"
			}
		}
		c.Statuses[i].Name = name
		c.Statuses[i].Symbol = sym
		c.statusByName[name] = c.Statuses[i]
		if !c.Statuses[i].Done && firstOpen == "" {
			firstOpen = name
		}
		if c.Statuses[i].Done && firstDone == "" {
			firstDone = name
		}
	}

	c.DefaultStatusName = strings.ToLower(strings.TrimSpace(c.DefaultStatusName))
	if c.DefaultStatusName == "" {
		if firstOpen != "" {
			c.DefaultStatusName = firstOpen
		} else {
			c.DefaultStatusName = c.Statuses[0].Name
		}
	}
	if _, ok := c.statusByName[c.DefaultStatusName]; !ok {
		return fmt.Errorf("default_status %q is not defined in statuses", c.DefaultStatusName)
	}

	c.DoneStatusName = strings.ToLower(strings.TrimSpace(c.DoneStatusName))
	if c.DoneStatusName == "" {
		c.DoneStatusName = firstDone
	}
	if c.DoneStatusName == "" {
		return fmt.Errorf("no done status defined (set done_status or mark a status with done: true)")
	}
	doneCfg, ok := c.statusByName[c.DoneStatusName]
	if !ok {
		return fmt.Errorf("done_status %q is not defined in statuses", c.DoneStatusName)
	}
	if !doneCfg.Done {
		return fmt.Errorf("done_status %q must have done: true", c.DoneStatusName)
	}

	if len(c.Priorities) == 0 {
		return fmt.Errorf("priorities list cannot be empty")
	}
	c.priorityByKey = make(map[string]int, len(c.Priorities)*2)
	c.priorityLabelVal = make(map[int]string, len(c.Priorities))
	for i := range c.Priorities {
		p := c.Priorities[i]
		if p.Value < 0 {
			return fmt.Errorf("priority %q value %d must be >= 0", p.Name, p.Value)
		}
		name := strings.ToLower(strings.TrimSpace(p.Name))
		if name == "" {
			return fmt.Errorf("priority[%d]: name cannot be empty", i)
		}
		if strings.ContainsAny(name, " \t\r\n") {
			return fmt.Errorf("priority %q cannot contain whitespace", name)
		}
		if _, dup := c.priorityLabelVal[p.Value]; dup {
			return fmt.Errorf("duplicate priority value %d", p.Value)
		}
		if _, dup := c.priorityByKey[name]; dup {
			return fmt.Errorf("duplicate priority name %q", name)
		}
		c.priorityLabelVal[p.Value] = name
		c.priorityByKey[name] = p.Value
		c.priorityByKey[strconv.Itoa(p.Value)] = p.Value

		cleanAliases := make([]string, 0, len(p.Aliases))
		for _, a := range p.Aliases {
			alias := strings.ToLower(strings.TrimSpace(a))
			if alias == "" {
				continue
			}
			if _, dup := c.priorityByKey[alias]; dup {
				return fmt.Errorf("duplicate priority alias %q", alias)
			}
			c.priorityByKey[alias] = p.Value
			cleanAliases = append(cleanAliases, alias)
		}
		c.Priorities[i].Name = name
		c.Priorities[i].Aliases = cleanAliases
	}

	c.DefaultPriorityName = strings.ToLower(strings.TrimSpace(c.DefaultPriorityName))
	if c.DefaultPriorityName == "" {
		if _, ok := c.priorityByKey["none"]; ok {
			c.DefaultPriorityName = "none"
		} else {
			c.DefaultPriorityName = c.Priorities[0].Name
		}
	}
	if _, ok := c.priorityByKey[c.DefaultPriorityName]; !ok {
		return fmt.Errorf("default_priority %q is not defined in priorities", c.DefaultPriorityName)
	}

	c.DefaultChildModeName = strings.ToLower(strings.TrimSpace(c.DefaultChildModeName))
	if c.DefaultChildModeName == "" {
		c.DefaultChildModeName = model.ChildModeSet
	}
	if err := model.ValidateChildMode(c.DefaultChildModeName); err != nil {
		return fmt.Errorf("default_child_mode: %w", err)
	}

	return nil
}

// ValidateStatus checks whether status is defined in this configuration.
func (c *Config) ValidateStatus(status string) error {
	s := strings.ToLower(strings.TrimSpace(status))
	if _, ok := c.statusByName[s]; !ok {
		return fmt.Errorf("invalid status %q (allowed: %s)", status, strings.Join(c.StatusNames(), ", "))
	}
	return nil
}

// IsDoneStatus reports whether status represents a completed state.
func (c *Config) IsDoneStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if sc, ok := c.statusByName[s]; ok {
		return sc.Done
	}
	return s == model.StatusDone
}

// StatusSymbol returns the tree checkbox/symbol for status.
func (c *Config) StatusSymbol(status string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	if sc, ok := c.statusByName[s]; ok {
		return sc.Symbol
	}
	if s == model.StatusDone {
		return "[x]"
	}
	if s == model.StatusOpen {
		return "[ ]"
	}
	return "[~]"
}

// DefaultStatus returns the configured default status for new/reopened todos.
func (c *Config) DefaultStatus() string {
	return c.DefaultStatusName
}

// DoneStatus returns the configured status used by `todo done`.
func (c *Config) DoneStatus() string {
	return c.DoneStatusName
}

// StatusNames returns all configured status names in declaration order.
func (c *Config) StatusNames() []string {
	out := make([]string, len(c.Statuses))
	for i, s := range c.Statuses {
		out[i] = s.Name
	}
	return out
}

// ParsePriority parses a priority name, alias, or numeric value.
func (c *Config) ParsePriority(raw string) (int, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return c.DefaultPriorityValue(), nil
	}
	if v, ok := c.priorityByKey[trimmed]; ok {
		return v, nil
	}
	return 0, fmt.Errorf("invalid priority %q (allowed: %s)", raw, strings.Join(c.PriorityNames(), ", "))
}

// PriorityLabel returns the display label for priority value p (empty string for default "none" 0).
func (c *Config) PriorityLabel(p int) string {
	if label, ok := c.priorityLabelVal[p]; ok {
		if p == 0 && label == "none" {
			return ""
		}
		return label
	}
	return model.PriorityLabel(p)
}

// ValidPriorityValue reports whether integer priority p is configured.
func (c *Config) ValidPriorityValue(p int) bool {
	_, ok := c.priorityLabelVal[p]
	return ok
}

// PriorityNames returns all configured priority names in declaration order.
func (c *Config) PriorityNames() []string {
	out := make([]string, len(c.Priorities))
	for i, p := range c.Priorities {
		out[i] = p.Name
	}
	return out
}

// DefaultPriority returns the default priority name.
func (c *Config) DefaultPriority() string {
	return c.DefaultPriorityName
}

// DefaultPriorityValue returns the default priority integer value.
func (c *Config) DefaultPriorityValue() int {
	return c.priorityByKey[c.DefaultPriorityName]
}

// DefaultChildMode returns the default child ordering mode ("list" or "set").
func (c *Config) DefaultChildMode() string {
	return c.DefaultChildModeName
}
