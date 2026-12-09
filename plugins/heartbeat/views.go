package main

import (
	"net"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const emptyHint = "No checks configured. Add lines in the plugin settings, for example: nightly-backup every=24h grace=1h"

func baseURL(publicURL, listen string) string {
	if u := strings.TrimRight(strings.TrimSpace(publicURL), "/"); u != "" {
		return u
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://HOST:9470"
	}
	return "http://HOST:" + port
}

func pingURL(base, token string) string { return base + "/ping/" + token }

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

// ChecksPage renders the check table and the copy-paste snippets.
func ChecksPage(rows []Row, base string) []pluginsdk.Widget {
	if len(rows) == 0 {
		return []pluginsdk.Widget{pluginsdk.Text("Heartbeat", emptyHint)}
	}
	items := make([]pluginsdk.StatusItem, 0, len(rows))
	trs := make([][]string, 0, len(rows))
	for _, r := range rows {
		item := pluginsdk.StatusItem{Name: r.Name, State: "unknown", Detail: "waiting for first check-in"}
		switch r.Status {
		case "up":
			item.State, item.Detail = "up", "last success "+fmtTime(r.LastSuccess)
		case "late":
			item.State, item.Detail = "down", "late, last success "+fmtTime(r.LastSuccess)
		case "failed":
			item.State, item.Detail = "down", "failed"
		}
		items = append(items, item)
		trs = append(trs, []string{r.Name, r.Schedule, r.Status, fmtTime(r.LastPing), firstLine(r.Output, 120), pingURL(base, r.Token)})
	}
	out := []pluginsdk.Widget{
		pluginsdk.Status("Checks", items...),
		pluginsdk.Table("Details", []string{"Name", "Schedule", "Status", "Last ping", "Last output", "Ping URL"}, trs),
	}
	return append(out, Snippets(pingURL(base, rows[0].Token), rows[0].Name)...)
}

// Snippets returns copy-paste integrations for the ping URL url of check name.
func Snippets(url, name string) []pluginsdk.Widget {
	curl := "curl -fsS -m 10 --retry 3 "
	return []pluginsdk.Widget{
		pluginsdk.Text("curl (example for "+name+")", strings.Join([]string{
			"# success",
			curl + url,
			"# signal the start, then report the exit code and the last output",
			curl + url + "/start",
			"./job.sh > /tmp/job.log 2>&1",
			curl + "--data-binary @/tmp/job.log " + url + "/$?",
		}, "\n")),
		pluginsdk.Text("restic", "restic backup /data && "+curl+url),
		pluginsdk.Text("borgmatic", "# in the borgmatic configuration\nhealthchecks:\n    ping_url: "+url),
		pluginsdk.Text("Proxmox backup (vzdump hook script)", strings.Join([]string{
			"# /usr/local/bin/vzdump-hook.sh, then add: script: /usr/local/bin/vzdump-hook.sh to /etc/vzdump.conf",
			"#!/bin/bash",
			`case "$1" in`,
			"  job-start) " + curl + url + "/start ;;",
			"  job-end) " + curl + url + " ;;",
			"  job-abort) " + curl + url + "/fail ;;",
			"esac",
			"exit 0",
		}, "\n")),
	}
}
