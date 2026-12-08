package rollout

import (
	"fmt"
	"reflect"
	"testing"
)

func rep(running, channel string) *NodeReport {
	return &NodeReport{Arch: "amd64", Channel: channel, Accept: true, Running: running}
}

func node(id string, r *NodeReport, tags ...string) NodeInput {
	return NodeInput{ID: id, Name: id, Tags: tags, Link: LinkOnline, Report: r}
}

var rel = ReleaseInfo{Version: "0.7.0", Channel: "stable", MinUpgradeFrom: "0.5.0"}

func plan(t *testing.T, nodes []NodeInput, mod func(*Settings), holds Holds) PlanResult {
	t.Helper()
	s := DefaultSettings()
	s.CanaryCount = 0
	if mod != nil {
		mod(&s)
	}
	return Plan(rel, nodes, s, holds)
}

func TestPlanSkipReasons(t *testing.T) {
	refuses := rep("0.6.0", "stable")
	refuses.Accept = false
	bad := rep("0.6.0", "stable")
	bad.Bad = []string{"v0.7.0"}
	revoked := node("rv", rep("0.6.0", "stable"))
	revoked.Revoked = true
	cases := []struct {
		name  string
		n     NodeInput
		holds Holds
		want  SkipReason
	}{
		{"unsupported", node("n", nil), nil, SkipUnsupported},
		{"refuses", node("n", refuses), nil, SkipRefuses},
		{"channel off", node("n", rep("0.6.0", "off")), nil, SkipChannel},
		{"stable host beta release", node("n", rep("0.6.0", "stable")), nil, SkipNone},
		{"held by node", node("n", rep("0.6.0", "stable")), Holds{"n": {}}, SkipHeld},
		{"held by tag", node("n", rep("0.6.0", "stable"), "db"), Holds{"tag:db": {}}, SkipHeld},
		{"other tag hold", node("n", rep("0.6.0", "stable"), "web"), Holds{"tag:db": {}}, SkipNone},
		{"blocked", node("n", rep("0.4.9", "stable")), nil, SkipBlocked},
		{"current equal", node("n", rep("0.7.0", "stable")), nil, SkipCurrent},
		{"current newer", node("n", rep("v0.7.1", "stable")), nil, SkipCurrent},
		{"bad", node("n", bad), nil, SkipBad},
		{"revoked", revoked, nil, SkipRevoked},
		{"unparsable running", node("n", rep("dev", "stable")), nil, SkipUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := plan(t, []NodeInput{c.n}, nil, c.holds)
			if got := p.Skipped[c.n.ID]; got != c.want {
				t.Fatalf("skip = %q, want %q", got, c.want)
			}
		})
	}
}

func TestPlanChannelMismatchBetaRelease(t *testing.T) {
	r := ReleaseInfo{Version: "0.7.0-beta.1", Channel: "beta", MinUpgradeFrom: "0.5.0"}
	p := Plan(r, []NodeInput{node("s", rep("0.6.0", "stable")), node("b", rep("0.6.0", "beta"))}, DefaultSettings(), nil)
	if p.Skipped["s"] != SkipChannel || p.Skipped["b"] != SkipNone {
		t.Fatalf("skipped = %v", p.Skipped)
	}
}

