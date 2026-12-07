package trinetra

import (
	"path/filepath"
	"testing"
	"time"
)

func TestParseMuteDuration(t *testing.T) {
	ok := map[string]time.Duration{
		"10m": 10 * time.Minute, "2h": 2 * time.Hour, "1d": 24 * time.Hour,
		"90": 90 * time.Minute, "1h30m": 90 * time.Minute, "7d": 7 * 24 * time.Hour,
	}
	for in, want := range ok {
		got, err := parseMuteDuration(in)
		if err != nil || got != want {
			t.Errorf("parseMuteDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "0", "-5m", "30s", "8d", "0m", "1e3h"} {
		if d, err := parseMuteDuration(in); err == nil {
			t.Errorf("parseMuteDuration(%q) = %v, want error", in, d)
		}
	}
}

func TestMuteStatePersistsAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mute.json")
	now := time.Unix(1_000_000, 0)
	m := loadMute(path)
	if _, on := m.Until(now); on {
		t.Fatal("fresh state muted")
	}
	until := now.Add(10 * time.Minute)
	if err := m.Set(until); err != nil {
		t.Fatal(err)
	}
	if got, on := loadMute(path).Until(now); !on || !got.Equal(until) {
		t.Errorf("after restart Until = %v, %v; want %v, true", got, on, until)
	}
	if _, on := loadMute(path).Until(now.Add(11 * time.Minute)); on {
		t.Error("mute still active after expiry")
	}
	if err := m.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, on := loadMute(path).Until(now); on {
		t.Error("cleared mute survived restart")
	}
}

func TestMuteStateNilSafeAndCorruptFile(t *testing.T) {
	var m *muteState
	if _, on := m.Until(time.Now()); on {
		t.Error("nil mute active")
	}
	path := filepath.Join(t.TempDir(), "mute.json")
	if err := writeFileAtomic(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, on := loadMute(path).Until(time.Now()); on {
		t.Error("corrupt file muted")
	}
}

func TestQuietNowCombinesQuietHoursAndMute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mute.json")
	m := loadMute(path)
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if quietNow("", m, noon) {
		t.Error("no quiet hours, no mute: quiet")
	}
	if !quietNow("11-13", m, noon) {
		t.Error("quiet hours ignored")
	}
	_ = m.Set(noon.Add(time.Minute))
	if !quietNow("", m, noon) {
		t.Error("mute ignored")
	}
	if quietNow("", m, noon.Add(2*time.Minute)) {
		t.Error("expired mute still quiet")
	}
}
