package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxGPUs bounds how many GPUs are tracked, so series stay far below the host's per-plugin cap.
const MaxGPUs = 16

const (
	vendorNvidia = "0x10de"
	vendorAMD    = "0x1002"
	vendorIntel  = "0x8086"
	smiQuery     = "index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw"
	maxOutput    = 1 << 20
)

var cardPattern = regexp.MustCompile(`^card([0-9]{1,3})$`)

// GPU is one graphics card. Nil fields are not available for that card.
type GPU struct {
	ID         string
	Vendor     string
	Name       string
	Util       *float64
	MemUsedMB  *float64
	MemTotalMB *float64
	TempC      *float64
	PowerW     *float64
	FreqMHz    *float64
}

// MemPct returns memory use in percent when both values are known and the total is above zero.
func (g GPU) MemPct() (float64, bool) {
	if g.MemUsedMB == nil || g.MemTotalMB == nil || *g.MemTotalMB <= 0 {
		return 0, false
	}
	return *g.MemUsedMB / *g.MemTotalMB * 100, true
}

// Series returns the metrics this GPU publishes, named gpu.<id>.<metric>.
func (g GPU) Series() map[string]float64 {
	m := map[string]float64{}
	p := "gpu." + g.ID + "."
	if g.Util != nil {
		m[p+"util_pct"] = *g.Util
	}
	if v, ok := g.MemPct(); ok {
		m[p+"mem_pct"] = v
	}
	if g.TempC != nil {
		m[p+"temp_c"] = *g.TempC
	}
	if g.PowerW != nil {
		m[p+"power_w"] = *g.PowerW
	}
	if g.FreqMHz != nil {
		m[p+"freq_mhz"] = *g.FreqMHz
	}
	return m
}

func num(s string) *float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil
	}
	return &v
}

func scaled(p *float64, div float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p / div
	return &v
}

// ParseNvidiaSMI parses nvidia-smi CSV output (noheader, nounits). Lines it cannot read are skipped;
// it errors only when text was present and no GPU line could be read.
func ParseNvidiaSMI(out string) ([]GPU, error) {
	var gpus []GPU
	first := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "no devices were found") {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 7 {
			if first == "" {
				first = line
			}
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(f[0]))
		if err != nil || idx < 0 {
			if first == "" {
				first = line
			}
			continue
		}
		n := len(f)
		gpus = append(gpus, GPU{
			ID: strconv.Itoa(idx), Vendor: "nvidia", Name: strings.TrimSpace(strings.Join(f[1:n-5], ",")),
			Util: num(f[n-5]), MemUsedMB: num(f[n-4]), MemTotalMB: num(f[n-3]), TempC: num(f[n-2]), PowerW: num(f[n-1]),
		})
	}
	if len(gpus) == 0 && first != "" {
		if len(first) > 80 {
			first = first[:80]
		}
		return nil, fmt.Errorf("unrecognised nvidia-smi output: %q", strings.ToValidUTF8(first, "?"))
	}
	return gpus, nil
}

func readTrim(fsys fs.FS, name string) (string, bool) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func readNum(fsys fs.FS, name string) *float64 {
	s, ok := readTrim(fsys, name)
	if !ok {
		return nil
	}
	return num(s)
}

func hwmonValue(fsys fs.FS, dev string, files ...string) *float64 {
	dirs, err := fs.ReadDir(fsys, dev+"/hwmon")
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		if !strings.HasPrefix(d.Name(), "hwmon") {
			continue
		}
		for _, f := range files {
			if v := readNum(fsys, dev+"/hwmon/"+d.Name()+"/"+f); v != nil {
				return v
			}
		}
	}
	return nil
}

