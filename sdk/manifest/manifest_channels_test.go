package manifest

import (
	"strings"
	"testing"
)

func channelManifest() Manifest {
	m := validManifest()
	m.Permissions = append(m.Permissions, PermAlertsDeliver)
	m.Contributes.Channels = []ChannelDecl{{Kind: "teams", Title: "Microsoft Teams", Fields: []ChannelField{
		{Key: "url", Title: "Webhook URL", Secret: true, Required: true, Description: "Incoming webhook"},
	}}}
	return m
}

func TestManifestChannelsNeedDeliverPermission(t *testing.T) {
	if err := channelManifest().Validate(); err != nil {
		t.Fatal(err)
	}
	m := channelManifest()
	m.Permissions = []Permission{PermMetricsRead}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), string(PermAlertsDeliver)) {
		t.Fatalf("want alerts.deliver error, got %v", err)
	}
}

func kindN(i int) string { return "k" + string(rune('a'+i)) }

func TestManifestChannelsLimits(t *testing.T) {
	rows := []struct {
		name string
		mut  func(m *Manifest)
	}{
		{"bad kind", func(m *Manifest) { m.Contributes.Channels[0].Kind = "Bad Kind" }},
		{"duplicate kind", func(m *Manifest) { m.Contributes.Channels = append(m.Contributes.Channels, m.Contributes.Channels[0]) }},
		{"too many channels", func(m *Manifest) {
			m.Contributes.Channels = nil
			for i := 0; i < 9; i++ {
				m.Contributes.Channels = append(m.Contributes.Channels, ChannelDecl{Kind: kindN(i) + "x", Title: "T"})
			}
		}},
		{"too many fields", func(m *Manifest) {
			m.Contributes.Channels[0].Fields = nil
			for i := 0; i < 9; i++ {
				m.Contributes.Channels[0].Fields = append(m.Contributes.Channels[0].Fields, ChannelField{Key: kindN(i), Title: "F"})
			}
		}},
		{"empty title", func(m *Manifest) { m.Contributes.Channels[0].Title = "" }},
		{"bad field key", func(m *Manifest) { m.Contributes.Channels[0].Fields[0].Key = "Bad-Key" }},
		{"duplicate field key", func(m *Manifest) {
			m.Contributes.Channels[0].Fields = append(m.Contributes.Channels[0].Fields, m.Contributes.Channels[0].Fields[0])
		}},
		{"empty field title", func(m *Manifest) { m.Contributes.Channels[0].Fields[0].Title = "" }},
	}
	for _, r := range rows {
		m := channelManifest()
		r.mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: want error", r.name)
		}
	}
	m := channelManifest()
	m.Contributes.Channels = nil
	for i := 0; i < 8; i++ {
		m.Contributes.Channels = append(m.Contributes.Channels, ChannelDecl{Kind: kindN(i) + "x", Title: "T"})
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("8 channels should be allowed: %v", err)
	}
}
