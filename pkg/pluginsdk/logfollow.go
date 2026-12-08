package pluginsdk

import (
	"context"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// LogFollowOptions tunes FollowLogFileWith; FromStart reads the file from offset 0 instead of its current end, and Poll (default one second) is the wait at end of file.
type LogFollowOptions struct {
	FromStart bool
	Poll      time.Duration
}

// FollowLogFile calls fn with each new chunk appended to the granted host log file at path, starting at its current end, until ctx ends or fn fails.
// It follows rotation by rename (draining the old file first) and copytruncate; it needs logs.files.
func (p *Plugin) FollowLogFile(ctx context.Context, path string, fn func(chunk []byte) error) error {
	return p.FollowLogFileWith(ctx, path, LogFollowOptions{}, fn)
}

func logMissing(err error) bool { return err != nil && strings.Contains(err.Error(), "does not exist") }

// FollowLogFileWith is FollowLogFile with options; it returns ctx.Err() when ctx ends.
func (p *Plugin) FollowLogFileWith(ctx context.Context, path string, o LogFollowOptions, fn func(chunk []byte) error) error {
	poll := o.Poll
	if poll <= 0 {
		poll = time.Second
	}
	wait := func() error {
		t := time.NewTimer(poll)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
	var (
		id      string
		off     int64
		started = o.FromStart
	)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !started {
			started = true
			r, err := p.ReadLogFile(plugin.ReadLogFileRequest{Path: path, Offset: -1, Max: 1})
			if err != nil && !logMissing(err) {
				return err
			}
			if err == nil {
				id, off = r.ID, r.Size
			}
		}
		r, err := p.ReadLogFile(plugin.ReadLogFileRequest{Path: path, Offset: off, Max: plugin.MaxLogRead})
		if logMissing(err) {
			if err := wait(); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case id == "":
			id = r.ID
		case r.ID != id:
			if err := p.drainLog(ctx, id, off, fn); err != nil {
				return err
			}
			id, off = r.ID, 0
			continue
		case r.Size < off:
			off = 0
			continue
		}
		if len(r.Data) > 0 {
			off += int64(len(r.Data))
			if err := fn(r.Data); err != nil {
				return err
			}
			if !r.EOF {
				continue
			}
		}
		if err := wait(); err != nil {
			return err
		}
	}
}

// drainLog delivers what is left of the file that had id when it was last read up to off, now found under its rotated name.
func (p *Plugin) drainLog(ctx context.Context, id string, off int64, fn func([]byte) error) error {
	list, err := p.LogFiles()
	if err != nil {
		return nil
	}
	for _, f := range list.Files {
		if f.ID != id {
			continue
		}
		for off < f.Size {
			if err := ctx.Err(); err != nil {
				return err
			}
			r, err := p.ReadLogFile(plugin.ReadLogFileRequest{Path: f.Path, Offset: off, Max: plugin.MaxLogRead})
			if err != nil || r.ID != id || len(r.Data) == 0 {
				return nil
			}
			off += int64(len(r.Data))
			if err := fn(r.Data); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}
