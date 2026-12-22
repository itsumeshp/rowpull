package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
)

// maxRounds ends the search for relations. Each round follows the relations of
// the one before.
const maxRounds = 20

func parseInitArgs(args []string) (settings, error) {
	cfg := settings{command: "setup"}
	fs := flag.NewFlagSet("rowpull init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&cfg.dsn, "dsn", "", "")
	fs.IntVar(&cfg.opts.Depth, "depth", defaultDepth, "")
	fs.IntVar(&cfg.opts.MaxChildren, "max-children", defaultMaxChildren, "")
	seeds, err := parseMixed(fs, args)
	if err != nil {
		return cfg, err
	}
	if len(seeds) > 1 {
		return cfg, errors.New("use 'rowpull init orders:48213', or 'rowpull init' for all tables")
	}
	if len(seeds) == 1 {
		if cfg.seed, err = seed.Parse(seeds[0]); err != nil {
			return cfg, err
		}
	}
	return cfg, checkLimits(cfg.opts)
}

// runSetup is 'rowpull init'.
func runSetup(ctx context.Context, cfg settings, env Env) error {
	proj := cfg.project
	if proj == nil {
		proj = newProject(env.Dir)
		cfg.project = proj
	}
	name := shorten(env.Dir, proj.path)
	verb := "using"
	if proj.disk == nil {
		verb = "creating"
	}
	logf(env.Stderr, "%s %s", verb, name)
	if env.Interactive && cfg.seed.Table == "" {
		var err error
		if cfg.seed, err = askSeed(ctx, env.prompts()); err != nil {
			return endSetup(env, cfg, err)
		}
	}

	seen := map[string]bool{}
	g, err := gather(ctx, cfg, env, seen)
	if err != nil {
		return err
	}
	// An answer can bring in more tables, and those can have links as well.
	for env.Interactive && len(g.proven)+len(g.unsure) > 0 {
		if err := askRelations(ctx, cfg, env, g); err != nil {
			return endSetup(env, cfg, err)
		}
		for _, f := range append(g.proven, g.unsure...) {
			seen[f.String()] = true
		}
		if g, err = gather(ctx, cfg, env, seen); err != nil {
			return err
		}
	}
	added := policy.MergeTables(g.sc, proj.Policy, g.tables)
	if err := proj.save(); err != nil {
		return err
	}
	if !env.Interactive {
		return reportSetup(cfg, env, g, added)
	}
	describeAdded(env, added)
	if err := decide(ctx, env.prompts(), g.sc, proj, g.tables, oneOff{cfg.dsn}); err != nil {
		return endSetup(env, cfg, err)
	}
	left := len(proj.Policy.Questions(g.sc, g.tables))
	bad, err := broken(ctx, oneOff{cfg.dsn}, g.sc, proj.Policy)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s has entries that do not fit the database and block every export, please correct them:\n  %s", name, strings.Join(bad, "\n  "))
	}
	logf(env.Stderr, "saved %s. It holds no data and no password, so commit it.", name)
	if left > 0 {
		logf(env.Stderr, "%d column name(s) are still undecided and block exports. Run '%s' to decide them.", left, cfg.initCommand())
		return nil
	}
	if cfg.seed.Table == "" {
		logf(env.Stderr, "next: rowpull orders:48213, with a table and id of your own")
		return nil
	}
	export, err := env.prompts().yes(ctx, "\nExport "+cfg.seed.Table+":"+cfg.seed.Raw+" now?", true)
	if err != nil || !export {
		return endSetup(env, cfg, err)
	}
	cfg.command, cfg.toFile = "", true
	return runExport(ctx, cfg, env)
}

// endSetup handles an answer that was not given.
func endSetup(env Env, cfg settings, err error) error {
	switch {
	case err == nil:
		logf(env.Stderr, "next: rowpull %s", quoteArg(cfg.seed.Table+":"+cfg.seed.Raw))
		return nil
	case stopped(err):
		if cfg.project.disk != nil {
			logf(env.Stderr, "your answers are saved in %s. Continue with '%s'.", shorten(env.Dir, cfg.project.path), cfg.initCommand())
		} else {
			logf(env.Stderr, "stopped, nothing was saved")
		}
		if errors.Is(err, errQuit) {
			return nil
		}
	}
	return err
}

func (c settings) initCommand() string {
	if c.seed.Table == "" {
		return "rowpull init"
	}
	return "rowpull init " + quoteArg(c.seed.Table+":"+c.seed.Raw)
}

