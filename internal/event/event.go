// Package event names the log records the bridge writes, so every writer and the journal agree.
package event

// Messages of the records the journal knows how to lay out.
const (
	Statement = "statement"
	Call      = "http"
	Session   = "session"
	Problem   = "problem"
)

// Attribute keys of those records.
const (
	KeyTarget = "target"
	KeyTook   = "took"
	KeyTag    = "tag"
	KeySQL    = "sql"
	KeyLane   = "lane"
	KeyMethod = "method"
	KeyPath   = "path"
	KeyStatus = "status"
	KeyMark   = "mark"
	KeyText   = "text"
)

// Marks of a session record.
const (
	MarkOpened   = "+"
	MarkReleased = "~"
	MarkCanceled = "x"
)
