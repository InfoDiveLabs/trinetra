package main

import "testing"

func tg(id string, t float64) GPU { return GPU{ID: id, Name: "card " + id, TempC: &t} }

func TestHotAlertHysteresis(t *testing.T) {
	r := NewRules()
	steps := []struct {
		temp    float64
		raise   bool
		resolve bool
	}{
		{70, false, false},
		{84.9, false, false},
		{85, true, false},
		{90, false, false},
		{82, false, false},
		{80, false, false},
		{79.9, false, true},
		{79, false, false},
		{86, true, false},
	}
	for i, s := range steps {
		ops := r.Observe([]GPU{tg("0", s.temp)}, 85)
		var raised, resolved bool
		for _, o := range ops {
			if o.Key != "gpu.0.hot" {
				t.Fatalf("step %d key %q", i, o.Key)
			}
			raised = raised || (!o.Resolve && o.Severity == "warning")
			resolved = resolved || o.Resolve
		}
		if raised != s.raise || resolved != s.resolve {
			t.Fatalf("step %d (%v C): raise=%v resolve=%v, want %v %v", i, s.temp, raised, resolved, s.raise, s.resolve)
		}
	}
}

func TestHotAlertResolvesWhenGPUVanishesAndRevert(t *testing.T) {
	r := NewRules()
	ops := r.Observe([]GPU{tg("amd0", 95), tg("1", 50)}, 85)
	if len(ops) != 1 || ops[0].Key != "gpu.amd0.hot" {
		t.Fatalf("ops = %+v", ops)
	}
	r.Revert(ops[0])
	if ops = r.Observe([]GPU{tg("amd0", 95)}, 85); len(ops) != 1 || ops[0].Resolve {
		t.Fatalf("raise must retry after revert: %+v", ops)
	}
	ops = r.Observe(nil, 85)
	if len(ops) != 1 || !ops[0].Resolve || ops[0].Key != "gpu.amd0.hot" {
		t.Fatalf("ops = %+v", ops)
	}
	r.Revert(ops[0])
	if ops = r.Observe(nil, 85); len(ops) != 1 || !ops[0].Resolve {
		t.Fatalf("resolve must retry after revert: %+v", ops)
	}
}

func TestNoTempNoAlert(t *testing.T) {
	r := NewRules()
	if ops := r.Observe([]GPU{{ID: "intel0"}}, 85); len(ops) != 0 {
		t.Fatalf("ops = %+v", ops)
	}
}
