// Package errlogtest captures errlog.Logger output in tests.
package errlogtest

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

// Line is one captured log line.
type Line struct{ Level, Msg string }

type capture struct {
	mu    *sync.Mutex
	lines *[]Line
}

func (c capture) Enabled(context.Context, slog.Level) bool { return true }

func (c capture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	*c.lines = append(*c.lines, Line{Level: r.Level.String(), Msg: r.Message})
	c.mu.Unlock()
	return nil
}

func (c capture) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c capture) WithGroup(string) slog.Handler { return c }

// New returns a Logger that records its lines and a func returning them.
func New(t testing.TB) (errlog.Logger, func() []Line) {
	t.Helper()
	c := capture{mu: &sync.Mutex{}, lines: &[]Line{}}
	return errlog.NewLogger(c, "test"), func() []Line {
		c.mu.Lock()
		defer c.mu.Unlock()
		return append([]Line(nil), *c.lines...)
	}
}
