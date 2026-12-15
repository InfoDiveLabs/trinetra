package errlog

import (
	"fmt"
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
		{"authorization header map", `map[Authorization:[Bearer abc.def]]`, `map[Authorization:[Bearer [redacted]]]`},
		{"authorization apikey", "Authorization: ApiKey abc123short", "Authorization: ApiKey [redacted]"},
		{"authorization unknown scheme", "Authorization: Custom abc123short", "Authorization: [redacted]"},
		{"authorization discord bot", "Authorization: Bot " + fakeToken("TVRrNE5qSXlORGd6TkRjeE9USTFNalE0LkNsMkZNUS5abkNqbTFYVlc3dlJ6ZTRiN0NxNHNlN2tLV3M="), "Authorization: Bot [redacted]"},
		{"authorization json apikey", `{"Authorization": "ApiKey abc123short"}`, `{"Authorization": "ApiKey [redacted]"}`},
		{"authorization map apikey", `map[Authorization:[ApiKey abc123short]]`, `map[Authorization:[ApiKey [redacted]]]`},
		{"authorization map quoted", `{"Authorization":["Bearer abc123short"]}`, `{"Authorization":["Bearer [redacted]"]}`},
		{"authorization negotiate", "Authorization: Negotiate YIIabc123", "Authorization: Negotiate [redacted]"},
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
		{"go struct last", "&{Token:0xc000123 Password:hunter2pw}", "&{Token:[redacted] Password:[redacted]}"},
		{"go sharp v", `cfg{User:"bob", Pass:"hunter2pw"}`, `cfg{User:"bob", Pass:"[redacted]"}`},
		{"json nested object", `{"token":{"value":"hunter2pw"}}`, `{"token":[redacted]}`},
		{"json nested array", `{"tokens":["hunter2pw","other9pw"]}`, `{"tokens":[redacted]}`},
		{"go slice value", "Passwords:[hunter2pw other9pw] next", "Passwords:[redacted] next"},
		{"value with ampersand", "password=p&ssw0rd9 user=bob", "password=[redacted] user=bob"},
		{"value with quote", `password=ab"cdef9 x`, "password=[redacted] x"},
		{"smtp pass", "SMTP_PASS=hunter2pw", "SMTP_PASS=[redacted]"},
		{"mysql pwd", "MYSQL_PWD=hunter2pw", "MYSQL_PWD=[redacted]"},
		{"mssql pwd", "Server=db;User Id=sa;Pwd=hunter2pw;", "Server=db;User Id=sa;Pwd=[redacted]"},
		{"semicolon in value", "password=ab;cdef9xyz next", "password=[redacted] next"},
		{"authorization_token", "authorization_token=hunter2pw", "authorization_token=[redacted]"},
		{"AuthorizationToken", "AuthorizationToken: hunter2pw", "AuthorizationToken: [redacted]"},
		{"ProxyAuthorization", "ProxyAuthorization=hunter2pw", "ProxyAuthorization=[redacted]"},
		{"authorization_header json", `{"authorization_header":"hunter2pw"}`, `{"authorization_header":"[redacted]"}`},
		{"argv quoted", `exec ["docker" "login" "--password" "hunter2pw"]: exit status 1`, `exec ["docker" "login" "--password" "[redacted]"]: exit status 1`},
		{"argv json", `["login","--password","hunter2pw"]`, `["login","--password","[redacted]"]`},
		{"flag tab", "login --password\thunter2pw", "login --password\t[redacted]"},
		{"go flag single dash", "trinetra-ctl -token hunter2pw -v", "trinetra-ctl -token [redacted] -v"},
		{"go flag single dash eq", "trinetra-ctl -password=hunter2pw", "trinetra-ctl -password=[redacted]"},
		{"flag sig eq", "cmd --sig=abc123", "cmd --sig=[redacted]"},
		{"flag signature", "cmd --signature abc123", "cmd --signature [redacted]"},
		{"flag credentials", "cmd --credentials abc123", "cmd --credentials [redacted]"},
		{"passphrase", "BORG_PASSPHRASE=hunter2pw", "BORG_PASSPHRASE=[redacted]"},
		{"underscore key", "ENCRYPTION_KEY=hunter2pw STRIPE_KEY=" + fakeToken("c2tfbGl2ZV80ZUMzOUhxTHlqV0Rhcmp0VDF6ZHA3ZGM="), "ENCRYPTION_KEY=[redacted] STRIPE_KEY=[redacted]"},
		{"auth env", "REDIS_AUTH=hunter2pw", "REDIS_AUTH=[redacted]"},
		{"env dump", "env: [PATH=/usr/bin HOME=/root DB_PASS=hunter2pw]", "env: [PATH=/usr/bin HOME=/root DB_PASS=[redacted]]"},
		{"pg keywords", "host=db user=app password=hunter2pw dbname=x", "host=db user=app password=[redacted] dbname=x"},
		{"query key", "GET /v1/x?key=hunter2pw&a=1", "GET /v1/x?key=[redacted]&a=1"},
		{"query and token", "GET /v1/x?a=1&token=hunter2pw&b=2", "GET /v1/x?a=1&token=[redacted]&b=2"},
		{"query api_key", "GET /v1/x?a=1&api_key=hunter2pw", "GET /v1/x?a=1&api_key=[redacted]"},
		{"yaml multi-line", "password:\n  hunter2pw\nuser: bob", "password:\n  [redacted]\nuser: bob"},
		{"yaml short password", "password: hunter2", "password: [redacted]"},
		{"yaml letters password", "db password: correcthorse", "db password: [redacted]"},
		{"flag password", `exec "docker login -u bob --password hunter2pw": exit 1`, `exec "docker login -u bob --password [redacted]": exit 1`},
		{"flag pass", "cmd --pass hunter2pw --verbose", "cmd --pass [redacted] --verbose"},
		{"flag token", "cmd --token hunter2pw", "cmd --token [redacted]"},
		{"flag secret", "cmd --secret=hunter2pw", "cmd --secret=[redacted]"},
		{"flag api-key", "cmd --api-key 'a b c'", "cmd --api-key '[redacted]'"},
		{"flag short p kept", "docker login -u bob -p hunter2pw", "docker login -u bob -p hunter2pw"},
		{"url password with hash", `parse "postgres://app:pa#ss9word@db:5432/x": invalid port ":pa" after host`, `parse "postgres://[redacted]@db:5432/x": invalid port ":pa" after host`},
		{"url password with slash", "postgres://app:pa/ss9word@db:5432/x", "postgres://[redacted]@db:5432/x"},
		{"url password with question", "postgres://app:pa?ss9word@db:5432/x", "postgres://[redacted]@db:5432/x"},
		{"url token only", "clone https://a1b2c3d4e5f6g7h8@github.com/x/y.git failed", "clone https://[redacted]@github.com/x/y.git failed"},
		{"url escaped slashes", `{"url":"https:\/\/deploy:hunter2pw@registry.example.com\/v2\/"}`, `{"url":"https:\/\/[redacted]@registry.example.com\/v2\/"}`},
		{"url empty user", "redis://:hunter2pw@10.0.0.4:6379/0", "redis://[redacted]@10.0.0.4:6379/0"},
		{"mongodb srv", "mongodb+srv://app:hunter2pw@c0.mongodb.net/db?retryWrites=true", "mongodb+srv://[redacted]@c0.mongodb.net/db?retryWrites=true"},
		{"mysql dsn", "dial: user:hunter2pw@tcp(10.0.0.4:3306)/app", "dial: user:[redacted]@tcp(10.0.0.4:3306)/app"},
		{"bare basic", "proxy said: Basic ZGVwbG95Omh1bnRlcjI= rejected", "proxy said: Basic [redacted] rejected"},
		{"bare bearer short", "sent Bearer abc123 to api", "sent Bearer [redacted] to api"},
		{"docker auth", `{"auths":{"ghcr.io":{"auth":"ZGVwbG95Omh1bnRlcjI="}}}`, `{"auths":[redacted]}`},
		{"docker config auth", `{"ghcr.io":{"auth":"ZGVwbG95Omh1bnRlcjI="}}`, `{"ghcr.io":{"auth":"[redacted]"}}`},
		{"docker pat", fakeToken("ZGNrcl9wYXRfYWJjREVGMTIzZ2hpSktMNDU2bW5vUFFSNzg5"), "[redacted]"},
		{"vault header", "X-Vault-Token: mysecretvault", "X-Vault-Token: [redacted]"},
		{"discord token", "login " + fakeToken("TVRrNE5qSXlORGd6TkRjeE9USTFNalE0LkNsMkZNUS5abkNqbTFYVlc3dlJ6ZTRiN0NxNHNlN2tLV3M=") + " failed", "login [redacted] failed"},
		{"discord webhook", "post https://discord.com/api/webhooks/1234567890123456789/abcDEFghiJKLmnoPQRstuVWXyz-abc: 404", "post https://discord.com/api/webhooks/[redacted]: 404"},
		{"slack gov webhook", "https://hooks.slack-gov.com/services/T0001/B0001/abcdEFGH1234abcdEFGH1234", "https://hooks.slack-gov.com/[redacted]"},
		{"telegram self-hosted", `Post "http://127.0.0.1:8081/bot` + sampleTG + `/sendMessage"`, `Post "http://127.0.0.1:8081/bot[redacted]/sendMessage"`},
		{"telegram file url", "https://api.telegram.org/file/bot" + sampleTG + "/doc.txt", "https://api.telegram.org/file/bot[redacted]/doc.txt"},
		{"ssh2 pem", "---- BEGIN SSH2 ENCRYPTED PRIVATE KEY ----\nAAAAB3NzaC1yc2EAAAADAQABAAABAQ\n---- END", "[redacted]"},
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
		"\tgithub.com/InfoDiveLabs/trinetra/internal/fleet/tokens.go:88 +0x1d4",
		"\tgithub.com/InfoDiveLabs/trinetra/internal/pluginhost/tokens.go:212 +0x90",
		"\tgithub.com/InfoDiveLabs/trinetra/internal/web/enroll_tokens.go:41 +0x2c",
		"github.com/InfoDiveLabs/trinetra/internal/fleet.(*tokenStore).Verify(0xc000123456, {0xc00001a0c0, 0x28})",
		"github.com/acme/trinetra-plugin-s3/internal/aws4.(*Signer).Sign(0xc0000a2000)",
		"\t/home/runner/go/pkg/mod/github.com/aws/aws-sdk-go-v2/service/s3@v1.53.1/api_op_PutObject.go:230 +0x1d",
		"\t/home/runner/work/plugin-s3/plugin-s3/vendor/github.com/x/y/z.go:10 +0x1d",
		"\t/usr/local/go/src/runtime/panic.go:770 +0x132",
		"read /sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq: no such file",
		"open /var/lib/trinetra/plugins/s3-backup/state/checks.json: permission denied",
		"open /var/lib/trinetra/fleet/children/web-01/state.json: no such file",
		"stat /var/lib/docker/overlay2/l/ABCDEFGHIJKLMNOPQRSTUVWXYZ: no such file",
		"open ./data/plugins/uptime-monitor-v2/cache/Results2026December.json: denied",
		"open ~/trinetra/plugins/uptime-monitor-v2/cache/Results2026December.json: denied",
		"/sys/fs/cgroup/system.slice/trinetra-plugin@disk2.service/memory.max",
		"plugin trinetra-plugin-uptime-monitor-v2-linux-amd64 crashed",
		"unit trinetra-plugin@uptime-monitor.service entered failed state",
		"Get \"http://host:8080/path?email=a@b.com\": EOF",
		"Get \"https://registry.npmjs.org:443/@scope/pkg\": EOF",
		"pull docker://registry:5000/img@sha256:e3b0c442 failed",
		"refresh token: expired at 2026-12-11T09:14:03Z",
		"unexpected token: got RBRACE9 want IDENT",
		"keyring: item not found",
		"plugin author: acme",
		"basic auth failed",
		"go test -v -count=1 -timeout 30s ./...",
		"ls -la /tmp",
		"dial tcp 10.0.0.4:5432: connect: connection refused",
		"host ip-10-0-0-4.eu-west-1.compute.internal",
		"fleet child web-01.prod.example.com batch 20261211T091403Z rejected",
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
		"a":         rep("a"),
		"eyJ":       rep("eyJ"),
		"eyJdot":    rep("eyJa."),
		"ghp":       rep("ghp_"),
		"url":       rep("://a:"),
		"urlat":     "://" + rep("a:@"),
		"key":       rep("token"),
		"keyeq":     rep("token=\""),
		"esc":       `token=\"` + rep(`\\`),
		"auth":      rep("Authorization: "),
		"cookie":    rep("Cookie:"),
		"pem":       rep("-----BEGIN A-----"),
		"hex":       rep("0123456789abcdef"),
		"b64":       rep("Ab0+/"),
		"digits":    rep("1234567:"),
		"bearer":    rep("bearer "),
		"eyJ-akia":  rep("eyJ_AKIAIOSFODNN7EXAMPLE_") + "!",
		"akia-akia": rep("AKIAa_AKIAIOSFODNN7EXAMPLE_") + "!",
		"ghp-akia":  rep("ghp__AKIAIOSFODNN7EXAMPLE_") + "!",
		"xox-akia":  rep("xoxb-_AKIAIOSFODNN7EXAMPLE_") + "!",
		"eyJ-ghp":   rep("eyJ_ghp_16C7e42F292c6912E7710c838347Ae178B4a_") + "!",
		"jwtish":    rep("eyJa.eyJb_") + "!",
		"urls":      rep("https://u:p@h/"),
		"schemes":   rep("a://b://c@"),
		"dsn":       rep("u:p@tcp("),
		"authz":     rep("Authorization: [Authorization: \""),
		"kvnest":    rep("token={[\"token="),
		"flags":     rep("--password --token "),
		"bare":      rep("Bearer Basic "),
		"runs":      rep("Ab0/") + "!",
		"discord":   rep("MTk4NjIyNDgzNDcxOTI1MjQ4.Cl2FMQ."),
		"tg":        rep("123456789:"),
		"closers":   "password=" + rep(")"),
		"escq":      rep(`token=\"a\" `),
		"mixed":     rep("ghp_a eyJ. xoxb- AKIA ://u:p@ token= Bearer -----BEGIN Authorization: Cookie: api.telegram.org/bot "),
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
	for range 5 {
		start := time.Now()
		f()
		best = min(best, time.Since(start))
	}
	return best
}

