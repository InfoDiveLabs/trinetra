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

func TestLinkWidgetWire(t *testing.T) {
	w := Widget{Kind: WidgetLink, Title: "t", Link: &LinkWidget{Text: "x", Links: []Link{{Label: "a", URL: "https://github.com/"}}}}
	b, err := json.Marshal(w)
	if err != nil || string(b) != `{"kind":"link","title":"t","link":{"text":"x","links":[{"label":"a","url":"https://github.com/"}]}}` {
		t.Fatalf("%s %v", b, err)
	}
	var out Widget
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(out, w) {
		t.Fatalf("round trip %+v %v", out, err)
	}
	if MaxLinksPerWidget != 4 || MaxLinkURL != 8192 || MaxLinkLabel != 80 {
		t.Fatal("link limits")
	}
}
