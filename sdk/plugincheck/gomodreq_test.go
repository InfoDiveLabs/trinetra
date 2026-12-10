package plugincheck

import "testing"

func TestSDKRequire(t *testing.T) {
	const sdk = "github.com/InfoDiveLabs/trinetra/sdk"
	for _, c := range []struct{ name, mod, want string }{
		{"single", "module m\n\nrequire " + sdk + " v0.1.0\n", "v0.1.0"},
		{"block", "module m\n\nrequire (\n\t" + sdk + " v0.2.0 // x\n)\n", "v0.2.0"},
		{"exclude ignored", "module m\n\nexclude " + sdk + " v9.9.9\nrequire " + sdk + " v0.1.0\n", "v0.1.0"},
		{"exclude block ignored", "module m\n\nexclude (\n\t" + sdk + " v9.9.9\n)\nrequire " + sdk + " v0.1.0\n", "v0.1.0"},
		{"comment ignored", "module m\n\n// require " + sdk + " v7.0.0\nrequire " + sdk + " v0.1.0\n", "v0.1.0"},
		{"only exclude", "module m\n\nexclude " + sdk + " v9.9.9\n", ""},
		{"twice", "module m\n\nrequire " + sdk + " v0.1.0\nrequire " + sdk + " v0.2.0\n", ""},
		{"not a tag", "module m\n\nrequire " + sdk + " v0.1.1-0.2026-abc\n", ""},
		{"single indirect", "module m\n\nrequire " + sdk + " v0.1.0 // indirect\n", "v0.1.0"},
		{"block indirect", "module m\n\nrequire (\n\t" + sdk + " v0.1.0 // indirect\n)\n", "v0.1.0"},
		{"other requires ignored", "module m\n\nrequire (\n\texample.com/x v1.0.0\n\t" + sdk + " v0.1.0\n)\n", "v0.1.0"},
		{"trailing token", "module m\n\nrequire " + sdk + " v0.1.0 v0.2.0\n", ""},
		{"block trailing token", "module m\n\nrequire (\n\t" + sdk + " v0.1.0 v0.2.0\n)\n", ""},
		{"unterminated block", "module m\n\nrequire (\n\t" + sdk + " v0.1.0\n", ""},
		{"nested paren", "module m\n\nrequire (\nrequire (\n" + sdk + " v0.1.0\n)\n)\n", ""},
		{"quoted", "module m\n\nrequire \"" + sdk + "\" v0.1.0\n", ""},
		{"replace single", "module m\n\nrequire " + sdk + " v0.1.0\nreplace " + sdk + " => ../x\n", ""},
		{"replace block", "module m\n\nrequire " + sdk + " v0.1.0\nreplace (\n\t" + sdk + " => ../x\n)\n", ""},
		{"glued block", "module m\n\nrequire(\n\t" + sdk + " v0.2.0\n)\nrequire " + sdk + " v0.1.0\n", ""},
		{"stray close", "module m\n\nrequire " + sdk + " v0.1.0\n)\n", ""},
		{"module block", "module (\n\tm\n)\nrequire " + sdk + " v0.1.0\n", ""},
		{"nbsp separator", "module m\n\nrequire " + sdk + "\u00a0v0.1.0\n", ""},
		{"exclude same version left to module rule and -mod=readonly", "module m\n\nexclude " + sdk + " v0.1.0\nrequire " + sdk + " v0.1.0\n", "v0.1.0"},
		{"unknown block verb", "module m\n\nfoo (\n" + sdk + " v0.1.0\n)\nrequire " + sdk + " v0.1.0\n", ""},
	} {
		got, err := SDKRequire([]byte(c.mod))
		if (err != nil) != (c.want == "") || got != c.want {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}
