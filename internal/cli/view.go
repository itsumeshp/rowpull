package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// view reports what happens. In a pipe or in CI it writes stable plain lines at
// once. On a terminal it collects warnings and shows them below the result, where
// they are read, and it keeps details for --verbose.
type view struct {
	ui      *ui.UI // Nil without a terminal.
	stderr  io.Writer
	verbose bool
	lines   []ui.Line
}

func newView(env Env, verbose bool) *view {
	return &view{ui: env.UI, stderr: env.Stderr, verbose: verbose}
}

// warn reports something that matters for the result. The plain text is for logs,
// the short one for people.
func (v *view) warn(plain, short string) {
	if v.ui == nil {
		logf(v.stderr, "%s", plain)
		return
	}
	v.lines = append(v.lines, v.marked(ui.Warn, "!", short)...)
}

// note reports a detail that a person only needs when asking for it.
func (v *view) note(plain string) {
	if v.ui == nil {
		logf(v.stderr, "%s", plain)
	} else if v.verbose {
		v.lines = append(v.lines, v.marked(ui.Dim, "-", strings.TrimPrefix(plain, "note: "))...)
	}
}

// aside is a quiet sentence that is always shown.
func (v *view) aside(text string) {
	v.lines = append(v.lines, v.marked(ui.Dim, " ", text)...)
}

func (v *view) marked(style ui.Style, mark, text string) []ui.Line {
	columns, _ := v.ui.Size()
	var out []ui.Line
	for i, part := range ui.Wrap(text, columns-6) {
		if i > 0 {
			mark = " "
		}
		out = append(out, ui.Line{{Style: style, Text: "  " + mark + " "}, {Text: part}})
	}
	return out
}

// flush shows what was collected.
func (v *view) flush() {
	if v.ui != nil && len(v.lines) > 0 {
		v.ui.Print(append([]ui.Line{nil}, v.lines...)...)
	}
	v.lines = nil
}

// busy shows progress on a terminal. The returned function ends it.
func (v *view) busy(text string) func() {
	if v.ui == nil {
		return func() {}
	}
	return v.ui.Busy(text)
}

// header names the tool, the database and the record.
func header(cfg settings) []ui.Line {
	what := cfg.seed.Table + " " + cfg.seed.Raw
	if cfg.seed.Table == "" {
		what = "all tables"
	}
	line := ui.Line{{Style: ui.Good, Text: "  ROWPULL"}, {Text: "   "}}
	if dsn, err := mysql.ParseDSN(cfg.dsn); err == nil && dsn.DBName != "" {
		line = line.Add(ui.Plain, dsn.DBName).Add(ui.Dim, " → ")
	}
	return []ui.Line{nil, line.Add(ui.Bold, what)}
}

// stop is an error with a friendly form for the terminal: what happened, why, and
// the command to run next. The plain error is for everybody else.
type stop struct {
	what, why string
	example   string // A command that does not have to work as it is.
	next      string
	plain     error
}

func (s *stop) Error() string { return s.plain.Error() }
func (s *stop) Unwrap() error { return s.plain }

