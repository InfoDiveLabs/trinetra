package errlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxLine      = 256 << 10
	defaultLimit = 500
	maxHosts     = 20
	recentN      = 5
)

// Query selects error groups.
type Query struct {
	Since           time.Time
	Component, Host string
	Limit           int
}

// Group is every record of one ErrID.
type Group struct {
	ErrID     string    `json:"err_id"`
	Component string    `json:"component"`
	Level     string    `json:"level"`
	Msg       string    `json:"msg"`
	Hosts     []string  `json:"hosts"`
	Count     int       `json:"count"`
	First     time.Time `json:"first"`
	Last      time.Time `json:"last"`
	Panic     bool      `json:"panic"`
}

// Detail is one group with its latest and most recent records.
type Detail struct {
	Group
	Latest Record   `json:"latest"`
	Recent []Record `json:"recent"`
}

type timed struct {
	r Record
	t time.Time
}

// Scan calls fn for each readable record, oldest file first, until fn returns false.
func Scan(dir string, fn func(Record) bool) error {
	return scan(dir, func(e timed) bool { return fn(e.r) })
}

func scan(dir string, fn func(timed) bool) error {
	files, err := openAll(dir)
	if err != nil {
		return err
	}
	readAll(files, fn)
	return nil
}

func openAll(dir string) ([]*os.File, error) {
	var (
		files   []*os.File
		infos   []os.FileInfo
		openErr error
	)
	for i := 0; i <= defaultKeep; i++ {
		name := FileName
		if i > 0 {
			name += "." + strconv.Itoa(i)
		}
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ELOOP) && openErr == nil {
				openErr = err
			}
			continue
		}
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() || slices.ContainsFunc(infos, func(o os.FileInfo) bool { return os.SameFile(o, fi) }) {
			f.Close()
			continue
		}
		files, infos = append(files, f), append(infos, fi)
	}
	if len(files) == 0 && openErr != nil {
		return nil, openErr
	}
	slices.Reverse(files)
	return files, nil
}

func readAll(files []*os.File, fn func(timed) bool) {
	more := true
	for _, f := range files {
		if more {
			_ = lines(bufio.NewReaderSize(f, 64<<10), func(line []byte) bool {
				if e, ok := decode(line); ok {
					more = fn(e)
				}
				return more
			})
		}
		f.Close()
	}
}

func lines(br *bufio.Reader, fn func([]byte) bool) error {
	var buf []byte
	over := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !over {
			if len(buf)+len(chunk) > maxLine+1 {
				over, buf = true, buf[:0]
			} else {
				buf = append(buf, chunk...)
			}
		}
		switch {
		case err == bufio.ErrBufferFull:
			continue
		case err == nil:
			if !over && !fn(buf) {
				return nil
			}
			buf, over = buf[:0], false
		case err == io.EOF:
			if !over && len(buf) > 0 {
				fn(buf)
			}
			return nil
		default:
			return err
		}
	}
}

func decode(line []byte) (timed, bool) {
	line = bytes.TrimSpace(bytes.TrimLeft(line, "\x00"))
	if len(line) == 0 || line[0] != '{' {
		return timed{}, false
	}
	var r Record
	if json.Unmarshal(line, &r) != nil || r.ErrID == "" {
		return timed{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil {
		return timed{}, false
	}
	r = Clean(r)
	if r.Count < 1 {
		r.Count = 1
	}
	return timed{r, t.UTC()}, true
}

func matchComponent(c, want string) bool {
	return want == "" || c == want || strings.HasPrefix(c, want+":")
}

func addCount(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

type agg struct {
	g     Group
	last  time.Time
	hosts map[string]bool
}

func (a *agg) add(e timed) {
	if a.hosts == nil {
		a.g.ErrID, a.g.First, a.hosts = e.r.ErrID, e.t, map[string]bool{}
	}
	if e.t.Before(a.g.First) {
		a.g.First = e.t
	}
	if !e.t.Before(a.g.Last) {
		a.g.Last, a.g.Component, a.g.Level, a.g.Msg = e.t, e.r.Component, e.r.Level, e.r.Msg
	}
	a.g.Count = addCount(a.g.Count, e.r.Count)
	a.g.Panic = a.g.Panic || e.r.Stack != ""
	if e.r.Host != "" && !a.hosts[e.r.Host] {
		if len(a.hosts) >= maxHosts {
			top := ""
			for h := range a.hosts {
				top = max(top, h)
			}
			if e.r.Host > top {
				return
			}
			delete(a.hosts, top)
		}
		a.hosts[e.r.Host] = true
	}
}

func (a *agg) group() Group {
	g := a.g
	g.Hosts = make([]string, 0, len(a.hosts))
	for h := range a.hosts {
		g.Hosts = append(g.Hosts, h)
	}
	sort.Strings(g.Hosts)
	if len(g.Hosts) > maxHosts {
		g.Hosts = g.Hosts[:maxHosts]
	}
	return g
}

// Groups returns the error groups matching q, newest first.
func Groups(dir string, q Query) ([]Group, error) {
	all := map[string]*agg{}
	err := scan(dir, func(e timed) bool {
		if e.t.Before(q.Since) || q.Host != "" && e.r.Host != q.Host || !matchComponent(e.r.Component, q.Component) {
			return true
		}
		a := all[e.r.ErrID]
		if a == nil {
			a = &agg{}
			all[e.r.ErrID] = a
		}
		a.add(e)
		return true
	})
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(all))
	for _, a := range all {
		out = append(out, a.group())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Last.Equal(out[j].Last) {
			return out[i].Last.After(out[j].Last)
		}
		return out[i].ErrID < out[j].ErrID
	})
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Get returns the group of errID over all time with its latest and recent records.
func Get(dir, errID string) (Detail, bool, error) {
	var (
		a      agg
		latest *timed
		recent []timed
	)
	err := scan(dir, func(e timed) bool {
		if e.r.ErrID != errID {
			return true
		}
		a.add(e)
		if latest == nil || latest.r.Stack == "" && (e.r.Stack != "" || !e.t.Before(latest.t)) ||
			e.r.Stack != "" && !e.t.Before(latest.t) {
			c := e
			latest = &c
		}
		i := sort.Search(len(recent), func(i int) bool { return !recent[i].t.After(e.t) })
		if i < recentN {
			recent = append(recent, timed{})
			copy(recent[i+1:], recent[i:])
			recent[i] = e
			if len(recent) > recentN {
				recent = recent[:recentN]
			}
		}
		return true
	})
	if err != nil || latest == nil {
		return Detail{}, false, err
	}
	d := Detail{Group: a.group(), Latest: latest.r, Recent: make([]Record, len(recent))}
	for i, e := range recent {
		d.Recent[i] = e.r
	}
	return d, true, nil
}

// Summary returns the number of errors recorded at or after since.
func Summary(dir string, since time.Time) (int, error) {
	n := 0
	err := scan(dir, func(e timed) bool {
		if !e.t.Before(since) {
			n = addCount(n, e.r.Count)
		}
		return true
	})
	return n, err
}
