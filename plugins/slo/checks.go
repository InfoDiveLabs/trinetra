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
	maxChunkReads = 100

	statusWaiting = "waiting for " + checksRef
	statusShort   = "window longer than available history"
)

type rangeFetch func(from, to int64) (pts []pluginsdk.SeriesPoint, truncated bool, err error)

// chunked reads [from, to] in one call and, when the host says the reply is too large or truncated, splits the range in half and retries each half, down to minChunk. It never returns partial data: a range that cannot be read at the minimum chunk is an error.
func chunked(fetch rangeFetch, from, to int64) ([]pluginsdk.SeriesPoint, error) {
	reads := 0
	var walk func(from, to int64) ([]pluginsdk.SeriesPoint, error)
	walk = func(from, to int64) ([]pluginsdk.SeriesPoint, error) {
		if reads++; reads > maxChunkReads {
			return nil, fmt.Errorf("%s history is too large to read: more than %d reads needed", checksRef, maxChunkReads)
		}
		pts, truncated, err := fetch(from, to)
		if err != nil && !errors.Is(err, pluginsdk.ErrTooLarge) {
			return nil, err
		}
		if err == nil && !truncated {
			return pts, nil
		}
		if time.Duration(to-from)*time.Second <= minChunk {
			return nil, fmt.Errorf("%s history is too large to read, even in %s chunks", checksRef, minChunk)
		}
		mid := from + (to-from)/2
		left, err := walk(from, mid)
		if err != nil {
			return nil, err
		}
		right, err := walk(mid+1, to)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	pts, err := walk(from, to)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].TS < pts[j].TS })
	return pts, nil
}

func upSeries(name string) string { return "check." + name + ".up" }

// checkPoints reads the up series of check name through checks@1.
func (a *app) checkPoints(name string, from, to int64, res int) ([]pluginsdk.SeriesPoint, error) {
	key := upSeries(name)
	return chunked(func(f, t int64) ([]pluginsdk.SeriesPoint, bool, error) {
		got, truncated, err := a.p.CapSeries("checks@1", key, f, t, res)
		return got[key], truncated, err
	}, from, to)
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
