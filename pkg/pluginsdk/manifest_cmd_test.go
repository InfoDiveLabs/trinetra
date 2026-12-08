package pluginsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func testManifest(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(plugin.Manifest{
		Schema: 1, ID: "demo", Name: "Demo", Version: "1.2.3", Publisher: "t", HostAPI: "^1.0",
		Permissions: []plugin.Permission{}, Binaries: []plugin.Binary{{OS: "linux", Arch: "amd64", SHA256: string(bytes.Repeat([]byte("a"), 64)), Size: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRunPrintsManifest(t *testing.T) {
	raw := testManifest(t)
	p := New(Options{Manifest: raw})
	p.args = func() []string { return []string{"x", "manifest"} }
	var out bytes.Buffer
	p.out = &out
	p.SetEnv(func(string) string { t.Fatal("manifest command must not read the environment"); return "" })
	if err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	m, err := plugin.DecodeSourceManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := m.IdentityJSON()
	if got := bytes.TrimSpace(out.Bytes()); !bytes.Equal(got, want) {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestRunRefusesMissingOrInvalidManifest(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("{}"), []byte("not json")} {
		p := New(Options{Manifest: raw})
		if err := p.Run(context.Background()); !errors.Is(err, ErrManifest) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}
