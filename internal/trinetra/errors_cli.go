package trinetra

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

const usageErrors = `usage:
  trinetra errors [--since 24h] [--component C] [--host H] [--json]
  trinetra errors show <err_id> [--json]`

const (
	errorsMsgCut    = 100
	errorsRecentMax = 5
	errorsTimeFmt   = "2006-01-02 15:04:05"
)

const errErrorsRefused = "trinetra errors: this control token may not read the error journal; it needs the daemon's admin token (run as root: sudo trinetra errors)"

type errorsReader interface {
	Groups(core.ErrorQuery) ([]core.ErrorGroup, error)
	Get(string) (core.ErrorDetail, error)
}

// errorsDialFn opens the daemon's error journal API (test seam).
var errorsDialFn = func() (core.ErrorsAPI, func(), error) {
	tok, tokErr := os.ReadFile(controlTokenPath())
	c, err := control.Dial(controlSocketPath(), strings.TrimSpace(string(tok)))
	switch {
	case err == nil:
		return c.Errors(), func() { c.Close() }, nil
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED):
		return nil, nil, errors.New("daemon not reachable")
	case errors.Is(err, os.ErrPermission):
		return nil, nil, errors.New("cannot open the control socket (run as root: sudo trinetra errors)")
	case tokErr != nil:
		return nil, nil, errors.New("cannot read the control token (run as root: sudo trinetra errors)")
	}
	return nil, nil, errors.New("the daemon rejected the control token")
}

type fileErrors struct{ dir string }

func (f fileErrors) Groups(q core.ErrorQuery) ([]core.ErrorGroup, error) {
	return errlog.Groups(f.dir, q)
}

func (f fileErrors) Get(id string) (core.ErrorDetail, error) {
	d, ok, err := errlog.Get(f.dir, id)
	if err == nil && !ok {
		err = core.ErrNotFound
	}
	return d, err
}

func cmdErrors(args []string) int {
	if len(args) > 0 && args[0] == "show" {
		return cmdErrorsShow(args[1:])
	}
	return cmdErrorsList(args)
}

func errorsUsage(msg string) int {
	if msg != "" {
		fmt.Fprintln(stderr, msg)
	}
	fmt.Fprintln(stderr, usageErrors)
	return 2
}

// parseSince parses a positive Go duration or a whole number of days such as 7d.
func parseSince(s string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days > 1<<20 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, err
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration %q must be positive", s)
	}
	return d, nil
}

// withErrors runs f on the daemon's journal API, or on the files under the state dir when the daemon does not answer.
func withErrors(f func(errorsReader) error) int {
	dir := errlog.Dir(stateDir)
	api, closeFn, err := errorsDialFn()
	if err != nil {
		fmt.Fprintf(stderr, "%v; reading %s\n", err, dir)
	} else {
		err = f(api)
		closeFn()
		switch {
		case err == nil:
			return 0
		case strings.Contains(err.Error(), "not permitted for this token"):
			fmt.Fprintln(stderr, errErrorsRefused)
			return 1
		case errors.Is(err, errErrorsShown):
			return 1
		}
		fmt.Fprintf(stderr, "daemon: %s; reading %s\n", termLine(err.Error()), dir)
	}
	err = f(fileErrors{dir})
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errErrorsShown):
	case errors.Is(err, os.ErrPermission):
		fmt.Fprintf(stderr, "cannot read the error journal: %v; run as root: sudo trinetra errors\n", err)
	default:
		fmt.Fprintf(stderr, "cannot read the error journal: %v\n", err)
	}
	return 1
}

var errErrorsShown = errors.New("reported")

func cmdErrorsList(args []string) int {
	fs := flag.NewFlagSet("errors", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	since := fs.String("since", "24h", "")
	component := fs.String("component", "", "")
	host := fs.String("host", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return errorsUsage(err.Error())
	}
	if fs.NArg() > 0 {
		return errorsUsage(fmt.Sprintf("unexpected argument %q", termLine(fs.Arg(0))))
	}
	d, err := parseSince(*since)
	if err != nil {
		return errorsUsage("invalid --since: " + termLine(err.Error()))
	}
	q := core.ErrorQuery{Since: time.Now().Add(-d), Component: *component, Host: *host}
	return withErrors(func(api errorsReader) error {
		gs, err := api.Groups(q)
		if err != nil {
			return err
		}
		if *asJSON {
			if gs == nil {
				gs = []core.ErrorGroup{}
			}
			return printJSON(gs)
		}
		if len(gs) == 0 {
			fmt.Fprintf(stdout, "no errors in the last %s\n", termLine(*since))
			return nil
		}
		printErrorGroups(stdout, gs)
		return nil
	})
}

func printErrorGroups(w io.Writer, gs []core.ErrorGroup) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ERR_ID\tLAST\tCOUNT\tCOMPONENT\tHOST\tMESSAGE")
	for _, g := range gs {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", termLine(g.ErrID), g.Last.Local().Format(errorsTimeFmt), g.Count,
			termLine(g.Component), hostsCell(g.Hosts), cutRunes(termLine(g.Msg), errorsMsgCut))
	}
	tw.Flush()
}

func hostsCell(hosts []string) string {
	switch len(hosts) {
	case 0:
		return "-"
	case 1:
		return termLine(hosts[0])
	}
	return fmt.Sprintf("%s +%d", termLine(hosts[0]), len(hosts)-1)
}