func scalesWithin(limit time.Duration, small, big func()) (d, db time.Duration, ok bool) {
	for range 3 {
		d, db = fastest(small), fastest(big)
		if db <= limit*d+time.Millisecond {
			return d, db, true
		}
	}
	return d, db, false
}

func TestRedactIsLinear(t *testing.T) {
	if raceEnabled() {
		t.Skip("timing is not meaningful under -race")
	}
	small, big := adversarial(32<<10), adversarial(128<<10)
	for name, in := range small {
		if d, db, ok := scalesWithin(8, func() { RedactSecrets(in) }, func() { RedactSecrets(big[name]) }); !ok {
			t.Errorf("%s: 4x the input took %v against %v, not linear", name, db, d)
		}
	}
}

func TestForPluginCappedRecordIsFast(t *testing.T) {
	if raceEnabled() {
		t.Skip("timing is not meaningful under -race")
	}
	budget := 50 * time.Millisecond
	for name := range adversarial(16) {
		f := map[string]string{}
		for i := range MaxFields {
			f[fmt.Sprintf("f%02d", i)] = adversarial(MaxFieldValue)[name]
		}
		r := Record{Msg: adversarial(MaxMsg)[name], Stack: adversarial(MaxStack)[name], Fields: f}
		if d := fastest(func() { ForPlugin(r) }); d > budget {
			t.Errorf("%s: ForPlugin took %v on a record at the caps", name, d)
		}
	}
}

