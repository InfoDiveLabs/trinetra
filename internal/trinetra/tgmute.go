package trinetra

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	minMute = time.Minute
	maxMute = 7 * 24 * time.Hour
)

// parseMuteDuration accepts Go durations ("90m", "1h30m"), a "<n>d" day count, or a bare
// number of minutes, within [1m, 7d].
func parseMuteDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	var d time.Duration
	switch {
	case s == "":
		return 0, fmt.Errorf("missing duration")
	case strings.HasSuffix(s, "d"):
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		d = time.Duration(n) * 24 * time.Hour
	default:
		if n, err := strconv.Atoi(s); err == nil {
			d = time.Duration(n) * time.Minute
		} else if pd, err := time.ParseDuration(s); err == nil {
			d = pd
		} else {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
	}
	if d < minMute || d > maxMute {
		return 0, fmt.Errorf("duration must be between 1m and 7d")
	}
	return d, nil
}

// muteState is the transient alert mute set from Telegram, persisted so a daemon restart
// does not silently unmute. A nil *muteState is never muted.
type muteState struct {
	mu    sync.Mutex
	path  string
	until int64
}

type muteFile struct {
	Until int64 `json:"until"`
}

func loadMute(path string) *muteState {
	m := &muteState{path: path}
	if b, err := os.ReadFile(path); err == nil {
		var f muteFile
		if json.Unmarshal(b, &f) == nil {
			m.until = f.Until
		}
	}
	return m
}

// Until reports the mute's end time and whether it is active at now.
func (m *muteState) Until(now time.Time) (time.Time, bool) {
	if m == nil {
		return time.Time{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.until <= now.Unix() {
		return time.Time{}, false
	}
	return time.Unix(m.until, 0), true
}

// Set mutes until t and persists it.
func (m *muteState) Set(t time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.until = t.Unix()
	return m.save()
}

// Clear ends the mute and persists that.
func (m *muteState) Clear() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.until = 0
	return m.save()
}

func (m *muteState) save() error {
	b, _ := json.Marshal(muteFile{Until: m.until})
	return writeFileAtomic(m.path, b, 0o644)
}

// quietNow is whether local delivery is in a quiet window: configured quiet hours or an
// active mute. Routes then apply their usual critical-overrides-quiet rule.
func quietNow(spec string, m *muteState, now time.Time) bool {
	if _, on := m.Until(now); on {
		return true
	}
	return inQuietHours(spec, now)
}
