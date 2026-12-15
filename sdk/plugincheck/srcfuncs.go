package plugincheck

// ImportsFunc checks the imports of every Go file under dir against the importPath of the plugin module.
type ImportsFunc func(dir, importPath string) ([]Finding, error)

// OutsideFunc rejects literal paths that leave the plugin directory.
type OutsideFunc func(dir string) ([]Finding, error)
