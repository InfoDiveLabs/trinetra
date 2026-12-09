package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

var lookPath = exec.LookPath

const needTrinetra = "trinetra-plugin run: trinetra is not on PATH; install Trinetra on this machine (https://github.com/InfoDiveLabs/trinetra) so that `trinetra plugin dev` is available"

func cmdRun(args []string, stdout, stderr io.Writer) int {
	flags := newFlags("run")
	watch := flags.Bool("watch", false, "")
	sdk := flags.String("sdk-dir", "", "")
	pos, perr := parseFlags(flags, args)
	if code, done := gate("run", args, gateRoot(pos), stderr); done {
		return code
	}
	if perr != nil {
		return usageErr(stderr, "run", perr)
	}
	arg, err := oneArg(pos)
	if err != nil {
		return usageErr(stderr, "run", err)
	}
	trinetra, err := lookPath("trinetra")
	if err != nil {
		fmt.Fprintln(stderr, needTrinetra)
		return 1
	}
	w, err := prepare(arg, *sdk, stderr)
	if err != nil {
		return usageErr(stderr, "run", err)
	}
	defer w.cleanup()
	dst, err := buildPlugin(w, "", false, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin run: %v\n", err)
		return 1
	}
	devArgs := []string{"plugin", "dev", dst}
	env := os.Environ()
	if *watch {
		self, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "trinetra-plugin run: %v\n", err)
			return 1
		}
		devArgs = append(devArgs, "--bin", self)
		env = append(env, envWatchDir+"="+w.dir)
		if *sdk != "" {
			abs, err := resolveSDKDir(*sdk)
			if err != nil {
				fmt.Fprintf(stderr, "trinetra-plugin run: %v\n", err)
				return 1
			}
			env = append(env, envWatchSDK+"="+abs)
		}
	}
	code, err := execTool(trinetra, devArgs, env)
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin run: %v\n", err)
		return 1
	}
	return code
}

var _ = errors.New
var _ = filepath.Join
