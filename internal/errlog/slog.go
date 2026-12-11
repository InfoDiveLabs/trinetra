package errlog

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	keyComponent = "component"
	keyTmpl      = "tmpl"
	keyStamp     = "stamp"
	keyStack     = "stack"
	keyFrame     = "frame"

	defaultComponent = "daemon"
	stampLayout      = "2006/01/02 15:04:05 "
)

type handler struct {
	stderr io.Writer
	mu     *sync.Mutex
	j      *Journal
	attrs  []slog.Attr
	prefix string
}

// NewHandler returns a handler that writes each message to stderr and WARN and above to j.
func NewHandler(stderr io.Writer, j *Journal) slog.Handler {
	return &handler{stderr: stderr, mu: &sync.Mutex{}, j: j}
}

func (h *handler) Enabled(context.Context, slog.Level) bool { return true }

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	p := parse(r, h.attrs, h.prefix)
	line := r.Message + "\n"
	if p.stamp {
		line = time.Now().Format(stampLayout) + line
	}
	h.mu.Lock()
	_, err := io.WriteString(h.stderr, line)
	h.mu.Unlock()
	if rec, ok := p.record(r); ok {
		h.j.Write(rec)
	}
	return err
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(h.attrs[:len(h.attrs):len(h.attrs)], qualify(attrs, h.prefix)...)
	return &c
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.prefix = h.prefix + name + "."
	return &c
}

func qualify(attrs []slog.Attr, prefix string) []slog.Attr {
	if prefix == "" {
		return attrs
	}
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = slog.Attr{Key: prefix + a.Key, Value: a.Value}
	}
	return out
}

type parsed struct {
	component, tmpl, stack, frame string
	stamp, hasTmpl, hasFrame      bool
	fields                        map[string]string
}

func parse(r slog.Record, attrs []slog.Attr, prefix string) parsed {
	p := parsed{component: defaultComponent}
	set := func(a slog.Attr) bool {
		v := a.Value.Resolve()
		switch a.Key {
		case keyComponent:
			p.component = v.String()
		case keyTmpl:
			p.tmpl, p.hasTmpl = v.String(), true
		case keyStamp:
			p.stamp = v.Kind() == slog.KindBool && v.Bool()
		case keyStack:
			p.stack = v.String()
		case keyFrame:
			p.frame, p.hasFrame = v.String(), true
		default:
			if a.Key == "" {
				return true
			}
			if p.fields == nil {
				p.fields = map[string]string{}
			}
			p.fields[a.Key] = fmt.Sprint(v.Any())
		}
		return true
	}
	for _, a := range attrs {
		set(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		a.Key = prefix + a.Key
		return set(a)
	})
	return p
}

func (p parsed) record(r slog.Record) (Record, bool) {
	if r.Level < slog.LevelWarn {
		return Record{}, false
	}
	level := LevelWarn
	if r.Level >= slog.LevelError {
		level = LevelError
	}
	tmpl := p.tmpl
	if !p.hasTmpl {
		tmpl = Template(r.Message)
	}
	frame := p.frame
	if !p.hasFrame && r.PC != 0 {
		f, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
		frame = f.Function
	}
	rec := Record{
		Level:     level,
		Component: p.component,
		Msg:       r.Message,
		Fields:    p.fields,
		Stack:     p.stack,
		ErrID:     ErrID(p.component, tmpl, frame),
	}
	if !r.Time.IsZero() {
		rec.Time = r.Time.UTC().Format(time.RFC3339Nano)
	}
	return rec, true
}

// RecordFrom builds the journal record for r logged through a handler holding attrs; ok is false below WARN.
func RecordFrom(r slog.Record, attrs []slog.Attr) (Record, bool) {
	return parse(r, attrs, "").record(r)
}

// Setup makes the handler the slog default and routes the standard log package through it.
func Setup(stderr io.Writer, j *Journal) {
	Install(NewHandler(stderr, j))
}

