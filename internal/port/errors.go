package port

import "errors"

// ErrNotFound reports a missing stored document.
var ErrNotFound = errors.New("port: not found")

// PgError is a statement failure; the session goes on.
type PgError struct {
	Severity string
	Code     string
	Message  string
	Detail   string
	Hint     string
	Position int
}

// Error returns the primary message.
func (e *PgError) Error() string {
	return e.Message
}

// LostError means the backend is gone; IsSafe says the statement never ran.
type LostError struct {
	Reason string
	IsSafe bool
}

// Error returns why the backend was lost.
func (e *LostError) Error() string {
	return e.Reason
}
