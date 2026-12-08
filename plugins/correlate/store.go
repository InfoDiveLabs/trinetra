package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	maxReports  = 50
	reportsFile = "reports.json"
)

// ContainerEvent is a container state change seen between two polls.
type ContainerEvent struct {
	Name string `json:"name"`
	At   int64  `json:"at"`
	What string `json:"what"`
}

// Report is what moved around one alert's fire time.
type Report struct {
	Key      string           `json:"key"`
	Severity string           `json:"severity"`
	Title    string           `json:"title,omitempty"`
	Fired    int64            `json:"fired"`
	Created  int64            `json:"created"`
	Movers   []Mover          `json:"movers"`
	Events   []ContainerEvent `json:"events"`
	Examined int              `json:"examined"`
	Skipped  int              `json:"skipped,omitempty"`
	Failed   int              `json:"failed,omitempty"`
}

// ReportStore keeps the most recent reports in a JSON file in the plugin state directory.
type ReportStore struct {
	mu      sync.Mutex
	path    string
	reports []Report
}

// OpenReports loads the stored reports; an unreadable file is reported and replaced by an empty list.
func OpenReports(dir string) (*ReportStore, error) {
	s := &ReportStore{path: filepath.Join(dir, reportsFile)}
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &s.reports)
	}
	if err != nil {
		s.reports = nil
		return s, fmt.Errorf("reports file ignored: %w", err)
	}
	if len(s.reports) > maxReports {
		s.reports = s.reports[len(s.reports)-maxReports:]
	}
	return s, nil
}

// Add appends r, drops the oldest beyond the limit and writes the file.
func (s *ReportStore) Add(r Report) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, r)
	if len(s.reports) > maxReports {
		s.reports = s.reports[len(s.reports)-maxReports:]
	}
	b, err := json.Marshal(s.reports)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// All returns the reports, newest first.
func (s *ReportStore) All() []Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Report, len(s.reports))
	for i, r := range s.reports {
		out[len(out)-1-i] = r
	}
	return out
}

// Has reports whether a report for this alert instance exists.
func (s *ReportStore) Has(key string, fired int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reports {
		if r.Key == key && r.Fired == fired {
			return true
		}
	}
	return false
}
