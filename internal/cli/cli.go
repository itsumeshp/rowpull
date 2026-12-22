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
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/itsumeshp/rowpull/internal/dump"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

const usage = `rowpull copies one row, and everything it needs, out of a MySQL database.

Usage:
  rowpull [flags] <seed>               export one row and what belongs to it
  rowpull policy init --policy FILE    add undecided columns to a policy file
  rowpull policy check --policy FILE   fail unless every column is decided (for CI)
  rowpull relations suggest            list relations that nothing declares, and
                                       print a draft of a relations file
  rowpull --version                    print the version

Seed:
  orders:48213                      table with a one column key
  order_items:order_id=1,line_no=2  composite key: name every key column, any order
                                    write a comma in a value as \, and a backslash as \\
  files:0xCAFE                      binary key, given as hex

What is collected:
  Parents   Rows that a collected row references. Always followed, no limit.
  Children  Rows that reference the seed, then their children, up to --depth.
            Children of rows that were only reached as a parent are not followed.

Flags:
  --dsn string         user:password@tcp(host:port)/database
                       Default: the ROWPULL_DSN environment variable. Prefer the
                       variable, because other users can see command arguments.
  --policy string      Masking policy. Required, unless --unsafe-no-mask is given.
  --unsafe-no-mask     Export the original data without any masking
  --out string         Output file, replaced only on success (default: stdout)
  --dry-run            Print tables, row counts, reasons and masks. Write no SQL.
                       With --policy, fail if the export would be refused.
  --depth int          Levels of children to follow, 0 for none (default 2)
  --max-children int   Most children per relation for each parent row (default 100)
  --relations string   JSON file with relations that have no foreign key
  --strict-relations   Fail instead of warn when a column of the slice, or a column
                       that seems to refer to it, looks like an undeclared relation
  --help               Show this help

Policy file:
  {
    "version": 1,
    "columns": {
      "created_at": "keep"
    },
    "tables": {
      "users": {
        "id": "keep",
        "email": "email",
        "born_on": {"action": "date_shift", "max_days": 90},
        "country": {"action": "fixed", "value": "XX"},
        "notes": "review"
      }
    }
  }
  keep            reviewed, exported as it is
  review          undecided, blocks every slice that contains the table
  email           u...@example.test
  person_name     two invented words
  phone           +999 and digits, a country code that nobody has
  street_address  a number and an invented street
  redact          [redacted], {} for JSON, no bytes for BLOB
  hash            opaque text, number or bytes that fit the column
  uuid            a valid UUID (version 4), for text of 32 or more characters and
                  for 16 bytes. Dashes and upper case stay as in the original.
                  Any other non-empty value also becomes a UUID, so a broken
                  UUID or a ULID does not stay one. For a ULID column use hash,
                  the result is opaque text and not a valid ULID.
  null            NULL
  fixed           the given value (binary as 0x...)
  date_shift      moved by 1 to max_days days, the time of day as well. Each date
                  moves by its own distance, so the order of dates is not kept.

  Equal values get equal masks within one run. NULL and empty text stay as they
  are. Columns tied together by keys or by the relations file need the same
  decision: keep, hash, uuid, email or phone. Pass the same --relations file to
  every command. 'policy init' never changes an existing entry.

  "columns" is optional. It holds rules: one decision for a column name in every
  table that is listed under "tables".
  - The entry of a table always wins.
  - A keep rule does not cover a column that 'policy init' would mask, or whose
    type differs from the others. Such a column needs its own entry.
  - A new table is not covered. It blocks until 'policy init' has listed it. init
    then prints which of its columns the rules decide. Check them.
  - A new column in a listed table is covered at once if it fits a rule.
  'policy init' writes one review rule for a name that is undecided in several
  tables. 'policy check' prints how many columns each rule covers.

  Leftover check: before anything is written, rowpull searches all values of the
  output for originals of masked columns, also inside JSON. If a column holds one,
  nothing is exported, and --dry-run fails as well. Mask that column too. If the
  match is harmless, accept it for this one column, in "tables" only:
    "slug": {"action": "keep", "allow_leftovers": true}
  'policy check' lists the columns that do so.
  - It finds whole values, in any case and with other punctuation. Phone numbers
    are compared by digits, UUIDs with or without dashes and as 16 bytes.
  - It does not look for single names, short text, numbers under 8 digits, dates
    and encrypted values. They are equal by chance too often, or unreadable. The
    export prints how many there were, --dry-run prints them for each column.
  - It misses other spellings, parts of a value, and base64 or URL encoded text.
    It does not replace your review.
  It runs on your machine and sends nothing. It is off with --unsafe-no-mask.

  A warning is printed for values that Laravel has encrypted. The application
  fails when it decrypts a masked one, so use null.

  ROWPULL_MASK_KEY  Optional secret of at least 32 bytes. It makes masks equal
                    across runs. Without it every run uses a new random key.
                    Whoever has the key can test guesses against the masks.

Relations file:
  {
    "foreign_keys": [
      {"table": "audit_logs", "columns": ["actor_id"],
       "references": {"table": "users", "columns": ["id"]}}
    ],
    "polymorphic": [
      {"table": "comments", "type_column": "commentable_type",
       "id_column": "commentable_id",
       "types": {"App\\Models\\Order": "orders"}}
    ],
    "ignore": [
      {"table": "users", "columns": ["legacy_id"]}
    ]
  }

  An export warns about columns that look like relations, such as user_id or
  created_by, but are neither declared nor ignored. It is a guess from names and
  is never followed. "ignore" marks columns that were reviewed and are no
  relations. To get a draft, then edit it:
    rowpull relations suggest > draft.json
    rowpull relations suggest --relations relations.json > draft.json
  The list goes to stderr. The draft contains the given file, so write it to
  another file than the one that is read. Type names are read from the data and
  printed only if they look like class or alias names.

Load the result into an empty copy of the schema:
  rowpull --policy policy.json --out slice.sql orders:48213
  mysql my_empty_copy < slice.sql

What the source server sees:
  Statements can end up in the general or slow query log of the server. rowpull
  never sends original values of masked columns in order to mask or check them.
  Three kinds of original values are still sent:
  - The seed, as you typed it.
  - Keys. Rows are looked up by the values of columns that a relation uses, on
    both sides, also if the policy masks these columns.
  - Kept columns that share one CHECK constraint, generated column or indexed
    expression with a masked column. MySQL needs both to check the masked row.
  Masked values are sent for these checks and for unique indexes.

The source is only read, in one consistent snapshot. Status and warnings go to
stderr. Masked output is pseudonymised, not anonymous: kept columns, dates and
the links between rows can still identify people.
Exit codes: 0 success, 1 failure, 2 wrong usage.
`

