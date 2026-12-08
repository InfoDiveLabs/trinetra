package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"testing/fstest"
	"time"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestParseNvidiaOneGPU(t *testing.T) {
	gs, err := ParseNvidiaSMI(fixture(t, "nvidia_1gpu.csv"))
	if err != nil || len(gs) != 1 {
		t.Fatalf("gpus=%v err=%v", gs, err)
	}
	g := gs[0]
	if g.ID != "0" || g.Vendor != "nvidia" || g.Name != "NVIDIA GeForce RTX 3090" {
		t.Fatalf("gpu = %+v", g)
	}
	want := map[string]float64{"gpu.0.util_pct": 23, "gpu.0.mem_pct": 1024.0 / 24576 * 100, "gpu.0.temp_c": 41, "gpu.0.power_w": 105.43}
	got := g.Series()
	if len(got) != len(want) {
		t.Fatalf("series = %v", got)
	}
	for k, v := range want {
		if d := got[k] - v; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestParseNvidiaNotAvailableValues(t *testing.T) {
	gs, err := ParseNvidiaSMI(fixture(t, "nvidia_2gpu_na.csv"))
	if err != nil || len(gs) != 3 {
		t.Fatalf("gpus=%v err=%v", gs, err)
	}
	s1 := gs[1].Series()
	if _, ok := s1["gpu.1.power_w"]; ok || len(s1) != 3 {
		t.Errorf("gpu 1 series = %v, want no power_w", s1)
	}
	if v, ok := s1["gpu.1.util_pct"]; !ok || v != 0 {
		t.Errorf("util 0 must be kept: %v", s1)
	}
	if s2 := gs[2].Series(); len(s2) != 0 {
		t.Errorf("gpu 2 series = %v, want none", s2)
	}
}

func TestParseNvidiaEmptyAndGarbage(t *testing.T) {
	for _, in := range []string{"", "\n\n  \n", fixture(t, "nvidia_nodevices.txt")} {
		gs, err := ParseNvidiaSMI(in)
		if err != nil || len(gs) != 0 {
			t.Errorf("%q: gpus=%v err=%v", in, gs, err)
		}
	}
	for _, in := range []string{fixture(t, "nvidia_garbage.txt"), "\x00\xff\xfe,,,,", "a,b,c", "x, y, 1, 2, 3, 4, 5\n", "0, name, 1, 2"} {
		gs, err := ParseNvidiaSMI(in)
		if err == nil || len(gs) != 0 {
			t.Errorf("%q: gpus=%v err=%v, want error", in, gs, err)
		}
	}
	gs, err := ParseNvidiaSMI("junk\n" + fixture(t, "nvidia_1gpu.csv"))
	if err != nil || len(gs) != 1 {
		t.Errorf("one bad line among good: gpus=%v err=%v", gs, err)
	}
	if _, err := ParseNvidiaSMI("0, n, -5, 1, 0, 1e999, nan"); err != nil {
		t.Errorf("odd numbers must not error: %v", err)
	}
}

func amdTree() fstest.MapFS {
	return fstest.MapFS{
		"class/drm/card0/device/vendor":                      file("0x1002\n"),
		"class/drm/card0/device/gpu_busy_percent":            file("37\n"),
		"class/drm/card0/device/mem_info_vram_used":          file("2147483648\n"),
		"class/drm/card0/device/mem_info_vram_total":         file("8589934592\n"),
		"class/drm/card0/device/product_name":                file("Radeon RX 6600\n"),
		"class/drm/card0/device/hwmon/hwmon3/temp1_input":    file("64000\n"),
		"class/drm/card0/device/hwmon/hwmon3/power1_average": file("52000000\n"),
		"class/drm/card0-HDMI-A-1/status":                    file("connected\n"),
		"class/drm/card0-DP-1/device/vendor":                 file("0x1002\n"),
		"class/drm/renderD128/device/vendor":                 file("0x1002\n"),
		"class/drm/version":                                  file("x"),
	}
}

func TestScanDRMAMD(t *testing.T) {
	gs, nv := ScanDRM(amdTree())
	if nv != 0 || len(gs) != 1 {
		t.Fatalf("gpus=%v nvidia=%d", gs, nv)
	}
	g := gs[0]
	if g.ID != "amd0" || g.Vendor != "amd" || g.Name != "Radeon RX 6600" {
		t.Fatalf("gpu = %+v", g)
	}
	s := g.Series()
	want := map[string]float64{"gpu.amd0.util_pct": 37, "gpu.amd0.mem_pct": 25, "gpu.amd0.temp_c": 64, "gpu.amd0.power_w": 52}
	if len(s) != len(want) {
		t.Fatalf("series = %v", s)
	}
	for k, v := range want {
		if s[k] != v {
			t.Errorf("%s = %v, want %v", k, s[k], v)
		}
	}
}

func TestScanDRMAMDMissingAndBadFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"class/drm/card1/device/vendor":              file("0x1002\n"),
		"class/drm/card1/device/gpu_busy_percent":    file("garbage\n"),
		"class/drm/card1/device/mem_info_vram_total": file("0\n"),
		"class/drm/card1/device/mem_info_vram_used":  file("5\n"),
	}
	gs, _ := ScanDRM(fsys)
	if len(gs) != 1 || gs[0].ID != "amd1" || len(gs[0].Series()) != 0 {
		t.Fatalf("gpus = %+v", gs)
	}
	if gs[0].Name == "" {
		t.Error("name must have a fallback")
	}
}

