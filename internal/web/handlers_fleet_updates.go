// handlers_fleet_updates.go: GET /fleet/updates -- the fleet's staged-rollout page: release
// channels, the active rollout, per-node progress, pin and holds, and the rollout settings.
package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

// fleetUpdatesFlash is the fixed set of ?flash= codes; nothing the client sends is echoed.
var fleetUpdatesFlash = map[string]string{
	"checked":        "Checked for releases.",
	"started":        "Rollout created. It starts inside the maintenance window.",
	"paused":         "Rollout paused.",
	"resumed":        "Rollout resumed.",
	"aborted":        "Rollout aborted.",
	"retried":        "Node put back in line.",
	"pinned":         "Rollouts are capped at the pinned version.",
	"unpinned":       "Pin removed.",
	"held":           "Held from rollouts.",
	"released":       "Released for rollouts.",
	"settings-saved": "Rollout settings saved.",
}

var skipReasonTexts = map[string]string{
	"unsupported": "older build without rollout support",
	"refuses":     "node refuses fleet updates",
	"channel":     "its channel does not take this release",
	"held":        "held by an operator",
	"blocked":     "too old to upgrade directly",
	"current":     "already up to date",
	"bad":         "release marked bad on this node",
	"revoked":     "node is revoked",
	"excluded":    "excluded from the rollout",
}

func skipReasonText(s string) string {
	if t, ok := skipReasonTexts[s]; ok {
		return t
	}
	return s
}

// FleetUpdateRow is one node row of the rollout table.
type FleetUpdateRow struct {
	ID         string
	Name       string
	Self       bool
	Running    string
	Channel    string
	Arch       string
	Link       string
	Group      string
	State      string
	StateClass string
	Note       string
	CanRetry   bool
}

// FleetUpdateChannelRow is one release channel line.
type FleetUpdateChannelRow struct {
	Channel   string
	Version   string
	CheckedAt int64
	Cached    bool
	Error     string
}

// FleetUpdatesTableData is what the self-polling node table fragment renders against.
type FleetUpdatesTableData struct {
	Rows     []FleetUpdateRow
	Editable bool
	CSRF     string
}

// FleetUpdatesPageData is what templates/fleet_updates.html renders against.
type FleetUpdatesPageData struct {
	PageData

	Unsupported  bool
	View         core.FleetUpdatesView
	Rows         []FleetUpdateRow
	Channels     []FleetUpdateChannelRow
	Editable     bool
	Window       string
	NextOpenText string
	Modes        []string
	Settings     fleetUpdatesSettingsForm
	Progress     int
	ShowStart    bool
	NodeTargets  []string

	Flash    string
	FlashErr bool
}

type fleetUpdatesSettingsForm struct {
	Mode          string
	BatchSize     string
	Soak          string
	CanarySoak    string
	NodeTimeout   string
	MaxFailures   int
	CanaryTag     string
	CanaryCount   int
	IncludeMaster bool
	Days          []fleetUpdatesDay
	From, To, TZ  string
}

type fleetUpdatesDay struct {
	Value int
	Label string
	On    bool
}

var fleetUpdatesDayLabels = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

func fmtSeconds(sec int64) string {
	s := (time.Duration(sec) * time.Second).String()
	s = strings.TrimSuffix(s, "0s")
	if strings.HasSuffix(s, "m") && len(s) > 1 && s[len(s)-2] == '0' && strings.Contains(s, "h") {
		s = strings.TrimSuffix(s, "0m")
	}
	if s == "" {
		return "0s"
	}
	return s
}

func fleetUpdatesStateClass(state string) string {
	switch state {
	case "healthy":
		return "ok"
	case "failed":
		return "crit"
	case "offered", "applying", "soaking":
		return "warn"
	}
	return ""
}

func newFleetUpdateRows(v core.FleetUpdatesView) []FleetUpdateRow {
	rows := make([]FleetUpdateRow, 0, len(v.Nodes))
	for _, n := range v.Nodes {
		row := FleetUpdateRow{ID: n.ID, Name: n.Name, Self: n.Self, Running: n.Running, Channel: n.Channel, Arch: n.Arch,
			Link: n.Link, Group: n.Group, State: n.State, StateClass: fleetUpdatesStateClass(n.State)}
		var notes []string
		if n.Skip != "" {
			notes = append(notes, skipReasonText(n.Skip))
		}
		if n.Reason != "" && n.Reason != n.Skip {
			notes = append(notes, n.Reason)
		}
		if n.Reported && !n.Self && !n.Accept && n.Skip == "" {
			notes = append(notes, skipReasonText("refuses"))
		}
		row.Note = strings.Join(notes, "; ")
		row.CanRetry = n.State == "failed"
		rows = append(rows, row)
	}
	return rows
}