type config struct {
	command   string // Empty for an export, or "init", "check" or "suggest".
	policy    string
	unsafe    bool
	maskKey   string
	dsn       string
	out       string
	dryRun    bool
	relations string
	strict    bool // Undeclared relations are an error.
	seed      seed.Seed
	opts      slice.Options
}

// Run executes the command and returns the exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := parseArgs(args, getenv)
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(stdout, usage); err != nil {
			return ExitFailure
		}
		return ExitOK
	}
	if err != nil {
		logf(stderr, "error: %v", err)
		logf(stderr, "run 'rowpull --help' for usage")
		return ExitUsage
	}
	do := run
	switch cfg.command {
	case "":
	case "suggest":
		do = runSuggest
	default:
		do = runPolicy
	}
	if err := do(ctx, cfg, stdout, stderr); err != nil {
		logf(stderr, "error: %v", err)
		return ExitFailure
	}
	return ExitOK
}

// logf writes to stderr. There is nowhere left to report a failure of that.
func logf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, "rowpull: "+format+"\n", args...)
}

func parseArgs(args []string, getenv func(string) string) (config, error) {
	if len(args) > 0 && args[0] == "policy" {
		return parsePolicyArgs(args[1:], getenv)
	}
	if len(args) > 0 && args[0] == "relations" {
		return parseRelationsArgs(args[1:], getenv)
	}
	cfg := config{maskKey: getenv(mask.KeyVariable)}
	fs := flag.NewFlagSet("rowpull", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&cfg.dsn, "dsn", "", "")
	fs.StringVar(&cfg.out, "out", "", "")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "")
	fs.StringVar(&cfg.policy, "policy", "", "")
	fs.BoolVar(&cfg.unsafe, "unsafe-no-mask", false, "")
	fs.StringVar(&cfg.relations, "relations", "", "")
	fs.BoolVar(&cfg.strict, "strict-relations", false, "")
	fs.IntVar(&cfg.opts.Depth, "depth", 2, "")
	fs.IntVar(&cfg.opts.MaxChildren, "max-children", 100, "")

	// The flag package stops at the first plain argument. Continue after it so
	// that flags can come before or after the seed.
	var seeds []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return cfg, err
		}
		if fs.NArg() == 0 {
			break
		}
		seeds = append(seeds, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(seeds) != 1 {
		return cfg, fmt.Errorf("expected exactly one seed such as orders:48213, got %d", len(seeds))
	}
	var err error
	if cfg.seed, err = seed.Parse(seeds[0]); err != nil {
		return cfg, err
	}
	if cfg.opts.Depth < 0 {
		return cfg, errors.New("--depth must be 0 or more")
	}
	if cfg.opts.MaxChildren < 1 {
		return cfg, errors.New("--max-children must be 1 or more, use --depth 0 to skip children")
	}
	if cfg.dryRun && cfg.out != "" {
		return cfg, errors.New("--dry-run writes no SQL, so it cannot be used with --out")
	}
	if cfg.dsn == "" {
		cfg.dsn = getenv("ROWPULL_DSN")
	}
	if cfg.dsn == "" {
		return cfg, errNoSource
	}
	if cfg.policy != "" && cfg.unsafe {
		return cfg, errors.New("--policy and --unsafe-no-mask exclude each other")
	}
	if cfg.policy == "" && !cfg.unsafe && !cfg.dryRun {
		return cfg, errors.New("refusing to export without a masking policy. Create one with " +
			"'rowpull policy init --policy policy.json', review it, and pass --policy policy.json. " +
			"To export the original data anyway, pass --unsafe-no-mask")
	}
	return cfg, nil
}

