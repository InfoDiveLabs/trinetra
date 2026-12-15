package rollout

import (
	"errors"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

// Window is the recurring period in which new offers may start. The zero value is always
// open. Empty Weekdays means every day; an empty TZ means UTC. Semantics match
// core.Maintenance.
type Window struct {
	Weekdays []int  `json:"weekdays,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	TZ       string `json:"tz,omitempty"`
}

// IsZero reports whether the window is unset (always open).
func (w Window) IsZero() bool {
	return len(w.Weekdays) == 0 && w.From == "" && w.To == "" && w.TZ == ""
}

func (w Window) maintenance() core.Maintenance {
	days := w.Weekdays
	if len(days) == 0 {
		days = []int{0, 1, 2, 3, 4, 5, 6}
	}
	tz := w.TZ
	if tz == "" {
		tz = "UTC"
	}
	return core.Maintenance{Weekdays: days, From: w.From, To: w.To, TZ: tz}
}

// Validate checks the window's fields.
func (w Window) Validate() error {
	if w.IsZero() {
		return nil
	}
	if w.From == "" || w.To == "" {
		return errors.New("from and to are both required")
	}
	for _, v := range []string{w.From, w.To} {
		if _, err := time.Parse("15:04", v); err != nil {
			return errors.New("times must be HH:MM")
		}
	}
	if w.From == w.To {
		return errors.New("from and to must differ")
	}
	for _, d := range w.Weekdays {
		if d < 0 || d > 6 {
			return errors.New("weekdays must be 0 (Sunday) to 6")
		}
	}
	if _, err := time.LoadLocation(w.maintenance().TZ); err != nil {
		return errors.New("unknown time zone")
	}
	return nil
}

// Open reports whether now falls inside the window.
func (w Window) Open(now time.Time) bool {
	if w.IsZero() {
		return true
	}
	occ, ok := core.NextMaintenanceOccurrence(w.maintenance(), now)
	return ok && occ.Start <= now.Unix()
}

// NextOpen returns now when the window is open, otherwise the start of the next opening.
// ok is false when the window never opens.
func (w Window) NextOpen(now time.Time) (time.Time, bool) {
	if w.IsZero() {
		return now, true
	}
	occ, ok := core.NextMaintenanceOccurrence(w.maintenance(), now)
	if !ok {
		return time.Time{}, false
	}
	if occ.Start <= now.Unix() {
		return now, true
	}
	return time.Unix(occ.Start, 0).UTC(), true
}