func TestRedactSecretsLargeInputIsBounded(t *testing.T) {
	if raceEnabled() {
		t.Skip("timing is not meaningful under -race")
	}
	in := strings.Repeat(`token=\"a\" `, (1<<20)/11)
	small := in[:len(in)/8]
	if d, db, ok := scalesWithin(16, func() { RedactSecrets(small) }, func() { RedactSecrets(in) }); !ok {
		t.Errorf("8x the input took %v against %v", db, d)
	}
	long := strings.Repeat("x", 40<<10) + " " + sampleGHP + "\n" + strings.Repeat("y ", 20<<10) + samplePAT
	got := RedactSecrets(long)
	if strings.Contains(got, sampleGHP[4:]) || strings.Contains(got, samplePAT[11:]) || len(got) < 80<<10 {
		t.Fatalf("long input lost redaction or content: len %d", len(got))
	}
}

func TestForPluginCapsUncleanInput(t *testing.T) {
	big := strings.Repeat("eyJ_AKIAIOSFODNN7EXAMPLE_", 40000)
	start := time.Now()
	got := ForPlugin(Record{Msg: big, Stack: big, Fields: map[string]string{"v": big}})
	if len(got.Msg) > MaxMsg || len(got.Stack) > MaxStack || len(got.Fields["v"]) > MaxFieldValue {
		t.Fatalf("caps not applied: %d %d %d", len(got.Msg), len(got.Stack), len(got.Fields["v"]))
	}
	if strings.Contains(got.Msg+got.Stack+got.Fields["v"], "AKIAIOSFODNN7EXAMPLE") {
		t.Fatal("secret survived")
	}
	if d := time.Since(start); d > time.Second && !raceEnabled() {
		t.Fatalf("1 MiB record took %v", d)
	}
}

