package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/dump"
	"github.com/itsumeshp/rowpull/internal/load"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// shownOpen is the number of undecided columns that a short report names.
const shownOpen = 10

// runExport is the daily command.
func runExport(ctx context.Context, cfg settings, env Env) error {
	stdout := io.Writer(cleaner{env.Stdout}) // For the tables of a dry run. SQL is written elsewhere.
	detail := cfg.verbose || cfg.dryRun
	v := newView(env, detail)
	if !cfg.started {
		cfg.started = true
		cfg.showHeader(env)
		if cfg.project != nil && cfg.project.disk != nil {
			sayProject(cfg, v)
			if cfg.project.database != "" { // Only with a terminal.
				v.aside("No database name in " + cfg.project.name + " yet. To add it: " + settings{seed: cfg.seed}.initCommand())
			}
		}
	}
	if cfg.out != "" {
		if err := checkOverwrite(cfg.out); err != nil {
			return err
		}
	}
	// Everything that can be checked without rows comes before the first row.
	pol, policyName, err := cfg.loadPolicy(env)
	if err != nil {
		return err
	}
	cfg.pol = pol
	if pol != nil && cfg.masker == nil {
		if cfg.masker, err = mask.NewMasker(cfg.maskKey); err != nil {
			return err
		}
	}
	working := v.busy("Reading the record")
	defer func() { working() }()
	var target *load.Target
	if cfg.load {
		if target, err = load.Open(ctx, cfg.localDSN); err != nil {
			return err
		}
		defer func() { _ = target.Close() }() // What was committed is safe already.
	}
	snap, sc, rel, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	// Read-only, so a failed close cannot lose anything. It is closed early, so
	// that no transaction waits for an answer.
	closed := false
	closeSource := func() {
		if !closed {
			closed = true
			_ = snap.Close()
		}
	}
	defer closeSource()
	related := false
	if target != nil {
		id, err := snap.Identity(ctx)
		if err != nil {
			return fmt.Errorf("refusing to load: cannot tell which server the source is: %w", err)
		}
		network, address := snap.Address()
		if related, err = target.CheckNotSource(id, load.IsLocal(ctx, network, address), cfg.sameServer); err != nil {
			return err
		}
	}

	var open []policy.Problem
	var plan *mask.Plan
	var decisions mask.Decisions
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
			return &stop{what: policyName + " does not fit the database.", why: "Nothing was exported. Correct these entries:\n" + err.Error(),
				next: "rowpull policy check", plain: fmt.Errorf("policy %s does not match the schema, nothing was exported:\n%w", policyName, err)}
		}
		decisions = pol.Decisions(sc)
		plan = mask.NewPlan(sc, decisions) // Before the first row is read.
	}
	table, key, err := seedKey(sc, cfg.seed)
	if err != nil {
		return err
	}
	res, err := collect(ctx, snap, sc, cfg, table, key)
	if err != nil {
		return err
	}

	// An open decision only matters for the tables of this slice.
	open = slices.DeleteFunc(open, func(p policy.Problem) bool {
		return !slices.ContainsFunc(res.Tables, func(t slice.TableRows) bool { return p.Concerns(t.Table.Name) })
	})
	if len(open) > 0 && cfg.usesProject() && env.UI != nil && !cfg.dryRun && !cfg.decided {
		closeSource()
		working()
		p, asked, err := decide(ctx, cfg, env)
		if err != nil {
			return err
		}
		if !asked && p.changed {
			if err := cfg.saveProject(env); err != nil {
				return err
			}
		}
		if len(p.added) > 0 {
			lines := p.news(env)
			if !asked {
				lines = append(lines, ui.S(ui.Dim, "    Saved in "+cfg.project.name+"."))
			}
			env.UI.Print(lines...)
		}
		cfg.decided, cfg.answered = true, asked
		return runExport(ctx, cfg, env)
	}

	if column := deletedBy(table, key, res, decisions); column != "" {
		text := "This record is marked as deleted: " + column + " is set. Your app may not show it."
		v.warn("warning: "+text, text)
	}
	for _, w := range res.Warnings {
		short, minor := shortWarning(w)
		if minor && env.UI != nil {
			v.note(w)
		} else {
			v.warn("warning: "+w, short)
		}
	}
	for _, t := range res.Truncations {
		v.warn(fmt.Sprintf("warning: TRUNCATED %s: %d parent row(s) have more than %d children, the rest was left out (raise --max-children)",
			t.Relation.Label(), t.Parents, t.Limit), truncationText(t))
	}
	if res.DepthStopped > 0 {
		v.note(fmt.Sprintf("note: depth limit %d reached, children of %d row(s) were not looked up", cfg.opts.Depth, res.DepthStopped))
	}
	if detail {
		v.note(fmt.Sprintf("collected %d row(s) from %d table(s) with %d row lookup queries", res.Total(), len(res.Tables), snap.Queries()))
	}
	command := cfg.exportCommand()
	setup := settings{seed: cfg.seed}.initCommand()
	advice := "run 'rowpull relations suggest' for the full list, then declare or ignore each of them in the relations file"
	if cfg.project != nil && cfg.relations == "" {
		advice = "run '" + setup + "' to accept or ignore them"
	}
	if err := warnUndeclared(ctx, snap, sc, rel, res, cfg.strict, advice, v); err != nil {
		return err
	}

	if cfg.dryRun {
		working()
		v.flush()
		if err := errors.Join(printPlan(stdout, res), printMasks(stdout, res, sc, pol, open)); err != nil {
			return err
		}
	}
	warnEncrypted(res, sc, pol, v)
	var shown []schema.ColumnRef
	if pol != nil {
		inSlice := func(refs []schema.ColumnRef) []schema.ColumnRef {
			return slices.DeleteFunc(refs, func(r schema.ColumnRef) bool {
				return !slices.ContainsFunc(res.Tables, func(t slice.TableRows) bool { return t.Table == r.Table })
			})
		}
		shown = inSlice(pol.ShownPersonal(sc))
		warnOld(inSlice(pol.MovedBirths(sc)), shown, cfg, v)
	}
	if len(open) > 0 {
		v.flush() // Also what stops here was looked at.
		return blocked(cfg, open, detail, command)
	}
	if pol != nil {
		original := res
		if res, err = plan.Apply(ctx, snap, cfg.masker, res); err != nil {
			return fmt.Errorf("nothing was exported: %w", err)
		}
		err := checkLeftovers(original, res, decisions, shown, cfg.dryRun, detail, stdout, v)
		var left *leftoverError
		if errors.As(err, &left) && cfg.usesProject() && env.UI != nil && !cfg.dryRun {
			closeSource()
			working()
			if err := settleLeftovers(ctx, cfg, env, sc, left); err != nil {
				return err
			}
			return runExport(ctx, cfg, env)
		}
		if err != nil {
			v.flush()
			return err
		}
	}
	// A value that cannot be written must stop the export before the first byte.
	if err := dump.Write(io.Discard, res); err != nil {
		return fmt.Errorf("nothing was exported: %w", err)
	}
	if cfg.dryRun {
		v.flush()
		return nil
	}
	closeSource()
	working()
	if env.UI != nil {
		if target == nil || cfg.out != "" {
			path, err := writeOutput(cfg, env, table, res, decisions)
			if err != nil {
				return err
			}
			showDone(cfg, env, v, res, decisions, pol != nil, path)
		}
		if target != nil {
			return loadScreen(ctx, cfg, env, v, target, table, res, sc.Relations, related, decisions, pol != nil)
		}
		return nil
	}
	stderr := env.Stderr

	masked := "nothing is masked"
	if res.Masked {
		masked = count(maskedColumns(res, decisions), "masked column")
	}
	logf(stderr, "%s from %s, %s", count(res.Total(), "row"), count(len(res.Tables), "table"), masked)
	switch {
	case !res.Masked && pol == nil:
		logf(stderr, "WARNING: the output contains UNMASKED data. Treat it like the source database.")
	case !res.Masked:
		logf(stderr, "WARNING: the policy masks nothing in these tables, so the output contains UNMASKED data.")
	case detail && cfg.maskKey != "":
		logf(stderr, "the output is pseudonymised with the stable key from %s", mask.KeyVariable)
	case detail:
		logf(stderr, "the output is pseudonymised with a random key for this run")
	}
	if res.Masked {
		logf(stderr, "note: masked is not anonymous. Kept columns hold original values and can still identify people.")
	}
	path, err := writeOutput(cfg, env, table, res, decisions)
	if err != nil {
		return err
	}
	if path != "" {
		logf(stderr, "wrote %s", shorten(env.Dir, path))
		if line := ignoreLine(env, path); line != "" && cfg.out == "" {
			logf(stderr, "tip: keep it out of git, add this line to .gitignore: %s", line)
		}
	}
	if target != nil {
		return loadLocal(ctx, cfg, env, target, res, sc.Relations, related)
	}
	return nil
}

