package pgadmin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	textTrue  = "t"
	textFalse = "f"
)

// columnInfo is how pgAdmin describes a result column.
type columnInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	TypeCode    uint32 `json:"type_code"`
	TableOID    uint32 `json:"table_oid"`
	TableColumn int16  `json:"table_column"`
}

func columnsOf(described []columnInfo) []port.Column {
	columns := make([]port.Column, 0, len(described))

	for _, c := range described {
		columns = append(columns, port.Column{
			Name:      cmpOr(c.DisplayName, c.Name),
			Type:      c.TypeCode,
			Table:     c.TableOID,
			Attribute: c.TableColumn,
		})
	}

	return columns
}

// rowsOf reads the rows of a result; pgAdmin sends a string there when the statement returned none.
func rowsOf(raw jsontext.Value) [][]jsontext.Value {
	rows := [][]jsontext.Value{}
	if len(raw) == 0 || raw[0] != '[' {
		return rows
	}

	if json.Unmarshal(raw, &rows, lenient) != nil {
		return [][]jsontext.Value{}
	}

	return rows
}

// statusOf reads the status text pgAdmin sends in place of rows.
func statusOf(raw jsontext.Value) string {
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}

	var status string
	if json.Unmarshal(raw, &status, lenient) != nil {
		return ""
	}

	return status
}

func rowOf(raw []jsontext.Value) (port.Row, error) {
	row := make(port.Row, 0, len(raw))

	for _, value := range raw {
		cell, err := cellOf(value)
		if err != nil {
			return nil, err
		}

		row = append(row, cell)
	}

	return row, nil
}

// cellOf turns a JSON value into the text PostgreSQL would send for it.
func cellOf(value jsontext.Value) (port.Cell, error) {
	kind := value.Kind()
	simple := map[jsontext.Kind]port.Cell{
		jsontext.KindNull:   port.Null(),
		jsontext.KindTrue:   port.Text(textTrue),
		jsontext.KindFalse:  port.Text(textFalse),
		jsontext.KindNumber: port.Text(string(value)),
	}

	if cell, isSimple := simple[kind]; isSimple {
		return cell, nil
	}

	if kind == jsontext.KindString {
		var text string
		if err := json.Unmarshal(value, &text, lenient); err != nil {
			return port.Cell{}, fmt.Errorf("decoding a value from pgAdmin: %w", err)
		}

		return port.Text(text), nil
	}

	spaced := value.Clone()
	if err := spaced.Format(jsontext.SpaceAfterColon(true), jsontext.SpaceAfterComma(true)); err != nil {
		return port.Cell{}, fmt.Errorf("formatting a json value from pgAdmin: %w", err)
	}

	return port.Text(string(spaced)), nil
}
