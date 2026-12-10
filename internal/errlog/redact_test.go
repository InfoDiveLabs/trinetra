package errlog

import (
	"maps"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

const (
	sampleGHP  = "ghp_16C7e42F292c6912E7710c838347Ae178B4a"
	samplePAT  = "github_pat_11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef"
	sampleXOX  = "xoxb-2048-3520-abcDEFghiJKLmnoPQRstuVWX"
	sampleJWT  = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIiwiaWF0IjoxNTE2MjM5MDIyfQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	sampleSHA  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	sampleB64  = "t/HWg6PzuFCcJ9Ov3GhhnvXkoisWrPeLFD4UspwmNUw="
	sampleTG   = "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw1"
	samplePEM  = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW\nQyNTUxOQAAACDx\n-----END OPENSSH PRIVATE KEY-----"
	redactedTk = "[redacted]"
)

func TestRedactSecretsTable(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"github ghp", sampleGHP, "[redacted]"},
		{"github ghp in text", "git push: " + sampleGHP + " rejected", "git push: [redacted] rejected"},
		{"github gho", "gho_16C7e42F292c6912E7710c838347Ae178B4a", "[redacted]"},
		{"github ghs", "token ghs_16C7e42F292c6912E7710c838347Ae178B4a.", "token [redacted]."},
		{"github pat", samplePAT, "[redacted]"},
		{"slack", sampleXOX, "[redacted]"},
		{"slack xoxp", "xoxp-1234567890-0987654321-abcdefABCDEF", "[redacted]"},
		{"jwt", sampleJWT, "[redacted]"},
		{"jwt in header", "Cookie-less call with " + sampleJWT + " failed", "Cookie-less call with [redacted] failed"},
		{"jwt without signature", "eyJhbGciOiJub25lIn0.eyJzdWIiOiJhZG1pbiJ9.", "[redacted]"},
		{"bearer", "Authorization: Bearer abc.def", "Authorization: Bearer [redacted]"},
		{"bearer lowercase", "authorization: bearer abc.def", "authorization: bearer [redacted]"},
		{"basic", "Authorization: Basic ZGVwbG95Omh1bnRlcjI=", "Authorization: Basic [redacted]"},
		{"authorization raw", "Authorization: s3cr3t", "Authorization: [redacted]"},
		{"authorization json", `{"Authorization":"Bearer abc.def"}`, `{"Authorization":"Bearer [redacted]"}`},
		{"authorization header map", `map[Authorization:[Bearer abc.def]]`, `map[Authorization:[Bearer [redacted]`},
		{"bare bearer", "sent Bearer Zm9vYmFyYmF6cXV4MTIz to api", "sent Bearer [redacted] to api"},
		{"url userinfo", "https://deploy:hunter2@registry.example.com/v2/", "https://[redacted]@registry.example.com/v2/"},
		{"url userinfo at in password", "Get \"https://u:p@ss@host.example/x\": EOF", "Get \"https://[redacted]@host.example/x\": EOF"},
		{"url userinfo no path", "redis://default:pa55@10.0.0.4:6379", "redis://[redacted]@10.0.0.4:6379"},
		{"aws access key", "AKIAIOSFODNN7EXAMPLE", "[redacted]"},
		{"aws secret key", "aws_secret=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_secret=[redacted]"},
		{"aws secret key bare", "key wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY used", "key [redacted] used"},
		{"sha256 hex", sampleSHA, "[redacted]"},
		{"hex 32", "id 0123456789abcdef0123456789ABCDEF end", "id [redacted] end"},
		{"base64 key", sampleB64, "[redacted]"},
		{"base64url key", "kV3nq_7rT-x9bZ0aLmP4cW8yE2dH6fJ1gK5sU0oI3tQ", "[redacted]"},
		{"json token", `{"token":"` + sampleGHP + `"}`, `{"token":"[redacted]"}`},
		{"query token", "GET /api?access_token=" + sampleGHP + "&page=2", "GET /api?access_token=[redacted]&page=2"},
		{"query short token", "GET /api?access_token=abc123&page=2", "GET /api?access_token=[redacted]&page=2"},
		{"json password with spaces", `{"password": "correct horse battery"}`, `{"password": "[redacted]"}`},
		{"json escaped quote", `{"password":"ab\"cd ef"}`, `{"password":"[redacted]"}`},
		{"escaped json", `body {\"client_secret\":\"s3cr3t value\"}`, `body {\"client_secret\":\"[redacted]\"}`},
		{"logfmt password", "login failed password=hunter2 user=bob", "login failed password=[redacted] user=bob"},
		{"single quoted", "DB_PASSWORD='p a s s'", "DB_PASSWORD='[redacted]'"},
		{"env style", "AWS_SECRET_ACCESS_KEY=abc/def+ghi", "AWS_SECRET_ACCESS_KEY=[redacted]"},
		{"api key", "x api_key = 12345", "x api_key = [redacted]"},
		{"pem", "key:\n" + samplePEM + "\nnext", "key:\n[redacted]\nnext"},
		{"pem cut", "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA", "[redacted]"},
		{"telegram url", `Post "https://api.telegram.org/bot` + sampleTG + `/sendMessage": dial tcp: i/o timeout`, `Post "https://api.telegram.org/bot[redacted]/sendMessage": dial tcp: i/o timeout`},
		{"telegram token", "token " + sampleTG, "token [redacted]"},
		{"slack webhook", "post https://hooks.slack.com/services/T0001/B0001/XXXXXXXXXXXXXXXXXXXXXXXX: 404", "post https://hooks.slack.com/[redacted]: 404"},
		{"cookie header", "Cookie: session=abc; csrf=def\nnext", "Cookie: [redacted]\nnext"},
		{"gitlab", fakeToken("Z2xwYXQt") + fakeToken("eHh4eHh4eHh4eHh4eHh4eHh4eHg="), "[redacted]"},
		{"google api key", "AIzaSyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWY", "[redacted]"},
		{"cut github at end", "clone with ghp_16C7e42F", "clone with [redacted]"},
		{"cut jwt payload", "tok eyJhbGciOiJIUzI1NiJ9.eyJzdWIi", "tok [redacted]"},
		{"base64 before go-like text", sampleB64 + ".go", "[redacted].go"},
		{"yaml quoted", `password: "hunter2"`, `password: "[redacted]"`},
		{"go struct", "bad config {User:bob Password:hunter2 Port:5432}", "bad config {User:bob Password:[redacted] Port:5432}"},
		{"go map", "map[api_key:abc password:pw]", "map[api_key:[redacted] password:[redacted]]"},
		{"colon secret-looking", "token: s3cr3tvalue9", "token: [redacted]"},
		{"two secrets", sampleXOX + " and " + sampleGHP, "[redacted] and [redacted]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RedactSecrets(c.in)
			if got != c.want {
				t.Fatalf("RedactSecrets(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
			if again := RedactSecrets(got); again != got {
				t.Fatalf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestRedactWrappedSecrets(t *testing.T) {
	secrets := []string{sampleGHP, samplePAT, sampleXOX, sampleJWT, sampleSHA, sampleB64, sampleTG,
		"AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", fakeToken("Z2xwYXQt") + fakeToken("Wng5eVc4dlU3dFM2clE1cE80bk0=")}
	wrappers := []string{"%s", `"%s"`, "'%s'", "`%s`", `{"token":"%s"}`, `{"data":"%s"}`, `{\"v\":\"%s\"}`,
		"?access_token=%s&x=1", "?x=%s", "&sig=%s#f", "(%s)", "[%s]", "<%s>", "x=%s,y", "\t%s\n",
		"https://example.com/cb#%s", "%s.", "key:%s", "line1\n%s\nline3", "Bearer %s", "%s %s", "%s,%s"}
	for _, sec := range secrets {
		for _, w := range wrappers {
			in := strings.ReplaceAll(w, "%s", sec)
			out := RedactSecrets(in)
			for i := 0; i+16 <= len(sec); i++ {
				if strings.Contains(out, sec[i:i+16]) {
					t.Errorf("wrapper %q: %q kept %q", w, out, sec[i:i+16])
					break
				}
			}
		}
	}
}

func TestRedactKeepsWhatIsNotSecret(t *testing.T) {
	keep := []string{
		"3fa9c1d2e4b7",
		"err_id=3fa9c1d2e4b7",
		"github.com/InfoDiveLabs/trinetra/internal/trinetra.(*pluginSupervisor).Start",
		"\tgithub.com/InfoDiveLabs/trinetra/internal/pluginhost/brokererr.go:123 +0x1d",
		"goroutine 17 [running]:",
		"main.run(0xc000123456, 0x10)",
		"exit status 137",
		"2026-12-11T09:14:03Z",
		"2026-12-11T09:14:03.123456789+05:30",
		"/var/lib/trinetra/errors/journal.jsonl",
		"/var/lib/trinetra/plugins/uptime-monitor/state/checks.json",
		"connection refused",
		"invalid token: signature mismatch",
		"refresh token expired",
		"token: context deadline exceeded",
		"password: wrong",
		"bearer token missing",
		"context deadline exceeded",
		"550e8400-e29b-41d4-a716-446655440000",
		"10.0.0.4:6379",
		"ssh://git@github.com/InfoDiveLabs/trinetra.git",
		"https://registry.example.com/v2/library/nginx/manifests/1.25-alpine",
		"0.8.0-beta.1",
		"plugin:uptime component stopped after repeated panics",
		"docker: Error response from daemon: No such container: web-1",
		"key not found",
		"monkey=banana",
		"signal=9 status=exited",
		"\t/home/runner/work/plugin-uptime2/plugin-uptime2/internal/check/http.go:88 +0x1d4",
	}
	for _, s := range keep {
		if got := RedactSecrets(s); got != s {
			t.Errorf("RedactSecrets(%q) = %q, want unchanged", s, got)
		}
	}
}

func brokerRecord() Record {
	return Record{
		Time:      "2026-12-11T09:14:03Z",
		Level:     LevelError,
		Component: "broker:docker",
		ErrID:     "3fa9c1d2e4b7",
		Msg:       "docker command failed",
		Host:      "web-1",
		Version:   "0.8.0-beta.2",
		Count:     3,
		Fields: map[string]string{
			"argv":        "docker run -e TOKEN=" + sampleGHP,
			"stderr_tail": "Error: " + sampleGHP,
			"stdout_tail": "ok",
			"verb":        "run",
			"target":      "nginx",
		},
	}
}

func TestForPluginDropsTailsAndArgv(t *testing.T) {
	got := ForPlugin(brokerRecord())
	want := map[string]string{"verb": "run", "target": "nginx"}
	if !maps.Equal(got.Fields, want) {
		t.Fatalf("fields = %v, want %v", got.Fields, want)
	}
	r := brokerRecord()
	r.Fields = map[string]string{"ARGV": "x", "Crash_Tail": "y", "tail": "t", "stderr": "z", "Output": "o", "verb": "run", "detail": "d"}
	if got := ForPlugin(r).Fields; !maps.Equal(got, map[string]string{"verb": "run", "detail": "d"}) {
		t.Fatalf("fields = %v, want verb and detail", got)
	}
}

func TestForPluginDropsSecretNamedKeys(t *testing.T) {
	r := brokerRecord()
	r.Fields = map[string]string{
		"api_token":      "a",
		"DB_PASSWORD":    "b",
		"client_secret":  "c",
		"ssh_key":        "d",
		"environment":    "e",
		"plugin_version": "1.2.3",
	}
	got := ForPlugin(r).Fields
	if !maps.Equal(got, map[string]string{"plugin_version": "1.2.3"}) {
		t.Fatalf("fields = %v, want only plugin_version", got)
	}
}

func TestForPluginRedactsMsgFieldsAndStack(t *testing.T) {
	r := Record{
		Component: "plugin:uptime",
		Msg:       "push with " + sampleGHP + " failed",
		Fields:    map[string]string{"url": "https://deploy:hunter2@registry.example.com/v2/", "detail": sampleJWT},
		Stack:     "goroutine 1 [running]:\nmain.f(" + sampleXOX + ")",
	}
	got := ForPlugin(r)
	if got.Msg != "push with [redacted] failed" {
		t.Errorf("msg = %q", got.Msg)
	}
	if got.Fields["url"] != "https://[redacted]@registry.example.com/v2/" || got.Fields["detail"] != "[redacted]" {
		t.Errorf("fields = %v", got.Fields)
	}
	if got.Stack != "goroutine 1 [running]:\nmain.f([redacted])" {
		t.Errorf("stack = %q", got.Stack)
	}
}

func TestForPluginKeepsIdentity(t *testing.T) {
	r := brokerRecord()
	got := ForPlugin(r)
	if got.Host != r.Host || got.Version != r.Version || got.Component != r.Component ||
		got.ErrID != r.ErrID || got.Count != r.Count || got.Time != r.Time || got.Level != r.Level {
		t.Fatalf("identity changed: %+v", got)
	}
}

func TestForPluginDropsFieldWithSecretKey(t *testing.T) {
	r := Record{Fields: map[string]string{sampleGHP: "x", "ok": "y"}}
	if got := ForPlugin(r).Fields; !maps.Equal(got, map[string]string{"ok": "y"}) {
		t.Fatalf("fields = %v", got)
	}
}

func TestForPluginRedactsCutEdges(t *testing.T) {
	v := "pR4sT8wY1bN6 " + strings.Repeat("x", MaxFieldValue-13)
	r := Clean(Record{Fields: map[string]string{"body": v}})
	if len(r.Fields["body"]) != MaxFieldValue {
		t.Fatalf("setup: len %d", len(r.Fields["body"]))
	}
	if got := ForPlugin(r).Fields["body"]; !strings.HasPrefix(got, "[redacted] xxx") {
		t.Fatalf("front-cut value kept its partial token: %q", got[:30])
	}

	m := strings.Repeat("m ", (MaxMsg-1-17)/2) + "Q7wE9rT2yU4iO6pA8"
	if len(m) < MaxMsg-3 {
		t.Fatalf("setup: len %d", len(m))
	}
	if got := ForPlugin(Record{Msg: m}).Msg; !strings.HasSuffix(got, "m [redacted]") {
		t.Fatalf("end-cut msg kept partial token: %q", got[len(got)-30:])
	}
	s := strings.Repeat("s ", (MaxStack-1-8)/2) + "Q7wE9rT2"
	if got := ForPlugin(Record{Stack: s}).Stack; !strings.HasSuffix(got, "s [redacted]") {
		t.Fatalf("end-cut stack kept partial token: %q", got[len(got)-30:])
	}

	short := Record{Msg: "plain ending Q7wE9rT2", Stack: "f Q7wE9rT2", Fields: map[string]string{"v": "Q7wE9rT2 start"}}
	got := ForPlugin(short)
	if got.Msg != short.Msg || got.Stack != short.Stack || got.Fields["v"] != "Q7wE9rT2 start" {
		t.Fatalf("uncut text changed: %+v", got)
	}
}

func TestForPluginDoesNotMutateInput(t *testing.T) {
	r := brokerRecord()
	r.Msg = "x " + sampleGHP
	r.Stack = "y " + sampleGHP
	before := maps.Clone(r.Fields)
	msg, stack := r.Msg, r.Stack
	got := ForPlugin(r)
	if !maps.Equal(r.Fields, before) || r.Msg != msg || r.Stack != stack {
		t.Fatal("input mutated")
	}
	got.Fields["verb"] = "changed"
	if r.Fields["verb"] != "run" {
		t.Fatal("output shares the input map")
	}
	if ForPlugin(Record{}).Fields != nil {
		t.Fatal("nil fields should stay nil")
	}
}

func adversarial(n int) map[string]string {
	rep := func(unit string) string { return strings.Repeat(unit, n/len(unit)) }
	return map[string]string{
		"a":      rep("a"),
		"eyJ":    rep("eyJ"),
		"eyJdot": rep("eyJa."),
		"ghp":    rep("ghp_"),
		"url":    rep("://a:"),
		"urlat":  "://" + rep("a:@"),
		"key":    rep("token"),
		"keyeq":  rep("token=\""),
		"esc":    `token=\"` + rep(`\\`),
		"auth":   rep("Authorization: "),
		"cookie": rep("Cookie:"),
		"pem":    rep("-----BEGIN A-----"),
		"hex":    rep("0123456789abcdef"),
		"b64":    rep("Ab0+/"),
		"digits": rep("1234567:"),
		"bearer": rep("bearer "),
		"mixed":  rep("ghp_a eyJ. xoxb- AKIA ://u:p@ token= Bearer -----BEGIN Authorization: Cookie: api.telegram.org/bot "),
	}
}

func raceEnabled() bool {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "-race" {
				return s.Value == "true"
			}
		}
	}
	return false
}

func fastest(f func()) time.Duration {
	best := time.Duration(1 << 62)
	for range 3 {
		start := time.Now()
		f()
		best = min(best, time.Since(start))
	}
	return best
}

func TestRedactIsLinear(t *testing.T) {
	budget, race := 50*time.Millisecond, raceEnabled()
	if race {
		budget *= 10
	}
	small, big := adversarial(16<<10), adversarial(128<<10)
	for name, in := range small {
		d := fastest(func() { RedactSecrets(in) })
		if d > budget {
			t.Errorf("%s: RedactSecrets took %v on a 16 KiB input", name, d)
		}
		dp := fastest(func() { ForPlugin(Record{Msg: in, Stack: in, Fields: map[string]string{"v": in}}) })
		if dp > 3*budget {
			t.Errorf("%s: ForPlugin took %v on three 16 KiB strings", name, dp)
		}
		if race {
			continue
		}
		if db := fastest(func() { RedactSecrets(big[name]) }); db > 32*d+2*time.Millisecond {
			t.Errorf("%s: 8x the input took %v against %v, not linear", name, db, d)
		}
	}
}

func FuzzRedactSecrets(f *testing.F) {
	for _, s := range []string{sampleGHP, sampleJWT, samplePEM, `{"token":"x"}`, `password: "a`, "Authorization: Bearer x", "https://u:p@h/", `token=\"a\\"`, "map[password:x]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := RedactSecrets(s)
		if again := RedactSecrets(out); again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q", s, out, again)
		}
		ForPlugin(Record{Msg: s, Stack: s, Fields: map[string]string{s: s, "v": s}})
	})
}
