//go:build !trinetra_testkeys

package main

import "testing"

func TestSignTestkeysAbsentInDefaultBuild(t *testing.T) {
	if _, ok := commands["sign-testkeys"]; ok {
		t.Fatal("sign-testkeys exists in a default build")
	}
	if code, _, e := runCLI("sign-testkeys", "-dir", t.TempDir()); code != 2 {
		t.Fatalf("exit %d %q, want unknown command", code, e)
	}
}
