// Package port declares what the core needs from the outside world and the data it exchanges with it.
package port

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"iter"
)

// Priority orders statements that compete for one pgAdmin login.
type Priority uint8

// Priorities of a statement; interactive ones overtake background ones.
const (
	PriorityUnknown Priority = iota
	PriorityInteractive
	PriorityBackground
)

// TxStatus is the transaction state of a backend after a statement.
type TxStatus uint8

// Transaction states as PostgreSQL reports them in ReadyForQuery.
const (
	TxUnknown TxStatus = iota
	TxIdle
	TxActive
	TxFailed
)

// Target is what a client asked to connect to.
type Target struct {
	User     string
	Database string
}

// Scope identifies one database behind one pgAdmin server.
type Scope struct {
	Instance string `json:"instance"`
	Server   int    `json:"server"`
	Database string `json:"database"`
}

// Column describes one column of a result.
type Column struct {
	Name      string `json:"name"`
	Type      uint32 `json:"type"`
	Table     uint32 `json:"table,omitzero"`
	Attribute int16  `json:"attribute,omitzero"`
}

// Cell is one value in PostgreSQL text format.
type Cell struct {
	Text   string
	IsNull bool
}

// Text returns a non-null cell.
func Text(value string) Cell {
	return Cell{Text: value}
}

// Null returns a null cell.
func Null() Cell {
	return Cell{IsNull: true}
}

// MarshalJSON stores the cell as a string or null.
func (c *Cell) MarshalJSON() ([]byte, error) {
	if c.IsNull {
		return []byte("null"), nil
	}

	return json.Marshal(c.Text)
}

// UnmarshalJSON restores a cell stored by MarshalJSON.
func (c *Cell) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*c = Cell{IsNull: true}

		return nil
	}

	c.IsNull = false

	return json.Unmarshal(data, &c.Text)
}

// Row is one row of a result.
type Row []Cell

// Result is the outcome of one statement; Rows can be consumed once.
type Result struct {
	Columns  []Column
	IsRowset bool
	Rows     iter.Seq2[Row, error]
	Status   string
	Notices  string
}

// Backend is one Query Tool: wider than three methods because a session drives its whole life.
type Backend interface {
	fmt.Stringer
	Run(ctx context.Context, sql string, priority Priority) (*Result, error)
	Autocommit(ctx context.Context) error
	Cancel(ctx context.Context)
	Close(ctx context.Context)
	Tx() TxStatus
	Scope() Scope
}
