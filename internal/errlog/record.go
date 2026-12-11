package errlog

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Journal limits and names.
const (
	LevelWarn, LevelError                 = "WARN", "ERROR"
	MaxMsg, MaxStack                      = 2048, 16 << 10
	MaxFields, MaxFieldKey, MaxFieldValue = 24, 64, 4096
	FoldWindow                            = 60 * time.Second
	FileName                              = "journal.jsonl"
)

const maxShort = 256

// Record is one line of the error journal.
type Record struct {
	Time      string            `json:"time"`
	Level     string            `json:"level"`
	Component string            `json:"component"`
	ErrID     string            `json:"err_id"`
	Msg       string            `json:"msg"`
	Fields    map[string]string `json:"fields,omitempty"`
	Stack     string            `json:"stack,omitempty"`
	Host      string            `json:"host"`
	Version   string            `json:"version"`
	Count     int               `json:"count"`
}

// Files returns the journal's file paths under dir, newest first.
func Files(dir string) []string {
	out := []string{filepath.Join(dir, FileName)}
	for i := 1; i <= defaultKeep; i++ {
		out = append(out, filepath.Join(dir, FileName+"."+strconv.Itoa(i)))
	}
	return out
}

// Dir returns the journal directory under stateDir.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, "errors")
}

// ErrID returns the stable 12-hex-character id of an error.
func ErrID(component, template, frame string) string {
	sum := sha256.Sum256([]byte(component + "\x00" + template + "\x00" + frame))
	return hex.EncodeToString(sum[:])[:12]
}

var (
	templateRE = regexp.MustCompile(`\[?[0-9a-fA-F.]*:[0-9a-fA-F.]*:[0-9a-fA-F:.]*(?:%[0-9A-Za-z_.-]+)?\]?|[0-9a-fA-F]{8,}|[0-9]+`)
	numberRE   = regexp.MustCompile(`[0-9a-fA-F]{8,}|[0-9]+`)
)

// Template turns a formatted message into a stable template; IP addresses become "ip".
func Template(msg string) string {
	return templateRE.ReplaceAllStringFunc(msg, func(m string) string {
		if strings.Contains(m, ":") {
			if _, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(m, "["), "]")); err == nil {
				return "ip"
			}
			return numberRE.ReplaceAllStringFunc(m, number)
		}
		return number(m)
	})
}

func number(m string) string {
	if len(m) >= 8 {
		return "x"
	}
	return "0"
}

// Clean applies the record caps and strips control characters.
func Clean(r Record) Record {
	if r.Level != LevelError {
		r.Level = LevelWarn
	}
	r.Time = head(sanitize(r.Time), maxShort)
	r.Component = head(sanitize(r.Component), maxShort)
	r.ErrID = head(sanitize(r.ErrID), maxShort)
	r.Host = head(sanitize(r.Host), maxShort)
	r.Version = head(sanitize(r.Version), maxShort)
	r.Msg = head(sanitize(r.Msg), MaxMsg)
	r.Stack = head(sanitize(r.Stack), MaxStack)
	if len(r.Fields) > 0 {
		keys := make([]string, 0, len(r.Fields))
		for k := range r.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]string, min(len(keys), MaxFields))
		for _, k := range keys {
			if len(out) == MaxFields {
				break
			}
			out[head(sanitize(k), MaxFieldKey)] = tail(sanitize(r.Fields[k]), MaxFieldValue)
		}
		r.Fields = out
	}
	return r
}

// Sanitize returns s as valid UTF-8 without control or format characters other than newline and tab.
func Sanitize(s string) string { return sanitize(s) }

func sanitize(s string) string {
	clean := true
	for _, c := range s {
		if c == utf8.RuneError || stripped(c) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(c rune) rune {
		if stripped(c) {
			return -1
		}
		return c
	}, s)
}

func stripped(c rune) bool {
	return unicode.IsControl(c) && c != '\n' && c != '\t' || unicode.Is(unicode.Cf, c)
}

func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}
