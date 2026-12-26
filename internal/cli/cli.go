// Package cli is the command line front end of rowpull.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/dump"
	"github.com/itsumeshp/rowpull/internal/load"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

const (
	defaultDepth       = 2
	defaultMaxChildren = 100
)

// Env is what the command sees of the outside world.
type Env struct {
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Dir            string // The current directory.
	UI             *ui.UI // Somebody in front of a terminal, or nil.
	StdoutTerminal bool   // Stdout is a screen, so SQL does not belong there.
}

type settings struct {
	command    string // Empty for an export, or "setup", "init", "check" or "suggest".
	policy     string
	unsafe     bool
	maskKey    string
	dsn        string
	out        string
	dryRun     bool
	verbose    bool
	relations  string
	strict     bool // Undeclared relations are an error.
	seed       seed.Seed
	opts       slice.Options
	load       bool
	localDSN   string
	existing   load.Existing
	yes        bool
	sameServer bool
	allowOther bool     // Accept a database that rowpull.json is not for, this once.
	sourceEnv  string   // The variable that the source comes from, empty with --dsn.
	project    *project // Nil without a rowpull.json.
	started    bool     // The header was shown.
	terminal   bool     // Somebody can read and answer.
	headed     bool     // The header is on the screen.
	pol        *policy.Policy
	decided    bool         // The open columns were settled just now.
	answered   bool         // The user has just answered.
	masker     *mask.Masker // Kept while questions are asked, so that examples stay true.
}

// usesProject reports whether the policy comes from rowpull.json.
func (c settings) usesProject() bool { return c.project != nil && c.policy == "" && !c.unsafe }

// Run executes the command without a terminal and returns the exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	dir, err := os.Getwd()
	if err != nil {
		logf(stderr, "error: %v", err)
		return ExitFailure
	}
	return RunEnv(ctx, args, Env{Stdout: stdout, Stderr: stderr, Getenv: getenv, Dir: dir})
}

// RunEnv executes the command and returns the exit code.
func RunEnv(ctx context.Context, args []string, env Env) int {
	if topic, ok := helpTopic(args); ok {
		text, known := helpTexts[topic]
		if !known {
			logf(env.Stderr, "error: there is no help about %q, use policy, relations, safety or flags", topic)
			return ExitUsage
		}
		if _, err := io.WriteString(env.Stdout, text); err != nil {
			return ExitFailure
		}
		return ExitOK
	}
	cfg, err := parseArgs(args)
	cfg.terminal = env.UI != nil
	if err == nil && cfg.seed.Table != "" && cfg.seed.Raw == "" && !cfg.terminal {
		err = fmt.Errorf("bad seed: %s names a table and no record. Use table:id, for example %s:48213, or table:col1=a,col2=b for a composite key. "+
			"On a terminal rowpull offers a list", cfg.seed.Table, cfg.seed.Table)
	}
	if err != nil {
		var s *stop
		if env.UI != nil && !errors.As(err, &s) {
			err = &stop{what: strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".", next: "rowpull --help", plain: err}
		}
		fail(env, cfg, err)
		if env.UI == nil {
			logf(env.Stderr, "run 'rowpull --help' for usage")
		}
		return ExitUsage
	}
	if cfg.project, err = findProject(env.Dir); err != nil {
		fail(env, cfg, err)
		return ExitFailure
	}
	if err := cfg.complete(env); err != nil {
		fail(env, cfg, err)
		return ExitUsage
	}
	do := runExport
	switch cfg.command {
	case "":
	case "setup":
		do = runSetup
	case "suggest":
		do = runSuggest
	default:
		do = runPolicy
	}
	err = cfg.checkDatabase(ctx, env)
	if err == nil && cfg.seed.Table != "" && cfg.seed.Raw == "" {
		err = pick(ctx, &cfg, env)
	}
	if err == nil {
		err = do(ctx, cfg, env)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = errors.Join(ui.ErrInterrupted, err)
		}
		fail(env, cfg, err)
		return ExitFailure
	}
	return ExitOK
}

