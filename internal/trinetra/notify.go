package trinetra

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"
)

func humanDur(sec int64) string {
	d := time.Duration(sec) * time.Second
	if d < time.Minute {
		return fmt.Sprintf("%ds", sec)
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func formatFire(e Event) string {
	prefix := "⚠️"
	if e.Critical {
		prefix = "🚨"
	}
	return fmt.Sprintf("%s ALERT: %s", prefix, e.Text)
}

// formatAlert renders a channel-agnostic Alert as a plain, phone-friendly message: a
// severity marker, the Title, then the Body on its own line.
func formatAlert(a Alert) string {
	return fmt.Sprintf("%s %s\n%s", alertMarker(a), a.Title, a.Body)
}

func alertMarker(a Alert) string {
	if a.Kind == "recover" {
		return "✅"
	}
	switch a.Severity {
	case SevCritical:
		return "🚨"
	case SevWarning:
		return "⚠️"
	default:
		return "ℹ️"
	}
}

func formatBootReport(evs []DownEvent, snap string) string {
	var b strings.Builder
	b.WriteString("🔌 <b>trinetra back online</b>")
	for _, e := range evs {
		if e.Type == "power_down" {
			start := time.Unix(e.Start, 0).Format("15:04")
			end := time.Unix(e.End, 0).Format("15:04")
			fmt.Fprintf(&b, "\n🔴 was down %s → %s (%s)", start, end, humanDur(e.DurationSec))
		}
	}
	if snap != "" {
		b.WriteString("\n\n" + snap)
	}
	return b.String()
}

// formatDowntimeList renders downtime events as a Telegram card covering the last days days.
func formatDowntimeList(evs []DownEvent, days int) string {
	if len(evs) == 0 {
		return fmt.Sprintf("🟢 no downtime in the last %dd", days)
	}
	var total int64
	for _, e := range evs {
		total += e.DurationSec
	}
	shown := evs
	if len(shown) > maxTableRows {
		shown = shown[len(shown)-maxTableRows:]
	}
	rows := make([][]string, 0, len(shown))
	for _, e := range shown {
		rows = append(rows, []string{e.Type, time.Unix(e.Start, 0).Format("01-02 15:04"), humanDur(e.DurationSec)})
	}
	out := cardHeader("📉", fmt.Sprintf("Downtime · last %dd · %d event%s · %s", days, len(evs), plural(len(evs)), humanDur(total))) + "\n" + preTable("llr", rows)
	if extra := len(evs) - len(shown); extra > 0 {
		out += fmt.Sprintf("\n+%d earlier", extra)
	}
	return out
}

// telegramText renders a for Telegram's HTML parse mode, escaping plain-text alerts once.
func telegramText(a Alert) string {
	if a.HTML {
		return formatAlert(a)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>%s</b>\n%s", alertMarker(a), alertLabel(a), html.EscapeString(a.Title))
	if a.Body != "" {
		b.WriteString("\n<i>" + html.EscapeString(a.Body) + "</i>")
	}
	return b.String()
}

func alertLabel(a Alert) string {
	if a.Kind == "recover" {
		return "RECOVERED"
	}
	switch a.Severity {
	case SevCritical:
		return "CRITICAL"
	case SevWarning:
		return "WARNING"
	default:
		return "INFO"
	}
}

var htmlTag = regexp.MustCompile(`<[^>]*>`)

// plain returns a with any HTML markup reduced to plain text.
func (a Alert) plain() Alert {
	if !a.HTML {
		return a
	}
	a.Title = html.UnescapeString(htmlTag.ReplaceAllString(a.Title, ""))
	a.Body = html.UnescapeString(htmlTag.ReplaceAllString(a.Body, ""))
	a.HTML = false
	return a
}

// textFor returns s in a's format: escaped when a carries HTML, unchanged otherwise.
func textFor(a Alert, s string) string {
	if a.HTML {
		return html.EscapeString(s)
	}
	return s
}

var unescapeEscapeString = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'", "&amp;", "&")

// legacyAlertTitle undoes the html.EscapeString that older releases applied to anomaly
// alert titles before logging and forwarding them.
func legacyAlertTitle(source, title string) string {
	if source != "anomaly" {
		return title
	}
	return unescapeEscapeString.Replace(title)
}
