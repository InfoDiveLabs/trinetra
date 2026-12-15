package errlog

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

const redacted = "[redacted]"

var (
	pemRE    = regexp.MustCompile(`-{4,5} ?BEGIN[ A-Z0-9]*-{4,5}(?s:.*?)(?:-{4,5} ?END[ A-Z0-9]*-{4,5}|\z)`)
	hookRE   = regexp.MustCompile(`(?i)(?:hooks\.slack(?:-gov)?\.com/|discord(?:app)?\.com/api/webhooks/)([A-Za-z0-9/_-]+)`)
	headerRE = regexp.MustCompile(`(?i)\b(?:set-cookie|cookie|x-[a-z0-9-]*(?:token|key|secret|auth)[a-z0-9-]*|api-key|private-token)["']?[ \t]*:[ \t]*([^\r\n]+)`)
)

type prefixRule struct {
	prefix   string
	class    func(byte) bool
	min, max int
}

var prefixRules = []prefixRule{
	{"ghp_", isAlnum, 20, 0}, {"gho_", isAlnum, 20, 0}, {"ghu_", isAlnum, 20, 0}, {"ghs_", isAlnum, 20, 0}, {"ghr_", isAlnum, 20, 0},
	{"github_pat_", isWordChar, 20, 0},
	{"xoxa-", isAlnumDash, 10, 0}, {"xoxb-", isAlnumDash, 10, 0}, {"xoxp-", isAlnumDash, 10, 0},
	{"xoxo-", isAlnumDash, 10, 0}, {"xoxs-", isAlnumDash, 10, 0}, {"xoxr-", isAlnumDash, 10, 0},
	{"AKIA", isUpperDigit, 16, 16}, {"ASIA", isUpperDigit, 16, 16},
	{"AIza", isURLChar, 35, 35},
	{"glpat-", isURLChar, 20, 0}, {"glrt-", isURLChar, 20, 0}, {"dckr_pat_", isURLChar, 20, 0},
	{"sk_live_", isAlnum, 16, 0}, {"rk_live_", isAlnum, 16, 0}, {"hf_", isAlnum, 30, 0},
}

var cutPrefixes = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxa-", "xoxb-", "xoxp-", "xoxo-", "xoxs-", "xoxr-", "AKIA", "ASIA", "glpat-", "glrt-", "dckr_pat_", "sk_live_", "rk_live_"}

var authSchemes = []string{"bearer", "basic", "token", "digest", "apikey", "bot", "negotiate", "ntlm", "hoba", "mutual", "vapid", "aws4-hmac-sha256"}

var passWords = []string{"pass", "pwd", "secret"}

var proseWords = []string{"wrong", "required", "expired", "invalid", "mismatch", "missing", "incorrect", "empty", "not", "is", "was", "too", "must", "cannot", "failed", "rejected", "denied", "changed", "reset", "updated", "set", "unset", "none", "null", "nil", "true", "false", "ok"}

type span struct{ a, b int }