// deletedBy returns the column that marks the record as deleted, or "". Laravel and
// other frameworks keep such rows and hide them from the app. If a mask empties the
// column, the copy is not deleted.
func deletedBy(table *schema.Table, key []schema.Value, res *slice.Result, decisions mask.Decisions) string {
	at := slices.IndexFunc(table.Columns, func(c schema.Column) bool {
		return c.Kind == schema.KindTemporal && slices.Equal(schema.Words(c.Name), []string{"deleted", "at"})
	})
	ref := schema.ColumnRef{Table: table, Col: at}
	if at < 0 || decisions[ref].Action == mask.Null {
		return ""
	}
	for _, t := range res.Tables {
		if t.Table != table {
			continue
		}
		for _, row := range t.Rows {
			// Links can bring other rows of the same table, and those do not count.
			same := len(t.Rows) == 1 || slices.EqualFunc(table.Key, key, func(col int, v schema.Value) bool { return row[col].Data == v.Data })
			if same && row[at].Valid {
				return ref.String()
			}
		}
	}
	return ""
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// sayProject names the file and what is taken from it.
func sayProject(cfg settings, v *view) {
	name := cfg.project.name
	switch {
	case cfg.usesProject() && cfg.relations == "":
		v.note("using " + name)
	case cfg.usesProject():
		v.note("using the policy of " + name + ", and the relations of " + cfg.relations)
	case cfg.relations == "":
		v.note("using only the relations of " + name)
	}
}

func maskedColumns(res *slice.Result, decisions mask.Decisions) int {
	n := 0
	for _, t := range res.Tables {
		for i := range t.Table.Columns {
			if decisions[schema.ColumnRef{Table: t.Table, Col: i}].Masks() {
				n++
			}
		}
	}
	return n
}

// blocked explains an export that waits for decisions.
func blocked(cfg settings, open []policy.Problem, detail bool, command string) error {
	const text = "the policy has no final decision for this slice, %d still open, nothing was exported:\n%w"
	if !cfg.usesProject() {
		return &stop{what: "Some columns have no decision yet.", why: "Nothing was exported. Decide these in " + cfg.policy + ":\n" + policy.Errors(open).Error(),
			plain: fmt.Errorf(text, len(open), policy.Errors(open))}
	}
	shown := open
	if !detail && len(open) > shownOpen {
		shown = open[:shownOpen]
	}
	// The messages are made for a policy file of its own.
	lines := strings.ReplaceAll(policy.Errors(shown).Error(), "'rowpull policy init'", "'rowpull init'")
	if more := len(open) - len(shown); more > 0 {
		lines += fmt.Sprintf("\n  and %d more (--verbose)", more)
	}
	return &stop{what: "Some columns have no decision yet.", why: "An export would stop here:\n" + lines, next: command,
		plain: fmt.Errorf(text, len(open), errors.New(lines+"\nrun '"+command+"' in a terminal to decide them"))}
}

// writeOutput sends the SQL to --out, to stdout, or to a file named after the
// seed when stdout is a screen. It returns the path of the file, if any.
func writeOutput(cfg settings, env Env, table *schema.Table, res *slice.Result, decisions mask.Decisions) (string, error) {
	path := cfg.out
	switch {
	case path != "":
	case cfg.load:
		return "", nil
	case env.StdoutTerminal:
		path = filepath.Join(env.Dir, fileName(cfg.seed, table, decisions))
	default:
		if err := dump.Write(env.Stdout, res); err != nil {
			return "", fmt.Errorf("write output: %w", err)
		}
		return "", nil
	}
	if err := checkOverwrite(path); err != nil {
		return "", err
	}
	if err := writeFile(path, res); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return path, nil
}

// checkOverwrite protects files that rowpull has not written.
func checkOverwrite(path string) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check the output file: %w", err)
	case info.IsDir():
		return fmt.Errorf("write %s: it is a directory", path)
	case !info.Mode().IsRegular() || info.Size() == 0:
		return nil // A device, a pipe, or nothing to lose.
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("check the output file: %w", err)
	}
	start := make([]byte, 256)
	n, err := io.ReadFull(f, start)
	if err := f.Close(); err != nil {
		return fmt.Errorf("check the output file: %w", err)
	}
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("check the output file: %w", err)
	}
	if !dump.Written(string(start[:n])) {
		return fmt.Errorf("%s exists and was not written by rowpull, so it is left alone. Move it, or choose another name with --out", path)
	}
	return nil
}

