package trinetra

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var testProject = pluginhost.ComposeProject{Name: "shop", WorkingDir: "/srv/shop", Files: []string{"/srv/shop/compose.yaml", "/srv/shop/prod.yaml"}}

func TestComposeArgv(t *testing.T) {
	for step, want := range map[string]string{
		"pull": "docker compose -p shop --project-directory /srv/shop -f /srv/shop/compose.yaml -f /srv/shop/prod.yaml pull",
		"up":   "docker compose -p shop --project-directory /srv/shop -f /srv/shop/compose.yaml -f /srv/shop/prod.yaml up -d --no-build",
	} {
		for _, da := range []dockerAccess{{available: true}, {available: true, sudo: true}} {
			var got []string
			x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
				got = append([]string{name}, args...)
				return []byte("done\n"), nil
			}}
			var out bytes.Buffer
			if err := da.composeRun(x, testProject, step, &out); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			w := want
			if da.sudo {
				w = "sudo -n " + w
			}
			if strings.Join(got, " ") != w || out.String() != "done\n" {
				t.Errorf("%s: got %q, want %q (out %q)", step, strings.Join(got, " "), w, out.String())
			}
		}
	}
}

func TestComposeRunRefuses(t *testing.T) {
	runs := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { runs++; return nil, nil }}
	da := dockerAccess{available: true}
	bad := map[string]func(p *pluginhost.ComposeProject) string{
		"step down":     func(*pluginhost.ComposeProject) string { return "down" },
		"step up -d":    func(*pluginhost.ComposeProject) string { return "up -d" },
		"name":          func(p *pluginhost.ComposeProject) string { p.Name = "-f"; return "pull" },
		"relative wd":   func(p *pluginhost.ComposeProject) string { p.WorkingDir = "srv/shop"; return "pull" },
		"unclean wd":    func(p *pluginhost.ComposeProject) string { p.WorkingDir = "/srv/../etc"; return "pull" },
		"relative file": func(p *pluginhost.ComposeProject) string { p.Files = []string{"compose.yaml"}; return "pull" },
		"flag file":     func(p *pluginhost.ComposeProject) string { p.Files = []string{"--file=/x.yaml"}; return "pull" },
		"no files":      func(p *pluginhost.ComposeProject) string { p.Files = nil; return "pull" },
		"five files": func(p *pluginhost.ComposeProject) string {
			p.Files = []string{"/a.yaml", "/b.yaml", "/c.yaml", "/d.yaml", "/e.yaml"}
			return "pull"
		},
	}
	for name, mut := range bad {
		p := testProject
		p.Files = append([]string(nil), p.Files...)
		step := mut(&p)
		if err := da.composeRun(x, p, step, &bytes.Buffer{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := (dockerAccess{}).composeRun(x, testProject, "pull", &bytes.Buffer{}); err == nil {
		t.Error("ran without docker")
	}
	if runs != 0 {
		t.Fatalf("ran %d", runs)
	}
}

const (
	cli29NoCompose = "unknown shorthand flag: 'p' in -p\n\nUsage:  docker [OPTIONS] COMMAND [ARG...]\n\nRun 'docker --help' for more information\n"
	cli20NoCompose = "unknown shorthand flag: 'p' in -p\nSee 'docker --help'.\n\nUsage:  docker [OPTIONS] COMMAND\n\nA self-sufficient runtime for containers\n\n" +
		"Commands:\n  attach      Attach local standard input\n\nRun 'docker COMMAND --help' for more information on a command.\n\n" +
		"To get more help with docker, check out our guides at https://docs.docker.com/go/guides/\n"
)

func TestComposeNotInstalled(t *testing.T) {
	for _, out := range []string{cli29NoCompose, cli20NoCompose,
		"docker: unknown command: docker compose\n\nRun 'docker --help' for more information\n",
		"docker: 'compose' is not a docker command.\nSee 'docker --help'\n"} {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		x := fakeExec{fn: func(string, ...string) ([]byte, error) {
			return []byte(out), errors.New("exit status 125: " + lines[len(lines)-1])
		}}
		var got bytes.Buffer
		err := (dockerAccess{available: true}).composeRun(x, testProject, "pull", &got)
		if !errors.Is(err, protocol.ErrNotAvailable) || !strings.Contains(err.Error(), "the Docker Compose plugin (docker compose) is not installed") || got.Len() != 0 {
			t.Errorf("%q: %v", lines[0], err)
		}
	}
}

func TestComposeAvailableProbe(t *testing.T) {
	composeSeen.Store(false)
	t.Cleanup(func() { composeSeen.Store(false) })
	var runs [][]string
	fail := true
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		runs = append(runs, append([]string{name}, args...))
		if fail {
			return []byte("docker: unknown command: docker compose\n\nRun 'docker --help' for more information\n"), errors.New("exit status 1: Run 'docker --help' for more information")
		}
		return []byte("Docker Compose version v5.8.1\n"), nil
	}}
	da := dockerAccess{available: true, sudo: true}
	if err := da.composeAvailable(x); !errors.Is(err, protocol.ErrNotAvailable) || !strings.Contains(err.Error(), "the Docker Compose plugin (docker compose) is not installed") {
		t.Fatalf("%v", err)
	}
	fail = false
	if err := da.composeAvailable(x); err != nil {
		t.Fatal(err)
	}
	if err := da.composeAvailable(x); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || strings.Join(runs[0], " ") != "sudo -n docker compose version" {
		t.Fatalf("a missing plugin is not cached, a present one is: %q", runs)
	}
}

