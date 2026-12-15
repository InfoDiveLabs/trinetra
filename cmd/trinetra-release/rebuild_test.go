package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/releasebuild"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fixture writes one file per release target into a fresh dir and returns a
// manifest whose entries describe exactly those files.
func fixture(t *testing.T) (string, update.Manifest) {
	t.Helper()
	dir := t.TempDir()
	m := update.Manifest{Version: "1.2.3"}
	for _, tg := range releasebuild.Targets() {
		body := []byte("bin:" + tg.Name())
		if err := os.WriteFile(filepath.Join(dir, tg.Name()), body, 0o755); err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, update.File{Name: tg.Name(), OS: "linux", Arch: tg.Arch, Size: int64(len(body)), SHA256: hexSum(body)})
	}
	return dir, m
}

func TestVerifyRebuildAllMatch(t *testing.T) {
	dir, m := fixture(t)
	table, err := verifyRebuild(m, dir)
	if err != nil {
		t.Fatalf("all-match refused: %v\n%s", err, table)
	}
	if strings.Count(table, "match") < 9 {
		t.Fatalf("table should list 9 matches:\n%s", table)
	}
}

func TestVerifyRebuildRefusesHashMismatch(t *testing.T) {
	dir, m := fixture(t)
	if err := os.WriteFile(filepath.Join(dir, "trinetra-web-linux-arm"), []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	table, err := verifyRebuild(m, dir)
	if err == nil {
		t.Fatal("mismatch accepted")
	}
	if !strings.Contains(table, "MISMATCH") || !strings.Contains(table, "trinetra-web-linux-arm") {
		t.Fatalf("table does not identify the mismatch:\n%s", table)
	}
}

func TestVerifyRebuildRefusesSizeMismatch(t *testing.T) {
	dir, m := fixture(t)
	m.Files[0].Size++
	if _, err := verifyRebuild(m, dir); err == nil {
		t.Fatal("size mismatch accepted")
	}
}

func TestVerifyRebuildRefusesMissingFromManifest(t *testing.T) {
	dir, m := fixture(t)
	m.Files = m.Files[1:]
	table, err := verifyRebuild(m, dir)
	if err == nil || !strings.Contains(table, "MISSING") {
		t.Fatalf("missing manifest entry accepted: err=%v\n%s", err, table)
	}
}

func TestVerifyRebuildRefusesMissingRebuiltFile(t *testing.T) {
	dir, m := fixture(t)
	if err := os.Remove(filepath.Join(dir, "trinetra-linux-amd64")); err != nil {
		t.Fatal(err)
	}
	table, err := verifyRebuild(m, dir)
	if err == nil || !strings.Contains(table, "MISSING") {
		t.Fatalf("missing rebuilt file accepted: err=%v\n%s", err, table)
	}
}

func TestVerifyRebuildRefusesUnverifiableExtraEntry(t *testing.T) {
	dir, m := fixture(t)
	m.Files = append(m.Files, update.File{Name: "trinetra-extra-linux-amd64", OS: "linux", Arch: "amd64", Size: 1, SHA256: hexSum([]byte("x"))})
	table, err := verifyRebuild(m, dir)
	if err == nil || !strings.Contains(table, "UNVERIFIED") {
		t.Fatalf("extra manifest entry accepted: err=%v\n%s", err, table)
	}
}

func stubRebuild(t *testing.T, dir string, err error) *[]string {
	t.Helper()
	var calls []string
	old := rebuildRelease
	rebuildRelease = func(source, tag string) (string, string, func(), error) {
		calls = append(calls, source+"@"+tag)
		return dir, "go1.24.2", func() {}, err
	}
	t.Cleanup(func() { rebuildRelease = old })
	return &calls
}

func TestRunRebuildCheckProceedsOnMatch(t *testing.T) {
	dir, m := fixture(t)
	calls := stubRebuild(t, dir, nil)
	var out bytes.Buffer
	if err := runRebuildCheck(&out, m, "v1.2.3", "https://example.invalid/r.git"); err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "https://example.invalid/r.git@v1.2.3" {
		t.Fatalf("calls = %v", *calls)
	}
	if !strings.Contains(out.String(), "go1.24.2") {
		t.Fatalf("output should name the toolchain:\n%s", out.String())
	}
}

func TestRunRebuildCheckRefusesOnMismatch(t *testing.T) {
	dir, m := fixture(t)
	m.Files[3].SHA256 = hexSum([]byte("something else"))
	stubRebuild(t, dir, nil)
	err := runRebuildCheck(&bytes.Buffer{}, m, "v1.2.3", "src")
	if err == nil || !strings.Contains(err.Error(), "refusing to co-sign") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunRebuildCheckRefusesWhenBuildFails(t *testing.T) {
	_, m := fixture(t)
	stubRebuild(t, "", errors.New("boom"))
	if err := runRebuildCheck(&bytes.Buffer{}, m, "v1.2.3", "src"); err == nil {
		t.Fatal("build failure did not refuse")
	}
}

func TestSplitRebuildFlags(t *testing.T) {
	rebuild, source, rest, err := splitRebuildFlags([]string{"v1.2.3", "--rebuild", "--key", "k", "--source=/x/y"})
	if err != nil || !rebuild || source != "/x/y" || strings.Join(rest, " ") != "v1.2.3 --key k" {
		t.Fatalf("got %v %q %v %v", rebuild, source, rest, err)
	}
	rebuild, source, rest, err = splitRebuildFlags([]string{"v1.2.3", "--key", "k"})
	if err != nil || rebuild || source != "" || len(rest) != 3 {
		t.Fatalf("got %v %q %v %v", rebuild, source, rest, err)
	}
	if _, _, _, err = splitRebuildFlags([]string{"v1", "--source", "/x"}); err == nil {
		t.Fatal("--source without --rebuild must be rejected")
	}
}

func TestDefaultSource(t *testing.T) {
	if got := defaultSource("org/repo"); got != "https://github.com/org/repo.git" {
		t.Fatal(got)
	}
}