var errNoSource = errors.New("no source given, set ROWPULL_DSN or use --dsn")

// connect opens the source and returns its schema with all relations, and the
// content of the relations file.
func connect(ctx context.Context, cfg config) (*source.Snapshot, *schema.Schema, relations.Config, error) {
	var rel relations.Config
	if cfg.relations != "" {
		data, err := os.ReadFile(cfg.relations)
		if err != nil {
			return nil, nil, rel, fmt.Errorf("read relations file: %w", err)
		}
		if rel, err = relations.Parse(data); err != nil {
			return nil, nil, rel, fmt.Errorf("relations file %s: %w", cfg.relations, err)
		}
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
		return nil, nil, rel, fmt.Errorf("relations file %s: %w", cfg.relations, err)
	}
	return snap, sc, rel, nil
}

func run(ctx context.Context, cfg config, stdout, stderr io.Writer) error {
	// Everything that can be checked without rows comes before the first row.
	var masker *mask.Masker
	var pol *policy.Policy
	if cfg.policy != "" {
		var err error
		if masker, err = mask.NewMasker(cfg.maskKey); err != nil {
			return err
		}
		if pol, err = readPolicy(cfg.policy); err != nil {
			return err
		}
	}
	snap, sc, rel, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	// Read-only, so a failed close cannot lose anything.
	defer func() { _ = snap.Close() }()

	var open []policy.Problem
	var plan *mask.Plan
	if pol != nil {
		problems, err := policy.Check(ctx, snap, sc, pol)
		if err != nil {
			return fmt.Errorf("check policy: %w", err)
		}
		var broken []policy.Problem
		for _, p := range problems {
			if p.Open() {
				open = append(open, p)
			} else {
				broken = append(broken, p)
			}
		}
		if err := policy.Errors(broken); err != nil {
			return fmt.Errorf("policy %s does not match the schema, nothing was exported:\n%w", cfg.policy, err)
		}
		plan = mask.NewPlan(sc, pol.Decisions(sc)) // Before the first row is read.
	}
	table, ok := sc.Table(cfg.seed.Table)
	if !ok {
		return fmt.Errorf("unknown table %q, or this user cannot read it", cfg.seed.Table)
	}
	key, err := cfg.seed.Key(table)
	if err != nil {
		return err
	}
	res, err := slice.Collect(ctx, sc, snap, table, key, cfg.opts)
	if errors.Is(err, slice.ErrSeedNotFound) {
		return fmt.Errorf("no row in %s has the given key (%s)", table.Name, strings.Join(table.ColumnNames(table.Key), ", "))
	}
	if err != nil {
		return err
	}

	for _, w := range res.Warnings {
		logf(stderr, "warning: %s", w)
	}
	for _, t := range res.Truncations {
		logf(stderr, "warning: TRUNCATED %s: %d parent row(s) have more than %d children, the rest was left out (raise --max-children)",
			t.Relation.Label(), t.Parents, t.Limit)
	}
	if res.DepthStopped > 0 {
		logf(stderr, "note: depth limit %d reached, children of %d row(s) were not looked up", cfg.opts.Depth, res.DepthStopped)
	}
	logf(stderr, "collected %d row(s) from %d table(s) with %d row lookup queries", res.Total(), len(res.Tables), snap.Queries())
	if err := warnUndeclared(ctx, snap, sc, rel, res, cfg.strict, stderr); err != nil {
		return err
	}

	// An open decision only matters for the tables of this slice.
	open = slices.DeleteFunc(open, func(p policy.Problem) bool {
		return !slices.ContainsFunc(res.Tables, func(t slice.TableRows) bool { return p.Concerns(t.Table.Name) })
	})
	if cfg.dryRun {
		if err := errors.Join(printPlan(stdout, res), printMasks(stdout, res, sc, pol, open)); err != nil {
			return err
		}
	}
	warnEncrypted(res, sc, pol, stderr)
	if err := policy.Errors(open); err != nil {
		return fmt.Errorf("the policy has no final decision for this slice, %d still open, nothing was exported:\n%w", len(open), err)
	}
	if pol != nil {
		original := res
		if res, err = plan.Apply(ctx, snap, masker, res); err != nil {
			return fmt.Errorf("nothing was exported: %w", err)
		}
		if err := checkLeftovers(original, res, pol.Decisions(sc), cfg.dryRun, stdout, stderr); err != nil {
			return err
		}
	}
	// A value that cannot be written must stop the export before the first byte.
	if err := dump.Write(io.Discard, res); err != nil {
		return fmt.Errorf("nothing was exported: %w", err)
	}
	if cfg.dryRun {
		return nil
	}

	switch {
	case res.Masked && cfg.maskKey != "":
		logf(stderr, "the output is pseudonymised with the stable key from %s", mask.KeyVariable)
	case res.Masked:
		logf(stderr, "the output is pseudonymised with a random key for this run")
	default:
		logf(stderr, "WARNING: the output contains UNMASKED data. Treat it like the source database.")
	}
	if res.Masked {
		logf(stderr, "note: it is not anonymous. Kept columns hold original values and can still identify people.")
	}
	if cfg.out == "" {
		if err := dump.Write(stdout, res); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
		return nil
	}
	if err := writeFile(cfg.out, res); err != nil {
		return fmt.Errorf("write %s: %w", cfg.out, err)
	}
	logf(stderr, "wrote %s", cfg.out)
	return nil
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