// fail shows why the command ended.
func fail(env Env, cfg settings, err error) {
	if env.UI == nil {
		logf(env.Stderr, "error: %v", err)
		return
	}
	var s *stop
	// A failure with an uncertain result must not look like a harmless cancel.
	if found := errors.As(err, &s); !found && (errors.Is(err, ui.ErrInterrupted) || errors.Is(err, ui.ErrCancelled)) {
		env.UI.Print(nil, ui.Line{{Style: ui.Bold, Text: "  Cancelled."}, {Text: " " + cfg.undone()}}, nil)
		return
	} else if !found {
		what, why, _ := strings.Cut(err.Error(), ": ")
		if first, rest, ok := strings.Cut(what, "\n"); ok { // The colon is in a later line.
			what, why = first, rest+": "+why
		}
		s = &stop{what: strings.ToUpper(what[:min(1, len(what))]) + what[min(1, len(what)):], why: why}
		if advice := connectAdvice(err); advice != "" {
			s.why = advice + "\n" + s.why
		}
	}
	columns, _ := env.UI.Size()
	lines := []ui.Line{nil}
	for i, part := range ui.Wrap(s.what, columns-15) {
		if i == 0 {
			lines = append(lines, ui.Line{{Style: ui.Bad, Text: "  STOPPED   "}, {Style: ui.Bold, Text: part}})
		} else {
			lines = append(lines, ui.S(ui.Bold, "            "+part))
		}
	}
	if s.why != "" {
		lines = append(lines, nil)
		for _, paragraph := range strings.Split(s.why, "\n") {
			if strings.HasPrefix(paragraph, "  ") { // A line of a list.
				lines = append(lines, ui.L("    "+strings.TrimSpace(paragraph)))
				continue
			}
			for _, part := range ui.Wrap(paragraph, columns-4) {
				lines = append(lines, ui.L("  "+part))
			}
		}
	}
	env.UI.Print(lines...)
	if s.example != "" {
		env.UI.PrintWhole(nil, ui.S(ui.Accent, "    "+s.example))
	}
	if s.next != "" {
		env.UI.PrintWhole(nil, ui.Line{{Style: ui.Bold, Text: "  Next:  "}, {Style: ui.Accent, Text: s.next}})
	}
	env.UI.Print(nil)
}

// connectAdvice explains the usual reasons why there is no connection.
func connectAdvice(err error) string {
	const wrongLogin, unknownDatabase, noAccess = 1045, 1049, 1044
	var refused *mysql.MySQLError
	var network net.Error
	var dial *net.OpError
	switch {
	case errors.As(err, &refused) && refused.Number == wrongLogin:
		return "The user name or the password is wrong. Check the address that you set."
	case errors.As(err, &refused) && (refused.Number == unknownDatabase || refused.Number == noAccess):
		return "The database name is wrong, or this user may not read it. Check the address that you set."
	case errors.As(err, &dial), errors.As(err, &network) && network.Timeout():
		return "No database answers there. Is it running, and are the host and port right?"
	}
	return ""
}

// undone says what a cancelled command has left behind.
func (c settings) undone() string {
	if c.load {
		return "Nothing was loaded."
	}
	return "No data was exported."
}

// setVariable shows how to set an environment variable in the usual shell.
func setVariable(name, value string) string {
	if runtime.GOOS == "windows" {
		return "$env:" + name + " = '" + value + "'"
	}
	return "export " + name + "='" + value + "'"
}

func noSource(variable string, c *settings) error {
	next := "rowpull orders:48213"
	if c.seed.Table != "" {
		next = "rowpull " + quoteArg(c.seed.Table+":"+c.seed.Raw)
	}
	return &stop{
		what:    "rowpull does not know where your data is yet.",
		why:     "Tell it once in this terminal, with a database user that can only read:",
		example: setVariable(variable, "user:password@tcp(host:3306)/database"),
		next:    next,
		plain:   fmt.Errorf("no source database given. Run: export %s='user:password@tcp(host:3306)/database'", variable),
	}
}

// cleaner makes text for people safe: names come from the database, and a hostile
// one could hold commands for the terminal. SQL never goes through it.
type cleaner struct{ out io.Writer }

func (c cleaner) Write(p []byte) (int, error) {
	if _, err := io.WriteString(c.out, ui.CleanLines(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// shortWarning returns the version of a slice warning for people. minor ones are
// details.
func shortWarning(text string) (short string, minor bool) {
	switch {
	case strings.Contains(text, "has no primary or unique key"):
		return text, true
	case strings.Contains(text, "point to rows that do not exist in the source"):
		return "Broken in the source too: " + text + ".", false
	}
	return strings.ToUpper(text[:1]) + text[1:] + ".", false
}

func truncationText(t slice.Truncation) string {
	return fmt.Sprintf("Incomplete: %s has more than %d rows for %s of %s, the rest was left out. Use --max-children to get more.",
		t.Relation.Child.Name, t.Limit, count(t.Parents, "row"), t.Relation.Parent.Name)
}
