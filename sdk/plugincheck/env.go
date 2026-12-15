package plugincheck

import "os"

var envPassthrough = []string{"PATH", "HOME", "TMPDIR", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY"}

// Env is the closed environment every go command of the check runs under; gowork "" means GOWORK=off and goVersion "" leaves GOTOOLCHAIN to the local Go.
func Env(goVersion, gowork string) []string {
	var env []string
	for _, k := range envPassthrough {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if gowork == "" {
		gowork = "off"
	}
	env = append(env, "GOWORK="+gowork, "GOFLAGS=-mod=readonly", "GOENV=off", "CGO_ENABLED=0")
	if goVersion != "" {
		env = append(env, "GOTOOLCHAIN=go"+goVersion)
	}
	return env
}
