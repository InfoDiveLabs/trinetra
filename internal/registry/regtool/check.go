package regtool

import (
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

// Check runs the static plugin check on pluginDir: manifest, registry lint rules, source rules, imports and the embedded manifest.
func Check(pluginDir string) error { return CheckWith(pluginDir, nil) }

// CheckWith is Check that also compares the plugin's capabilities with cat.
func CheckWith(pluginDir string, cat capability.Catalog) error {
	res, err := plugincheck.Dir(pluginDir, plugincheck.Options{
		Catalog: cat, Source: srclint.Source, Imports: srclint.Imports, Outside: srclint.Outside, Static: true,
	})
	if err != nil {
		return err
	}
	if len(res.Findings) == 0 {
		return nil
	}
	msgs := make([]string, len(res.Findings))
	for i, f := range res.Findings {
		msgs[i] = f.String()
	}
	return fmt.Errorf("check: %s", strings.Join(msgs, "; "))
}