// Install makes h the slog default and routes the standard log package through it as stamped stdlog lines.
func Install(h slog.Handler) {
	slog.SetDefault(slog.New(h))
	slog.SetLogLoggerLevel(slog.LevelWarn)
	log.SetOutput(stdWriter{h.WithAttrs([]slog.Attr{slog.String(keyComponent, "stdlog"), slog.Bool(keyStamp, true)})})
}

type stdWriter struct{ h slog.Handler }

func (w stdWriter) Write(b []byte) (int, error) {
	r := slog.NewRecord(time.Now(), slog.LevelWarn, strings.TrimSuffix(string(b), "\n"), 0)
	return len(b), w.h.Handle(context.Background(), r)
}

// Logger is a printf logger for one component whose format string is the error template.
type Logger struct {
	h         slog.Handler
	component string
	stamp     bool
	fields    []slog.Attr
}

// For returns a Logger for component on the slog default handler at the time of each call.
func For(component string) Logger {
	return Logger{component: component}
}

// NewLogger returns a Logger for component on h.
func NewLogger(h slog.Handler, component string) Logger {
	return Logger{h: h, component: component}
}

// Stamped returns l with the log date prefix on stderr.
func (l Logger) Stamped() Logger {
	l.stamp = true
	return l
}

// With returns l with a field added to its journal records.
func (l Logger) With(key, value string) Logger {
	l.fields = append(l.fields[:len(l.fields):len(l.fields)], slog.String(key, value))
	return l
}

// Handler returns the handler l logs through, carrying l's component, stamp and fields.
func (l Logger) Handler() slog.Handler {
	h := l.h
	if h == nil {
		h = slog.Default().Handler()
	}
	var attrs []slog.Attr
	if l.component != "" {
		attrs = append(attrs, slog.String(keyComponent, l.component))
	}
	if l.stamp {
		attrs = append(attrs, slog.Bool(keyStamp, true))
	}
	return h.WithAttrs(append(attrs, l.fields...))
}

// Infof logs to stderr only.
func (l Logger) Infof(format string, args ...any) {
	l.log(slog.LevelInfo, format, func() string { return fmt.Sprintf(format, args...) })
}

// Warnf logs to stderr and the journal at WARN.
func (l Logger) Warnf(format string, args ...any) {
	l.log(slog.LevelWarn, format, func() string { return fmt.Sprintf(format, args...) })
}

// Errorf logs to stderr and the journal at ERROR.
func (l Logger) Errorf(format string, args ...any) {
	l.log(slog.LevelError, format, func() string { return fmt.Sprintf(format, args...) })
}

// Panic logs a recovered panic with its stack; frame is the panicking function.
func (l Logger) Panic(v any, stack []byte, frame string) {
	extra := []slog.Attr{slog.String(keyStack, string(stack))}
	if frame != "" {
		extra = append(extra, slog.String(keyFrame, frame))
	}
	l.log(slog.LevelError, "panic", func() string { return "panic: " + fmt.Sprint(v) }, extra...)
}

func (l Logger) log(level slog.Level, tmpl string, msg func() string, extra ...slog.Attr) {
	h := l.h
	if h == nil {
		h = slog.Default().Handler()
	}
	ctx := context.Background()
	if !h.Enabled(ctx, level) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	r := slog.NewRecord(time.Now(), level, msg(), pcs[0])
	r.AddAttrs(slog.String(keyTmpl, tmpl))
	if l.component != "" {
		r.AddAttrs(slog.String(keyComponent, l.component))
	}
	if l.stamp {
		r.AddAttrs(slog.Bool(keyStamp, true))
	}
	r.AddAttrs(l.fields...)
	r.AddAttrs(extra...)
	_ = h.Handle(ctx, r)
}

type tlsNoise struct{ slog.Handler }

// DemoteTLSNoise returns h with net/http's "TLS handshake error" lines lowered to INFO, so they reach stderr only.
func DemoteTLSNoise(h slog.Handler) slog.Handler { return tlsNoise{h} }

func (h tlsNoise) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "http: TLS handshake error") {
		r.Level = slog.LevelInfo
	}
	return h.Handler.Handle(ctx, r)
}
