package capability

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const nameToken = "<name>"

var (
	seriesNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	fixedPartPattern  = regexp.MustCompile(`^[a-z0-9_.-]*$`)
)

// splitPattern returns the fixed parts around the single <name> of a series pattern.
func splitPattern(pattern string) (prefix, suffix string, ok bool) {
	if strings.Count(pattern, nameToken) != 1 {
		return "", "", false
	}
	prefix, suffix, _ = strings.Cut(pattern, nameToken)
	return prefix, suffix, fixedPartPattern.MatchString(prefix) && fixedPartPattern.MatchString(suffix) &&
		manifest.MetricPattern.MatchString(prefix+"n"+suffix)
}

func checkPattern(pattern string) error {
	if _, _, ok := splitPattern(pattern); !ok {
		return fmt.Errorf("series pattern %q needs exactly one %s and only a-z 0-9 _ . - elsewhere", pattern, nameToken)
	}
	return nil
}

// MatchSeries returns the <name> a series key carries under pattern.
func MatchSeries(pattern, key string) (name string, ok bool) {
	prefix, suffix, valid := splitPattern(pattern)
	if !valid || len(key) <= len(prefix)+len(suffix) || !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) {
		return "", false
	}
	name = key[len(prefix) : len(key)-len(suffix)]
	if !seriesNamePattern.MatchString(name) || !manifest.MetricPattern.MatchString(key) {
		return "", false
	}
	return name, true
}

// Select compiles a series query: a declared pattern with <name>, "*" or a literal name in the name position.
func (c Contract) Select(query string) (match func(key string) bool, err error) {
	var wild []string
	literal := false
	for _, s := range c.Series {
		prefix, suffix, ok := splitPattern(s.Pattern)
		if !ok || len(query) <= len(prefix)+len(suffix) || !strings.HasPrefix(query, prefix) || !strings.HasSuffix(query, suffix) {
			continue
		}
		mid := query[len(prefix) : len(query)-len(suffix)]
		switch {
		case mid == "*" || mid == nameToken:
			wild = append(wild, s.Pattern)
		case seriesNamePattern.MatchString(mid) && manifest.MetricPattern.MatchString(query):
			literal = true
		}
	}
	if len(wild) == 0 && !literal {
		return nil, fmt.Errorf("query %q matches no series of %s", query, c.Capability)
	}
	return func(key string) bool {
		if literal && key == query {
			return true
		}
		for _, p := range wild {
			if _, ok := MatchSeries(p, key); ok {
				return true
			}
		}
		return false
	}, nil
}

// patternsOverlap reports whether one key could match both patterns: their fixed prefixes and their fixed suffixes are each nested.
func patternsOverlap(a, b string) bool {
	pa, sa, okA := splitPattern(a)
	pb, sb, okB := splitPattern(b)
	if !okA || !okB {
		return false
	}
	return (strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)) && (strings.HasSuffix(sa, sb) || strings.HasSuffix(sb, sa))
}
