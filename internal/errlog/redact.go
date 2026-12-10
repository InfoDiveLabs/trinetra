package errlog

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const redacted = "[redacted]"

var (
	pemRE       = regexp.MustCompile(`-----BEGIN[ A-Z0-9]*-----(?s:.*?)(?:-----END[ A-Z0-9]*-----|\z)`)
	telegramRE  = regexp.MustCompile(`(?i)(api\.telegram\.org/bot)[^/\s"'?#]+`)
	slackHookRE = regexp.MustCompile(`(?i)(hooks\.slack\.com/)(?:services|workflows|triggers)/[A-Za-z0-9/_-]+`)
	userinfoRE  = regexp.MustCompile(`://[^/\s?#@"':]*:[^/\s?#"']*@`)
	authRE      = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:\[?(?:bearer|basic|token|digest)\s+)?)[^\s"',;]+`)
	headerRE    = regexp.MustCompile(`(?i)(\b(?:set-cookie|cookie|x-api-key|api-key|x-auth-token|private-token|x-amz-security-token)["']?\s*:\s*)[^\r\n]+`)
	kvRE        = regexp.MustCompile(`(?i)((?:token|passwd|password|secret|api[_-]?key|access[_-]?key|private[_-]?key|credentials?|signature)[A-Za-z0-9_.-]*(?:\\?["']\s*:\s*|\s*=\s*))("(?:[^"\\\n]|\\.)*"?|\\"(?:[^\\\n]|\\[^"\n])*(?:\\")?|'[^'\n]*'?|[^\s"'&<>]+)`)
	kvColonRE   = regexp.MustCompile(`(?i)((?:token|passwd|password|secret|api[_-]?key|access[_-]?key|private[_-]?key|credentials?|signature)[A-Za-z0-9_.-]*:(\s*))(\[redacted\]|"(?:[^"\\\n]|\\.)*"?|'[^'\n]*'?|[^\s"'&<>,;)}\]]+)`)
	bearerRE    = regexp.MustCompile(`(\b(?i:bearer)\s+)[A-Za-z0-9._~+/=-]{16,}`)
	tokenRE     = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abposr]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]*)?|(?:AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|glpat-[A-Za-z0-9_-]{20,}|(?:gh[pousr]_|github_pat_|xox[abposr]-|glpat-|AKIA|ASIA)[A-Za-z0-9_-]*\z`)
	botTokenRE  = regexp.MustCompile(`[0-9]{6,}:[A-Za-z0-9_-]{30,}`)
	runRE       = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}={0,2}(?:\.go:)?`)
	hexRE       = regexp.MustCompile(`[0-9a-fA-F]{32,}`)
	leadRunRE   = regexp.MustCompile(`\A[A-Za-z0-9+/=_.~%-]+`)
	trailRunRE  = regexp.MustCompile(`[A-Za-z0-9+/=_.~%-]+\z`)

	tokenPrefixes = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xox", "eyJ", "AKIA", "ASIA", "AIza", "glpat-"}
	kvWords       = []string{"token", "passw", "secret", "api", "access", "private", "credential", "signature"}
	headerWords   = []string{"cookie", "api-key", "-token"}
)

// RedactSecrets replaces credential-shaped substrings of s with [redacted].
func RedactSecrets(s string) string {
	lower := strings.ToLower(strings.ReplaceAll(s, "\u017f", "s"))
	if strings.Contains(s, "-----BEGIN") {
		s = pemRE.ReplaceAllLiteralString(s, redacted)
	}
	if strings.Contains(lower, "api.telegram.org/bot") {
		s = telegramRE.ReplaceAllString(s, "${1}"+redacted)
	}
	if strings.Contains(lower, "hooks.slack.com/") {
		s = slackHookRE.ReplaceAllString(s, "${1}"+redacted)
	}
	if strings.Contains(s, "://") {
		s = userinfoRE.ReplaceAllLiteralString(s, "://"+redacted+"@")
	}
	if strings.Contains(lower, "authorization") {
		s = authRE.ReplaceAllString(s, "${1}"+redacted)
	}
	if containsAny(lower, headerWords) {
		s = headerRE.ReplaceAllString(s, "${1}"+redacted)
	}
	if containsAny(lower, kvWords) {
		s = kvRE.ReplaceAllStringFunc(s, redactValue)
		s = kvColonRE.ReplaceAllStringFunc(s, redactColonValue)
	}
	if strings.Contains(lower, "bearer") {
		s = bearerRE.ReplaceAllString(s, "${1}"+redacted)
	}
	if containsAny(s, tokenPrefixes) {
		s = tokenRE.ReplaceAllLiteralString(s, redacted)
	}
	if strings.Contains(s, ":") {
		s = botTokenRE.ReplaceAllLiteralString(s, redacted)
	}
	return runRE.ReplaceAllStringFunc(s, redactRun)
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func redactRun(m string) string {
	if strings.HasSuffix(m, ".go:") {
		return m
	}
	if len(strings.TrimRight(m, "=")) >= 40 && strings.ContainsAny(m, "0123456789") && strings.IndexFunc(m, isLetter) >= 0 {
		return redacted
	}
	return hexRE.ReplaceAllLiteralString(m, redacted)
}

func redactValue(m string) string {
	sm := kvRE.FindStringSubmatchIndex(m)
	if sm == nil {
		return redacted
	}
	return quoteRedacted(m[:sm[4]], m[sm[4]:])
}

func redactColonValue(m string) string {
	sm := kvColonRE.FindStringSubmatchIndex(m)
	if sm == nil {
		return redacted
	}
	key, v := m[:sm[6]], m[sm[6]:]
	spaced := sm[5] > sm[4]
	if spaced && !strings.ContainsAny(v[:1], `"'`) && !(len(v) >= 8 && strings.ContainsAny(v, "0123456789") && strings.IndexFunc(v, isLetter) >= 0) {
		return m
	}
	return quoteRedacted(key, v)
}

func quoteRedacted(key, v string) string {
	for _, q := range []string{`\"`, `"`, `'`} {
		if strings.HasPrefix(v, q) {
			if len(v) >= 2*len(q) && strings.HasSuffix(v, q) {
				return key + q + redacted + q
			}
			return key + q + redacted
		}
	}
	return key + redacted
}

func isLetter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

// ForPlugin returns the copy of r that errors.read plugins may see.
func ForPlugin(r Record) Record {
	out := r
	out.Msg = RedactSecrets(cutEnd(r.Msg, MaxMsg))
	out.Stack = RedactSecrets(cutEnd(r.Stack, MaxStack))
	if r.Fields == nil {
		return out
	}
	out.Fields = make(map[string]string, len(r.Fields))
	for k, v := range r.Fields {
		if hiddenKey(k) {
			continue
		}
		if len(v) > MaxFieldValue-utf8.UTFMax {
			v = leadRunRE.ReplaceAllLiteralString(v, redacted)
		}
		out.Fields[k] = RedactSecrets(v)
	}
	return out
}

func cutEnd(s string, limit int) string {
	if len(s) > limit-utf8.UTFMax {
		return trailRunRE.ReplaceAllLiteralString(s, redacted)
	}
	return s
}

func hiddenKey(k string) bool {
	l := strings.ToLower(k)
	if l == "argv" || l == "tail" || strings.HasSuffix(l, "_tail") || RedactSecrets(k) != k {
		return true
	}
	for _, w := range []string{"token", "password", "secret", "key", "env", "auth", "cookie", "credential", "passwd", "stderr", "stdout", "output"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}
