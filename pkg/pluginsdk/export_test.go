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
