package notify

import (
	"time"

	"github.com/aaronkyriesenbach/bookkeeper/internal/config"
)

type ID string

type Item struct {
	Repository string
	Branch     string
}

type DueKind string

const (
	DueExact     DueKind = "exact"
	DueOnOrAfter DueKind = "onOrAfter"
	DueNextRun   DueKind = "nextRun"
)

type Due struct {
	Kind DueKind
	At   time.Time
}

type Notice struct {
	ID     ID
	Item   Item
	Action config.Action
	Due    Due
}

type CompletedAction struct {
	ID     ID
	Item   Item
	Action config.Action
	Tip    string
}

type QueuedAction struct {
	ID     ID
	Item   Item
	Action config.Action
}

type Problem struct {
	ID         ID
	Repository string
	Message    string
}

type Digest struct {
	Notices   []Notice
	Completed []CompletedAction
	Queued    []QueuedAction
	Problems  []Problem
}
