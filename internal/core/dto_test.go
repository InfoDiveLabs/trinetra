package core

import "testing"

func TestProcessRowKeyDiffersOnPIDReuse(t *testing.T) {
	a := MonitoringProcessView{PID: 1234, Name: "x", StartTicks: 100}
	b := MonitoringProcessView{PID: 1234, Name: "x", StartTicks: 200}
	if a.RowKey() == b.RowKey() {
		t.Fatalf("RowKey equal for reused pid: %q", a.RowKey())
	}
	if got := a.RowKey(); got != "1234:100" {
		t.Errorf("RowKey = %q, want 1234:100", got)
	}
}
