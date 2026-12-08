// Command verify checks the probes' published series against the expectations table for one tier.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/InfoDiveLabs/trinetra/test/sandboxprobe/expect"
)

func main() {
	tier := flag.String("tier", "", "systemd | namespaces-root | namespaces-user | none")
	probe := flag.String("probe", "base", "base | grants")
	cgroup := flag.Bool("cgroup", false, "the tier line claims cgroup limits")
	skip := flag.String("skip", "", "comma-separated checks to leave out")
	names := flag.Bool("names", false, "print the check names of the probe and exit")
	flag.Parse()
	checks := expect.BaseChecks
	switch *probe {
	case "grants":
		checks = expect.GrantsChecks
	case "net":
		checks = expect.NetChecks
	}
	if *skip != "" {
		var kept []string
		for _, c := range checks {
			if !slices.Contains(strings.Split(*skip, ","), c) {
				kept = append(kept, c)
			}
		}
		checks = kept
	}
	if *names {
		fmt.Println(strings.Join(checks, "\n"))
		return
	}
	results := map[string]float64{}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		if v, err := strconv.ParseFloat(f[1], 64); err == nil {
			results[f[0]] = v
		}
	}
	bad := expect.Verify(checks, expect.Tier(*tier), *cgroup, results)
	for _, c := range checks {
		fmt.Printf("%-18s %v\n", c, results[c])
	}
	for _, b := range bad {
		fmt.Println("FAIL:", b)
	}
	if len(bad) > 0 {
		os.Exit(1)
	}
	fmt.Println("all expectations met for tier", *tier)
}
