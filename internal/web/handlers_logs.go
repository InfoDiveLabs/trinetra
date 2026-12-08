package web

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// nodeNotConnectedReason is the fixed UI string this package uses wherever a remote-node
// action is disabled/refused because the node's stream isn't currently connected.
const nodeNotConnectedReason = "node is not connected"

// containerLogsErrStatus maps a remote node's ContainerLogs error text to this endpoint's
// JSON status, matched by exact SUFFIX.
func containerLogsErrStatus(err error) (status int, fixed bool) {
	msg := err.Error()
	switch {
	case strings.HasSuffix(msg, "node is not connected"):
		return http.StatusServiceUnavailable, true
	case strings.HasSuffix(msg, "node did not answer in 10s"):
		return http.StatusGatewayTimeout, true
	case strings.HasSuffix(msg, "node busy"):
		return http.StatusTooManyRequests, true
	}
	return http.StatusNotFound, false
}

// containerLogsHandler serves GET /api/container/logs?name=<c>&tail=<n>: a plain-text
// snapshot of a docker container's recent logs (#115).
func containerLogsHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if name == "" {
			http.Error(w, "missing container name", http.StatusBadRequest)
			return
		}
		tail := 200
		if t := r.URL.Query().Get("tail"); t != "" {
			n, err := strconv.Atoi(t)
			if err != nil || n <= 0 || n > 5000 {
				http.Error(w, "invalid tail", http.StatusBadRequest)
				return
			}
			tail = n
		}
		api := apiFor(r, d)
		if api == nil {
			http.Error(w, "logs unavailable", http.StatusServiceUnavailable)
			return
		}
		logs, err := api.ContainerLogs(name, tail)
		if err != nil {
			if status, fixed := containerLogsErrStatus(err); fixed {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			// An unknown container / docker-unavailable is a client-facing 404, not a 500: it is an
			// ordinary outcome (container gone, no docker), and the message is safe.
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if _, err := w.Write([]byte(logs)); err != nil {
			return
		}
	}
}

// containerLogsStreamHandler serves GET /api/container/logs/stream?name=<c>&tail=<n>: a live
// `docker logs --follow` as newline-delimited JSON ({"t":line,"d":dropped}). The docker child
// is bound to the request context, so a closed tab or aborted fetch kills it.
func containerLogsStreamHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if name == "" {
			http.Error(w, "missing container name", http.StatusBadRequest)
			return
		}
		tail := 200
		if t := r.URL.Query().Get("tail"); t != "" {
			n, err := strconv.Atoi(t)
			if err != nil || n < 0 || n > 5000 {
				http.Error(w, "invalid tail", http.StatusBadRequest)
				return
			}
			tail = n
		}
		if !nodeFrom(r).Self {
			writeJSONError(w, http.StatusNotImplemented, "live follow is only available for this node's own containers; use the log snapshot for remote nodes")
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok || d.API == nil {
			http.Error(w, "logs unavailable", http.StatusServiceUnavailable)
			return
		}
		ch, err := d.API.FollowContainerLogs(r.Context(), name, tail)
		if err != nil {
			status := http.StatusNotFound
			if strings.Contains(err.Error(), "too many") {
				status = http.StatusTooManyRequests
			}
			writeJSONError(w, status, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		enc := json.NewEncoder(w)
		for {
			select {
			case <-r.Context().Done():
				return
			case l, ok := <-ch:
				if !ok {
					return
				}
				if err := enc.Encode(struct {
					T string `json:"t"`
					D int    `json:"d,omitempty"`
				}{l.Text, l.Dropped}); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
