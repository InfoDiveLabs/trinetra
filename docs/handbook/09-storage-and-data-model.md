# Storage and the data model

Everything trinetra knows about your server ends up on disk in one of three
shapes. This chapter is about telling them apart, because the shape a datapoint
lives in is not an implementation detail you can ignore. It is the single most
useful thing to know when you go looking for an answer, and it decides three
different questions for you at once:

- Is this a value with **history** you can scan back through time?
- Is it a live read of **right now**, gone the moment it is overwritten?
- Or is it a discrete **thing that happened**, a record of an event?

Get the shape right and the tool to reach it follows immediately. Queryable
history comes out of `trinetra dump`. The live picture comes out of
`trinetra status`. Events come out of `trinetra alerts`. Guess the shape
wrong and you will hunt for CPU load in the event log, or expect a container's
network throughput to have a history it was never given.

The three shapes are:

1. **Time-series** under `/var/lib/trinetra/ts/`, the tsfile store: bounded,
   low-cardinality numeric metrics sampled on a fixed cadence.
2. **The live snapshot**, `status.json`, rewritten on every fast tick: the full
   in-memory view of "now", including fields that are refreshed constantly but
   never kept as history.
3. **The event log**: `alertlog.jsonl` for alert notifications, and
   `ts/events.tsd` for downtime events (see [Downtime and
   liveness](07-downtime-and-liveness.md)).

Each shape has one command that reads it:

```mermaid
graph TD
  subgraph shapes[Three data shapes]
    ts[Time-series<br/>ts/ tsfile store]
    snap[Live snapshot<br/>status.json]
    ev[Event log<br/>alertlog.jsonl and ts/events.tsd]
  end
  dump[trinetra dump] --> ts
  status[trinetra status] --> snap
  alerts[trinetra alerts] --> ev
```

The rest of this chapter takes them one at a time, then closes with the full
on-disk layout so you can see how the pieces sit together.

## 1. Time-series: the queryable history

Time-series is the shape for numbers that change continuously and that you want
to look back on. CPU usage over the last day, memory pressure overnight, how
full a disk was getting last week. These are values you sample on a regular
cadence and keep, so that later you can scan a range of time and see the shape
of it.

