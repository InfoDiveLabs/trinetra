package pluginsdk

import "time"

// SetServeTimeout shortens the handler timeout for a test and returns the restore function.
func SetServeTimeout(d time.Duration) func() {
	old := serveTimeout
	serveTimeout = d
	return func() { serveTimeout = old }
}

// ServeTimeout returns the handler timeout in force.
func ServeTimeout() time.Duration { return serveTimeout }

// HostCall calls a host method with arbitrary params.
func HostCall(p *Plugin, method string, params, result any) error {
	return p.hostCall(method, params, result)
}