// quoteArg makes an argument safe to paste into a shell.
func quoteArg(arg string) string {
	if strings.Trim(arg, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-:=,.@/") == "" {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func askSeed(ctx context.Context, ask *prompter) (seed.Seed, error) {
	ask.say("\nWhich record do you need first? rowpull then asks only about the tables around it.")
	for {
		text, err := ask.line(ctx, "  Table and id, such as orders:48213 (Enter = all tables) >")
		if err != nil || text == "" {
			return seed.Seed{}, err
		}
		s, err := seed.Parse(text)
		if err == nil {
			return s, nil
		}
		ask.say("  %v", err)
	}
}

// gathered is what the source says before any question.
type gathered struct {
	sc     *schema.Schema // With the relations of the project.
	tables []string       // The tables to ask about.
	proven []relations.Finding
	unsure []relations.Finding
}

// gather finds the tables and the relations to ask about. It closes the
// connection, so no transaction waits for the user.
// Links in seen were asked about before, so they are left out.
func gather(ctx context.Context, cfg settings, env Env, seen map[string]bool) (*gathered, error) {
	snap, sc, rel, err := connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	if err := snap.CheckReadable(ctx, sc); err != nil {
		return nil, err
	}
	g := &gathered{sc: sc, tables: sc.TableNames()}
	var key []schema.Value
	if cfg.seed.Table != "" {
		table, k, err := seedKey(sc, cfg.seed)
		if err != nil {
			return nil, err
		}
		cfg.seed.Table, key = table.Name, k
	}
	reader := newTypeReader(ctx, snap, suggestQueryTime, suggestTotalTime)
	weighed := map[string]relations.Finding{}
	for range maxRounds {
		// Later rounds follow what the data has confirmed, to see where it leads.
		// Nothing of this is stored before the user agrees.
		if len(g.proven) > 0 {
			if sc, err = snap.Schema(ctx); err != nil {
				return nil, fmt.Errorf("read schema: %w", err)
			}
			if err := rel.Draft(g.proven).Apply(sc); err != nil {
				return nil, fmt.Errorf("apply the relations: %w", err)
			}
			reader.cache = map[schema.ColumnRef][]string{}
		}
		found, err := reader.detect(sc, rel, env.Stderr)
		if err != nil {
			return nil, err
		}
		if key != nil {
			res, err := collect(ctx, snap, sc, cfg, sc.Tables[cfg.seed.Table], key)
			if err != nil {
				return nil, err
			}
			g.tables = tableNames(res)
			found = undeclared(found, res)
		}
		g.unsure = nil
		more := false
		for _, f := range found {
			if !f.Undeclared() || seen[f.String()] {
				continue
			}
			if w, ok := weighed[f.String()]; ok {
				f = w
			} else {
				if err := weigh(ctx, snap, &f, reader.deadline); err != nil {
					return nil, err
				}
				weighed[f.String()] = f
			}
			if (f.Status == relations.Clear || f.Status == relations.Likely) && f.Proven() {
				g.proven = append(g.proven, f)
				more = true
			} else {
				g.unsure = append(g.unsure, f)
			}
		}
		if !more || key == nil {
			break
		}
	}
	return g, nil
}

// askRelations stores the relations that the user accepts, each one at once.
func askRelations(ctx context.Context, cfg settings, env Env, g *gathered) error {
	ask := env.prompts()
	if len(g.proven) > 0 {
		ask.say("\nLinks between tables that MySQL does not know (%d). Every sampled value exists in the other table.", len(g.proven))
		for _, f := range g.proven {
			ask.say("    %s  (%d of %d)", f, f.Found, f.Checked)
		}
		ask.say("  Few values can match by chance, so check that the names make sense.\n  An accepted link is followed, so the copy has these rows too.")
		answer, err := ask.choose(ctx, "accept all", option{word: "accept all"}, option{word: "one by one"}, option{word: "none"}, option{word: "quit"})
		switch {
		case err != nil:
			return err
		case answer == "quit":
			return errQuit
		case answer == "accept all":
			if err := storeRelations(ctx, cfg, cfg.project.Relations.Draft(g.proven)); err != nil {
				return err
			}
		case answer == "one by one":
			if err := askEach(ctx, ask, cfg, g.proven); err != nil {
				return err
			}
		}
	}
	if len(g.unsure) > 0 {
		ask.say("\n%d more column(s) look like links, but the data does not prove it.", len(g.unsure))
		look, err := ask.yes(ctx, "  Look at them now? If not, exports warn about them.", false)
		if err != nil {
			return err
		}
		if look {
			return askEach(ctx, ask, cfg, g.unsure)
		}
	}
	return nil
}

// storeRelations saves relations after it has checked them against the source. A
// relation that does not fit would make the file unusable.
func storeRelations(ctx context.Context, cfg settings, rel relations.Config) error {
	before := cfg.project.Relations
	cfg.project.Relations = rel
	snap, _, _, err := connect(ctx, cfg)
	if err != nil {
		cfg.project.Relations = before
		return err
	}
	_ = snap.Close() // Read-only, nothing can be lost.
	return cfg.project.save()
}

func askEach(ctx context.Context, ask *prompter, cfg settings, found []relations.Finding) error {
	for i, f := range found {
		ask.say("\n[%d of %d] %s\n  %s", i+1, len(found), f, f.Note)
		if len(f.Unmapped) > 0 {
			ask.say("  types without a table: %s", strings.Join(f.Unmapped, ", "))
		}
		options := []option{{word: "not a link"}, {word: "skip"}, {word: "quit"}}
		if f.Types != nil || len(f.Targets) == 1 {
			options = append([]option{{word: "accept"}}, options...)
		} else if len(f.Targets) > 1 {
			ask.say("  More than one table fits. Skip it, and name the right one in the file.")
		}
		answer, err := ask.choose(ctx, "", options...)
		if err != nil {
			return err
		}
		next := cfg.project.Relations
		switch answer {
		case "accept":
			f.Status = relations.Likely // The user has decided.
			next = next.Draft([]relations.Finding{f})
		case "not a link":
			next.Ignore = append(slices.Clone(next.Ignore), relations.Ignore{Table: f.Child.Name, Columns: f.Child.ColumnNames(f.Cols)})
		case "quit":
			return errQuit
		default:
			continue
		}
		if err := storeRelations(ctx, cfg, next); err != nil {
			if ctx.Err() != nil {
				return errInterrupted
			}
			ask.say("  That does not work, nothing was changed: %v", err)
		}
	}
	return nil
}

// describeAdded says in a few lines what was decided without a question.
func describeAdded(env Env, added []policy.Added) {
	masked, kept := map[string]bool{}, 0
	for _, a := range added {
		switch {
		case a.Column == "" || a.Decision.Action == mask.Review:
		case a.Decision.Action == mask.Keep:
			kept++
		default:
			masked[a.Column] = true
		}
	}
	if len(masked) == 0 && kept == 0 {
		return
	}
	ask := env.prompts()
	ask.say("\nDecided from names and types, please check them in the file later:")
	if len(masked) > 0 {
		names := make([]string, 0, len(masked))
		for name := range masked {
			names = append(names, name)
		}
		slices.Sort(names)
		ask.say("  masked: %s", strings.Join(names, ", "))
	}
	if kept > 0 {
		ask.say("  kept:   %d ids, numbers and fixed choices", kept)
	}
}

// reportSetup is the end of init without a terminal.
func reportSetup(cfg settings, env Env, g *gathered, added []policy.Added) error {
	for _, a := range added {
		if _, err := fmt.Fprintf(env.Stdout, "added: %s\n", a); err != nil {
			return err
		}
	}
	questions := cfg.project.Policy.Questions(g.sc, g.tables)
	for _, q := range questions {
		if _, err := fmt.Fprintf(env.Stdout, "review: %s in %s\n", q.Column, tablesOf(q, false)); err != nil {
			return err
		}
	}
	links := append(slices.Clone(g.proven), g.unsure...)
	for _, f := range links {
		if _, err := fmt.Fprintf(env.Stdout, "possible relation: %s\n", f); err != nil {
			return err
		}
	}
	logf(env.Stderr, "wrote %s. %d column name(s) are undecided and block exports, %d possible relation(s) were not added. "+
		"Run '%s' in a terminal to decide, or edit the file.", shorten(env.Dir, cfg.project.path), len(questions), len(links), cfg.initCommand())
	return nil
}

func seedKey(sc *schema.Schema, s seed.Seed) (*schema.Table, []schema.Value, error) {
	table, ok := sc.Table(s.Table)
	if !ok {
		return nil, nil, fmt.Errorf("unknown table %q, or this user cannot read it", s.Table)
	}
	key, err := s.Key(table)
	return table, key, err
}

func collect(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, cfg settings, table *schema.Table, key []schema.Value) (*slice.Result, error) {
	res, err := slice.Collect(ctx, sc, snap, table, key, cfg.opts)
	if errors.Is(err, slice.ErrSeedNotFound) {
		return nil, fmt.Errorf("no row in %s has the given key (%s)", table.Name, strings.Join(table.ColumnNames(table.Key), ", "))
	}
	return res, err
}

func tableNames(res *slice.Result) []string {
	out := make([]string, len(res.Tables))
	for i, t := range res.Tables {
		out[i] = t.Table.Name
	}
	return out
}
