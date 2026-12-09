# GPU

GPU utilisation, memory, temperature and power for NVIDIA, AMD and Intel cards. It adds a dashboard panel, a GPUs section on the host overview, graphs, and an alert when a card runs hot. It only reads.

Needs host API 1.1.

Permissions:

- `hw.gpu`: lets the plugin open the NVIDIA and DRM device nodes. Plugins run with a private `/dev`; this permission opens only `/dev/nvidia*`, `/dev/nvidia-uvm` and `/dev/dri` (read-write, because `nvidia-smi` opens them that way) and keeps every other device closed. AMD and Intel readings come from `/sys`, which every plugin can read, but the permission is what lets `nvidia-smi` talk to the driver.
- `metrics.publish`: records the GPU series.
- `alerts.raise`: raises and resolves the overheating alert.

## How each vendor is read

| Vendor | Source | Values |
|---|---|---|
| NVIDIA | `nvidia-smi --query-gpu=index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw --format=csv,noheader,nounits`, run as a child with a 5 second timeout. Found on `PATH` or in `/usr/bin`, `/usr/local/bin`. | utilisation, memory, temperature, power. Values the card does not support (`[N/A]`, `[Not Supported]`) are left out. |
| AMD (vendor `0x1002`) | `/sys/class/drm/card*/device/gpu_busy_percent`, `mem_info_vram_used`, `mem_info_vram_total`, and in `device/hwmon/hwmon*/` the files `temp1_input` (millidegrees) and `power1_average` or `power1_input` (microwatts). | utilisation, memory, temperature, power, when the driver exposes them. |
| Intel (vendor `0x8086`) | `/sys/class/drm/card*/gt_cur_freq_mhz`. | clock frequency only. Utilisation is not available without perf, which the plugin does not use. |

The `nvidia-smi` binary comes with the NVIDIA driver; the plugin does not ship it. If it is missing on a machine with an NVIDIA card, or it fails, times out or prints something unreadable, the plugin status turns `degraded` with the reason and AMD and Intel cards are still read. A machine with no GPU is not an error: the status is `ok` with "no GPU found".

An NVIDIA card also appears in `/sys/class/drm`. Cards with vendor `0x10de` are skipped there so a card is never counted twice. Connector entries such as `card0-HDMI-A-1`, render nodes and other vendors are ignored.

## Settings

| Setting | Meaning |
|---|---|
| `interval` | Poll interval, default 15s, minimum 5s. |
| `temp_warn` | Alert at or above this temperature in degrees C. Default 85. |

## Series

At most 16 GPUs are tracked, each with at most 5 series, so the plugin stays under the host's limit of 200. If more are found, the page says so.

The index is the `nvidia-smi` index for NVIDIA cards (`0`, `1`), and the kernel card number with a vendor prefix for the others (`amd0`, `intel0`, from `card0`). It stays stable as long as the kernel numbers the cards the same way.

- `gpu.<idx>.util_pct`: NVIDIA and AMD.
- `gpu.<idx>.mem_pct`: used memory in percent, when the total is known.
- `gpu.<idx>.temp_c`
- `gpu.<idx>.power_w`
- `gpu.<idx>.freq_mhz`: Intel only.

A value a card does not report is not published.

## Alerts

| Key | When | Severity |
|---|---|---|
| `gpu.<idx>.hot` | Temperature at or above `temp_warn`. Resolves when it drops below `temp_warn` minus 5, or when the card is no longer found. | warning |

## Build

```
make plugins PLUGINS=gpu
```

## Permissions

<!-- trinetra:permissions -->
- `hw.gpu` (low): Reads GPU devices and vendor tools (nvidia-smi, rocm-smi, /dev/dri) to get utilisation, memory, temperature and power.
- `metrics.publish` (low): Publishes the GPU readings as metric series for graphs.
- `alerts.raise` (medium): Raises an alert when a GPU runs hotter than the configured temperature.
<!-- /trinetra:permissions -->
