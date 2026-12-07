package web

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// containerMonitoringHandler serves POST /api/container/monitoring (name, enabled): it
// pauses or resumes alerting for the docker:<name> target through config.Config.SetTarget,
// the same override `trinetra monitor enable|disable` writes.
func containerMonitoringHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !nodeFrom(r).Self {
			http.Error(w, "monitoring can only be changed on the node itself", http.StatusConflict)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		name := strings.TrimSpace(r.PostForm.Get("name"))
		if name == "" {
			http.Error(w, "missing container name", http.StatusBadRequest)
			return
		}
		var enabled bool
		switch r.PostForm.Get("enabled") {
		case "true":
			enabled = true
		case "false":
		default:
			http.Error(w, "enabled must be true or false", http.StatusBadRequest)
			return
		}

		target := "docker:" + name
		oldCfg := d.Cfg()
		newCfg, err := cloneConfig(oldCfg)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		newCfg.SetTarget(target, enabled)
		if err := d.API.ApplyConfig(newCfg); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if oldCfg.TargetEnabled(target) != enabled {
			logAudit(d, r, "config.set", "targets", "", target+" enabled="+strconv.FormatBool(enabled))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "enabled": enabled})
	}
}