// logf writes to stderr. There is nowhere left to report a failure of that.
func logf(w io.Writer, format string, args ...any) {
	_, _ = io.WriteString(w, "rowpull: "+ui.CleanLines(fmt.Sprintf(format, args...))+"\n")
}

func parseArgs(args []string) (settings, error) {
	if len(args) > 0 {
		switch args[0] {
		case "init":
			return parseInitArgs(args[1:])
		case "policy":
			return parsePolicyArgs(args[1:])
		case "relations":
			return parseRelationsArgs(args[1:])
		}
	}
	var cfg settings
	var existing string
	fs := flag.NewFlagSet("rowpull", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&cfg.dsn, "dsn", "", "")
	fs.StringVar(&cfg.out, "out", "", "")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "")
	fs.BoolVar(&cfg.verbose, "verbose", false, "")
	fs.StringVar(&cfg.policy, "policy", "", "")
	fs.BoolVar(&cfg.unsafe, "unsafe-no-mask", false, "")
	fs.StringVar(&cfg.relations, "relations", "", "")
	fs.BoolVar(&cfg.strict, "strict-relations", false, "")
	fs.IntVar(&cfg.opts.Depth, "depth", defaultDepth, "")
	fs.IntVar(&cfg.opts.MaxChildren, "max-children", defaultMaxChildren, "")
	fs.BoolVar(&cfg.load, "load", false, "")
	fs.StringVar(&existing, "existing", "", "")
	fs.BoolVar(&cfg.yes, "yes", false, "")
	fs.BoolVar(&cfg.sameServer, "allow-same-server", false, "")
	fs.BoolVar(&cfg.allowOther, "allow-other-database", false, "")
	seeds, err := parseMixed(fs, args)
	if err != nil {
		return cfg, err
	}
	if len(seeds) != 1 {
		plain := fmt.Errorf("expected exactly one seed such as orders:48213, got %d", len(seeds))
		if len(seeds) > 1 {
			return cfg, plain
		}
		return cfg, &stop{what: "Which record do you want?", why: "Give a table and an id, for example order 48213:", next: "rowpull orders:48213", plain: plain}
	}
	if cfg.seed, err = parseSeed(seeds[0]); err != nil {
		return cfg, err
	}
	if err := checkLimits(cfg.opts); err != nil {
		return cfg, err
	}
	if cfg.dryRun && (cfg.out != "" || cfg.load) {
		return cfg, errors.New("--dry-run writes nothing, so it cannot be used with --out or --load")
	}
	if cfg.policy != "" && cfg.unsafe {
		return cfg, errors.New("--policy and --unsafe-no-mask exclude each other")
	}
	cfg.existing = load.Existing(existing)
	switch cfg.existing {
	case load.Refuse, load.Skip, load.Replace:
	default:
		return cfg, errors.New("--existing must be skip or replace")
	}
	if !cfg.load && (cfg.yes || cfg.sameServer || existing != "") {
		return cfg, errors.New("--yes, --existing and --allow-same-server only work together with --load")
	}
	return cfg, nil
}

// parseSeed also accepts a table alone. Then the record is chosen from a list.
func parseSeed(arg string) (seed.Seed, error) {
	if arg != "" && !strings.Contains(arg, ":") {
		return seed.Seed{Table: arg}, nil
	}
	return seed.Parse(arg)
}

