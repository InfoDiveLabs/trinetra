package manifest

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseHostAPI parses "^MAJOR.MINOR" or "MAJOR.MINOR".
func ParseHostAPI(rng string) (major, minor int, err error) {
	s := strings.TrimPrefix(rng, "^")
	a, b, ok := strings.Cut(s, ".")
	if !ok {
		return 0, 0, fmt.Errorf("host_api %q: want MAJOR.MINOR", rng)
	}
	major, err1 := strconv.Atoi(a)
	minor, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || major < 0 || minor < 0 {
		return 0, 0, fmt.Errorf("host_api %q: want MAJOR.MINOR", rng)
	}
	return major, minor, nil
}

// HostAPIFloor returns the lower bound of a host_api range such as "^1.1".
func HostAPIFloor(rng string) (major, minor int, err error) { return ParseHostAPI(rng) }

func floorAtLeast(rng string, major, minor int) bool {
	maj, mn, err := HostAPIFloor(rng)
	return err == nil && (maj > major || (maj == major && mn >= minor))
}