func newFleetUpdatesSettingsForm(s core.RolloutSettings) fleetUpdatesSettingsForm {
	f := fleetUpdatesSettingsForm{Mode: s.Mode, BatchSize: s.BatchSize, Soak: fmtSeconds(s.SoakSec), CanarySoak: fmtSeconds(s.CanarySoakSec),
		NodeTimeout: fmtSeconds(s.NodeTimeoutSec), MaxFailures: s.MaxFailures, CanaryTag: s.CanaryTag, CanaryCount: s.CanaryCount,
		IncludeMaster: s.IncludeMaster, From: s.Window.From, To: s.Window.To, TZ: s.Window.TZ}
	for i, l := range fleetUpdatesDayLabels {
		on := false
		for _, d := range s.Window.Weekdays {
			on = on || d == i
		}
		f.Days = append(f.Days, fleetUpdatesDay{Value: i, Label: l, On: on})
	}
	return f
}

func fleetRolloutAPI(d Deps) (core.RolloutAPI, error) {
	fleet, err := fleetAPIFor(d)
	if err != nil {
		return nil, err
	}
	ro, ok := fleet.(core.RolloutAPI)
	if !ok {
		return nil, core.ErrRolloutUnsupported
	}
	return ro, nil
}

type fleetUpdatesOptions struct {
	Flash    string
	FlashErr bool
}

func buildFleetUpdatesPageData(r *http.Request, d Deps, opts fleetUpdatesOptions) FleetUpdatesPageData {
	data := FleetUpdatesPageData{
		PageData: newPageData(r, d, "Fleet updates", "Staged, signed releases across the fleet"),
		Editable: currentRole(r) == "admin",
		Modes:    []string{"off", "manual", "auto"},
		Flash:    opts.Flash, FlashErr: opts.FlashErr,
	}
	if data.Flash == "" {
		data.Flash = fleetUpdatesFlash[r.URL.Query().Get("flash")]
	}
	ro, err := fleetRolloutAPI(d)
	var v core.FleetUpdatesView
	if err == nil {
		v, err = ro.Rollouts()
	}
	switch {
	case errors.Is(err, core.ErrRolloutUnsupported):
		data.Unsupported = true
		return data
	case err != nil:
		data.Flash, data.FlashErr = "Rollout status is unavailable. See the daemon log for details.", true
		return data
	}
	data.View = v
	data.Rows = newFleetUpdateRows(v)
	data.Settings = newFleetUpdatesSettingsForm(v.Settings)
	for _, c := range v.Channels {
		data.Channels = append(data.Channels, FleetUpdateChannelRow{Channel: c.Channel, Version: c.Version, CheckedAt: c.CheckedAt, Cached: c.Cached, Error: c.Error})
	}
	switch {
	case v.WindowOpen:
		data.Window = "open"
	case v.NextOpen != 0:
		data.Window = "closed"
		data.NextOpenText = time.Unix(v.NextOpen, 0).Local().Format("Mon 15:04 MST")
	default:
		data.Window = "closed"
	}
	if a := v.Active; a != nil && a.Total > 0 {
		data.Progress = a.Healthy * 100 / a.Total
	}
	data.ShowStart = v.Active == nil && v.Settings.Mode != "off"
	seen := map[string]bool{}
	for _, n := range v.Nodes {
		if !n.Self && !seen[n.Name] {
			seen[n.Name] = true
			data.NodeTargets = append(data.NodeTargets, n.Name)
		}
		for _, t := range n.Tags {
			if !seen["tag:"+t] {
				seen["tag:"+t] = true
				data.NodeTargets = append(data.NodeTargets, "tag:"+t)
			}
		}
	}
	return data
}

func renderFleetUpdatesPage(w http.ResponseWriter, data FleetUpdatesPageData, status int) error {
	tmpl, err := template.New("base.html").Funcs(funcMap).
		ParseFS(templatesFS, "templates/base.html", "templates/fleet_updates.html")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	return tmpl.ExecuteTemplate(w, "base.html", data)
}

func fleetUpdatesPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if fleetGateHTML(w, r, d) {
			return
		}
		if err := renderFleetUpdatesPage(w, buildFleetUpdatesPageData(r, d, fleetUpdatesOptions{}), http.StatusOK); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func fleetUpdatesTableHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if fleetGatePlain(w, r, d) {
			return
		}
		ro, err := fleetRolloutAPI(d)
		if err != nil {
			http.Error(w, "rollouts unavailable", http.StatusNotImplemented)
			return
		}
		v, err := ro.Rollouts()
		if err != nil {
			http.Error(w, "rollouts unavailable", http.StatusBadGateway)
			return
		}
		data := FleetUpdatesTableData{Rows: newFleetUpdateRows(v), Editable: currentRole(r) == "admin"}
		if sess, ok := sessionFromContext(r); ok {
			data.CSRF = sess.CSRF
		}
		tmpl, err := template.New("fleet_updates.html").Funcs(funcMap).ParseFS(templatesFS, "templates/fleet_updates.html")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := tmpl.ExecuteTemplate(w, "fleet_updates_rows", data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func fleetUpdatesErrStatus(err error) int {
	if errors.Is(err, core.ErrRolloutUnsupported) {
		return http.StatusNotImplemented
	}
	return fleetAPIErrStatus(err)
}

func redirectToFleetUpdates(w http.ResponseWriter, r *http.Request, flash string) {
	target := "/fleet/updates"
	if flash != "" {
		target += "?" + url.Values{"flash": {flash}}.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// fleetUpdatesAction builds an admin POST handler: do calls the API and returns the audit
// key, the audit detail and the fixed flash code to redirect with.
func fleetUpdatesAction(d Deps, name string, do func(ro core.RolloutAPI, r *http.Request, actor string) (key, detail, flash string, err error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if fleetGateHTML(w, r, d) {
			return
		}
		fail := func(err error, status int) {
			data := buildFleetUpdatesPageData(r, d, fleetUpdatesOptions{Flash: err.Error(), FlashErr: true})
			if errors.Is(err, core.ErrRolloutUnsupported) {
				data.Flash, data.FlashErr = "", false
			}
			if rerr := renderFleetUpdatesPage(w, data, status); rerr != nil {
				http.Error(w, rerr.Error(), http.StatusInternalServerError)
			}
		}
		if err := r.ParseForm(); err != nil {
			fail(errors.New("the form could not be read"), http.StatusBadRequest)
			return
		}
		ro, err := fleetRolloutAPI(d)
		if err != nil {
			fail(err, fleetUpdatesErrStatus(err))
			return
		}
		key, detail, flash, err := do(ro, r, auditUser(r))
		if err != nil {
			status := fleetUpdatesErrStatus(err)
			var ve fleetUpdatesFormError
			if errors.As(err, &ve) {
				status = http.StatusBadRequest
			}
			fail(err, status)
			return
		}
		logAudit(d, r, "fleet.rollout."+name, key, "", detail)
		redirectToFleetUpdates(w, r, flash)
	}
}

type fleetUpdatesFormError struct{ msg string }

func (e fleetUpdatesFormError) Error() string { return e.msg }

func formErr(format string, a ...any) error { return fleetUpdatesFormError{fmt.Sprintf(format, a...)} }

// fleetUpdatesCheckHandler lifts the server's write deadline: a check may download several
// binaries before it answers.
func fleetUpdatesCheckHandler(d Deps) http.HandlerFunc {
	h := fleetUpdatesAction(d, "check", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		_, err := ro.CheckReleases(r.Context(), actor)
		return "releases", "", "checked", err
	})
	return func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(16 * time.Minute))
		h(w, r)
	}
}

func fleetUpdatesStartHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "start", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		spec := core.RolloutSpec{Version: strings.TrimSpace(r.FormValue("version")), Channel: strings.TrimSpace(r.FormValue("channel"))}
		rv, err := ro.StartRollout(spec, actor)
		return rv.ID, strings.TrimSpace(spec.Version + " " + spec.Channel), "started", err
	})
}

func fleetUpdatesPauseHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "pause", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		reason := strings.TrimSpace(r.FormValue("reason"))
		if len(reason) > 200 {
			return "", "", "", formErr("the reason is too long (200 characters at most)")
		}
		return "rollout", reason, "paused", ro.PauseRollout(reason, actor)
	})
}

func fleetUpdatesResumeHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "resume", func(ro core.RolloutAPI, _ *http.Request, actor string) (string, string, string, error) {
		return "rollout", "", "resumed", ro.ResumeRollout(actor)
	})
}

func fleetUpdatesAbortHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "abort", func(ro core.RolloutAPI, _ *http.Request, actor string) (string, string, string, error) {
		return "rollout", "", "aborted", ro.AbortRollout(actor)
	})
}

func fleetUpdatesRetryHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "retry", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		node := strings.TrimSpace(r.FormValue("node"))
		if node == "" {
			return "", "", "", formErr("a node is required")
		}
		return node, "", "retried", ro.RetryRolloutNode(node, actor)
	})
}

func fleetUpdatesPinHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "pin", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		v := strings.TrimSpace(r.FormValue("version"))
		flash := "pinned"
		if v == "" {
			flash = "unpinned"
		}
		return "pin", v, flash, ro.PinRelease(v, actor)
	})
}

func fleetUpdatesHoldHandler(d Deps, hold bool) http.HandlerFunc {
	name, flash := "release", "released"
	if hold {
		name, flash = "hold", "held"
	}
	return fleetUpdatesAction(d, name, func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		target := strings.TrimSpace(r.FormValue("target"))
		reason := strings.TrimSpace(r.FormValue("reason"))
		if target == "" {
			return "", "", "", formErr("a node or tag:<name> is required")
		}
		if len(reason) > 200 {
			return "", "", "", formErr("the reason is too long (200 characters at most)")
		}
		return target, reason, flash, ro.HoldNode(target, reason, actor, hold)
	})
}

func parseSettingsSeconds(r *http.Request, field string) (int64, error) {
	v := strings.TrimSpace(r.FormValue(field))
	dur, err := time.ParseDuration(v)
	if err != nil {
		return 0, formErr("%s must be a duration such as 10m or 1h", strings.ReplaceAll(field, "_", " "))
	}
	return int64(dur / time.Second), nil
}

func parseSettingsInt(r *http.Request, field string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(r.FormValue(field)))
	if err != nil {
		return 0, formErr("%s must be a whole number", strings.ReplaceAll(field, "_", " "))
	}
	return n, nil
}

func parseRolloutSettingsForm(r *http.Request) (core.RolloutSettings, error) {
	s := core.RolloutSettings{
		Mode:          strings.TrimSpace(r.FormValue("mode")),
		BatchSize:     strings.TrimSpace(r.FormValue("batch_size")),
		CanaryTag:     strings.TrimSpace(r.FormValue("canary_tag")),
		IncludeMaster: r.FormValue("include_master") != "",
		Window: core.RolloutWindow{From: strings.TrimSpace(r.FormValue("window_from")), To: strings.TrimSpace(r.FormValue("window_to")),
			TZ: strings.TrimSpace(r.FormValue("window_tz"))},
	}
	var err error
	if s.SoakSec, err = parseSettingsSeconds(r, "soak"); err != nil {
		return s, err
	}
	if s.CanarySoakSec, err = parseSettingsSeconds(r, "canary_soak"); err != nil {
		return s, err
	}
	if s.NodeTimeoutSec, err = parseSettingsSeconds(r, "node_timeout"); err != nil {
		return s, err
	}
	if s.MaxFailures, err = parseSettingsInt(r, "max_failures"); err != nil {
		return s, err
	}
	if s.CanaryCount, err = parseSettingsInt(r, "canary_count"); err != nil {
		return s, err
	}
	for _, raw := range r.Form["window_day"] {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 6 {
			return s, formErr("window days must be Sunday to Saturday")
		}
		s.Window.Weekdays = append(s.Window.Weekdays, n)
	}
	return s, nil
}

func fleetUpdatesSettingsHandler(d Deps) http.HandlerFunc {
	return fleetUpdatesAction(d, "settings", func(ro core.RolloutAPI, r *http.Request, actor string) (string, string, string, error) {
		s, err := parseRolloutSettingsForm(r)
		if err != nil {
			return "", "", "", err
		}
		detail := fmt.Sprintf("mode=%s batch=%s soak=%s canary_soak=%s node_timeout=%s max_failures=%d include_master=%t",
			s.Mode, s.BatchSize, fmtSeconds(s.SoakSec), fmtSeconds(s.CanarySoakSec), fmtSeconds(s.NodeTimeoutSec), s.MaxFailures, s.IncludeMaster)
		return "settings", detail, "settings-saved", ro.SetRolloutSettings(s, actor)
	})
}
