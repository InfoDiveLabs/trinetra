package trinetra

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf8"
)

// The helpers below build Telegram HTML. Inline tags never span a newline, and <pre> blocks
// open and close on their own lines, so the chunker in internal/telegram keeps every chunk
// tag-balanced.

const meterWidth = 10

// meterBar draws pct (0-100) as a width-cell bar; any non-zero value shows at least one cell.
func meterBar(pct float64, width int) string {
	filled := int(pct / 100 * float64(width))
	if pct > 0 && filled == 0 {
		filled = 1
	}
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

// sparkline maps vals onto eight block heights between lo and hi.
func sparkline(vals []float64, lo, hi float64) string {
	const blocks = "▁▂▃▄▅▆▇█"
	runes := []rune(blocks)
	var b strings.Builder
	for _, v := range vals {
		idx := 0
		if hi > lo {
			idx = int((v - lo) / (hi - lo) * float64(len(runes)-1))
		}
		if idx < 0 {
			idx = 0
		}
		if idx > len(runes)-1 {
			idx = len(runes) - 1
		}
		b.WriteRune(runes[idx])
	}
	return b.String()
}

// sevDot is the traffic-light glyph for a warn/crit classification.
func sevDot(warn, crit bool) string {
	switch {
	case crit:
		return "🔴"
	case warn:
		return "🟡"
	default:
		return "🟢"
	}
}

// cardHeader is a section header line.
func cardHeader(icon, title string) string {
	return "<b>" + icon + " " + html.EscapeString(title) + "</b>"
}

// preTable renders rows as an aligned monospace block. align has one 'l' or 'r' per column;
// cells are HTML-escaped after widths are measured on the raw text.
func preTable(align string, rows [][]string) string {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			if n := utf8.RuneCountInString(c); n > widths[i] {
				widths[i] = n
			}
		}
	}
	var b strings.Builder
	b.WriteString("<pre>\n")
	for _, r := range rows {
		var line strings.Builder
		for i, c := range r {
			if i > 0 {
				line.WriteString("  ")
			}
			pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c))
			left := i >= len(align) || align[i] != 'r'
			switch {
			case left && i == len(r)-1:
				line.WriteString(html.EscapeString(c))
			case left:
				line.WriteString(html.EscapeString(c) + pad)
			default:
				line.WriteString(pad + html.EscapeString(c))
			}
		}
		b.WriteString(line.String())
		b.WriteString("\n")
	}
	b.WriteString("</pre>")
	return b.String()
}

// humanSpan is a coarse duration for uptimes and ages: "5s", "1m 5s", "3h 2m", "2d 4h".
func humanSpan(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm %ds", sec/60, sec%60)
	case sec < 86400:
		return fmt.Sprintf("%dh %dm", sec/3600, sec%3600/60)
	default:
		return fmt.Sprintf("%dd %dh", sec/86400, sec%86400/3600)
	}
}
