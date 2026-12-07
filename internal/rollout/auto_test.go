package rollout

import "testing"

func decide(mode string, ptrs map[string]string, active *Rollout, nodes []NodeInput, pin string) (*ReleaseChoice, bool) {
	return Decide(mode, ptrs, active, nodes, pin, nil)
}

var stableNodes = []NodeInput{node("a", rep("0.6.0", "stable")), node("b", rep("0.6.1", "stable"))}

func TestDecideNewerThanLowestEligible(t *testing.T) {
	c, sup := decide(ModeAuto, map[string]string{"stable": "0.7.0"}, nil, stableNodes, "")
	if c == nil || c.Version != "0.7.0" || c.Channel != "stable" || sup {
		t.Fatalf("%+v %v", c, sup)
	}
}

func TestDecideAllCurrent(t *testing.T) {
	nodes := []NodeInput{node("a", rep("0.7.0", "stable")), node("b", rep("0.7.1", "stable"))}
	if c, _ := decide(ModeAuto, map[string]string{"stable": "0.7.0"}, nil, nodes, ""); c != nil {
		t.Fatalf("%+v", c)
	}
}

func TestDecideModes(t *testing.T) {
	for _, m := range []string{ModeManual, ModeOff, ""} {
		if c, sup := decide(m, map[string]string{"stable": "0.7.0"}, nil, stableNodes, ""); c != nil || sup {
			t.Fatalf("mode %q: %+v", m, c)
		}
	}
}

func TestDecidePin(t *testing.T) {
	ptrs := map[string]string{"stable": "0.7.0"}
	cases := []struct {
		name string
		pin  string
		want string
	}{
		{"pin above available caps nothing", "0.9.0", "0.7.0"},
		{"pin equal to available", "0.7.0", "0.7.0"},
		{"pin below available targets the pin", "0.6.5", "0.6.5"},
		{"pin below everything", "0.6.0", ""},
		{"pin normalised", "v0.6.5", "0.6.5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := decide(ModeAuto, ptrs, nil, stableNodes, c.pin)
			switch {
			case c.want == "" && got != nil:
				t.Fatalf("want none, got %+v", got)
			case c.want != "" && (got == nil || got.Version != c.want):
				t.Fatalf("want %s, got %+v", c.want, got)
			}
		})
	}
}

func TestDecideActiveRollouts(t *testing.T) {
	ptrs := map[string]string{"stable": "0.7.0"}
	cases := []struct {
		name    string
		active  Rollout
		create  bool
		supersd bool
	}{
		{"in progress", Rollout{Version: "0.6.5", Phase: PhaseBatches}, false, false},
		{"waiting", Rollout{Version: "0.6.5", Phase: PhaseWaiting}, false, false},
		{"paused catchup", Rollout{Version: "0.6.5", Phase: PhaseCatchup, Paused: true}, false, false},
		{"paused in progress", Rollout{Version: "0.6.5", Phase: PhaseCanary, Paused: true}, false, false},
		{"catchup older", Rollout{Version: "0.6.5", Phase: PhaseCatchup}, true, true},
		{"catchup same", Rollout{Version: "0.7.0", Phase: PhaseCatchup}, false, false},
		{"catchup newer", Rollout{Version: "0.8.0", Phase: PhaseCatchup}, false, false},
		{"aborted is not active", Rollout{Version: "0.6.5", Phase: PhaseAborted}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := c.active
			got, sup := decide(ModeAuto, ptrs, &a, stableNodes, "")
			if (got != nil) != c.create || sup != c.supersd {
				t.Fatalf("create %+v supersede %v", got, sup)
			}
		})
	}
}

func TestDecideStableAndBetaPointers(t *testing.T) {
	ptrs := map[string]string{"stable": "0.7.0", "beta": "0.8.0-beta.1"}
	stableOnly := []NodeInput{node("a", rep("0.6.0", "stable"))}
	if c, _ := decide(ModeAuto, ptrs, nil, stableOnly, ""); c == nil || c.Version != "0.7.0" || c.Channel != "stable" {
		t.Fatalf("stable hosts never take beta: %+v", c)
	}
	withBeta := []NodeInput{node("a", rep("0.6.0", "stable")), node("b", rep("0.6.0", "beta"))}
	if c, _ := decide(ModeAuto, ptrs, nil, withBeta, ""); c == nil || c.Version != "0.8.0-beta.1" || c.Channel != "beta" {
		t.Fatalf("newest acceptable wins: %+v", c)
	}
	betaOld := []NodeInput{node("b", rep("0.8.0", "beta"))}
	if c, _ := decide(ModeAuto, ptrs, nil, betaOld, ""); c != nil {
		t.Fatalf("a beta host already past the pointers: %+v", c)
	}
}

func TestDecideIgnoresBadPointersAndIneligibleNodes(t *testing.T) {
	refuses := rep("0.6.0", "stable")
	refuses.Accept = false
	nodes := []NodeInput{node("a", refuses), node("b", nil)}
	if c, _ := decide(ModeAuto, map[string]string{"stable": "0.7.0", "beta": "junk"}, nil, nodes, ""); c != nil {
		t.Fatalf("nobody can take it: %+v", c)
	}
	self := node("m", rep("0.6.0", "stable"))
	self.Self = true
	if c, _ := decide(ModeAuto, map[string]string{"stable": "0.7.0"}, nil, []NodeInput{self}, ""); c == nil {
		t.Fatal("a master alone still rolls")
	}
}

func TestDecideSkipsAbortedVersion(t *testing.T) {
	ptrs := map[string]string{"stable": "0.7.0"}
	if c, _ := Decide(ModeAuto, ptrs, nil, stableNodes, "", map[string]bool{"0.7.0": true}); c != nil {
		t.Fatalf("%+v", c)
	}
	if c, _ := Decide(ModeAuto, ptrs, nil, stableNodes, "0.6.5", map[string]bool{"0.7.0": true}); c == nil || c.Version != "0.6.5" {
		t.Fatalf("%+v", c)
	}
	if c, _ := Decide(ModeAuto, ptrs, nil, stableNodes, "0.6.5", map[string]bool{"0.6.5": true}); c != nil {
		t.Fatalf("%+v", c)
	}
}
