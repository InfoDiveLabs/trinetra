package web

import (
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	alertDetailEvents = 10
	alertKeyMax       = 256
	alertGone         = "This alert is no longer in history."
)

type alertEventView struct {
	Word, When, Delivered string
}

type alertDetailView struct {
	Message                   string
	Title, Key                string
	Severity, SevClass        string
	Reason, Since, SinceAt    string
	Active, Acked, CanRespond bool
	Offline                   bool
	RemoteReason              string
	CSRF, AckAction, AckLabel string
	Buttons                   []ActionView
	Events                    []alertEventView
	Sections                  []template.HTML
}

func alertSeverity(sev string) (word, class string) {
	switch sev {
	case "critical":
		return sev, "crit"
	case "warning":
		return sev, "warn"
	}
	return sev, ""
}

func alertEventWord(kind string) string {
	switch kind {
	case "recover":
		return "recovered"
	case "report":
		return "report"
	}
	return "fired"
}

// hostLabel is host-owned text cut to n runes with control and bidi characters removed, safe to put in a dialog.
func hostLabel(s string, n int) string {
	return cutRunes(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || plugin.HasBidiOrC1(string(r)) {
			return -1
		}
		return r
	}, s), n)
}

// alertDetailFor builds the detail of one alert from the active list and the history; ok is false when neither knows the key.
func alertDetailFor(r *http.Request, d Deps, key string) (alertDetailView, bool) {
	v := alertDetailView{Key: key, CanRespond: currentRole(r) != "" && roleRank(Role(currentRole(r))) >= roleRank(RoleResponder)}
	var active *activeAlertView
	for _, a := range activeAlertsViaAPI(r, d) {
		if a.Key == key {
			a := a
			active = &a
			break
		}
	}
	var events []alertEventView
	var latest string
	var sev string
	for _, ev := range alertHistoryViaAPI(r, d) {
		if ev.Key != key {
			continue
		}
		if latest == "" {
			latest, sev = ev.Title, ev.Severity
		}
		if len(events) < alertDetailEvents {
			events = append(events, alertEventView{Word: alertEventWord(ev.Kind), When: silenceTimeText(ev.Time), Delivered: strings.Join(ev.DeliveredTo, ", ")})
		}
	}
	if active == nil && events == nil {
		return v, false
	}
	v.Events = events
	v.Title = latest
	if active != nil {
		v.Active, v.Acked = true, active.Acked
		v.Reason, v.Since, v.SinceAt = active.Reason, agoText(active.Since), silenceTimeText(active.Since)
		if active.Title != "" {
			v.Title = active.Title
		}
		sev = "warning"
		if active.Critical {
			sev = "critical"
		}
	}
	if v.Title == "" {
		v.Title = key
	}
	v.Severity, v.SevClass = alertSeverity(sev)
	return v, true
}

func renderAlertDetail(w http.ResponseWriter, status int, v alertDetailView) {
	t, err := template.New("alert_detail.html").Funcs(funcMap).ParseFS(templatesFS, "templates/alert_detail.html", "templates/plugin_widgets.html", "templates/plugin_rowhooks.html")
	if err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		err = t.ExecuteTemplate(w, "alert-detail", v)
	}
	if err != nil {
		webLog.Errorf("web: alert detail render: %v", err)
	}
}

// alertDetailHandler answers GET /alerts/detail?key=<key> with the drawer fragment for one alert.
func alertDetailHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("key")
		if key == "" || len(key) > alertKeyMax {
			renderAlertDetail(w, http.StatusNotFound, alertDetailView{Title: "Alert", Message: alertGone})
			return
		}
		v, ok := alertDetailFor(r, d, key)
		if !ok {
			renderAlertDetail(w, http.StatusNotFound, alertDetailView{Title: "Alert", Message: alertGone})
			return
		}
		prefix := nodeFrom(r).Prefix
		if sess, ok := sessionFromContext(r); ok {
			v.CSRF = sess.CSRF
		}
		v.Offline = !nodeConnectedFor(r)
		v.RemoteReason = nodeNotConnectedReason
		if v.Active {
			v.AckAction = nodeHref(prefix, "/alerts/"+credentialParam([]byte(key))+"/ack")
			v.AckLabel = "Ack"
			if v.Acked {
				v.AckAction = nodeHref(prefix, "/alerts/"+credentialParam([]byte(key))+"/unack")
				v.AckLabel = "Unack"
			}
			v.Buttons = alertDetailButtons(r, d, key, v)
		}
		if m := pluginManager(d); m != nil && protocol.ValidPageParam("alert", key) {
			for _, o := range slotOffers(r, d, manifest.SlotAlertSection) {
				v.Sections = append(v.Sections, template.HTML(placeholderFor(alertSlotRef(r, o, key), o.PluginName)))
			}
		}
		renderAlertDetail(w, http.StatusOK, v)
	}
}

// alertDetailButtons are the plugin alert actions for one active alert; on a node that is not connected they are shown disabled with the reason.
func alertDetailButtons(r *http.Request, d Deps, key string, v alertDetailView) []ActionView {
	if !protocol.ValidRowKey(key) {
		return nil
	}
	state := alertState(v.Acked)
	hooks := rowHooksFor(r, d, "alert", []protocol.RowRef{{Key: key, State: state, Name: cutRunes(v.Title, 120)}})
	row := hooks.Row(key)
	buttons := append(slices.Clone(row.Inline), row.More...)
	if v.Offline {
		for i := range buttons {
			buttons[i].Reason = v.RemoteReason
		}
	}
	return buttons
}

// alertSlotRef is the slot URL of one alert.section offer for one alert key.
func alertSlotRef(r *http.Request, o plugin.SlotOffer, key string) pluginSlotRef {
	ref := slotRefFor(r, o, "")
	ref.Src += "&alert=" + url.QueryEscape(key)
	ref.Wrap = ref.Src + "&wrap=1"
	return ref
}