var (
	plainName = regexp.MustCompile(`^[A-Za-z0-9_]+(-[A-Za-z0-9_]+)*$`)
	oddRunes  = regexp.MustCompile(`[^A-Za-z0-9_]+`)
)

// fileName makes a name from the seed. If the policy masks the key, the name does
// not contain it.
func fileName(s seed.Seed, table *schema.Table, decisions mask.Decisions) string {
	const longest = 80
	for _, col := range table.Key {
		if decisions[schema.ColumnRef{Table: table, Col: col}].Masks() {
			s.Raw = "slice"
		}
	}
	name := table.Name + "-" + s.Raw
	if plainName.MatchString(name) && len(name) <= longest {
		return name + ".sql"
	}
	// Different seeds can look the same after cleaning, so a hash tells them apart.
	sum := sha256.Sum256([]byte(name))
	clean := strings.Trim(oddRunes.ReplaceAllString(name, "-"), "-")
	return strings.Trim(clean[:min(len(clean), longest)]+fmt.Sprintf("-%x", sum[:4]), "-") + ".sql"
}

// ignoreEscaper protects what .gitignore reads as a pattern.
var ignoreEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

// ignoreLine returns the line for .gitignore if git would pick the file up.
func ignoreLine(env Env, path string) string {
	root, ok := config.RepoRoot(env.Dir)
	if !ok {
		return ""
	}
	var exit *exec.ExitError
	err := exec.Command("git", "-C", root, "check-ignore", "-q", "--", path).Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "" // It is ignored, or git cannot tell.
	}
	// Only the name of the file is cut. A folder can have a dash as well.
	folder, name := filepath.Split(shorten(root, path))
	table, _, _ := strings.Cut(name, "-")
	return "/" + ignoreEscaper.Replace(filepath.ToSlash(folder)) + table + "-*.sql"
}