func TestForPluginGroup(t *testing.T) {
	g := Group{ErrID: "3fa9c1d2e4b7", Component: "plugin:x", Msg: "push with " + sampleGHP, Hosts: []string{"web-1"}, Count: 2}
	got := ForPluginGroup(g)
	if got.Msg != "push with [redacted]" || got.ErrID != g.ErrID || got.Count != 2 || got.Hosts[0] != "web-1" {
		t.Fatalf("group = %+v", got)
	}
	got.Hosts[0] = "changed"
	if g.Hosts[0] != "web-1" || g.Msg != "push with "+sampleGHP {
		t.Fatal("input mutated")
	}
}

func TestForPluginDropsCommandAndOutputKeys(t *testing.T) {
	r := Record{Fields: map[string]string{
		"broker_argv": "a", "argv_json": "a", "args": "a", "cmd": "a", "command": "a", "cmdline": "a",
		"tail_lines": "a", "tails": "a", " crash_tail ": "a", "pass": "a", "pwd": "a", "dsn": "a", "session": "a",
		"detail": "kept", "verb": "kept",
	}}
	if got := ForPlugin(r).Fields; !maps.Equal(got, map[string]string{"detail": "kept", "verb": "kept"}) {
		t.Fatalf("fields = %v", got)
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

func TestSessionCookieDSNKeys(t *testing.T) {
	for _, k := range []string{"session", "session_id", "X-Session-Token", "cookie", "set-cookie", "dsn", "database_dsn"} {
		if !SecretKey(k) {
			t.Errorf("%s not a secret key", k)
		}
	}
	for in, want := range map[string]string{
		"session_id=abc123def": "session_id=[redacted]",
		"cookie=sid42":         "cookie=[redacted]",
		"dsn=pg-main":          "dsn=[redacted]",
	} {
		if got := RedactSecrets(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for _, s := range []string{"session ended", "session: closed by peer", "cookie jar is empty", "dsn: not configured", "3 sessions open", "plugin session started"} {
		if got := RedactSecrets(s); got != s {
			t.Errorf("over-redacted %q to %q", s, got)
		}
	}
}

func TestRedactToolPasswordFlags(t *testing.T) {
	for in, want := range map[string]string{
		"curl -u bob:hunter2pw https://x":                   "curl -u bob:[redacted] https://x",
		"curl -sS --user bob:hunter2pw https://x":           "curl -sS --user bob:[redacted] https://x",
		"curl --user=bob:hunter2pw https://x":               "curl --user=bob:[redacted] https://x",
		`exec "curl -u 'bob:hunter2pw' https://x": exit 22`: `exec "curl -u 'bob:[redacted]' https://x": exit 22`,
		`exec "mysql -u root -phunter2pw app": exit 1`:      `exec "mysql -u root -p[redacted] app": exit 1`,
		"/usr/bin/mysqldump -u root -p hunter2pw app":       "/usr/bin/mysqldump -u root -p [redacted] app",
		"mariadb -h db -phunter2pw":                         "mariadb -h db -p[redacted]",
		"sshpass -p hunter2pw ssh root@host":                "sshpass -p [redacted] ssh root@host",
		"sshpass -phunter2pw ssh host":                      "sshpass -p[redacted] ssh host",
		"PGPASSWORD=hunter2pw psql -h db":                   "PGPASSWORD=[redacted] psql -h db",
		"SSHPASS=hunter2pw sshpass -e ssh host":             "SSHPASS=[redacted] sshpass -e ssh host",
		"curl -u bob:pw1 a; mysql -pPW2 b":                  "curl -u bob:[redacted] a; mysql -p[redacted] b",
		"sshpass -p hunter2pw ssh -p 2222 host":             "sshpass -p [redacted] ssh -p 2222 host",
	} {
		if got := RedactSecrets(in); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	for _, s := range []string{
		"docker run -p 8080:80 nginx", "nc -p 8080 host", "ssh -p 2222 host", "curl -u bob https://x",
		"docker run -u 1000:1000 img", "mysql -P 3306 -u root app", "curl -p https://x", "mysql -u root -p",
		"mysql -h db --port 3306", "iperf -p 5201 -u", "mysql ok; nc -p 8080 host",
	} {
		if got := RedactSecrets(s); got != s {
			t.Errorf("over-redacted %q to %q", s, got)
		}
	}
}

func TestRedactKeepsPlaceholders(t *testing.T) {
	for _, s := range []string{
		"token=[token]", "password: [removed]", "Authorization: [redacted]", "signature: [removed]",
		`{"api_key":"[key]","session":"[user id]"}`, "GET /x?access_token=[token]&page=2", "--password [removed]",
		"https://github.com/o/r/issues/new?body=token%3D[token]+host=[host]+[email]",
	} {
		if got := RedactSecrets(s); got != s {
			t.Errorf("RedactSecrets(%q) = %q", s, got)
		}
	}
	for in, want := range map[string]string{
		"token=[abc123longsecretvalueXYZ]":        "token=[redacted]",
		"token=[" + sampleGHP:                     "token=[redacted]",
		"token=[hunter2]":                         "token=[redacted]",
		"password: [x]" + sampleGHP:               "password: [redacted]",
		"token=[" + strings.Repeat("a", 30) + "]": "token=[redacted]",
	} {
		if got := RedactSecrets(in); strings.Contains(got, "secret") || strings.Contains(got, "ghp_") || strings.Contains(got, "hunter2") || strings.Contains(got, "aaaaa") || got != want {
			t.Errorf("RedactSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}
