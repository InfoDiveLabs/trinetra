package plugincheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Meta is a plugin's meta.json, which the registry reads and the host never sees.
type Meta struct {
	Origin          string   `json:"origin"`
	Maintainers     []string `json:"maintainers"`
	SecurityContact string   `json:"security_contact"`
}

// ReadMeta strictly decodes dir/meta.json.
func ReadMeta(dir string) (Meta, error) {
	var m Meta
	p := filepath.Join(dir, "meta.json")
	st, err := os.Lstat(p)
	if err != nil {
		return m, err
	}
	if !st.Mode().IsRegular() {
		return m, errors.New("meta.json is not a regular file")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Meta{}, fmt.Errorf("meta.json: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Meta{}, errors.New("meta.json: trailing bytes after the JSON document")
	}
	return m, nil
}

var maintainerRe = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

const firstPartyPublisher = "InfoDiveLabs"

const placeholderMaintainer = "your-github-login"

func metaFindings(dir, publisher string) []Finding {
	var fs []Finding
	add := func(rule, format string, a ...any) {
		fs = append(fs, Finding{Rule: rule, Msg: fmt.Sprintf(format, a...)})
	}
	m, err := ReadMeta(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Finding{{Rule: "meta", Msg: "meta.json is missing"}}
	}
	if err != nil {
		return []Finding{{Rule: "meta", Msg: err.Error()}}
	}
	if m.Origin != "first-party" && m.Origin != "community" {
		add("meta", "origin %q must be first-party or community", m.Origin)
	}
	if len(m.Maintainers) == 0 {
		add("meta", "maintainers needs at least one entry")
	}
	for _, mt := range m.Maintainers {
		if !maintainerRe.MatchString(mt) {
			add("meta", "maintainer %q must be a GitHub handle", mt)
		}
		if strings.EqualFold(strings.TrimPrefix(mt, "@"), placeholderMaintainer) {
			add("meta", "maintainer is still the placeholder %s; set a real GitHub login", placeholderMaintainer)
		}
	}
	if u, err := url.Parse(m.SecurityContact); !(err == nil && u.Scheme == "https" && u.Host != "") && !strings.Contains(m.SecurityContact, "@") {
		add("meta", "security_contact %q must be an https:// URL or an email address", m.SecurityContact)
	}
	if (m.Origin == "first-party" || m.Origin == "community") && (publisher == firstPartyPublisher) != (m.Origin == "first-party") {
		add("publisher-origin", "publisher %q and origin %q disagree: %s is the publisher of first-party plugins only", publisher, m.Origin, firstPartyPublisher)
	}
	return fs
}