func cmdErrorsShow(args []string) int {
	var id string
	asJSON := false
	for _, a := range args {
		switch {
		case a == "--json" || a == "-json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			return errorsUsage(fmt.Sprintf("unknown flag %q", termLine(a)))
		case id != "":
			return errorsUsage(fmt.Sprintf("unexpected argument %q", termLine(a)))
		default:
			id = a
		}
	}
	if id == "" {
		return errorsUsage("errors show needs an err_id")
	}
	notFound := func() error {
		fmt.Fprintf(stderr, "no error with id %s\n", termLine(id))
		return errErrorsShown
	}
	return withErrors(func(api errorsReader) error {
		if !errIDRE.MatchString(id) {
			return notFound()
		}
		d, err := api.Get(id)
		if errors.Is(err, core.ErrNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(d)
		}
		printErrorDetail(stdout, d)
		return nil
	})
}

func printErrorDetail(w io.Writer, d core.ErrorDetail) {
	panicked := "no"
	if d.Panic {
		panicked = "yes"
	}
	hosts := make([]string, len(d.Hosts))
	for i, h := range d.Hosts {
		hosts[i] = termLine(h)
	}
	for _, kv := range [][2]string{
		{"err_id", termLine(d.ErrID)},
		{"component", termLine(d.Component)},
		{"level", termLine(d.Level)},
		{"count", strconv.Itoa(d.Count)},
		{"first", d.First.Local().Format(errorsTimeFmt)},
		{"last", d.Last.Local().Format(errorsTimeFmt)},
		{"hosts", strings.Join(hosts, ", ")},
		{"panic", panicked},
		{"message", termLine(d.Msg)},
	} {
		fmt.Fprintf(w, "%-10s %s\n", kv[0], kv[1])
	}
	if len(d.Latest.Fields) > 0 {
		fmt.Fprintln(w, "fields")
		keys := make([]string, 0, len(d.Latest.Fields))
		for k := range d.Latest.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  %s: %s\n", termLine(k), termLine(d.Latest.Fields[k]))
		}
	}
	if s := termBlock(d.Latest.Stack); s != "" {
		fmt.Fprintln(w, "stack")
		for _, l := range strings.Split(s, "\n") {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	if len(d.Recent) > 0 {
		fmt.Fprintln(w, "recent")
		for _, r := range d.Recent[:min(len(d.Recent), errorsRecentMax)] {
			at := termLine(r.Time)
			if t, err := time.Parse(time.RFC3339Nano, r.Time); err == nil {
				at = t.Local().Format(errorsTimeFmt)
			}
			fmt.Fprintf(w, "  %s  %s  x%d  %s\n", at, termLine(r.Host), r.Count, cutRunes(termLine(r.Msg), errorsMsgCut))
		}
	}
}

func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// termLine makes s safe to print on one terminal line.
func termLine(s string) string {
	return strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' {
			return ' '
		}
		return c
	}, errlog.Sanitize(s))
}

// termBlock makes s safe to print as lines on a terminal, keeping newlines and tabs.
func termBlock(s string) string {
	return strings.TrimRight(errlog.Sanitize(s), "\n")
}

// doctorErrors is the doctor's errors line for the journal under dir, with its size and fix hints.
func doctorErrors(dir string, now time.Time) (string, []string) {
	const restart = ", then sudo systemctl restart trinetra"
	var notes []string
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "0 in the last 24 h, 0 crash reports", []string{"journal: " + dir + " does not exist; the daemon creates it at start: sudo systemctl restart trinetra"}
	case err != nil:
		return "unreadable: " + err.Error(), nil
	case fi.Mode()&os.ModeSymlink != 0:
		notes = append(notes, dir+" is a symlink, so crash reports cannot be written; fix: sudo mv "+dir+" "+dir+".old"+restart)
		if fi, err = os.Stat(dir); err == nil && !fi.IsDir() {
			return "unreadable: " + dir + " is not a directory", notes
		}
	case !fi.IsDir():
		return "unreadable: " + dir + " is not a directory", []string{"fix: sudo mv " + dir + " " + dir + ".old" + restart}
	}
	unreadable := func(err error) (string, []string) {
		if errors.Is(err, os.ErrPermission) {
			notes = append(notes, "fix: run doctor as root: sudo trinetra doctor")
		}
		return "unreadable: " + err.Error(), notes
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return unreadable(err)
	}
	var size int64
	files := 0
	for _, p := range errlog.Files(dir) {
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			size += st.Size()
			files++
		}
	}
	noun := "files"
	if files == 1 {
		noun = "file"
	}
	notes = append([]string{fmt.Sprintf("journal: %s, %s in %d %s", dir, binarySize(size), files, noun)}, notes...)
	if m := fi.Mode().Perm(); m != 0o700 {
		notes = append(notes, fmt.Sprintf("%s has mode %04o, want 0700; fix: sudo chmod 700 %s", dir, m, dir))
	}
	loose := 0
	for _, e := range ents {
		if st, err := e.Info(); err == nil && st.Mode().IsRegular() && st.Mode().Perm() != 0o600 {
			loose++
		}
	}
	if loose > 0 {
		what := "files under " + dir + " are"
		if loose == 1 {
			what = "file under " + dir + " is"
		}
		notes = append(notes, fmt.Sprintf("%d %s not mode 0600; fix: sudo find %s -type f -exec chmod 600 {} +", loose, what, dir))
	}
	n, err := errlog.Summary(dir, now.Add(-24*time.Hour))
	if err != nil {
		return unreadable(err)
	}
	crashes, err := errlog.Crashes(dir)
	if err != nil {
		return unreadable(err)
	}
	line := fmt.Sprintf("%d in the last 24 h, %d crash report", n, len(crashes))
	if len(crashes) != 1 {
		line += "s"
	}
	for _, c := range crashes {
		if t, err := time.Parse(time.RFC3339Nano, c.Time); err == nil {
			line += " (latest " + t.UTC().Truncate(time.Second).Format(time.RFC3339) + ")"
			break
		}
	}
	return line, notes
}