// parseMixed allows flags before and after plain arguments. The flag package
// stops at the first plain one.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var plain []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return plain, nil
		}
		plain = append(plain, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func checkLimits(o slice.Options) error {
	if o.Depth < 0 {
		return errors.New("--depth must be 0 or more")
	}
	if o.MaxChildren < 1 {
		return errors.New("--max-children must be 1 or more, use --depth 0 to skip children")
	}
	return nil
}

// complete adds what comes from the environment and from rowpull.json.
func (c *settings) complete(env Env) error {
	c.maskKey = env.Getenv(mask.KeyVariable)
	source, local := config.DefaultSourceEnv, config.DefaultLocalEnv
	if c.project != nil {
		if c.project.SourceEnv != "" {
			source = c.project.SourceEnv
		}
		if c.project.LocalEnv != "" {
			local = c.project.LocalEnv
		}
	}
	if c.dsn == "" {
		c.dsn, c.sourceEnv = env.Getenv(source), source
	}
	if c.dsn == "" {
		return noSource(source, c)
	}
	if c.load {
		if c.localDSN = env.Getenv(local); c.localDSN == "" {
			return &stop{what: "rowpull does not know your local database yet.",
				why:     "Tell it once in this terminal. The tables must exist, so run your migrations there first.",
				example: setVariable(local, "user:password@tcp(127.0.0.1:3306)/database"),
				next:    c.exportCommand() + " --load",
				plain:   fmt.Errorf("--load needs your local database. Run: export %s='user:password@tcp(127.0.0.1:3306)/database'", local)}
		}
	}
	switch {
	case c.command == "check" && c.policy == "" && c.project == nil:
		return errors.New("--policy is required, because there is no " + config.Name + " here")
	case c.command != "" || c.policy != "" || c.project != nil || c.unsafe || c.dryRun || env.UI != nil:
		return nil
	}
	return fmt.Errorf("refusing to export without a masking policy, and there is no %s here. Run 'rowpull %s' in a terminal, "+
		"or write a policy with 'rowpull policy init --policy policy.json'. To export the original data, pass --unsafe-no-mask",
		config.Name, quoteArg(c.seed.Table+":"+c.seed.Raw))
}

// connect opens the source and returns its schema with all relations, and the
// declared relations.
func connect(ctx context.Context, cfg settings) (*source.Snapshot, *schema.Schema, relations.Config, error) {
	rel, from, err := cfg.loadRelations()
	if err != nil {
		return nil, nil, rel, err
	}
	snap, err := source.Open(ctx, cfg.dsn)
	if err != nil {
		return nil, nil, rel, err
	}
	sc, err := snap.Schema(ctx)
	if err != nil {
		_ = snap.Close()
		return nil, nil, rel, fmt.Errorf("read schema: %w", err)
	}
	if err := rel.Apply(sc); err != nil {
		_ = snap.Close()
		return nil, nil, rel, fmt.Errorf("%s: %w", from, err)
	}
	return snap, sc, rel, nil
}

func printPlan(w io.Writer, res *slice.Result) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "TABLE\tROWS\tWHY (a row can have more than one reason)")
	for _, t := range res.Tables {
		for i, r := range t.Reasons {
			if i == 0 {
				_, _ = fmt.Fprintf(tw, "%s\t%d\t%d %s\n", t.Table.Name, len(t.Rows), r.Rows, r.Text)
			} else {
				_, _ = fmt.Fprintf(tw, "\t\t%d %s\n", r.Rows, r.Text)
			}
		}
	}
	_, _ = fmt.Fprintf(tw, "TOTAL\t%d\t\n", res.Total())
	return tw.Flush()
}

// writeFile writes through a temporary file, so a failed run never leaves half
// a slice behind. The file is private, because even masked data can be personal.
func writeFile(path string, res *slice.Result) (err error) {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if info, statErr := os.Stat(path); statErr == nil && !info.Mode().IsRegular() {
		if info.IsDir() {
			return errors.New("it is a directory")
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0) // A device or a pipe.
		if err != nil {
			return err
		}
		return errors.Join(dump.Write(f, res), f.Close())
	}
	return replaceFile(path, 0o600, func(w io.Writer) error { return dump.Write(w, res) })
}

// replaceFile puts a complete new file in place of path, or changes nothing.
func replaceFile(path string, mode os.FileMode, write func(io.Writer) error) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rowpull-*") // Mode 0600.
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if err := errors.Join(write(tmp), tmp.Chmod(mode), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