func TestComposeRunFailureKeepsOutputOffThePlugin(t *testing.T) {
	exit := exec.Command("sh", "-c", "exit 3").Run()
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return []byte("reading /srv/shop/secret.env\nError: bad\n"), fmt.Errorf("%w: Error: bad", exit)
	}}
	var out bytes.Buffer
	err := (dockerAccess{available: true}).composeRun(x, testProject, "up", &out)
	var re *ComposeRunError
	if !errors.As(err, &re) || re.Verb != "up" || re.Exit != 3 || !strings.Contains(re.Output, "/srv/shop/secret.env") || out.Len() != 0 {
		t.Fatalf("%#v %q", err, out.String())
	}
	if msg := err.Error(); strings.Contains(msg, "\n") || !strings.Contains(msg, "docker compose up exited 3: ") || !strings.Contains(msg, "Error: bad") || re.ComposeExit() != 3 {
		t.Fatalf("%q", msg)
	}
	x = fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(strings.Repeat("é", 2000)), exit }}
	if msg := (dockerAccess{available: true}).composeRun(x, testProject, "pull", &out).Error(); len(msg) > 512 || !utf8.ValidString(msg) {
		t.Fatalf("%d %v", len(msg), utf8.ValidString(msg))
	}
}

func TestComposeErrors(t *testing.T) {
	x := fakeExec{fn: func(string, ...string) ([]byte, error) {
		return []byte("partial\n"), errors.New("exit status 1: sudo: a password is required")
	}}
	var out bytes.Buffer
	err := (dockerAccess{available: true, sudo: true}).composeRun(x, testProject, "up", &out)
	if err == nil || err.Error() != `Trinetra reaches Docker through sudo and the sudoers rule does not allow "docker compose up"; see trinetra doctor` || out.Len() != 0 {
		t.Fatalf("%v %q", err, out.String())
	}
	x = fakeExec{fn: func(string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 18: Error response from daemon: pull access denied\nmore")
	}}
	if err := (dockerAccess{available: true}).composeRun(x, testProject, "pull", &bytes.Buffer{}); err == nil || err.Error() != "Error response from daemon: pull access denied" {
		t.Fatalf("%v", err)
	}
}

func composeInspectLine(id, name string, labels map[string]string, netMode string) string {
	var b strings.Builder
	b.WriteString("{")
	first := true
	for k, v := range labels {
		if !first {
			b.WriteString(",")
		}
		first = false
		fmt.Fprintf(&b, "%q:%q", k, v)
	}
	b.WriteString("}")
	dir := "/var/lib/docker/containers/" + id
	return strings.Join([]string{id, fmt.Sprintf("%q", "/"+name), b.String(), dir + "/hostname", dir + "/hosts", dir + "/resolv.conf", netMode, ""}, "\t")
}

func withLabel(m map[string]string, k, v string) map[string]string {
	m[k] = v
	return m
}

func shopLabels(files, wd string) map[string]string {
	return map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.project.config_files": files,
		"com.docker.compose.project.working_dir": wd, "other": "x\ty"}
}