func TestPlanBetaNodeGetsStableRelease(t *testing.T) {
	p := plan(t, []NodeInput{node("b", rep("0.6.0", "beta"))}, nil, nil)
	if p.Skipped["b"] != SkipNone || len(p.Batches) != 1 {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanCanaryByTag(t *testing.T) {
	nodes := []NodeInput{
		node("a", rep("0.6.0", "stable")),
		node("b", rep("0.6.0", "stable"), "canary"),
		node("c", rep("0.6.0", "stable"), "canary"),
		node("d", rep("0.6.0", "stable")),
	}
	p := plan(t, nodes, func(s *Settings) { s.CanaryCount = 1; s.BatchSize = "10" }, nil)
	if !reflect.DeepEqual(p.Canary, []string{"b", "c"}) {
		t.Fatalf("canary = %v", p.Canary)
	}
	if !reflect.DeepEqual(p.Batches, [][]string{{"a", "d"}}) {
		t.Fatalf("batches = %v", p.Batches)
	}
}

func TestPlanCanaryCount(t *testing.T) {
	nodes := []NodeInput{node("z", rep("0.6.0", "stable")), node("a", rep("0.6.0", "stable")), node("m", rep("0.6.0", "stable"))}
	p := plan(t, nodes, func(s *Settings) { s.CanaryCount = 2; s.BatchSize = "5" }, nil)
	if !reflect.DeepEqual(p.Canary, []string{"a", "m"}) || !reflect.DeepEqual(p.Batches, [][]string{{"z"}}) {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanNoCanary(t *testing.T) {
	nodes := []NodeInput{node("a", rep("0.6.0", "stable")), node("b", rep("0.6.0", "stable"))}
	p := plan(t, nodes, func(s *Settings) { s.CanaryCount = 0; s.BatchSize = "5" }, nil)
	if len(p.Canary) != 0 || !reflect.DeepEqual(p.Batches, [][]string{{"a", "b"}}) {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanCanaryTagSkippedNodeNotCanary(t *testing.T) {
	cur := node("c", rep("0.7.0", "stable"), "canary")
	nodes := []NodeInput{cur, node("a", rep("0.6.0", "stable"))}
	p := plan(t, nodes, func(s *Settings) { s.CanaryCount = 0 }, nil)
	if len(p.Canary) != 0 {
		t.Fatalf("canary = %v", p.Canary)
	}
}

func TestPlanBatchSizing(t *testing.T) {
	mk := func(n int) []NodeInput {
		var out []NodeInput
		for i := 0; i < n; i++ {
			out = append(out, node(fmt.Sprintf("n%02d", i), rep("0.6.0", "stable")))
		}
		return out
	}
	sizes := func(b [][]string) []int {
		var o []int
		for _, x := range b {
			o = append(o, len(x))
		}
		return o
	}
	cases := []struct {
		n     int
		batch string
		want  []int
	}{
		{7, "25%", []int{2, 2, 2, 1}},
		{7, "3", []int{3, 3, 1}},
		{1, "10%", []int{1}},
		{10, "100%", []int{10}},
		{10, "1", []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1}},
		{0, "25%", nil},
	}
	for _, c := range cases {
		p := plan(t, mk(c.n), func(s *Settings) { s.BatchSize = c.batch }, nil)
		if got := sizes(p.Batches); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%d nodes at %s: sizes %v, want %v", c.n, c.batch, got, c.want)
		}
	}
}

func TestPlanPercentOfRemainingAfterCanary(t *testing.T) {
	var nodes []NodeInput
	for i := 0; i < 9; i++ {
		nodes = append(nodes, node(fmt.Sprintf("n%d", i), rep("0.6.0", "stable")))
	}
	p := plan(t, nodes, func(s *Settings) { s.CanaryCount = 1; s.BatchSize = "50%" }, nil)
	if len(p.Canary) != 1 || len(p.Batches) != 2 || len(p.Batches[0]) != 4 || len(p.Batches[1]) != 4 {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanDeterministicOrder(t *testing.T) {
	a := NodeInput{ID: "2", Name: "same", Report: rep("0.6.0", "stable")}
	b := NodeInput{ID: "1", Name: "same", Report: rep("0.6.0", "stable")}
	c := NodeInput{ID: "9", Name: "alpha", Report: rep("0.6.0", "stable")}
	p1 := plan(t, []NodeInput{a, b, c}, func(s *Settings) { s.BatchSize = "10" }, nil)
	p2 := plan(t, []NodeInput{c, b, a}, func(s *Settings) { s.BatchSize = "10" }, nil)
	want := [][]string{{"9", "1", "2"}}
	if !reflect.DeepEqual(p1.Batches, want) || !reflect.DeepEqual(p2.Batches, want) {
		t.Fatalf("batches = %v / %v", p1.Batches, p2.Batches)
	}
}

func TestPlanSelfStage(t *testing.T) {
	self := func(r *NodeReport) NodeInput {
		n := node("m", r)
		n.Self = true
		return n
	}
	cases := []struct {
		name string
		n    NodeInput
		mod  func(*Settings)
		want SelfStage
	}{
		{"runs", self(rep("0.6.0", "stable")), nil, SelfStage{Run: true}},
		{"excluded", self(rep("0.6.0", "stable")), func(s *Settings) { s.IncludeMaster = false }, SelfStage{Reason: SkipExcluded}},
		{"channel off", self(rep("0.6.0", "off")), nil, SelfStage{Reason: SkipChannel}},
		{"channel mismatch", self(rep("0.6.0", "stable")), func(s *Settings) {}, SelfStage{Run: true}},
		{"current", self(rep("0.7.0", "stable")), nil, SelfStage{Reason: SkipCurrent}},
		{"no report", self(nil), nil, SelfStage{Reason: SkipUnsupported}},
		{"blocked", self(rep("0.4.0", "stable")), nil, SelfStage{Reason: SkipBlocked}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := plan(t, []NodeInput{c.n}, c.mod, nil)
			if p.Self != c.want {
				t.Fatalf("self = %+v, want %+v", p.Self, c.want)
			}
			if len(p.Batches) != 0 || len(p.Canary) != 0 {
				t.Fatalf("self must not be batched: %+v", p)
			}
		})
	}
}

func TestPlanNoSelfNode(t *testing.T) {
	p := plan(t, []NodeInput{node("a", rep("0.6.0", "stable"))}, nil, nil)
	if p.Self.Run || p.Self.Reason != SkipExcluded {
		t.Fatalf("self = %+v", p.Self)
	}
}

func TestPlanFloorAboveTargetIsCurrent(t *testing.T) {
	r := rep("0.6.0", "stable")
	r.Floor = "0.7.1"
	p := plan(t, []NodeInput{node("n", r)}, nil, nil)
	if p.Skipped["n"] != SkipCurrent {
		t.Fatalf("skipped = %v", p.Skipped)
	}
}
