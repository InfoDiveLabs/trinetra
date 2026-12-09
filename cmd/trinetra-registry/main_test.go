package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestRunArgumentRouting(t *testing.T) {
	if code, _, e := runCLI(); code != 2 || !strings.Contains(e, "usage") {
		t.Fatalf("no args: %d %q", code, e)
	}
	if code, _, e := runCLI("bogus"); code != 2 || !strings.Contains(e, "unknown command") {
		t.Fatalf("unknown: %d %q", code, e)
	}
	for name := range commands {
		if code, _, e := runCLI(name); code != 1 || !strings.Contains(e, "required") {
			t.Errorf("%s with no flags: %d %q", name, code, e)
		}
	}
}

func TestKeygenSignVerifyCheck(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	code, out, e := runCLI("keygen", "-out", key)
	if code != 0 || !strings.HasPrefix(out, "public: ") {
		t.Fatalf("keygen: %d %q %q", code, out, e)
	}
	pub := strings.TrimSpace(strings.Split(strings.Split(out, "\n")[0], "public: ")[1])
	msg := filepath.Join(dir, "m.json")
	if err := os.WriteFile(msg, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("sign", "-key", key, "-kind", "manifest", "-in", msg, "-out", msg+".sig"); code != 0 {
		t.Fatalf("sign: %d %q", code, e)
	}
	if code, out, e := runCLI("verify", "-pubkey", pub, "-kind", "manifest", "-in", msg, "-sig", msg+".sig"); code != 0 || strings.TrimSpace(out) != "ok" {
		t.Fatalf("verify: %d %q %q", code, out, e)
	}
	if code, _, _ := runCLI("verify", "-pubkey", pub, "-kind", "index", "-in", msg, "-sig", msg+".sig"); code != 1 {
		t.Fatal("cross-kind verify passed")
	}
	if code, _, _ := runCLI("sign", "-key", key, "-kind", "nope", "-in", msg, "-out", msg+".x"); code != 1 {
		t.Fatal("bad kind accepted")
	}
}

func TestIndexCommandWritesEmptyIndexAndRefusesRegress(t *testing.T) {
	dir := t.TempDir()
	idx := filepath.Join(dir, "index.json")
	if code, out, e := runCLI("index", "-serial", "5", "-lifetime", "21d", "-out", idx); code != 0 {
		t.Fatalf("index: %d %q %q", code, out, e)
	}
	if code, _, e := runCLI("index", "-serial", "5", "-prev", idx, "-out", idx+".2"); code != 1 || !strings.Contains(e, "greater") {
		t.Fatalf("regress: %d %q", code, e)
	}
	if code, _, e := runCLI("index", "-serial", "6", "-prev", idx, "-out", idx+".2"); code != 0 {
		t.Fatalf("resign: %d %q", code, e)
	}
}

func TestCatalogCommandSignsAndVerifies(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("capabilities/checks@1/0.json", `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}]}`)
	write("capabilities/checks@1/meta.json", `{"default_provider":"uptime"}`)
	write("plugins/uptime/plugin.json", `{"id":"uptime","provides":["checks@1"]}`)
	out := filepath.Join(dir, "capabilities.json")
	args := []string{"catalog", "-dir", filepath.Join(dir, "capabilities"), "-plugins", filepath.Join(dir, "plugins"),
		"-serial", "1", "-index-serial", "1", "-lifetime", "720h", "-out", out}
	if code, _, e := runCLI(args...); code != 0 {
		t.Fatalf("catalog: %d %q", code, e)
	}
	key := filepath.Join(dir, "key")
	_, kout, _ := runCLI("keygen", "-out", key)
	pub := strings.TrimSpace(strings.Split(strings.Split(kout, "\n")[0], "public: ")[1])
	if code, _, e := runCLI("sign", "-key", key, "-kind", "capabilities", "-in", out, "-out", out+".sig"); code != 0 {
		t.Fatalf("sign: %d %q", code, e)
	}
	if code, o, e := runCLI("verify", "-pubkey", pub, "-kind", "capabilities", "-in", out, "-sig", out+".sig"); code != 0 || !strings.Contains(o, "ok") {
		t.Fatalf("verify: %d %q %q", code, o, e)
	}
	if code, _, _ := runCLI("verify", "-pubkey", pub, "-kind", "index", "-in", out, "-sig", out+".sig"); code == 0 {
		t.Fatal("catalog signature verified as an index signature")
	}
}

func TestCatalogCommandRequiresIndexSerial(t *testing.T) {
	code, _, e := runCLI("catalog", "-dir", "d", "-plugins", "p", "-serial", "1", "-out", filepath.Join(t.TempDir(), "o.json"))
	if code == 0 || !strings.Contains(e, "-index-serial") {
		t.Fatalf("%d %q", code, e)
	}
}

func TestCheckCatalogFlag(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("plugins/hello/plugin.json", `{"schema":1,"id":"hello","name":"Hello","version":"1.0.0","publisher":"InfoDive","description":"Says hello",
 "host_api":"^1.2","permissions":[],"binaries":[],"requires":[{"capability":"checks@1"}],"contributes":{"files":[{"name":"report.txt","title":"Report","content_type":"text/plain"}]}}`)
	write("plugins/hello/main.go", "package main\n\nfunc main() {}\n")
	if err := os.MkdirAll(filepath.Join(dir, "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	plug := filepath.Join(dir, "plugins", "hello")
	code, _, e := runCLI("check", "-dir", plug, "-catalog", filepath.Join(dir, "capabilities"), "-plugins", filepath.Join(dir, "plugins"))
	if code == 0 || !strings.Contains(e, "cap-unknown") {
		t.Fatalf("with catalog: %d %q", code, e)
	}
	if _, _, e := runCLI("check", "-dir", plug); strings.Contains(e, "cap-unknown") {
		t.Fatalf("without catalog: %q", e)
	}
}

func TestSourceDigestCommand(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(mod, []byte("module x\n\ngo 1.27.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, e := runCLI("source-digest", "-dir", d, "-gomod", mod)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, e)
	}
	if got := strings.TrimSuffix(out, "\n"); len(got) != 64 || strings.Trim(got, "0123456789abcdef") != "" || !strings.HasSuffix(out, "\n") {
		t.Fatalf("output %q", out)
	}
	if code, _, e := runCLI("source-digest", "-gomod", mod); code != 1 || !strings.Contains(e, "-dir is required") {
		t.Fatalf("missing -dir: %d %q", code, e)
	}
}

func TestBumpCheckCommand(t *testing.T) {
	mk := func(version, src string) string {
		root := t.TempDir()
		for name, body := range map[string]string{
			"go.mod":                   "module x\n\ngo 1.27.5\n",
			"plugins/up/plugin.json":   `{"id":"up","version":"` + version + `"}`,
			"plugins/up/main.go":       src,
			"plugins/down/plugin.json": `{"id":"down","version":"0.3.9"}`,
			"plugins/down/main.go":     "package main\n",
		} {
			p := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	base := mk("0.4.0", "package main\n")
	head := mk("0.4.0", "package main // edit\n")
	if err := os.WriteFile(filepath.Join(base, "plugins/down/plugin.json"), []byte(`{"id":"down","version":"0.4.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("bump-check", "-base", base, "-head", head)
	want := "down: version 0.3.9 is lower than 0.4.0; set the version above 0.4.0 by hand\n" +
		"up: source changed since 0.4.0 but the version is still 0.4.0; run scripts/bump-plugins.sh up\n"
	if code != 1 || out != want {
		t.Fatalf("default: %d %q", code, out)
	}
	code, out, _ = runCLI("bump-check", "-base", base, "-head", head, "-ids")
	if code != 1 || out != "down\nup\n" {
		t.Fatalf("-ids: %d %q", code, out)
	}
	if code, out, _ = runCLI("bump-check", "-base", base, "-head", base); code != 0 || out != "" {
		t.Fatalf("clean: %d %q", code, out)
	}
}
