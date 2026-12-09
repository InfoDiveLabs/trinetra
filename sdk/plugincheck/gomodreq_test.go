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
	} {
		got, err := SDKRequire([]byte(c.mod))
		if (err != nil) != (c.want == "") || got != c.want {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}
