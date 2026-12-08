package main

import (
	"fmt"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

const noReport = "No report has been sent yet. Use Send now to send one."

func (a *app) page() []pluginsdk.Widget {
	a.mu.Lock()
	sc, st, lastErr, cfgErr := a.sched, a.st, a.err, a.cfgErr
	a.mu.Unlock()

	const f = "Mon 2 Jan 2006 15:04 MST"
	kind := "daily"
	if sc.Weekly {
		kind = "weekly"
	}
	out := []pluginsdk.Widget{
		pluginsdk.Text("Schedule", fmt.Sprintf("%s, next report %s.", kind, sc.Next(a.now()).In(sc.Loc).Format(f))),
	}
	if cfgErr != "" {
		out = append(out, pluginsdk.Text("Settings problem", cfgErr))
	}
	if lastErr != "" {
		out = append(out, pluginsdk.Text("Last send failed", lastErr))
	}
	text, title := st.LastReport, "Last report"
	if text == "" {
		text = noReport
	} else {
		title += ", " + time.Unix(st.LastReportAt, 0).In(sc.Loc).Format(f)
	}
	return append(out, pluginsdk.Text(title, text), pluginsdk.Action("send-now", nil))
}
