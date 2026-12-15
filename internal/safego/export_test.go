package safego

import "io"

// Reset waits for every goroutine started by Go and Once, then restores the state before Init with w as stderr.
func Reset(w io.Writer) {
	wg.Wait()
	mu.Lock()
	stopped = map[string]bool{}
	refused = map[string]bool{}
	mu.Unlock()
	stderr = w
	cfg.Store(defaults(Config{}))
	inited.Store(false)
}

// Wait waits for every goroutine started by Go and Once.
func Wait() { wg.Wait() }