// ScanDRM reads GPUs from <sys>/class/drm: AMD fully, Intel by frequency only. It also returns how many
// NVIDIA cards it saw, which it does not read. Connector entries, render nodes and other vendors are skipped.
func ScanDRM(sys fs.FS) ([]GPU, int) {
	if sys == nil {
		return nil, 0
	}
	ents, err := fs.ReadDir(sys, "class/drm")
	if err != nil {
		return nil, 0
	}
	type card struct {
		n    int
		name string
	}
	var cards []card
	for _, e := range ents {
		if m := cardPattern.FindStringSubmatch(e.Name()); m != nil {
			n, _ := strconv.Atoi(m[1])
			cards = append(cards, card{n, e.Name()})
		}
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].n < cards[j].n })
	var gpus []GPU
	nvidia := 0
	for _, c := range cards {
		base := "class/drm/" + c.name
		vendor, _ := readTrim(sys, base+"/device/vendor")
		switch strings.ToLower(vendor) {
		case vendorNvidia:
			nvidia++
		case vendorAMD:
			dev := base + "/device"
			g := GPU{ID: "amd" + strconv.Itoa(c.n), Vendor: "amd", Name: "AMD GPU (" + c.name + ")",
				Util:       readNum(sys, dev+"/gpu_busy_percent"),
				MemUsedMB:  scaled(readNum(sys, dev+"/mem_info_vram_used"), 1<<20),
				MemTotalMB: scaled(readNum(sys, dev+"/mem_info_vram_total"), 1<<20),
				TempC:      scaled(hwmonValue(sys, dev, "temp1_input"), 1000),
				PowerW:     scaled(hwmonValue(sys, dev, "power1_average", "power1_input"), 1e6),
			}
			if n, ok := readTrim(sys, dev+"/product_name"); ok && n != "" {
				g.Name = n
			}
			gpus = append(gpus, g)
		case vendorIntel:
			gpus = append(gpus, GPU{ID: "intel" + strconv.Itoa(c.n), Vendor: "intel", Name: "Intel GPU (" + c.name + ")",
				FreqMHz: readNum(sys, base+"/gt_cur_freq_mhz")})
		}
	}
	return gpus, nvidia
}

// Sources are the system seams: finding a binary, running it, and the sysfs root (the directory that holds class/drm).
type Sources struct {
	Look func(name string) (string, error)
	Run  func(ctx context.Context, path string, args ...string) ([]byte, error)
	Sys  fs.FS
}

// SystemSources reads the real machine.
func SystemSources() Sources {
	return Sources{Look: lookBinary, Run: runBinary, Sys: os.DirFS("/sys")}
}

func lookBinary(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, d := range []string{"/usr/bin", "/usr/local/bin", "/bin"} {
		p := d + "/" + name
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found", name)
}

type capped struct {
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	if room := maxOutput - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func runBinary(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var out capped
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return out.buf.Bytes(), err
}

// Result is one collection pass.
type Result struct {
	GPUs  []GPU
	Total int
	Errs  []string
}

// Collect reads NVIDIA through nvidia-smi and AMD and Intel through sysfs. A missing nvidia-smi is only an
// error when the kernel shows an NVIDIA card. NVIDIA cards seen in sysfs are never counted twice.
func Collect(ctx context.Context, src Sources, smiTimeout time.Duration) Result {
	var r Result
	var gpus []GPU
	drm, nvCards := ScanDRM(src.Sys)
	path, err := src.Look("nvidia-smi")
	switch {
	case err != nil:
		if nvCards > 0 {
			r.Errs = append(r.Errs, "an NVIDIA GPU is present but nvidia-smi was not found on PATH or in /usr/bin")
		}
	default:
		sctx, cancel := context.WithTimeout(ctx, smiTimeout)
		out, rerr := src.Run(sctx, path, "--query-gpu="+smiQuery, "--format=csv,noheader,nounits")
		timedOut := errors.Is(sctx.Err(), context.DeadlineExceeded)
		cancel()
		switch {
		case timedOut:
			r.Errs = append(r.Errs, fmt.Sprintf("nvidia-smi did not finish within %s", smiTimeout))
		case rerr != nil:
			r.Errs = append(r.Errs, "nvidia-smi failed: "+briefErr(rerr, out))
		default:
			parsed, perr := ParseNvidiaSMI(string(out))
			if perr != nil {
				r.Errs = append(r.Errs, perr.Error())
			}
			gpus = parsed
		}
	}
	gpus = append(gpus, drm...)
	r.Total = len(gpus)
	if len(gpus) > MaxGPUs {
		gpus = gpus[:MaxGPUs]
	}
	r.GPUs = gpus
	return r
}

func briefErr(err error, out []byte) string {
	msg := err.Error()
	if line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n"); line != "" {
		if len(line) > 120 {
			line = line[:120]
		}
		msg += ": " + strings.ToValidUTF8(line, "?")
	}
	return msg
}
