package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const (
	checksRef     = "checks@1"
	checksPrefix  = "checks:"
	minChunk      = time.Hour
	firstChunk    = 7 * 24 * time.Hour
	maxChunkReads = 100

	statusWaiting = "waiting for " + checksRef
	statusShort   = "window longer than available history"
)

type rangeFetch func(from, to int64) (pts []pluginsdk.SeriesPoint, truncated bool, err error)

// chunked reads [from, to] in pieces of size (0 reads it whole) and, when the host says a reply is too large or truncated, halves that piece and retries, down to minChunk. It returns the smallest piece that was read in one call, and never partial data: a range that cannot be read at the minimum chunk is an error.
func chunked(fetch rangeFetch, from, to int64, size time.Duration) ([]pluginsdk.SeriesPoint, time.Duration, error) {
	reads := 0
	used := time.Duration(0)
	var walk func(from, to int64, halved bool) ([]pluginsdk.SeriesPoint, error)
	walk = func(from, to int64, halved bool) ([]pluginsdk.SeriesPoint, error) {
		if reads++; reads > maxChunkReads {
			return nil, fmt.Errorf("%s history is too large to read: more than %d reads needed", checksRef, maxChunkReads)
		}
		pts, truncated, err := fetch(from, to)
		if err != nil && !errors.Is(err, pluginsdk.ErrTooLarge) {
			return nil, err
		}
		span := time.Duration(to-from) * time.Second
		if err == nil && !truncated {
			if !halved {
				span = size
				if size <= 0 {
					span = time.Duration(to-from) * time.Second
				}
			}
			if used == 0 || span < used {
				used = span
			}
			return pts, nil
		}
		if span <= minChunk {
			return nil, fmt.Errorf("%s history is too large to read: a reply still did not fit below %s", checksRef, minChunk)
		}
		mid := from + (to-from)/2
		left, err := walk(from, mid, true)
		if err != nil {
			return nil, err
		}
		right, err := walk(mid+1, to, true)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	step := int64(size / time.Second)
	if step <= 0 {
		step = to - from
	}
	var all []pluginsdk.SeriesPoint
	for a := from; ; a += step + 1 {
		b := min(a+step, to)
		pts, err := walk(a, b, false)
		if err != nil {
			return nil, 0, err
		}
		all = append(all, pts...)
		if b >= to {
			break
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].TS < all[j].TS })
	return all, used, nil
}

func upSeries(name string) string { return "check." + name + ".up" }

// checkPoints reads the up series of check name through checks@1.
func (a *app) checkPoints(name string, from, to int64, res int, size time.Duration) ([]pluginsdk.SeriesPoint, time.Duration, error) {
	key := upSeries(name)
	return chunked(func(f, t int64) ([]pluginsdk.SeriesPoint, bool, error) {
		got, truncated, err := a.p.CapSeries("checks@1", key, f, t, res)
		return got[key], truncated, err
	}, from, to, size)
}

func parseChecksTarget(v string) (string, error) {
	name := strings.TrimPrefix(v, checksPrefix)
	if !metricPattern.MatchString(name) {
		return "", fmt.Errorf("check name %q is not valid", name)
	}
	return name, nil
}

// shortHistory reports whether the oldest point inside the window starts well after the window does.
func shortHistory(pts []pluginsdk.SeriesPoint, window time.Duration, now time.Time) bool {
	from := now.Add(-window).Unix()
	oldest := int64(-1)
	for _, p := range pts {
		if p.TS >= from && (oldest < 0 || p.TS < oldest) {
			oldest = p.TS
		}
	}
	return oldest > from+int64(window/10/time.Second)
}
