package model

import (
	"fmt"
	"strings"
	"time"
)

const (
	HistoryEventAdd     = "add"
	HistoryEventStatus  = "status"
	HistoryEventEdit    = "edit"
	HistoryEventNote    = "note"
	HistoryEventMove    = "move"
	HistoryEventDelete  = "delete"
	HistoryEventRestore = "restore"
	HistoryEventPurge   = "purge"
)

// AllHistoryEventTypes returns all canonical history event types in display order.
func AllHistoryEventTypes() []string {
	return []string{
		HistoryEventAdd,
		HistoryEventStatus,
		HistoryEventEdit,
		HistoryEventNote,
		HistoryEventMove,
		HistoryEventDelete,
		HistoryEventRestore,
		HistoryEventPurge,
	}
}

// ValidateHistoryEventType verifies that eventType is a supported canonical history event type.
func ValidateHistoryEventType(eventType string) error {
	switch eventType {
	case HistoryEventAdd,
		HistoryEventStatus,
		HistoryEventEdit,
		HistoryEventNote,
		HistoryEventMove,
		HistoryEventDelete,
		HistoryEventRestore,
		HistoryEventPurge:
		return nil
	default:
		return fmt.Errorf("invalid event type %q (must be one of: %s)", eventType, strings.Join(AllHistoryEventTypes(), ", "))
	}
}

// HistoryEvent represents an append-only recorded mutation event for a todo.
type HistoryEvent struct {
	ID          int64     `json:"id"`
	TodoID      int64     `json:"todo_id"`
	TodoTopic   string    `json:"todo_topic"`
	EventType   string    `json:"event_type"`
	Summary     string    `json:"summary"`
	Detail      string    `json:"detail,omitempty"`
	Actor       string    `json:"actor,omitempty"`
	OldParentID *int64    `json:"old_parent_id,omitempty"`
	NewParentID *int64    `json:"new_parent_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// HistoryFilter controls which history events are returned.
type HistoryFilter struct {
	ParentID   *int64
	TodoID     *int64
	EventTypes []string
	Since      *time.Time
	Actor      string
	Limit      int
}

// SanitizeSingleLine collapses line breaks and tabs into single spaces, trims whitespace,
// and optionally truncates the result to maxRunes runes with an ellipsis suffix.
func SanitizeSingleLine(s string, maxRunes int) string {
	replaced := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s)
	collapsed := strings.Join(strings.Fields(replaced), " ")
	if maxRunes <= 0 {
		return collapsed
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
