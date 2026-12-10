package protocol

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestTableWidgetRowActionsWire(t *testing.T) {
	plain, _ := json.Marshal(TableWidget{Columns: []string{"a"}, Rows: [][]string{{"1"}}})
	if string(plain) != `{"columns":["a"],"rows":[["1"]]}` {
		t.Errorf("plain table: %s", plain)
	}
	in := TableWidget{Columns: []string{"a"}, Rows: [][]string{{"1"}}, RowActions: [][]string{{"restart", "stop"}}, RowTargets: []string{"web"}}
	b, _ := json.Marshal(in)
	if string(b) != `{"columns":["a"],"rows":[["1"]],"row_actions":[["restart","stop"]],"row_targets":["web"]}` {
		t.Errorf("row actions: %s", b)
	}
	var out TableWidget
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(in, out) {
		t.Errorf("round trip: %+v %v", out, err)
	}
	if MaxRowActions != 4 || MaxActionRows != 200 {
		t.Errorf("limits %d %d", MaxRowActions, MaxActionRows)
	}
}