The design rule that keeps this store fast and small is deliberate and worth
stating up front: **only bounded, low-cardinality numeric metrics get a
series.** A handful of system-wide gauges, one series per real filesystem, one
per running container, one per network interface. What is explicitly kept out
is anything whose count can grow without limit, like a per-process series or a
per-container network series. Those live in the snapshot instead (shape #2).
Unbounded cardinality is exactly what a time-series store handles badly, so
trinetra simply refuses to create it.

### The complete list of series

There is a fixed, knowable set of series. Discovery adds one per disk, per
container, per interface, and per SMART device it finds, but the *kinds* are
these and only these:

| Series id | Tier | Notes |
| --- | --- | --- |
| `cpu`, `mem`, `swap` | fast | percent utilisation |
| `load1`, `load5`, `load15` | fast | load averages |
| `temp` | fast | temperature |
| `disk:<mount>` | slow | one per discovered filesystem |
| `docker:<name>:cpu`, `docker:<name>:mem` | slow | one pair per running container, opt-in via `collect.container_stats` (default on) |
| `net:<iface>:rx`, `net:<iface>:tx` | slow | bytes/sec per interface, opt-in via `collect.net_throughput` (default on) |
| `smart:<dev>:temp` | slow | one per SMART device that reports a temperature, opt-in via `collect.smart_attrs` (default on) |

The **fast tier** is sampled every `fast_interval`. The **slow tier** is
sampled on the slower cadence, which is why the more expensive collectors
(disks, containers, interfaces, SMART) live there. The opt-in series are all
opt-out in practice, since each of those `collect.*` toggles defaults to on;
turning one off simply stops the matching series from being written.

One wrinkle worth knowing: the `net:<iface>` series are empty until the second
slow tick. A rate needs a prior sample to diff against, so the very first tick
has nothing to compute a per-second figure from and writes nothing.

That is the whole list. Per-container network I/O, the systemd unit inventory,
and the process table are deliberately *not* here. They are refreshed live but
never given a series, precisely because their cardinality is unbounded. They
belong to shape #2.

### The metric id is the address

Every series is addressed by a stable string id: `cpu`, `mem`, `disk:/`,
`docker:web:cpu`, and so on. That id maps one-to-one to a file on disk, and it
is the same key the anomaly engine (see [Alerting and notification
channels](06-alerting-and-channels.md)) uses internally. This is why a newly
discovered disk or a newly started container gets its own series automatically
with no code change: a new metric is simply a new id, which is simply a new
file.

### On-disk format: the tsfile store

The default backend is called `tsfile`, and it is a columnar, per-series,
append-only binary store. One file per series, per resolution:

```
/var/lib/trinetra/ts/
  raw/cpu.tsd   raw/mem.tsd   raw/swap.tsd   raw/load1.tsd ...
  1m/cpu.tsd    1m/mem.tsd    ...
  events.tsd
```

Because a series is just a file, adding a new metric never changes the format
and never triggers a schema migration. That is the main win over a single
fixed-column table, where adding one column would rewrite the shape of every
record.

Each file starts with a fixed 16-byte, self-describing header, followed by
fixed-width records:

```
Header (16 bytes):
  magic       [4]byte    "SWTS"
  version     uint16     format version; readers switch on this
  recordLen   uint16     bytes per record; lets a reader skip records it can't size
  resolution  uint32     seconds per point (0 = raw / irregular)
  reserved    [4]byte
Records (append-only, sorted by timestamp):
  ts    int64     unix seconds
  min   float64
  avg   float64
  max   float64   (for raw points, min = avg = max = the sampled value)
```

The header being self-describing is what makes the format future-safe. A reader
checks the `magic` to confirm it is looking at a tsfile at all, switches on
`version` to know the layout, and uses `recordLen` to walk records even if a
newer writer added fields it does not understand. The magic doubles as a
corruption guard: a file that does not start with `SWTS` is rejected rather than
misread.

Three properties fall out of the fixed-width layout:

- **Range scans binary-search by time.** Because every record is exactly
  `recordLen` bytes and records are sorted by timestamp, finding the start of a
  time range is an O(log n) seek to a computed offset, not a full-file parse.
  You scan only the window you asked for.
- **Appends are O(1).** Writing a sample is a seek to the end of the file and a
  single record write. No rewrite, no compaction on the hot path.
- **Reads tolerate a torn final record.** If the daemon was killed mid-write,
  the last record may be shorter than `recordLen`. A read that finds fewer than
  `recordLen` trailing bytes ignores them rather than failing. The rest of the
  file is still perfectly good.

### Resolutions, downsampling, and retention

Raw samples are not kept forever, because at fast-tier cadence they would pile
up quickly. There are two resolutions in play:

- **`raw`** holds every sampled point, at full cadence.
- **`1m`** holds a one-minute rollup, storing the min, avg, and max over each
  minute. This is why every record carries all three numbers even though a raw
  point sets them equal.

On the slow tick a downsampler rolls recent raw points up into the `1m` series.
Retention is then applied per resolution, governed by two config keys (see
[Configuration](04-configuration.md)):

| Key | Default | Governs |
| --- | --- | --- |
| `storage.raw_retention` | `48h` | how long raw-resolution points are kept, fast- and slow-tier alike |
| `storage.rollup_retention` | `720h` (30 days) | how long 1-minute rollups (and downtime events) are kept |

Because retention is per-resolution, extending how far back your history goes is
a config change, not a redesign. And because a query picks the coarsest
resolution that satisfies the requested range, asking for a longer window does
not mean scanning more raw data than you need.

### Querying a series

You read history with `trinetra dump`:

```bash
trinetra dump --metric cpu
trinetra dump --metric disk:/ --since 24h
trinetra dump --metric mem --since 168h --res 1m --format csv
```

The flags are:

- `--metric <id>` the series to export, using the ids from the table above.
- `--since <dur>` how far back to scan, a Go duration (for example `24h`,
  `168h`); day and week units like `7d` are not accepted.
- `--res raw|1m` which resolution to read; omit it and the store chooses.
- `--format csv|json` the output shape, for piping into a spreadsheet or a
  graphing tool.

This export command is what keeps a binary store human-inspectable. You lose the
ability to `cat` a `.tsd` file directly, but you gain a clean CSV or JSON stream
of any series on demand.

### The store is behind an interface

All of the above is the *default* backend, not a hard-wired assumption. Every
caller in the daemon talks to a `SampleStore` interface, never to a file format
directly:

```go
type SampleStore interface {
    Append(ts int64, m MetricSet) error
    Query(metric string, from, to int64, res Resolution) ([]Point, error)
    AppendEvent(DownEvent) error
    Events(from, to int64) ([]DownEvent, error)
    Prune(now int64) error
    Close() error
}
```

The `tsfile` backend described here is the default and the only one meant for
production. A `memory` backend also exists, used mainly by tests, and is
non-persistent. Selecting it is a matter of `storage.backend`. The point of the
seam is that a future SQLite or remote-TSDB backend could drop in behind the
same interface without the daemon, the handlers, or the digests noticing.

## 2. The live snapshot: a read of "now"

The second shape is a single JSON document, `status.json`, rewritten in full on
every fast tick. It is the daemon's complete in-memory `Snapshot` serialised to
disk. Both `trinetra status` and a plain `cat /var/lib/trinetra/status.json`
read this one file.

The snapshot carries the current value of every series from shape #1, so you can
see the live numbers without querying history. But its real reason to exist is
everything it holds that is *not* a series: fields that are refreshed on each
tick and then thrown away, never accumulated into history. This is where all the
unbounded-cardinality state lives, exactly the state the time-series store
refuses to keep.

What the snapshot carries beyond the live series values:

- **Services.** The full systemd unit inventory (name, load, active, sub, and
  description for every unit), opt-in via `collect.services` (default on).
  Separately, `failed_units`, the alerting-only list of units currently in the
  `failed` state, is always collected regardless of that toggle.
- **Processes.** A process overview: total, running, sleeping, and zombie
  counts, plus a bounded top-N (by CPU, falling back to memory on the very
  first tick) of pid, name, state, cpu%, memory, and thread count. Opt-in via
  `collect.processes` (default on).
- **Container state and stats.** `containers` maps each container name to its
  state and is always collected once Docker is reachable. `container_stats`
  adds per-container cpu%, memory, *and* network rx/tx, opt-in via
  `collect.container_stats`. Note the asymmetry: the per-container **network**
  figures are snapshot-only. Unlike cpu and mem, they are never fed into a
  series. This is the concrete case of the cardinality rule in action.
- **Network rates.** `net_rates`, the same per-interface rx/tx bytes/sec that
  also feeds the `net:<iface>` series.
- **Disk detail.** Per-mount device path, filesystem type, inode-usage percent,
  free and total bytes, and, once enough `disk:<mount>` history exists, a linear
  fill-rate projection of how many days until the mount is full. Always
  collected, no toggle.
- **SMART health and attributes.** `smart_health` maps each device to PASSED,
  FAILED, or UNKNOWN and is always collected. `smart_attrs` adds per-device
  temperature, wear percent, and reallocated-sector counts, opt-in via
  `collect.smart_attrs`.

### A gotcha for anyone parsing status.json directly

The nested per-entity types in the snapshot (container stats, interface rates,
disk detail, SMART attributes, unit info, the process snapshot) do not carry
explicit `json` struct tags. As a result their keys in the raw file are the Go
field names *verbatim*, not the lower-snake-case names you might expect from the
top-level fields.

Concretely, a container's CPU percentage is at `container_stats.<name>.CPUPct`,
not `container_stats.<name>.cpu_pct`. If you are consuming `status.json`
programmatically rather than through the CLI or Telegram, keep this in mind and
read the field names off the Go types in `internal/trinetra/status.go` (and
the collectors in `docker.go`, `net.go`, `proc.go`, and `discover.go`) rather
than guessing. Reading it through `trinetra status` sidesteps the issue
entirely.

## 3. The event log: things that happened

The third shape is for discrete events, records of a thing occurring at a moment
in time, as opposed to a sampled value or a live reading. There are two event
streams.

**`alertlog.jsonl`** is an append-only JSON-lines file recording every alert
transition the daemon has raised: every fire and every recover, written the
instant the transition happens, by every anomaly check, the boot report, and
the daily and weekly digests. Delivery itself is asynchronous (see [Alert
history](06-alerting-and-channels.md#alert-history)), so an entry here is not
a delivery receipt, just a record that the alert happened; per-channel
outcomes are appended separately to `alertlog-deliveries.jsonl` and merged in
on read. It is pruned to roughly 30 days on each slow tick. Read it with
`trinetra alerts` rather than parsing the file, which prints the currently
active alerts followed by recent history.

**`ts/events.tsd`** holds downtime events, specifically `power_down` and
`net_down`. These are event-shaped, not sampled values, but they live *inside*
the tsfile store rather than in a separate JSONL file. The reason is pragmatic:
by living in the tsfile store they share its retention and downsampling
machinery, kept for the `rollup_retention` window (720h by default) exactly like
the 1-minute series. It is the one case where an event and a time-series share a
home.

## The error journal: what went wrong inside Trinetra

Beside the three shapes about your server, Trinetra keeps one record of its own
failures: the **error journal** under `/var/lib/trinetra/errors/`. Every
warning and error the daemon, `trinetra-web`, the plugin brokers, the plugins
and (on a fleet master) the children log, and every panic, lands here. Read it
with `trinetra errors` or the admin Errors page rather than parsing the file
(see [Operations: Troubleshooting](10-operations.md#reading-errors)).

- **Files.** The directory is `0700` and every file in it `0600`, owned by the
  daemon's user. `journal.jsonl` is the live file. When the next line would take
  it past 8 MiB it is rotated: `.2` becomes `.3`, `.1` becomes `.2`, the live
  file becomes `.1`, so at most 32 MiB is kept and the oldest file is dropped.
  The directory also holds up to 10 crash reports (`crash-<time>.json`) and two
  crash-output files, `crash-output-trinetra.txt` and
  `crash-output-trinetra-web.txt`, which are empty unless a process crashed (see
  [Crash reports](10-operations.md#crash-reports)).
- **Only `WARN` and `ERROR`.** Info lines stay on stderr and in the systemd
  journal. The text on stderr is unchanged; the journal is a second copy with
  structure.
- **One writer.** The daemon is the only process that writes the journal.
  `trinetra-web`, plugins and fleet children send their records to it. A write
  never blocks the code that logged: records go through a queue of 1,024, and
  when it is full they are dropped and counted in a `journal: N records dropped`
  record. A full or read-only disk prints one line to stderr and the daemon
  carries on; writes resume when space returns.

Each line is one JSON record:

| Field | Meaning |
|---|---|
| `time` | When it happened, RFC 3339 in UTC. |
| `level` | `WARN` or `ERROR`. |
| `component` | Who logged it: `daemon`, `config`, `notifier`, `collector`, `control`, `fleet`, `rollout`, `web`, `plugins`, `registry`, `plugin:<id>`, `broker:<permission>` and so on. |
| `err_id` | 12 hex characters naming the error, the same every time it happens (see below). |
| `msg` | The message, at most 2,048 bytes. |
| `fields` | Up to 24 key and value strings (keys at most 64 bytes, values at most 4,096). Command output is kept only under keys ending `_tail`, a command line only under `argv`. |
| `stack` | A goroutine stack for a panic, at most 16 KiB. |
| `host` | The host it happened on. On a fleet master, a child's records carry the node's name. |
| `version` | The Trinetra version that wrote it. |
| `count` | How many occurrences this line stands for (see folding). |

**`err_id` and folding.** The id is a hash of the component, the message with
its numbers and long hex runs blanked out, and the function that logged it, so
`send failed after 3 tries` and `send failed after 5 tries` from the same
place share an id. The first occurrence of an id on a host is written at once with `count`
1. Repeats within the next 60 seconds are only counted, and when the window
closes one more line is written with `count` set to the number of repeats. A
component that fails in a loop therefore writes at most two lines a minute.
Readers add up `count`. A broken or hand-edited line (a crash mid-write, a
binary blob, a line over 256 KiB) is skipped by every reader.

**Redaction.** Every record, the daemon's own log lines included, is put through
a secret redactor as it is written: its message, stack and field values, and
any field whose name says it holds a secret (`password`, `token`, `api_key` and
the like). Stderr and journald still get the unredacted line. Records from
plugins, `trinetra-web`, fleet children, brokers and crash reports are redacted
once more where they come in. Long hex strings look like secrets to the
redactor, so ids such as container and node ids in a message show as
`[redacted]`; the `node_id` and `origin_err_id` fields are kept. The redactor
knows common token and credential shapes (GitHub, GitLab, Slack, AWS, Google and Telegram tokens,
JWTs, PEM blocks, `Authorization` and cookie headers, `user:password@` in URLs,
`password=` and similar keys, and long random-looking strings) and replaces
them with `[redacted]`. It is best effort: a secret with no recognisable shape
or name, or one a writer split across two fields, can survive. Treat the journal
like the rest of `/var/lib/trinetra`: root-only data that may hold host names,
paths and, rarely, a secret.

## The on-disk layout

Putting it all together, here is what lives under `/var/lib/trinetra`:

```
/var/lib/trinetra/
  status.json           the live snapshot; check this first (shape #2)
  heartbeat             last-alive unix timestamp, rewritten every heartbeat_interval
  ts/                   the tsfile store (shapes #1 and part of #3)
    raw/<metric>.tsd    raw samples per series, binary (storage.raw_retention, 48h)
    1m/<metric>.tsd     1-minute min/avg/max rollups (storage.rollup_retention, 720h/30d)
    events.tsd          downtime events: power_down / net_down (rollup_retention window)
  baseline.json         rolling per-metric mean/stddev for the anomaly engine
  alerts.json           active-alert state (fire-once + recovery dedup)
  alertlog.jsonl        alert notification history (shape #3), pruned to ~30d
  alertlog-deliveries.jsonl  per-channel delivery outcomes, appended, pruned with the log
  errors/               the error journal and crash reports, 0700
    journal.jsonl       WARN and ERROR records, rotated at 8 MiB to .1, .2 and .3
    crash-*.json        crash reports, the newest 10
    crash-output-trinetra.txt      the Go runtime's fatal output for the daemon (empty unless it crashed)
    crash-output-trinetra-web.txt  the same for trinetra-web
  outbox-errors/        fleet children only: journal records waiting for the master, 4 MiB at most
```

A note on the `<metric>` filenames: the metric id is used directly as the
filename, with any byte that is not filesystem-safe percent-encoded. So the
`disk:/` series lands at `ts/raw/disk%3A%2F.tsd`. You should not need to know
this in practice, because `trinetra dump --metric disk:/` reads it for you.
Reach for the CLI rather than the raw files, and the encoding stays invisible.

Read this layout back through the lens of the three shapes and it tells its own
story. `status.json` is the live now. Everything under `ts/` and the
`alertlog.jsonl` beside it is history and events, one queryable through `dump`,
the other through `alerts`. The small mutable state files (`baseline.json`,
`alerts.json`) stay as plain JSON on purpose: they are tiny, read and written
whole, and there is no reason to binary-encode something you want to be able to
inspect by eye.

---

[Previous: The web UI](08-web-ui.md) | [Handbook index](README.md) | [Next: Operations](10-operations.md)
