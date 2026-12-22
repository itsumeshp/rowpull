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
	"github.com/itsumeshp/rowpull/internal/leak"
	"github.com/itsumeshp/rowpull/internal/load"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// shownOpen is the number of undecided columns that a short report names.
const shownOpen = 10

// runExport is the daily command.
func runExport(ctx context.Context, cfg settings, env Env) error {
	stdout, stderr := env.Stdout, env.Stderr
	detail := cfg.verbose || cfg.dryRun
	if cfg.project == nil && cfg.policy == "" && !cfg.unsafe && !cfg.dryRun {
		return offerSetup(ctx, cfg, env) // Only with a terminal, see complete.
	}
	if cfg.project != nil && !cfg.projectSaid {
		sayProject(cfg, env)
		cfg.projectSaid = true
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
	var masker *mask.Masker
	if pol != nil {
		if masker, err = mask.NewMasker(cfg.maskKey); err != nil {
			return err
		}
	}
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
			return fmt.Errorf("policy %s does not match the schema, nothing was exported:\n%w", policyName, err)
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
	if detail {
		logf(stderr, "collected %d row(s) from %d table(s) with %d row lookup queries", res.Total(), len(res.Tables), snap.Queries())
	}
	setup := settings{seed: cfg.seed}.initCommand()
	advice := "run 'rowpull relations suggest' for the full list, then declare or ignore each of them in the relations file"
	if cfg.project != nil && cfg.relations == "" {
		advice = "run '" + setup + "' to accept or ignore them"
	}
	if err := warnUndeclared(ctx, snap, sc, rel, res, cfg.strict, advice, stderr); err != nil {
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
	if len(open) > 0 {
		if cfg.usesProject() && env.Interactive && !cfg.dryRun {
			closeSource()
			return decideNow(ctx, cfg, env, sc, res)
		}
		return blocked(cfg, open, detail, setup)
	}
	if pol != nil {
		original := res
		if res, err = plan.Apply(ctx, snap, masker, res); err != nil {
			return fmt.Errorf("nothing was exported: %w", err)
		}
		err := checkLeftovers(original, res, decisions, cfg.dryRun, detail, stdout, stderr)
		var left *leftoverError
		if errors.As(err, &left) && cfg.usesProject() && env.Interactive && !cfg.dryRun {
			closeSource()
			return settleLeftovers(ctx, cfg, env, sc, left.findings)
		}
		if err != nil {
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
	closeSource()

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
	if err := writeOutput(cfg, env, table, res, decisions); err != nil {
		return err
	}
	if target != nil {
		return loadLocal(ctx, cfg, env, target, res, sc.Relations, related)
	}
	return nil
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// sayProject names the file and what is taken from it.
func sayProject(cfg settings, env Env) {
	name := shorten(env.Dir, cfg.project.path)
	switch {
	case cfg.usesProject() && cfg.relations == "":
		logf(env.Stderr, "using %s", name)
	case cfg.usesProject():
		logf(env.Stderr, "using the policy of %s, and the relations of %s", name, cfg.relations)
	case cfg.relations == "":
		logf(env.Stderr, "using only the relations of %s", name)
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
func blocked(cfg settings, open []policy.Problem, detail bool, setup string) error {
	const text = "the policy has no final decision for this slice, %d still open, nothing was exported:\n%w"
	if !cfg.usesProject() {
		return fmt.Errorf(text, len(open), policy.Errors(open))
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
	return fmt.Errorf(text, len(open), errors.New(lines+"\nrun '"+setup+"' in a terminal to decide them"))
}

// offerSetup starts init when there is no rowpull.json yet.
func offerSetup(ctx context.Context, cfg settings, env Env) error {
	ok, err := env.prompts().yes(ctx, "There is no "+config.Name+" here yet, and nothing is exported without it. Set it up now?", true)
	if err != nil || !ok {
		if err == nil || errors.Is(err, errQuit) {
			err = fmt.Errorf("nothing was exported. Run '%s' when you are ready", settings{seed: cfg.seed}.initCommand())
		}
		return err
	}
	cfg.command = "setup"
	return runSetup(ctx, cfg, env)
}

// decideNow asks for the undecided columns of this slice and starts again.
func decideNow(ctx context.Context, cfg settings, env Env, sc *schema.Schema, res *slice.Result) error {
	tables := tableNames(res)
	added := policy.MergeTables(sc, cfg.project.Policy, tables)
	if err := cfg.project.save(); err != nil {
		return err
	}
	describeAdded(env, added)
	n := len(cfg.project.Policy.Questions(sc, tables))
	if n > 0 {
		ok, err := env.prompts().yes(ctx, fmt.Sprintf("\nThe tables of this record have %s without a decision, and nothing is exported before that. Decide now?", count(n, "column name")), true)
		if err == nil && ok {
			err = decide(ctx, env.prompts(), sc, cfg.project, tables, oneOff{cfg.dsn})
		}
		if err != nil && !stopped(err) {
			return err
		}
		if n = len(cfg.project.Policy.Questions(sc, tables)); n > 0 || err != nil {
			return fmt.Errorf("nothing was exported, %s left without a decision. Your answers are saved, run the command again to continue", count(n, "column name"))
		}
	}
	return runExport(ctx, cfg, env)
}

// settleLeftovers asks what to do with kept columns that hold masked values, and
// starts again.
func settleLeftovers(ctx context.Context, cfg settings, env Env, sc *schema.Schema, findings []leak.Finding) error {
	ask := env.prompts()
	ev := oneOff{cfg.dsn}
	groups := sc.Groups()
	ask.say("\nNothing is exported yet. Values that are masked in one column are still readable in another (%d):", len(findings))
	for _, f := range findings {
		ask.say("\n  %s", f)
		refs := []schema.ColumnRef{f.Column}
		if g := groups[f.Column]; g != nil {
			refs = g
		}
		var options []option
		fallback := ""
		if m, ok := policy.MaskFor(sc, refs); ok && f.Action == mask.Keep {
			options, fallback = append(options, option{word: "mask", hint: "it too (" + string(m.Action) + ")"}), "mask"
		}
		if f.Action == mask.Keep {
			options = append(options, option{word: "allow", hint: "(the values stay readable)"})
		}
		answer, err := ask.choose(ctx, fallback, append(options, option{word: "quit"})...)
		if err != nil && !stopped(err) {
			return err
		}
		if err != nil || answer == "quit" {
			return errors.New("nothing was exported. Run the command again to continue")
		}
		before, err := broken(ctx, ev, sc, cfg.project.Policy)
		if err != nil {
			return err
		}
		old := cfg.project.Policy.Clone()
		if answer == "allow" {
			cfg.project.Policy.Set([]schema.ColumnRef{f.Column}, mask.Decision{Action: mask.Keep, AllowLeftovers: true})
		} else {
			cfg.project.Policy.AnswerMask(sc, policy.Question{Column: f.Column.Column().Name, Refs: refs})
		}
		after, err := broken(ctx, ev, sc, cfg.project.Policy)
		if err != nil {
			return err
		}
		if len(after) > len(before) {
			cfg.project.Policy = old
			return fmt.Errorf("nothing was exported, because that does not work for %s:\n  %s", f.Column, strings.Join(after, "\n  "))
		}
		if err := cfg.project.save(); err != nil {
			return err
		}
	}
	return runExport(ctx, cfg, env)
}

// writeOutput sends the SQL to --out, to stdout, or to a file named after the
// seed when stdout is a screen.
func writeOutput(cfg settings, env Env, table *schema.Table, res *slice.Result, decisions mask.Decisions) error {
	path := cfg.out
	named := path != ""
	switch {
	case named:
	case cfg.load:
		return nil
	case env.StdoutTerminal || cfg.toFile:
		path = filepath.Join(env.Dir, fileName(cfg.seed, table, decisions))
	default:
		if err := dump.Write(env.Stdout, res); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
		return nil
	}
	if err := checkOverwrite(path); err != nil {
		return err
	}
	if err := writeFile(path, res); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	logf(env.Stderr, "wrote %s", shorten(env.Dir, path))
	if !named {
		suggestIgnore(env, path)
	}
	return nil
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

// suggestIgnore mentions .gitignore if git would pick the file up.
func suggestIgnore(env Env, path string) {
	root, ok := config.RepoRoot(env.Dir)
	if !ok {
		return
	}
	var exit *exec.ExitError
	err := exec.Command("git", "-C", root, "check-ignore", "-q", "--", path).Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return // It is ignored, or git cannot tell.
	}
	table, _, _ := strings.Cut(shorten(root, path), "-")
	logf(env.Stderr, "tip: keep it out of git, add this line to .gitignore: /%s-*.sql", filepath.ToSlash(table))
}

// loadLocal writes the slice into the local database after a confirmation.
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
		if existing == load.Refuse && !env.Interactive {
			return errors.New("nothing was loaded. Choose --existing skip to keep the local rows, or --existing replace to overwrite them")
		}
		if existing == load.Refuse {
			answer, err := env.prompts().choose(ctx, "", option{word: "skip", hint: "(keep the local rows)"},
				option{word: "replace", hint: "(overwrite them)"}, option{word: "quit"})
			if err != nil || answer == "quit" {
				return errors.Join(errors.New("nothing was loaded"), hideQuit(err))
			}
			existing = load.Existing(answer)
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
		if !env.Interactive {
			return errors.New("nothing was loaded. Without a terminal, --load needs --yes")
		}
		ok, err := env.prompts().yes(ctx, fmt.Sprintf("Load into %s: %s?", target.Database, plan.Counts(existing)), false)
		if err != nil || !ok {
			return errors.Join(errors.New("nothing was loaded"), hideQuit(err))
		}
	}
	done, err := target.Load(ctx, res, plan, existing, declared)
	switch {
	case errors.Is(err, load.ErrCommitUnknown):
		return fmt.Errorf("%w. Look at table %s in %s before you try again", err, cfg.seed.Table, target.Database)
	case err != nil && triggers != "":
		return fmt.Errorf("the load failed and its rows were rolled back, but what the triggers on %s wrote elsewhere may remain: %w", triggers, err)
	case err != nil:
		return fmt.Errorf("the load failed and its rows were rolled back: %w", err)
	}
	logf(stderr, "loaded into %s: %s", target.Database, done)
	return nil
}

func hideQuit(err error) error {
	if errors.Is(err, errQuit) {
		return nil
	}
	return err
}
