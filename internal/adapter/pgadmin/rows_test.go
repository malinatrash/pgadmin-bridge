package pgadmin

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

func TestCellOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		value    string
		expected port.Cell
	}{
		{name: "null", value: `null`, expected: port.Null()},
		{name: "true", value: `true`, expected: port.Text("t")},
		{name: "false", value: `false`, expected: port.Text("f")},
		{name: "integer past float precision", value: `9007199254740993`, expected: port.Text("9007199254740993")},
		{name: "number keeps its digits", value: `1.50`, expected: port.Text("1.50")},
		{name: "string", value: `"it's \"x\""`, expected: port.Text(`it's "x"`)},
		{name: "escaped non-ascii", value: `"фы"`, expected: port.Text("фы")},
		{name: "object the way jsonb prints", value: `{"a":1,"b":[1,2,{"c":"ф"}]}`, expected: port.Text(`{"a": 1, "b": [1, 2, {"c": "ф"}]}`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, err := cellOf(jsontext.Value(tt.value)); err != nil || got != tt.expected {
				t.Errorf("cellOf(%s) = %+v, %v, want %+v", tt.value, got, err, tt.expected)
			}
		})
	}
}

func TestRowsOfAndStatusOf(t *testing.T) {
	t.Parallel()

	if rows := rowsOf(jsontext.Value(`[[1,"a"],[2,null]]`)); len(rows) != 2 || len(rows[1]) != 2 {
		t.Errorf("rows of a result = %v", rows)
	}

	if rows := rowsOf(jsontext.Value(`"UPDATE 3"`)); len(rows) != 0 {
		t.Errorf("rows of a status = %v", rows)
	}

	if status := statusOf(jsontext.Value(`"UPDATE 3"`)); status != "UPDATE 3" {
		t.Errorf("status = %q", status)
	}

	if status := statusOf(jsontext.Value(`[[1]]`)); status != "" {
		t.Errorf("status of rows = %q", status)
	}
}
