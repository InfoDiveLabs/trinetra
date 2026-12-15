package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUpdateFleetRolloutKey(t *testing.T) {
	c := Default()
	if v, ok := c.Get("update.fleet_rollout"); !ok || v != "accept" {
		t.Fatalf("default = %q %v, want accept", v, ok)
	}
	if c.UpdateFleetRollout() != "accept" {
		t.Fatalf("getter default %q", c.UpdateFleetRollout())
	}
	if err := c.Set("update.fleet_rollout", "refuse"); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("update.fleet_rollout"); v != "refuse" || c.UpdateFleetRollout() != "refuse" {
		t.Fatalf("after set = %q", v)
	}
	if err := c.Set("update.fleet_rollout", "maybe"); err == nil || !strings.Contains(err.Error(), "accept|refuse") {
		t.Fatalf("invalid value accepted: %v", err)
	}
	if err := c.Unset("update.fleet_rollout"); err != nil || c.UpdateFleetRollout() != "accept" {
		t.Fatalf("unset: %v %q", err, c.UpdateFleetRollout())
	}
}

func TestUpdateFleetRolloutKeyInfo(t *testing.T) {
	var found *KeyInfo
	for _, k := range Keys() {
		if k.Name == "update.fleet_rollout" {
			k := k
			found = &k
		}
	}
	if found == nil || found.Group != "Updates" || found.Kind != "enum" {
		t.Fatalf("key info = %+v", found)
	}
}

func TestUpdateFleetRolloutOmittedWhenDefault(t *testing.T) {
	b, err := json.Marshal(Default())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "fleet_rollout") {
		t.Fatalf("default config must not write the key: %s", b)
	}
}