func TestComposeProjectFromInspect(t *testing.T) {
	id1, id2 := strings.Repeat("1", 64), strings.Repeat("2", 64)
	run := func(inspect string, ps string) (pluginhost.ComposeProject, [][]string, error) {
		var calls [][]string
		x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(calls) == 1 {
				return []byte(ps), nil
			}
			return []byte(inspect), nil
		}}
		p, err := (dockerAccess{available: true, sudo: true}).composeProject(x, "shop")
		return p, calls, err
	}
	envLabel := func(m map[string]string) map[string]string {
		return withLabel(m, "com.docker.compose.project.environment_file", "/srv/shop/.env")
	}
	good := composeInspectLine(id1, "shop-web-1", envLabel(shopLabels("/srv/shop/compose.yaml,/srv/shop/prod.yaml", "/srv/shop")), "shop_default") + "\n" +
		composeInspectLine(id2, "shop-db-1", envLabel(shopLabels("/srv/shop/compose.yaml,/srv/shop/prod.yaml", "/srv/shop")), "container:"+id1) + "\n"
	p, calls, err := run(good, id1+"\n"+id2+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || strings.Join(calls[0], " ") != "sudo -n docker ps -aq --no-trunc --filter label=com.docker.compose.project=shop" ||
		strings.Join(calls[1][:7], " ") != "sudo -n docker inspect --type container --format" || calls[1][7] != dockerComposeFormat || strings.Join(calls[1][8:], " ") != "-- "+id1+" "+id2 {
		t.Fatalf("%q", calls)
	}
	if p.Name != "shop" || p.WorkingDir != "/srv/shop" || strings.Join(p.Files, ",") != "/srv/shop/compose.yaml,/srv/shop/prod.yaml" || len(p.Containers) != 2 ||
		p.Containers[0].Name != "shop-web-1" || p.Containers[0].ID != id1 || p.Containers[1].NetworkMode != "container:"+id1 ||
		p.Containers[0].HostnamePath != "/var/lib/docker/containers/"+id1+"/hostname" || p.Containers[1].ResolvConfPath != "/var/lib/docker/containers/"+id2+"/resolv.conf" {
		t.Fatalf("%+v", p)
	}
	for name, c := range map[string]struct{ inspect, ps, want string }{
		"no containers": {"", "\n", "shop is not a Compose project this plugin may update"},
		"short id":      {good, id1[:12] + "\n", "unexpected"},
		"disagree": {composeInspectLine(id1, "a", shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "bridge") + "\n" +
			composeInspectLine(id2, "b", shopLabels("/srv/shop/other.yaml", "/srv/shop"), "bridge") + "\n", id1 + "\n" + id2 + "\n", "disagree"},
		"wd disagree": {composeInspectLine(id1, "a", shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "bridge") + "\n" +
			composeInspectLine(id2, "b", shopLabels("/srv/shop/compose.yaml", "/srv"), "bridge") + "\n", id1 + "\n" + id2 + "\n", "disagree"},
		"other project":       {composeInspectLine(id1, "a", map[string]string{"com.docker.compose.project": "shop2", "com.docker.compose.project.config_files": "/a.yaml", "com.docker.compose.project.working_dir": "/"}, "bridge") + "\n", id1 + "\n", "unexpected"},
		"env file label":      {composeInspectLine(id1, "a", withLabel(shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "com.docker.compose.project.environment_file", "/srv/shop/prod.env"), "bridge") + "\n", id1 + "\n", "com.docker.compose.project.environment_file"},
		"env file label list": {composeInspectLine(id1, "a", withLabel(shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "com.docker.compose.project.environment_file", "/srv/shop/.env,/srv/shop/b.env"), "bridge") + "\n", id1 + "\n", "com.docker.compose.project.environment_file"},
		"env file label disagree": {composeInspectLine(id1, "a", withLabel(shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "com.docker.compose.project.environment_file", "/srv/shop/.env"), "bridge") + "\n" +
			composeInspectLine(id2, "b", shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "bridge") + "\n", id1 + "\n" + id2 + "\n", "disagree"},
		"no labels":   {composeInspectLine(id1, "a", map[string]string{"com.docker.compose.project": "shop"}, "bridge") + "\n", id1 + "\n", "no compose file labels"},
		"line count":  {good, id1 + "\n", "unexpected"},
		"id mismatch": {composeInspectLine(id2, "a", shopLabels("/a.yaml", "/"), "bridge") + "\n", id1 + "\n", "unexpected"},
		"fields":      {id1 + "\tx\n", id1 + "\n", "unexpected"},
	} {
		if _, _, err := run(c.inspect, c.ps); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _, lerr := run(composeInspectLine(id1, "a", withLabel(shopLabels("/srv/shop/compose.yaml", "/srv/shop"), "com.docker.compose.project.environment_file", "/srv/shop/prod.env"), "bridge")+"\n", id1+"\n")
	var ce *ComposeCheckError
	if !errors.As(lerr, &ce) || ce.Path != "/srv/shop/prod.env" || ce.Key != "label com.docker.compose.project.environment_file" {
		t.Errorf("env file label: %#v", lerr)
	}
	runs := 0
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { runs++; return nil, nil }}
	for _, name := range []string{"-f", "../x", "A", "", "a b"} {
		if _, err := (dockerAccess{available: true}).composeProject(x, name); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
	if runs != 0 {
		t.Fatalf("ran %d", runs)
	}
}

// composeProbes holds the review's probe files: 'r' rows are refused before any file is followed, 'p' rows name no file, and 'f' rows name app.env or x, which the walk follows.
var composeProbes = []struct {
	name, doc string
	want      byte
}{
	{"aliaskey", "x-k: &k env_file\nservices:\n  a:\n    image: busybox\n    *k : ./app.env\n", 'r'},
	{"anchorkey", "services:\n  a:\n    image: busybox\n    &z env_file: ./app.env\n", 'f'},
	{"binbuild", "services:\n  a:\n    image: busybox\n    !!binary YnVpbGQ=: .\n", 'r'},
	{"binextends", "services:\n  a:\n    image: busybox\n    !!binary ZXh0ZW5kcw==: {!!binary ZmlsZQ== : ./other.yaml, service: inc}\n", 'r'},
	{"binflow", "services: {a: {image: busybox, !!binary ZW52X2ZpbGU= : ./app.env}}\n", 'r'},
	{"bininc", "services:\n  a:\n    image: busybox\n!!binary aW5jbHVkZQ==:\n  - ./other.yaml\n", 'r'},
	{"binkey", "services:\n  a:\n    image: busybox\n    !!binary ZW52X2ZpbGU=: ./app.env\n", 'r'},
	{"binmerge", "x-e: &e {!!binary ZW52X2ZpbGU= : ./app.env}\nservices:\n  a:\n    image: busybox\n    <<: *e\n", 'r'},
	{"flow", "services: {a: {image: busybox,env_file: ./app.env}}\n", 'f'},
	{"flowq", "services: {a: {image: busybox,\"env_file\": ./app.env}}\n", 'f'},
	{"indentinc", "  services:\n    a:\n      image: busybox\n  !!binary aW5jbHVkZQ==:\n    - ./other.yaml\n", 'r'},
	{"interp", "services:\n  a:\n    image: ${IMG:-busybox}\n    volumes:\n      - ${HOSTP:-/tmp}:/x\n", 'p'},
	{"merge", "x-e: &e\n  env_file: ./app.env\nservices:\n  a:\n    image: busybox\n    <<: *e\n", 'f'},
	{"multidoc", "services:\n  a:\n    image: busybox\n---\nservices:\n  a:\n    env_file: ./app.env\n", 'f'},
	{"other", "services:\n  inc:\n    image: busybox\n    privileged: true\n    command: [injected]\n    volumes: [\"/:/host\"]\n", 'p'},
	{"qtab", "services:\n  a:\n    image: busybox\n    \"env_file\"\t: ./app.env\n", 'f'},
	{"seccomp", "services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=./nope.json\n", 'r'},
	{"seccomp2", "services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp:./nope.json\n", 'r'},
	{"strtag", "services:\n  a:\n    image: busybox\n    !!str env_file: ./app.env\n", 'r'},
	{"r2/blockkey", "services:\n  a:\n    image: busybox\n    ? |\n      env_file\n    : ./app.env\n", 'r'},
	{"r2/bomindent", "\ufeff  services:\n    a:\n      image: busybox\n", 'r'},
	{"r2/crlf", "services:\r\n  a:\r\n    image: busybox\n    env_file: x\r\n", 'f'},
	{"r2/cronly", "services:\r  a:\r    image: busybox\rapiVersion: v1\r", 'r'},
	{"r2/dashindent", "services: {}\n---\n  apiVersion: v1\n", 'r'},
	{"r2/directive", "%YAML 1.2\n---\nservices: {}\n", 'r'},
	{"r2/sc1", "services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp:./x\n", 'r'},
	{"r2/sc2", "services:\n  a:\n    image: busybox\n    security_opt:\n      - \"seccomp=./x\"\n", 'r'},
	{"r2/sc3", "services:\n  a:\n    image: busybox\n    security_opt: [no-new-privileges:true, 'seccomp=./x']\n", 'r'},
	{"r2/sc4", "services:\n  a:\n    image: busybox\n    security_opt: [\"seccomp:x.json\"]\n", 'r'},
	{"r2/sc_comma", "services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=unconfined,./x\n", 'r'},
	{"r2/sc_interp1", "services:\n  a:\n    image: busybox\n    command: sleep 600\n    security_opt:\n      - ${Z:-seccomp=./nope.json}\n", 'r'},
	{"r2/sc_interp2", "services:\n  a:\n    image: busybox\n    command: sleep 600\n    security_opt:\n      - sec${Z:-}comp=./nope.json\n", 'r'},
	{"r2/sc_ok", "services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=unconfined\n      - apparmor=docker-default\n      - no-new-privileges:true\n", 'p'},
	{"r2/tabroot", "\tservices: {}\n", 'r'},
	{"r2/tagcomma", "services:\n  a:\n    image: busybox\n    x: [a,!!binary ZW52X2ZpbGU=]\n", 'r'},
	{"r2/tagdir", "%TAG !e! tag:yaml.org,2002:\n---\nservices: {}\n", 'r'},
}

func TestComposeRefusalProbes(t *testing.T) {
	for _, c := range composeProbes {
		if _, _, rule := composeParse([]byte(c.doc)); (rule != "") != (c.want == 'r') {
			t.Errorf("%s: want %c, got %q", c.name, c.want, rule)
		}
	}
}

func TestComposeRefusalScan(t *testing.T) {
	ok := []string{
		plainComposeDoc,
		"name: shop\nx-common: &c\n  restart: always\nservices:\n  web:\n    <<: *c\n    image: myrepo/build:1\n    command: [\"sh\", \"-c\", \"echo hi\"]\n    labels:\n      a.build: x\n      filename: y\n    environment:\n      - A=1\n",
		"---\n# a comment\nservices:\n  web:\n    image: nginx\nvolumes:\n  data: {}\nnetworks:\n  default:\n...\n",
		"\ufeffservices:\n  web:\n    image: nginx\n",
		"services:\n  a:\n    security_opt: [no-new-privileges:true]\n    image: ${IMG:-busybox}\n  b:\n    security_opt:\n      - seccomp=unconfined\n    environment:\n      - P=$HOME\n",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=unconfined\n      - \"seccomp:unconfined\"\n      - apparmor=docker-default\n      - label=disable\n      - label:type:svirt_apache_t\n      - no-new-privileges:true\n",
		"include:\n  - other.yaml\n",
		"\ufeffinclude:\n  - other.yaml\n",
		"services:\n  web:\n    extends: base\n",
		"services:\n  web:\n    env_file: a.env\n",
		"services:\n  web:\n    env_file : a.env\n",
		"services:\n  web:\n    \"env_file\": a.env\n",
		"services:\n  web:\n    'label_file': l\n",
		"services: {web: {image: x, env_file: a.env}}\n",
		"services:\n  web:\n    build: .\n",
		"services:\n  web:\n    image: x\nsecrets:\n  s:\n    file: ./s\n",
		"configs:\n  c:\n    \"file\":\t/etc/c\n",
	}
	for _, doc := range ok {
		if _, _, rule := composeParse([]byte(doc)); rule != "" {
			t.Errorf("%q refused: %s", doc, rule)
		}
	}
	for doc, want := range map[string]string{
		"services:\n  web:\n    x: [env_file: a]\n":                                                      "YAML this check does not read",
		"services:\n  web:\n    image: x\n\u2028    env_file: a.env\n":                                   "line break",
		"services:\n  web:\n    image: x\u0085env_file: a.env\n":                                         "line break",
		"services:\n  web:\n    image: x\n  \ufeffenv_file: a.env\n":                                     "line break",
		"services:\n  web:\n    image: \"x\x00\"\n":                                                      "control character",
		"services:\n  web:\n    image: \xff\n":                                                           "control character",
		"x-k: &k env_file\nservices:\n  web:\n    *k : a.env\n":                                          "alias as a key",
		"x-k: &k env_file\nservices:\n  web:\n    *k: a.env\n":                                           "alias as a key",
		"services:\n  web:\n    ? env_file # c\n    : a.env\n":                                           "explicit YAML key",
		"services:\n  web:\n    \"env\\x5ffile\": a.env\n":                                               "escape",
		"services:\n  web:\n    \"env\\u005Ffile\": a.env\n":                                             "escape",
		"services:\n  web:\n    ? \"env_\\\n      file\"\n    : a.env\n":                                 "uses",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=./nope.json\n":          "seccomp",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp:./nope.json\n":          "seccomp",
		"services:\n  a:\n    image: busybox\n    security_opt: [\"seccomp=/etc/x.json\"]\n":             "seccomp",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - seccomp=${P}\n":                 "security_opt",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - credentialspec=file://c.json\n": "credentialspec",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - apparmor=/etc/apparmor.d/x\n":   "apparmor",
		"services:\n  a:\n    image: busybox\n    security_opt:\n      - label:./x\n":                    "label",
		"services:\n  a:\n    image: x\n    !!str env_file: ./app.env\n":                                 "YAML tag",
		"services:\n  a:\n    image: x\n    !local key: v\n":                                             "YAML tag",
		"  services:\n    a:\n      image: busybox\n":                                                    "indented",
		"# c\n\n  services:\n    a:\n      image: busybox\n":                                             "indented",
		"services:\n  a:\n    image: busybox\n---\n  services:\n    a: {}\n":                             "indented",
		"services:\n  a:\n    image: busybox\n---\n  include:\n    - ./other.yaml\n":                     "indented",
		"%YAML 1.2\n---\nservices: {}\n":                                                                 "directive",
		"services:\n  a:\n    image: x\n    security_opt:\n      - ${Z:-seccomp=./x}\n":                  "security_opt",
		"services:\n  a:\n    image: x\n    security_opt:\n      - sec${Z:-}comp=./x\n":                  "security_opt",
		"services:\n  a:\n    image: x\n    security_opt: [\"${Z:-seccomp=./x}\"]\n":                     "security_opt",
		"services: {a: {image: x, security_opt: [\"sec$Z\"]}}\n":                                         "security_opt",
		"services:\n  a:\n    image: x\n    security_opt:\n    - $Z\n":                                   "security_opt",
		"x-s: &s [\"seccomp=./x\"]\nservices:\n  a:\n    image: x\n    security_opt: *s\n":               "security_opt",
		"x-s: &s seccomp=./x\nservices:\n  a:\n    image: x\n    security_opt:\n      - *s\n":            "security_opt",
		"services:\n  a:\n    image: x\n    security_opt:\n      - seccomp=unconfined,./x\n":             "seccomp",
		"services:\n  a:\n    image: x\n    security_opt:\n      - seccomp = unconfined\n":               "seccomp",
		"services:\r  a:\r    image: x\rapiVersion: v1\r":                                                "top-level key",
		"x-s: &s \"${Z:-seccomp=./x}\"\nservices:\n  a:\n    image: x\n    security_opt:\n      - *s\n":  "security_opt",
		"apiVersion: v1\nclusters: []\n":                                                                 "top-level key",
		"{\"services\": {}}\n":                                                                           "top-level key",
		"services:\n  web:\n    image: x\nimage: y\n":                                                    "top-level key",
		"jobs:\n  j:\n    env_file: a.env\n":                                                             "top-level key",
	} {
		if _, _, rule := composeParse([]byte(doc)); !strings.Contains(rule, want) {
			t.Errorf("%q: got %q, want %q", doc, rule, want)
		}
	}
}

func dumpYAML(n *yNode) string {
	switch n.kind {
	case 'm':
		var b []string
		for i, k := range n.keys {
			b = append(b, k+":"+dumpYAML(n.vals[i]))
		}
		return "{" + strings.Join(b, ",") + "}"
	case 'l':
		var b []string
		for _, it := range n.items {
			b = append(b, dumpYAML(it))
		}
		return "[" + strings.Join(b, ",") + "]"
	case 'b':
		return "|" + n.s + "|"
	}
	if n.s == "" {
		return "~"
	}
	return n.s
}

func TestComposeYAML(t *testing.T) {
	for doc, want := range map[string]string{
		"a: 1\nb:\n  c: d # note\n  e: 'f # g'\n# x\nh: \"i\\tj\"\n":   "{a:1,b:{c:d,e:f # g},h:i\tj}",
		"a:\n- x\n- y: 1\n  z: 2\n-   - p\n    - q\nb: ''\n":           "{a:[x,{y:1,z:2},[p,q]],b:~}",
		"a:\n  - x\n  -\n    y: 1\n  - # c\n    z\n":                   "{a:[x,{y:1},z]}",
		"a: [x, 'y', \"z\" , [1,2], {k: v, m: [n]}, ]\nb: {}\nc: []\n": "{a:[x,y,z,[1,2],{k:v,m:[n]}],b:{},c:[]}",
		"a: &x\n  k: v\nb: *x\nc: &y s\nd: [*y, *x]\n":                 "{a:{k:v},b:{k:v},c:s,d:[s,{k:v}]}",
		"a: &x {k: v}\nb:\n  <<: *x\n  j: 1\n":                         "{a:{k:v},b:{<<:{k:v},j:1}}",
		"&a k: v\nb: *a\n":                                             "{k:v,b:k}",
		"a: |\n  one\n   two\n\n  three\nb: >-\n    x\nc: 1\n":         "{a:|one\n two\n\nthree|,b:|x|,c:1}",
		"a: x:y\nb: -1\nc: a#b\n":                                      "{a:x:y,b:-1,c:a#b}",
		"\"a b\"\t: 1\n'c''d': 2\nk:\t3\n":                             "{a b:1,c'd:2,k:3}",
		"a:\n  [x, y]\nb:\n  plain\n":                                  "{a:[x,y],b:plain}",
		"a: 1\n---\nb: 2\n...\n---\n# only\n":                          "{a:1}|{b:2}",
		"a:\n  b: 1\n  c:\n  - x\nd: 2\n":                              "{a:{b:1,c:[x]},d:2}",
	} {
		docs, err := parseYAML(doc)
		if err != nil {
			t.Errorf("%q: %v", doc, err)
			continue
		}
		var got []string
		for _, d := range docs {
			got = append(got, dumpYAML(d))
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q: got %s, want %s", doc, strings.Join(got, "|"), want)
		}
	}
	for _, doc := range []string{
		"a: b\n  c\n",
		"a: \"b\n  c\"\n",
		"a: [b,\n  c]\n",
		"a: 1\na: 2\n",
		"a: {k: 1, k: 2}\n",
		"a: *nope\n",
		"a: &x [*x]\n",
		"a:\n\t b: 1\n",
		"a:\n  b: 1\n \tc: 2\n",
		"a: [k: v]\n",
		"a: {k:v}\n",
		"a: {\"k\":v}\n",
		"a: {k}\n",
		"a: b: c\n",
		"a: |2\n  x\n",
		"a: \"\\q\"\n",
		"a: \"\\N\"\n",
		"a: &x b: c\n",
		"a: &x\n  b: &x 1\nc: *x\n",
		"&x a: &x 1\n",
		"&x: v\n",
		"a: &a.b x\n",
		"a: &x, y\n",
		"a: &x y\nb: *x:\n",
		"a:\n" + strings.Repeat("- ", 65) + "x\n",
		"a: " + strings.Repeat("[", 65) + strings.Repeat("]", 65) + "\n",
		"- a\n",
		"a: 1\n- b\n",
		"a:\n  - x\n  b: 1\n",
		"a:\n- x\n  y\n",
		"a: 1\n b: 2\n",
		"a: 'x' y\n",
		"a: [x] y\n",
		"a: &x 1\nb: *x y\n",
		"d: \"k\": 1\n",
		"a: 1\n--- b: 2\n",
		"[a]: 1\n",
		"a: @x\n",
		"a: `x\n",
		"a: [x, &y z]\n",
		"a: { : x}\n",
		"a: [ , x]\n",
		"a: - x\n",
		"? a\n: b\n",
		"a: !!str x\n",
		"a: %x\n",
		"a: |\n  x\n b: 1\n",
	} {
		if docs, err := parseYAML(doc); err == nil {
			var got []string
			for _, d := range docs {
				got = append(got, dumpYAML(d))
			}
			t.Errorf("%q read as %s", doc, strings.Join(got, "|"))
		}
	}
}

func TestComposeYAMLLimits(t *testing.T) {
	for _, doc := range []string{
		"x-a:\n" + strings.Repeat("- ", 63) + "x\n",
		"x-a: " + strings.Repeat("[", 63) + strings.Repeat("]", 63) + "\n",
		"include:\n- a.yaml\nservices: {}\n",
	} {
		if _, _, rule := composeParse([]byte(doc)); rule != "" {
			t.Errorf("%.40q: %s", doc, rule)
		}
	}
	var b strings.Builder
	b.WriteString("x-a0: &a0 [x, x]\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "x-a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
	}
	b.WriteString("services:\n  web:\n    image: x\n    environment: *a40\n    env_file: *a40\n")
	docs, _, rule := composeParse([]byte(b.String()))
	if rule != "" || len(docs) != 1 {
		t.Fatalf("alias bomb: %s", rule)
	}
}

// TestComposeYAMLAnchorFuzzRows holds the review's differential fuzz finds: go-yaml reads each differently, so each must be refused.
func TestComposeYAMLAnchorFuzzRows(t *testing.T) {
	for _, doc := range []string{
		"a:\n- &x:\t\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\r=: \n",
		"a:\n   &x:: 0env_file\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n    \n",
		"x-k: &x\n  env_file: e.env\nb:\n  \n &x:\n  ~,  :\n\n",
		"x-k: &x\n  env_file: e.env\nb:\n  -  &x:\n",
		"a:\n- &x:\n",
		"a:\n  &x:\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x: \n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n          \n\n",
		"a:\n  &x: #'*y&x]x-k\n",
		"a:\n  &x:\n   \n          \n\n",
		"a:\n  &x:\n\n",
		"a:\n  &x:\n---\n\n",
		"a:\n- &x:\n      0x-k\n\n",
		"a:\n  &x:\n   \\t\n  \n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n   # c\n      0\\{\n\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x&x&x:\n",
		"a:\n  &x:&x:\n   ''\n\n\n---\n\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x::\n      \n",
		"&x:\n \n ~ :\n",
		"a:\n    &x:\n",
		"a:\n  \n  &x:: \\t.[\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &xenv_file: \n\n  \t\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n...\n\n",
		"a:\n  \n  &x: #  |-x-kb - \n",
		"a:\n  -  &x: #@\n",
		"a:\n- &x:\r\n",
		"a:\n  &x: #\n",
		"a:\n- &x:\n  \t\n",
		"a: \r\n\n      &x:  \n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:  \n",
		"a:\n- &a.b \\ ,  ----&x:\n          \n- &x:\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n    \n---\n\n",
		"a:\n- &x:\n \n",
		"a:\n- &x: \\/&y \\/.\n",
		"a:\n- &x:&x:\n",
		"a:\n  \n  #\n      -  - &x:\n          \n\n",
		"a:\n- &x:: \n",
		"a:\n- &x:\n\n",
		"a:\n- &x: \n",
		"a:\n  &x: \n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x|&x:\n    \n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x:\n  \t \n",
		"a:\n- &x:\r\n\n\n",
		"x-k: &x\n  env_file: e.env\nb:\n  &x|:\n",
		"a: \n    \n      \n      &x: \n",
		"x-k*x \\n&x:\n  &x: #\n",
	} {
		if docs, err := parseYAML(strings.ReplaceAll(strings.ReplaceAll(doc, "\r\n", "\n"), "\r", "\n")); err == nil {
			var got []string
			for _, d := range docs {
				got = append(got, dumpYAML(d))
			}
			t.Errorf("%q read as %s", doc, strings.Join(got, "|"))
		}
	}
}

func TestComposeCheckErrorText(t *testing.T) {
	for _, c := range []struct {
		e    ComposeCheckError
		want string
	}{
		{ComposeCheckError{Key: "compose file", Path: "/w/c.yaml", Rule: "is writable by group or others"}, "compose file /w/c.yaml is writable by group or others"},
		{ComposeCheckError{File: "/w/c.yaml", Key: "services.web.env_file[1]", Path: "/w/b.env", Rule: "was not found"}, "compose file /w/c.yaml: services.web.env_file[1] /w/b.env was not found"},
		{ComposeCheckError{File: "/w/c.yaml", Rule: "uses a YAML tag"}, "compose file /w/c.yaml uses a YAML tag"},
		{ComposeCheckError{File: "/w/c.yaml", Key: "line 3", Rule: "uses YAML this check does not read"}, "compose file /w/c.yaml: line 3 uses YAML this check does not read"},
		{ComposeCheckError{File: "/w/c d.yaml", Key: "services.a b.env_file", Path: "/w/\n", Rule: "was not found"}, "compose file \"/w/c d.yaml\": services.a b.env_file \"/w/\\n\" was not found"},
	} {
		if got := c.e.Error(); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

const plainComposeDoc = "services:\n  web:\n    image: nginx\n    ports:\n      - \"80:80\"\n"

func TestWireHostPassesComposeSeams(t *testing.T) {
	perms := []manifest.Permission{manifest.PermDockerUpdate}
	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerUpdate: {Verbs: []string{"update"}, Targets: []string{"all"}, Unattended: true}}}
	orig := pluginActionAudit
	pluginActionAudit = func(plugin.AuditEntry) error { return nil }
	t.Cleanup(func() { pluginActionAudit = orig })
	m := manifest.Manifest{ID: "c", Version: "1.0.0", HostAPI: "^1.3", Permissions: perms}
	d := &pluginDeps{stateDir: t.TempDir(), self: liveCore{},
		inventory: newHostTestInventory(plugin.Installed{ID: "c", Version: "1.0.0", State: plugin.StateEnabled, Granted: perms, GrantedScope: scope, Manifest: m})}
	wireHost(d)
	svc := d.hostReg.(*pluginhost.Service)
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.Registrar.Register("c", perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Host.Hello("c", protocol.HelloRequest{HostAPI: "^1.3", PluginID: "c", PluginVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Host.ComposeUpdate("c", protocol.ComposeUpdateRequest{Project: "shop"}); errors.Is(err, protocol.ErrUnavailable) || !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
}

func TestOwnRuleNamesOnlyRootWhenRootIsRequired(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a file not owned by root")
	}
	p := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("is owned by uid %d, not root", os.Geteuid())
	if got := ownRule(fi, false, false, 0); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if got := ownRule(fi, false, false, os.Geteuid()); got != "" {
		t.Fatalf("%q", got)
	}
}