// loadLocal writes the slice into the local database, without a terminal.
func loadLocal(ctx context.Context, cfg settings, env Env, target *load.Target, res *slice.Result, declared []*schema.Relation, related bool) error {
	stderr := env.Stderr
	plan, err := target.Prepare(ctx, res)
	if err != nil {
		return fmt.Errorf("nothing was loaded: %w", err)
	}
	logf(stderr, "target: database %s at %s, the server calls itself %s, MySQL %s", target.Database, target.Address(), target.Host, target.Version)
	logf(stderr, "check this name. A local port or socket can lead to a remote server through a tunnel or proxy, and rowpull cannot see that.")
	if related {
		logf(stderr, "warning: this server shares replication history with the source, so it can be a replica of it or a copy")
	}
	existing := cfg.existing
	if plan.Existing > 0 {
		logf(stderr, "%s with the same key already there: %s", count(plan.Existing, "row"), strings.Join(plan.Tables, ", "))
		if existing == load.Refuse {
			return errors.New("nothing was loaded. Choose --existing skip to keep the local rows, or --existing replace to overwrite them")
		}
	}
	// Before the first write, and again inside the transaction.
	if err := target.CheckReferences(ctx, res, plan, existing, declared); err != nil {
		return fmt.Errorf("nothing was loaded: %w", err)
	}
	triggers := strings.Join(plan.Triggers(existing), ", ")
	if triggers != "" {
		logf(stderr, "warning: your triggers on %s will run. If the load fails, its rows are rolled back, but not what a trigger wrote to a table without transactions, such as MyISAM", triggers)
	}
	if !cfg.yes {
		return errors.New("nothing was loaded. Without a terminal, --load needs --yes")
	}
	done, err := target.Load(ctx, res, plan, existing, declared)
	if err != nil {
		return loadError(err, triggers, cfg, target)
	}
	logf(stderr, "loaded into %s: %s", target.Database, done)
	return nil
}

// loadError says how much is certain after a failed load.
func loadError(err error, triggers string, cfg settings, target *load.Target) error {
	switch {
	case errors.Is(err, load.ErrCommitUnknown):
		return fmt.Errorf("%w. Look at table %s in %s before you try again", err, cfg.seed.Table, target.Database)
	case triggers != "":
		return fmt.Errorf("the load failed and its rows were rolled back, but what the triggers on %s wrote elsewhere may remain: %w", triggers, err)
	}
	return fmt.Errorf("the load failed and its rows were rolled back: %w", err)
}
