// Command trinetra-plugin checks, tests, builds and packages Trinetra plugins.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const usageText = `usage: trinetra-plugin <command> [flags] [dir|id ...]

  check   [--base REF] [--changed [--list]] [--all] [--build-only] [--out DIR] [--sdk-dir PATH] [dir|id ...]
  test    [--sdk-dir PATH] [dir] [-- <go test args>]
  build   [--matrix] [--out DIR] [--sdk-dir PATH] [dir]
  run     [--watch] [--sdk-dir PATH] [dir]
  package [--os OS] [--arch ARCH] [--out DIR] [dir]
  new     <id> [--publisher NAME] [--maintainer LOGIN] [--sdk-version vX.Y.Z]
  fmt     [dir]
  bump    [--minor|--major] [dir] | --all --base REF
  version`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if code, ok := maybeSupervise(stderr); ok {
			return code
		}
		fmt.Fprintln(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "check":
		return cmdCheck(args[1:], stdout, stderr)
	case "test":
		return cmdTest(args[1:], stdout, stderr)
	case "build":
		return cmdBuild(args[1:], stdout, stderr)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "package":
		return cmdPackage(args[1:], stdout, stderr)
	case "new":
		return cmdNew(args[1:], stdout, stderr)
	case "fmt":
		return cmdFmt(args[1:], stdout, stderr)
	case "bump":
		return cmdBump(args[1:], stdout, stderr)
	case "codeowners":
		return cmdCodeowners(args[1:], stdout, stderr)
	case "digest":
		return cmdDigest(args[1:], stdout, stderr)
	case "build-info":
		return cmdBuildInfo(args[1:], stdout, stderr)
	case "docs-check":
		return cmdDocsCheck(args[1:], stdout, stderr)
	case "version":
		v := selfVersion()
		if v == "" {
			v = "(devel)"
		}
		fmt.Fprintf(stdout, "trinetra-plugin %s host_api %s\n", v, protocol.HostAPIString())
		return 0
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usageText)
		return 0
	}
	fmt.Fprintf(stderr, "trinetra-plugin: unknown command %q\n%s\n", args[0], usageText)
	return 2
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags parses flags and positionals in any order; "--" ends flag parsing.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for i, a := range args {
		if a == "--" {
			args, rest = args[:i], args[i+1:]
			break
		}
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return append(pos, rest...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func usageErr(stderr io.Writer, cmd string, err error) int {
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stderr, usageText)
		return 0
	}
	fmt.Fprintf(stderr, "trinetra-plugin %s: %v\n%s\n", cmd, err, usageText)
	return 2
}

// safeID makes a name printable on one line.
func safeID(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '?'
	}, s)
}