func TestScanDRMIntelAndNvidia(t *testing.T) {
	fsys := fstest.MapFS{
		"class/drm/card0/device/vendor":   file("0x8086\n"),
		"class/drm/card0/gt_cur_freq_mhz": file("350\n"),
		"class/drm/card1/device/vendor":   file("0x10de\n"),
		"class/drm/card2/device/vendor":   file("0x1af4\n"),
	}
	gs, nv := ScanDRM(fsys)
	if nv != 1 || len(gs) != 1 {
		t.Fatalf("gpus=%+v nvidia=%d", gs, nv)
	}
	g := gs[0]
	s := g.Series()
	if g.ID != "intel0" || g.Vendor != "intel" || len(s) != 1 || s["gpu.intel0.freq_mhz"] != 350 {
		t.Fatalf("gpu=%+v series=%v", g, s)
	}
}

func TestScanDRMEmpty(t *testing.T) {
	for _, f := range []fstest.MapFS{nil, {}, {"class/drm/version": file("x")}} {
		gs, nv := ScanDRM(f)
		if len(gs) != 0 || nv != 0 {
			t.Errorf("gpus=%v nvidia=%d", gs, nv)
		}
	}
}

type fakeSrc struct {
	look   func(string) (string, error)
	run    func(ctx context.Context, path string, args ...string) ([]byte, error)
	sys    fstest.MapFS
	called int
}

func (f *fakeSrc) sources() Sources {
	return Sources{
		Look: f.look,
		Run: func(ctx context.Context, path string, args ...string) ([]byte, error) {
			f.called++
			return f.run(ctx, path, args...)
		},
		Sys: f.sys,
	}
}

func missingSMI(string) (string, error) { return "", errors.New("not found") }

func okSMI(out string) *fakeSrc {
	return &fakeSrc{
		look: func(string) (string, error) { return "/usr/bin/nvidia-smi", nil },
		run:  func(context.Context, string, ...string) ([]byte, error) { return []byte(out), nil },
	}
}

func TestCollectNoGPU(t *testing.T) {
	f := &fakeSrc{look: missingSMI, sys: fstest.MapFS{}}
	r := Collect(context.Background(), f.sources(), time.Second)
	if len(r.GPUs) != 0 || len(r.Errs) != 0 || f.called != 0 {
		t.Fatalf("result = %+v called=%d", r, f.called)
	}
}

func TestCollectNvidiaSkipsDRMDuplicate(t *testing.T) {
	f := okSMI(fixture(t, "nvidia_1gpu.csv"))
	f.sys = fstest.MapFS{
		"class/drm/card0/device/vendor": file("0x10de\n"),
		"class/drm/card1/device/vendor": file("0x1002\n"),
	}
	r := Collect(context.Background(), f.sources(), time.Second)
	if len(r.Errs) != 0 || len(r.GPUs) != 2 || r.GPUs[0].ID != "0" || r.GPUs[1].ID != "amd1" {
		t.Fatalf("result = %+v", r)
	}
}

func TestCollectNvidiaCardWithoutSMI(t *testing.T) {
	f := &fakeSrc{look: missingSMI, sys: fstest.MapFS{"class/drm/card0/device/vendor": file("0x10de\n")}}
	r := Collect(context.Background(), f.sources(), time.Second)
	if len(r.GPUs) != 0 || len(r.Errs) != 1 {
		t.Fatalf("result = %+v", r)
	}
}

func TestCollectExecFailureAndGarbage(t *testing.T) {
	f := okSMI("")
	f.run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("Failed to initialize NVML"), errors.New("exit status 9")
	}
	r := Collect(context.Background(), f.sources(), time.Second)
	if len(r.Errs) != 1 || len(r.GPUs) != 0 {
		t.Fatalf("result = %+v", r)
	}
	g := okSMI(fixture(t, "nvidia_garbage.txt"))
	r = Collect(context.Background(), g.sources(), time.Second)
	if len(r.Errs) != 1 || len(r.GPUs) != 0 {
		t.Fatalf("garbage result = %+v", r)
	}
}

func TestCollectTimeout(t *testing.T) {
	f := okSMI("")
	f.run = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	start := time.Now()
	r := Collect(context.Background(), f.sources(), 50*time.Millisecond)
	if len(r.Errs) != 1 || time.Since(start) > 2*time.Second {
		t.Fatalf("result = %+v after %v", r, time.Since(start))
	}
}

func TestCollectCapsAtMaxGPUs(t *testing.T) {
	sys := fstest.MapFS{}
	for i := 0; i < 20; i++ {
		sys["class/drm/card"+strconv.Itoa(i)+"/device/vendor"] = file("0x1002\n")
		sys["class/drm/card"+strconv.Itoa(i)+"/device/gpu_busy_percent"] = file("1\n")
	}
	f := &fakeSrc{look: missingSMI, sys: sys}
	r := Collect(context.Background(), f.sources(), time.Second)
	if len(r.GPUs) != MaxGPUs || r.Total != 20 {
		t.Fatalf("gpus=%d total=%d", len(r.GPUs), r.Total)
	}
	n := 0
	for _, g := range r.GPUs {
		n += len(g.Series())
	}
	if n > 200 {
		t.Fatalf("series = %d", n)
	}
}
