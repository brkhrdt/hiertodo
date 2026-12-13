package model

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	StatusOpen = "open"
	StatusDone = "done"

	ChildModeList = "list"
	ChildModeSet  = "set"

	PriorityNone   = 0
	PriorityLow    = 1
	PriorityMedium = 2
	PriorityHigh   = 3
)

// Todo represents a hierarchical todo item stored in SQLite.
type Todo struct {
	ID          int64
	Topic       string
	Description string
	ParentID    *int64
	ChildMode   string
	Position    int
	Priority    int
	Status      string
	CompletedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

// Note represents an append-only timestamped log entry on a todo.
type Note struct {
	ID        int64
	TodoID    int64
	Content   string
	CreatedAt time.Time
}

// NoteSummary holds aggregated note metadata for a todo.
type NoteSummary struct {
	Count      int
	LastNoteAt time.Time
}

// SearchMatch records which fields of a todo matched a search query.
type SearchMatch struct {
	TodoID             int64
	MatchedTopic       bool
	MatchedDescription bool
	MatchedNotes       []*Note
}

// CreateInput holds parameters for creating a new todo.
type CreateInput struct {
	Topic       string
	Description string
	ParentID    *int64
	ChildMode   string
	Position    *int
	Priority    int
}

// UpdateInput holds optional partial-update fields for an existing todo.
type UpdateInput struct {
	Topic       *string
	Description *string
	ChildMode   *string
	SetParent   bool
	ParentID    *int64
	Position    *int
	Priority    *int
}

// ListFilter controls visibility of soft-deleted todos when listing.
type ListFilter struct {
	IncludeDeleted bool
	OnlyDeleted    bool
}

// ValidateChildMode verifies that mode is either "list" or "set".
func ValidateChildMode(mode string) error {
	switch mode {
	case ChildModeList, ChildModeSet:
		return nil
	default:
		return fmt.Errorf("invalid child mode %q (must be 'list' or 'set')", mode)
	}
}

// ValidateStatus verifies that status is either "open" or "done".
func ValidateStatus(status string) error {
	switch status {
	case StatusOpen, StatusDone:
		return nil
	default:
		return fmt.Errorf("invalid status %q (must be 'open' or 'done')", status)
	}
}

// ParsePriority parses a priority string (none/0, low/1, medium/med/2, high/3).
func ParsePriority(s string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "0", "":
		return PriorityNone, nil
	case "low", "1":
		return PriorityLow, nil
	case "medium", "med", "2":
		return PriorityMedium, nil
	case "high", "3":
		return PriorityHigh, nil
	default:
		return 0, fmt.Errorf("invalid priority %q (must be none, low, medium, or high)", s)
	}
}

// PriorityLabel returns a human-readable label for a priority level.
func PriorityLabel(p int) string {
	switch p {
	case PriorityNone:
		return ""
	case PriorityLow:
		return "low"
	case PriorityMedium:
		return "medium"
	case PriorityHigh:
		return "high"
	default:
		return strconv.Itoa(p)
	}
}
