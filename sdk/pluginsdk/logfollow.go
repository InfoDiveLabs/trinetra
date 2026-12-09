package pluginsdk

import (
	"context"
	"errors"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const maxFollowBackoff = 30 * time.Second

// LogFollowOptions tunes FollowLogFileWith; FromStart reads the file from offset 0 instead of its current end, and Poll (default one second) is the wait at end of file.
// OnGap, when set, is told why data may have been missed (a rotated file that could not be drained); the follow goes on.
type LogFollowOptions struct {
	FromStart bool
	Poll      time.Duration
	OnGap     func(reason string)
}

// FollowLogFile calls fn with each new chunk appended to the granted host log file at path, starting at its current end, until ctx ends or fn fails.
// It follows rotation by rename (draining the old file first) and copytruncate, but a copytruncated file that regrows past the old offset between two polls is not noticed; it needs logs.files.
func (p *Plugin) FollowLogFile(ctx context.Context, path string, fn func(chunk []byte) error) error {
	return p.FollowLogFileWith(ctx, path, LogFollowOptions{}, fn)
}

type follower struct {
	p    *Plugin
	ctx  context.Context
	poll time.Duration
	cur  time.Duration

	listFn func() (protocol.LogFilesResponse, error)
}

func (f *follower) sleep(d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-f.ctx.Done():
		return f.ctx.Err()
	case <-t.C:
		return nil
	}
}

func (f *follower) backoff() error {
	if f.cur == 0 {
		f.cur = f.poll
	} else {
		f.cur = min(f.cur*2, max(maxFollowBackoff, f.poll))
	}
	return f.sleep(f.cur)
}

func throttled(err error) bool {
	return errors.Is(err, protocol.ErrRateLimited) || errors.Is(err, protocol.ErrBusy)
}

// read is ReadLogFile that waits out host rate limits instead of failing.
func (f *follower) read(req protocol.ReadLogFileRequest) (protocol.ReadLogFileResponse, error) {
	for {
		if err := f.ctx.Err(); err != nil {
			return protocol.ReadLogFileResponse{}, err
		}
		r, err := f.p.ReadLogFile(req)
		if throttled(err) {
			if err := f.backoff(); err != nil {
				return protocol.ReadLogFileResponse{}, err
			}
			continue
		}
		if err == nil {
			f.cur = 0
		}
		return r, err
	}
}

func (f *follower) list() (protocol.LogFilesResponse, error) {
	for {
		listFn := f.listFn
		if listFn == nil {
			listFn = f.p.LogFiles
		}
		l, err := listFn()
		if err == nil {
			f.cur = 0
		}
		if throttled(err) {
			if err := f.backoff(); err != nil {
				return l, err
			}
			continue
		}
		return l, err
	}
}

// FollowLogFileWith is FollowLogFile with options; it returns ctx.Err() when ctx ends.
// Host rate limits are waited out with an exponential backoff, never ended on.
func (p *Plugin) FollowLogFileWith(ctx context.Context, path string, o LogFollowOptions, fn func(chunk []byte) error) error {
	f := &follower{p: p, ctx: ctx, poll: o.Poll}
	if f.poll <= 0 {
		f.poll = time.Second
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
			r, err := f.read(protocol.ReadLogFileRequest{Path: path, Offset: -1, Max: 1})
			if err != nil && !errors.Is(err, protocol.ErrNoLogFile) {
				return err
			}
			if err == nil {
				id, off = r.ID, r.Size
			}
			started = true
		}
		r, err := f.read(protocol.ReadLogFileRequest{Path: path, Offset: off, Max: protocol.MaxLogRead})
		if errors.Is(err, protocol.ErrNoLogFile) {
			if err := f.sleep(f.poll); err != nil {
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
			if err := f.drain(id, off, fn, o.OnGap); err != nil {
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
		if err := f.sleep(f.poll); err != nil {
			return err
		}
	}
}

// drain delivers what is left of the file that had id when it was last read up to off, now found under its rotated name; what it cannot recover goes to onGap.
func (f *follower) drain(id string, off int64, fn func([]byte) error, onGap func(string)) error {
	gap := func(reason string) {
		if onGap != nil {
			onGap(reason)
		}
	}
	list, err := f.list()
	if ctxErr := f.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		gap("rotated log file could not be located: " + err.Error())
		return nil
	}
	for _, e := range list.Files {
		if e.ID != id {
			continue
		}
		for off < e.Size {
			r, err := f.read(protocol.ReadLogFileRequest{Path: e.Path, Offset: off, Max: protocol.MaxLogRead})
			if err := f.ctx.Err(); err != nil {
				return err
			}
			if err != nil {
				gap("rotated log file could not be read: " + err.Error())
				return nil
			}
			if r.ID != id || len(r.Data) == 0 {
				gap("rotated log file changed while it was read")
				return nil
			}
			off += int64(len(r.Data))
			if err := fn(r.Data); err != nil {
				return err
			}
		}
		return nil
	}
	if list.Truncated {
		gap("rotated log file not found; the host's log listing was truncated")
	} else if off > 0 {
		gap("rotated log file is gone")
	}
	return nil
}