// RedactSecrets replaces credential-shaped substrings of s with [redacted].
func RedactSecrets(s string) string {
	if len(s) <= MaxStack {
		return redactChunk(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		n := min(len(s), MaxStack)
		if n < len(s) {
			if k := strings.LastIndexAny(s[:n], "\n \t"); k > 0 {
				n = k + 1
			} else if k := strings.LastIndexFunc(s[:n], func(r rune) bool { return r >= utf8.RuneSelf || !isCutChar(byte(r)) }); k > 0 {
				n = k + 1
			}
		}
		b.WriteString(redactChunk(s[:n]))
		s = s[n:]
	}
	return b.String()
}

func redactChunk(s string) string {
	l := lowerASCII(s)
	var m []span
	mark := func(a, b int) {
		if a < b {
			m = append(m, span{a, b})
		}
	}
	if strings.Contains(s, "BEGIN") {
		for _, x := range pemRE.FindAllStringIndex(s, -1) {
			mark(x[0], x[1])
		}
	}
	if strings.Contains(l, "hooks.slack") || strings.Contains(l, "webhooks/") {
		for _, x := range hookRE.FindAllStringSubmatchIndex(s, -1) {
			mark(x[2], x[3])
		}
	}
	if strings.Contains(l, "cookie") || strings.Contains(l, "x-") || strings.Contains(l, "api-key") || strings.Contains(l, "private-token") {
		for _, x := range headerRE.FindAllStringSubmatchIndex(s, -1) {
			mark(x[2], x[3])
		}
	}
	markUserinfo(s, mark)
	markDSN(s, mark)
	markAuthorization(s, l, mark)
	markKeyValues(s, l, mark)
	markFlags(s, l, mark)
	markToolFlags(s, mark)
	markBareSchemes(l, mark)
	markTokens(s, mark)
	covered := make([]bool, len(s))
	for _, x := range m {
		for i := x.a; i < x.b; i++ {
			covered[i] = true
		}
	}
	markRuns(s, covered, mark)
	return apply(s, m)
}

func apply(s string, m []span) string {
	if len(m) == 0 {
		return s
	}
	sort.Slice(m, func(i, j int) bool { return m[i].a < m[j].a })
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for i := 0; i < len(m); {
		a, e := m[i].a, m[i].b
		for i++; i < len(m) && m[i].a <= e; i++ {
			e = max(e, m[i].b)
		}
		if a < pos {
			a = pos
		}
		b.WriteString(s[pos:a])
		b.WriteString(redacted)
		pos = e
	}
	b.WriteString(s[pos:])
	return b.String()
}

func markUserinfo(s string, mark func(a, b int)) {
	for i := 0; i < len(s); {
		k := strings.IndexByte(s[i:], ':')
		if k < 0 {
			return
		}
		p := i + k
		a := p + schemeLen(s, p)
		if a == p {
			i = p + 1
			continue
		}
		e := a
		for e < len(s) && !isURLStop(s[e]) && schemeLen(s, e) == 0 {
			e++
		}
		i = e
		seg := s[a:e]
		at := strings.LastIndexByte(seg, '@')
		if at <= 0 {
			continue
		}
		cand := seg[:at]
		if !strings.Contains(cand, "=") {
			if c := strings.IndexByte(cand, ':'); c >= 0 {
				rest := cand[c+1:]
				if sl := strings.IndexAny(rest, `/\`); sl >= 0 {
					rest = rest[:sl]
				}
				if rest == "" || !allDigits(rest) {
					mark(a, a+at)
					continue
				}
			}
		}
		auth := seg
		if x := strings.IndexAny(auth, `/?#\`); x >= 0 {
			auth = auth[:x]
		}
		if at2 := strings.LastIndexByte(auth, '@'); at2 > 0 && auth[:at2] != "git" {
			mark(a, a+at2)
		}
	}
}

func schemeLen(s string, p int) int {
	switch {
	case strings.HasPrefix(s[p:], "://"):
		return 3
	case strings.HasPrefix(s[p:], `:\/\/`):
		return 5
	}
	return 0
}

func isURLStop(c byte) bool {
	return c <= ' ' || c == '"' || c == '\'' || c == '`' || c == '<' || c == '>'
}

func markDSN(s string, mark func(a, b int)) {
	floor := 0
	for i := 0; i < len(s); {
		k := strings.IndexByte(s[i:], '@')
		if k < 0 {
			return
		}
		at := i + k
		i = at + 1
		r := s[i:]
		if !strings.HasPrefix(r, "tcp(") && !strings.HasPrefix(r, "unix(") && !strings.HasPrefix(r, "udp(") {
			continue
		}
		st := at
		for st > floor && !isURLStop(s[st-1]) {
			st--
		}
		floor = at
		if c := strings.IndexByte(s[st:at], ':'); c >= 0 {
			mark(st+c+1, at)
		}
	}
}

func markAuthorization(s, l string, mark func(a, b int)) {
	const word = "authorization"
	for i := 0; i < len(l); {
		k := strings.Index(l[i:], word)
		if k < 0 {
			return
		}
		p := i + k
		j := p + len(word)
		i = j
		if p > 0 && isAlnum(l[p-1]) {
			continue
		}
		if j < len(s) && s[j] == '\\' {
			j++
		}
		if j < len(s) && (s[j] == '"' || s[j] == '\'') {
			j++
		}
		j = skipBlank(s, j)
		if j >= len(s) || (s[j] != ':' && s[j] != '=') {
			continue
		}
		v := skipBlank(s, j+1)
		a, e, next := valueRegion(s, v, "\r\n")
		i = max(i, next)
		if a < e && (s[a] == '[' || s[a] == '{') && !strings.HasPrefix(s[a:], redacted) {
			a++
			if e > a && (s[e-1] == ']' || s[e-1] == '}') {
				e--
			}
		}
		for a < e && (s[a] == '"' || s[a] == '\'' || s[a] == '\\') {
			a++
		}
		for e > a && (s[e-1] == '"' || s[e-1] == '\'' || s[e-1] == '\\') {
			e--
		}
		w := a
		for w < e && (isAlnum(s[w]) || s[w] == '-') {
			w++
		}
		if w < e && (s[w] == ' ' || s[w] == '\t') && slices.Contains(authSchemes, l[a:w]) {
			a = skipBlank(s, w)
		}
		mark(a, e)
	}
}

// valueRegion returns the span to redact for the value at v and where scanning resumes.
// Quoted and bracketed values end at their closer; others end at a byte in stops.
func valueRegion(s string, v int, stops string) (a, e, next int) {
	if v >= len(s) {
		return v, v, v
	}
	if n := placeholder(s, v); n > 0 {
		return v, v, v + n
	}
	if strings.HasPrefix(s[v:], redacted) {
		return v, v + len(redacted), v + len(redacted)
	}
	switch {
	case strings.HasPrefix(s[v:], `\"`):
		end := strings.Index(s[v+2:], `\"`)
		if end < 0 {
			e = lineEnd(s, v+2)
			return v + 2, e, e
		}
		if nl := strings.IndexByte(s[v+2:v+2+end], '\n'); nl >= 0 {
			return v + 2, v + 2 + nl, v + 2 + nl
		}
		if placeholder(s, v+2) == end {
			return v + 2, v + 2, v + 4 + end
		}
		return v + 2, v + 2 + end, v + 4 + end
	case s[v] == '"' || s[v] == '\'':
		q := s[v]
		for e = v + 1; e < len(s) && s[e] != q && s[e] != '\n'; e++ {
			if s[e] == '\\' && q == '"' && e+1 < len(s) && s[e+1] != '\n' {
				e++
			}
		}
		if e < len(s) && s[e] == q {
			if placeholder(s, v+1) == e-v-1 {
				return v + 1, v + 1, e + 1
			}
			return v + 1, e, e + 1
		}
		return v + 1, e, e
	case s[v] == '[' || s[v] == '{':
		e = matchClose(s, v)
		return v, e, e
	}
	e = v
	for e < len(s) && !strings.ContainsRune(stops, rune(s[e])) {
		e++
	}
	return v, e, e
}

// placeholder returns the length of a redaction placeholder such as [token] that ends a value at s[v:], or 0.
func placeholder(s string, v int) int {
	if v >= len(s) || s[v] != '[' || v+1 >= len(s) || s[v+1] < 'a' || s[v+1] > 'z' {
		return 0
	}
	for e := v + 2; e < len(s) && e <= v+25; e++ {
		c := s[e]
		switch {
		case c == ']':
			if e+1 < len(s) && !strings.ContainsRune(" \t\r\n\"'`&#,;)}]\\", rune(s[e+1])) {
				return 0
			}
			return e + 1 - v
		case c >= 'a' && c <= 'z', c == ' ', c == '_', c == '-':
		default:
			return 0
		}
	}
	return 0
}

func matchClose(s string, v int) int {
	depth, inStr := 0, false
	for e := v; e < len(s); e++ {
		c := s[e]
		switch {
		case inStr && c == '\\':
			e++
		case c == '"':
			inStr = !inStr
		case inStr:
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
			if depth == 0 {
				return e + 1
			}
		case c == '\n':
			return e
		}
	}
	return len(s)
}

func lineEnd(s string, i int) int {
	if k := strings.IndexAny(s[i:], "\r\n"); k >= 0 {
		return i + k
	}
	return len(s)
}

func markKeyValues(s, l string, mark func(a, b int)) {
	floor := 0
	for p := 0; p < len(s); p++ {
		c := s[p]
		if (c != '=' && c != ':') || p < floor {
			continue
		}
		if c == ':' && (schemeLen(s, p) > 0 || p+1 < len(s) && s[p+1] == ':') {
			continue
		}
		ke := p
		for ke > floor && (s[ke-1] == ' ' || s[ke-1] == '\t') {
			ke--
		}
		quoted := false
		if ke > floor && (s[ke-1] == '"' || s[ke-1] == '\'') {
			quoted = true
			ke--
			if ke > floor && s[ke-1] == '\\' {
				ke--
			}
		}
		ks := ke
		for ks > floor && isKeyChar(s[ks-1]) {
			ks--
		}
		key := l[ks:ke]
		if !secretKey(key) || key == "authorization" || key == "proxy-authorization" || ks >= 3 && s[ks-3:ks] == "://" {
			continue
		}
		v := p + 1
		spaced := c == ':' && v < len(s) && (s[v] == ' ' || s[v] == '\t')
		v = skipBlank(s, v)
		if c == ':' && v < len(s) && s[v] == '\n' && containsAny(key, passWords) {
			v, spaced = skipBlank(s, v+1), true
		}
		if v >= len(s) {
			continue
		}
		stops := " \t\r\n"
		if ks > 0 && (s[ks-1] == '?' || s[ks-1] == '&') {
			stops += "&#\"'"
		}
		if quoted {
			stops += ",}]"
		}
		a, e, next := valueRegion(s, v, stops)
		bare := a == v && s[v] != '[' && s[v] != '{' && !strings.HasPrefix(s[v:], redacted)
		if bare {
			e = trimClosers(s, a, e)
			val := l[a:e]
			if c == ':' && strings.Contains(key, ".") && allDigits(val) {
				continue
			}
			if spaced && !quoted {
				word := strings.TrimRight(val, ".,;:!")
				if containsAny(key, passWords) {
					if slices.Contains(proseWords, word) {
						continue
					}
				} else if !secretLooking(val) {
					continue
				}
			}
		}
		mark(a, e)
		floor = max(next, e)
		p = floor - 1
	}
}

func trimClosers(s string, a, e int) int {
	for range 4 {
		if e <= a {
			return e
		}
		var open byte
		switch s[e-1] {
		case ')':
			open = '('
		case ']':
			open = '['
		case '}':
			open = '{'
		case '"', '\'':
			if strings.Count(s[a:e], s[e-1:e])%2 == 1 && strings.IndexByte(s[a:e-1], s[e-1]) < 0 {
				e--
				continue
			}
			return e
		default:
			return e
		}
		if strings.Count(s[a:e], string(open)) >= strings.Count(s[a:e], s[e-1:e]) {
			return e
		}
		e--
	}
	return e
}

// SecretKey reports whether a field or parameter named name holds a secret.
func SecretKey(name string) bool {
	return secretKey(strings.ToLower(name))
}

func secretKey(key string) bool {
	key = strings.TrimLeft(key, "-")
	switch key {
	case "key", "sig", "signature", "apikey", "accesskey", "privatekey":
		return true
	}
	return containsAny(key, []string{"pass", "pwd", "secret", "token", "auth", "credential", "session", "cookie", "dsn"}) ||
		strings.HasSuffix(key, "_key") || strings.HasSuffix(key, "-key")
}

func secretLooking(v string) bool {
	return len(v) >= 8 && strings.ContainsAny(v, "0123456789") && strings.IndexFunc(v, isLetter) >= 0
}

var passwordTools = map[string]string{"curl": "user", "mysql": "p", "mysqldump": "p", "mariadb": "p", "mariadb-dump": "p", "sshpass": "p"}

func markToolFlags(s string, mark func(a, b int)) {
	tool, expect := "", ""
	for i := 0; i < len(s); {
		if s[i] == ' ' || s[i] == '\t' {
			i++
			continue
		}
		if s[i] == '\n' || s[i] == '\r' {
			tool, expect = "", ""
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] != ' ' && s[j] != '\t' && s[j] != '\n' && s[j] != '\r' {
			j++
		}
		a, b := i, j
		for a < b && strings.IndexByte("\"'`(", s[a]) >= 0 {
			a++
		}
		for b > a && strings.IndexByte("\"'`):,;|&", s[b-1]) >= 0 {
			b--
		}
		word := s[a:b]
		switch {
		case expect == "user":
			markUserPass(s, a, b, mark)
			expect = ""
		case expect == "p":
			if word != "" && word[0] != '-' {
				mark(a, b)
				tool = ""
			}
			expect = ""
		case passwordTools[word[strings.LastIndexByte(word, '/')+1:]] != "":
			tool = passwordTools[word[strings.LastIndexByte(word, '/')+1:]]
		case tool == "user" && (word == "-u" || word == "--user"):
			expect = "user"
		case tool == "user" && strings.HasPrefix(word, "--user="):
			markUserPass(s, a+len("--user="), b, mark)
		case tool == "p" && word == "-p":
			expect = "p"
		case tool == "p" && strings.HasPrefix(word, "-p") && word[2] != '-':
			mark(a+2, b)
			tool = ""
		}
		if strings.IndexByte(";|&", s[j-1]) >= 0 {
			tool, expect = "", ""
		}
		i = j
	}
}

func markUserPass(s string, a, b int, mark func(a, b int)) {
	if k := strings.IndexByte(s[a:b], ':'); k > 0 {
		mark(a+k+1, b)
	}
}

func markFlags(s, l string, mark func(a, b int)) {
	for i := 0; i < len(s); {
		k := strings.IndexByte(s[i:], '-')
		if k < 0 {
			return
		}
		p := i + k
		n := p + 1
		if n < len(s) && s[n] == '-' {
			n++
		}
		st := n
		for n < len(s) && (isAlnum(s[n]) || s[n] == '-' || s[n] == '_') {
			n++
		}
		i = max(n, p+1)
		if p > 0 && !isURLStop(s[p-1]) || n == st || !secretKey(l[st:n]) {
			continue
		}
		v := n
		if v < len(s) && (s[v] == '"' || s[v] == '\'') {
			v++
		}
		w := v
		for w < len(s) && (s[w] == ' ' || s[w] == '\t' || s[w] == ',') {
			w++
		}
		if w == v || w >= len(s) || s[w] == '-' {
			continue
		}
		a, e, next := valueRegion(s, w, " \t\r\n\"'`,]")
		mark(a, e)
		i = max(i, next)
	}
}

func markBareSchemes(l string, mark func(a, b int)) {
	for _, w := range []string{"bearer", "basic"} {
		for i := 0; i < len(l); {
			k := strings.Index(l[i:], w)
			if k < 0 {
				break
			}
			p := i + k
			i = p + len(w)
			if p > 0 && isAlnum(l[p-1]) || i >= len(l) || l[i] != ' ' && l[i] != '\t' {
				continue
			}
			a := skipBlank(l, i)
			e := a
			for e < len(l) && (isURLChar(l[e]) || strings.IndexByte(".~+/=", l[e]) >= 0) {
				e++
			}
			tok := l[a:e]
			if strings.ContainsAny(tok, "0123456789") || len(tok) >= 16 || strings.HasSuffix(tok, "=") {
				mark(a, e)
			}
			i = max(i, e)
		}
	}
}

func markTokens(s string, mark func(a, b int)) {
	jwtFail := -1
	for i := 0; i < len(s); {
		c := s[i]
		if isDigit(c) && (i == 0 || !isDigit(s[i-1])) {
			if e := botToken(s, i); e > i {
				mark(i, e)
				i = e
				continue
			}
		}
		if c == 'e' && i > jwtFail && strings.HasPrefix(s[i:], "eyJ") {
			e, ok := jwt(s, i)
			if ok {
				mark(i, e)
				i = e
				continue
			}
			jwtFail = e
		}
		matched := false
		for _, r := range prefixRules {
			if r.prefix[0] != c || !strings.HasPrefix(s[i:], r.prefix) {
				continue
			}
			st := i + len(r.prefix)
			e := st
			for e < len(s) && r.class(s[e]) && (r.max == 0 || e-st < r.max) {
				e++
			}
			if e-st >= r.min {
				mark(i, e)
				i, matched = e, true
				break
			}
		}
		if !matched {
			i++
		}
	}
	t := len(s)
	for t > 0 && isURLChar(s[t-1]) {
		t--
	}
	first := -1
	for _, p := range cutPrefixes {
		if k := strings.Index(s[t:], p); k >= 0 && (first < 0 || k < first) {
			first = k
		}
	}
	if first >= 0 {
		mark(t+first, len(s))
	}
}

func botToken(s string, i int) int {
	d := i
	for d < len(s) && isDigit(s[d]) {
		d++
	}
	if d-i < 6 || d >= len(s) || s[d] != ':' {
		return i
	}
	e := d + 1
	for e < len(s) && isURLChar(s[e]) {
		e++
	}
	if e-d-1 < 30 {
		return i
	}
	return e
}

func jwt(s string, i int) (int, bool) {
	j := scanClass(s, i+3, isURLChar)
	if j == i+3 || j >= len(s) || s[j] != '.' || !strings.HasPrefix(s[j+1:], "eyJ") {
		return j, false
	}
	k := scanClass(s, j+4, isURLChar)
	if k < len(s) && s[k] == '.' {
		k = scanClass(s, k+1, isURLChar)
	}
	return k, true
}

func markRuns(s string, covered []bool, mark func(a, b int)) {
	for i := 0; i < len(s); {
		if !isRunChar(s[i]) || covered[i] {
			i++
			continue
		}
		j := i
		for j < len(s) && isRunChar(s[j]) && !covered[j] {
			j++
		}
		if e := discord(s, i, j); e > j {
			mark(i, e)
			i = e
			continue
		}
		p := j
		for p < len(s) && p-j < 2 && s[p] == '=' {
			p++
		}
		run := s[i:j]
		switch {
		case strings.HasPrefix(s[j:], ".go:"):
		case len(run) >= 40 && hasClasses(run) && !pathLike(run):
			mark(i, p)
		default:
			markHex(s, i, j, mark)
		}
		i = p
	}
}

func discord(s string, i, j int) int {
	if j-i < 24 || j >= len(s) || s[j] != '.' {
		return j
	}
	k := scanClass(s, j+1, isURLChar)
	if k-j-1 != 6 || k >= len(s) || s[k] != '.' {
		return j
	}
	e := scanClass(s, k+1, isURLChar)
	if e-k-1 < 27 {
		return j
	}
	return e
}

func markHex(s string, i, j int, mark func(a, b int)) {
	for i < j {
		if !isHex(s[i]) {
			i++
			continue
		}
		e := scanClass(s[:j], i, isHex)
		if e-i >= 32 {
			mark(i, e)
		}
		i = e
	}
}

func hasClasses(run string) bool {
	var u, l, d bool
	for i := 0; i < len(run); i++ {
		c := run[i]
		u = u || c >= 'A' && c <= 'Z'
		l = l || c >= 'a' && c <= 'z'
		d = d || isDigit(c)
	}
	return u && l && d
}

func pathLike(run string) bool {
	if !strings.Contains(run, "/") {
		return false
	}
	segs := strings.Split(run, "/")
	lead, words := run[0] == '/', true
	for _, seg := range segs {
		if len(seg) > 32 {
			lead = false
		}
		lower, letters := true, true
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			lower = lower && !(c >= 'A' && c <= 'Z') && c != '+'
			letters = letters && isLetter(rune(c))
		}
		words = words && (lower || letters)
	}
	return lead || words
}

func scanClass(s string, i int, class func(byte) bool) int {
	for i < len(s) && class(s[i]) {
		i++
	}
	return i
}

func skipBlank(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func lowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	return s != "" && scanClass(s, 0, isDigit) == len(s)
}

func isDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isAlnum(c byte) bool      { return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isWordChar(c byte) bool   { return isAlnum(c) || c == '_' }
func isAlnumDash(c byte) bool  { return isAlnum(c) || c == '-' }
func isURLChar(c byte) bool    { return isAlnum(c) || c == '-' || c == '_' }
func isRunChar(c byte) bool    { return isURLChar(c) || c == '+' || c == '/' }
func isKeyChar(c byte) bool    { return isURLChar(c) || c == '.' }
func isUpperDigit(c byte) bool { return isDigit(c) || c >= 'A' && c <= 'Z' }
func isHex(c byte) bool        { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
func isLetter(r rune) bool     { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }

// ForPlugin returns the copy of r that errors.read plugins may see.
func ForPlugin(r Record) Record {
	c := Clean(r)
	out := r
	out.Msg = RedactSecrets(cutEnd(c.Msg, MaxMsg))
	out.Stack = RedactSecrets(cutEnd(c.Stack, MaxStack))
	if r.Fields == nil {
		return out
	}
	out.Fields = make(map[string]string, len(c.Fields))
	for k, v := range c.Fields {
		if hiddenKey(k) {
			continue
		}
		if len(v) > MaxFieldValue-utf8.UTFMax {
			v = redactLeadRun(v)
		}
		out.Fields[k] = RedactSecrets(v)
	}
	return out
}

// ForPluginGroup returns the copy of g that errors.read plugins may see.
func ForPluginGroup(g Group) Group {
	g.Msg = ForPlugin(Record{Msg: g.Msg}).Msg
	g.Hosts = slices.Clone(g.Hosts)
	return g
}

func isCutChar(c byte) bool {
	return isKeyChar(c) || c == '+' || c == '/' || c == '=' || c == '~' || c == '%'
}

func redactLeadRun(s string) string {
	if e := scanClass(s, 0, isCutChar); e > 0 {
		return redacted + s[e:]
	}
	return s
}

func cutEnd(s string, limit int) string {
	if len(s) <= limit-utf8.UTFMax {
		return s
	}
	t := len(s)
	for t > 0 && isCutChar(s[t-1]) {
		t--
	}
	if t == len(s) {
		return s
	}
	return s[:t] + redacted
}

func hiddenKey(k string) bool {
	l := strings.ToLower(strings.TrimSpace(k))
	if strings.Contains(strings.ReplaceAll(l, "detail", ""), "tail") || RedactSecrets(k) != k {
		return true
	}
	return containsAny(l, []string{"argv", "args", "cmd", "command", "token", "pass", "pwd", "secret", "key", "env", "auth", "cookie", "credential", "dsn", "session", "stderr", "stdout", "output"})
}
