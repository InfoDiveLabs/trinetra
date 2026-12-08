package web

import (
	"fmt"
	"html/template"
	"net/http"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// HostPageData is what templates/host.html renders against: the static host hardware/OS
// inventory (#100).
type HostPageData struct {
	PageData
	Available      bool // false when the API is unavailable or errored
	Hostname       string
	OS             string
	Kernel         string
	CPU            string // "model (N cores / M threads @ F MHz)"
	Memory         string // humanized bytes
	Uptime         string // "Nd Nh Nm"
	LocalIP        string
	PublicIP       string
	Disks          []hostDiskRow
	ZFSPools       []hostZPoolRow
	PluginSections []pluginSlotRef
}

type hostDiskRow struct {
	Device, Model, Kind, Size, FSType, Mount string
}

type hostZPoolRow struct {
	Name, Health, Size, Used, Free, Cap, Frag, Scrub string
	Bad                                              bool
}

// HostSummary is the compact host strip shown on the dashboard (#100 followup): a
// one-line-per-field digest of the same inventory the /host page renders in full.
type HostSummary struct {
	Available bool
	Name      string
	OS        string
	CPU       string // short form: "2x Xeon ... (64t)"
	Memory    string
	Uptime    string
	LocalIP   string
}

// buildHostSummary fetches host info via the API and renders the compact dashboard strip.
func buildHostSummary(r *http.Request, d Deps) HostSummary {
	api := apiFor(r, d)
	if api == nil {
		return HostSummary{}
	}
	h, err := api.HostInfo()
	if err != nil {
		return HostSummary{}
	}
	return HostSummary{
		Available: true,
		Name:      h.Hostname,
		OS:        h.OS,
		CPU:       shortCPU(h),
		Memory:    humanBytesIEC(h.MemTotalBytes),
		Uptime:    humanUptime(h.UptimeSec),
		LocalIP:   h.LocalIP,
	}
}

// shortCPU is formatCPU's compact cousin for the dashboard strip: the model
// (socket-prefixed when multi-socket) plus a "(Nt)" thread count.
func shortCPU(h core.HostInfoView) string {
	s := h.CPUModel
	if s == "" {
		return ""
	}
	if h.CPUSockets > 1 {
		s = fmt.Sprintf("%d× %s", h.CPUSockets, s)
	}
	if h.CPUThreads > 0 {
		s += fmt.Sprintf(" (%dt)", h.CPUThreads)
	}
	return s
}

func buildHostPageData(r *http.Request, d Deps) HostPageData {
	data := HostPageData{PageData: newPageData(r, d, "Host", "Hardware and OS inventory")}
	data.PluginSections = slotRefs(r, d, plugin.SlotHostSection)
	api := apiFor(r, d)
	if api == nil {
		return data
	}
	h, err := api.HostInfo()
	if err != nil {
		return data
	}
	data.Available = true
	data.Hostname = h.Hostname
	data.OS = h.OS
	data.Kernel = h.Kernel
	data.CPU = formatCPU(h)
	data.Memory = humanBytesIEC(h.MemTotalBytes)
	data.Uptime = humanUptime(h.UptimeSec)
	data.LocalIP = h.LocalIP
	data.PublicIP = h.PublicIP
	for _, disk := range h.Disks {
		kind := "SSD"
		if disk.Rotational {
			kind = "HDD"
		}
		data.Disks = append(data.Disks, hostDiskRow{
			Device: disk.Device, Model: disk.Model, Kind: kind,
			Size: humanBytesIEC(disk.SizeBytes), FSType: disk.FSType, Mount: disk.Mount,
		})
	}
	for _, p := range h.ZFSPools {
		data.ZFSPools = append(data.ZFSPools, zpoolRow(p))
	}
	return data
}

func zpoolRow(p core.HostZPoolView) hostZPoolRow {
	scrub := "never"
	switch {
	case p.Scrubbing:
		scrub = "in progress"
	case p.LastScrubUnix > 0:
		scrub = time.Unix(p.LastScrubUnix, 0).UTC().Format("2006-01-02")
	}
	return hostZPoolRow{
		Name: p.Name, Health: p.Health, Size: humanBytesIEC(p.SizeBytes), Used: humanBytesIEC(p.AllocBytes),
		Free: humanBytesIEC(p.FreeBytes), Cap: fmt.Sprintf("%d%%", p.CapPct), Frag: fmt.Sprintf("%d%%", p.FragPct),
		Scrub: scrub, Bad: p.Health != "ONLINE",
	}
}

func formatCPU(h core.HostInfoView) string {
	s := h.CPUModel
	if h.CPUSockets > 1 {
		s = fmt.Sprintf("%d× %s", h.CPUSockets, s) // "2x Intel Xeon ..."
	}
	if h.CPUThreads > 0 {
		if h.CPUSockets > 1 {
			s += fmt.Sprintf("  (%d sockets / %d cores / %d threads", h.CPUSockets, h.CPUCores, h.CPUThreads)
		} else {
			s += fmt.Sprintf("  (%d cores / %d threads", h.CPUCores, h.CPUThreads)
		}
		if h.CPUBaseMHz > 0 {
			s += fmt.Sprintf(" @ %.0f MHz", h.CPUBaseMHz)
		}
		s += ")"
	}
	return s
}

// humanBytesIEC renders a byte count in binary units (KiB/MiB/GiB/...).
func humanBytesIEC(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// humanUptime renders a duration in seconds as "Nd Nh Nm".
func humanUptime(sec int64) string {
	if sec <= 0 {
		return "unknown"
	}
	d := sec / 86400
	hh := (sec % 86400) / 3600
	mm := (sec % 3600) / 60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd %dh %dm", d, hh, mm)
	case hh > 0:
		return fmt.Sprintf("%dh %dm", hh, mm)
	case mm > 0:
		return fmt.Sprintf("%dm", mm)
	default:
		return fmt.Sprintf("%ds", sec)
	}
}

func renderHostPage(w http.ResponseWriter, data HostPageData) error {
	tmpl, err := template.New("base.html").Funcs(funcMap).
		ParseFS(templatesFS, "templates/base.html", "templates/host.html")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return tmpl.ExecuteTemplate(w, "base.html", data)
}

func hostPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := renderHostPage(w, buildHostPageData(r, d)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}
