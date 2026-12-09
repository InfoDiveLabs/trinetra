package plugincheck

type RunFunc = runFunc

var DefaultRun = run

func SetRun(f runFunc) func() {
	old := run
	run = f
	return func() { run = old }
}

func Sanitize(b []byte) string { return tail(b) }
