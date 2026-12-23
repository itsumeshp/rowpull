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
	"github.com/itsumeshp/rowpull/internal/ui"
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

// runSetup is 'rowpull init'. On a terminal it is the first half of an export.
func runSetup(ctx context.Context, cfg settings, env Env) error {
	created := cfg.project == nil
	if created {
		cfg.project = newProject(env.Dir)
	}
	name := shorten(env.Dir, cfg.project.path)
	if env.UI != nil {
		var err error
		if cfg.masker, err = mask.NewMasker(cfg.maskKey); err != nil {
			return err
		}
		env.UI.Print(header(cfg)...)
		if err := decide(ctx, cfg, env); err != nil {
			return err
		}
		env.UI.Print(nil, ui.Line{{Style: ui.Good, Text: "  ✓ SAVED   "}, {Style: ui.Bold, Text: name}}, nil)
		if cfg.seed.Table != "" {
			env.UI.PrintWhole(ui.Line{{Style: ui.Bold, Text: "  Next:  "}, {Style: ui.Accent, Text: "rowpull " + quoteArg(cfg.seed.Table+":"+cfg.seed.Raw)}}, nil)
		}
		return nil
	}
	if created {
		logf(env.Stderr, "creating %s", name)
	} else {
		logf(env.Stderr, "using %s", name)
	}
	g, err := gather(ctx, cfg, env)
	if err != nil {
		return err
	}
	added := policy.MergeTables(g.sc, cfg.project.Policy, g.tables)
	if err := cfg.project.save(); err != nil {
		return err
	}
	return reportSetup(cfg, env, g, added)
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

// gathered is what the source says before any question.
type gathered struct {
	sc     *schema.Schema // With the relations of the project.
	tables []string       // The tables to ask about.
	proven []relations.Finding
	unsure []relations.Finding
}

// gather finds the tables and the relations to ask about. It closes the
// connection, so no transaction waits for the user.
func gather(ctx context.Context, cfg settings, env Env) (*gathered, error) {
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
		found, err := reader.detect(sc, rel, newView(env, cfg.verbose).note)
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
			if !f.Undeclared() {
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

// reportSetup is the end of init without a terminal.
func reportSetup(cfg settings, env Env, g *gathered, added []policy.Added) error {
	for _, a := range added {
		if _, err := fmt.Fprintf(cleaner{env.Stdout}, "added: %s\n", a); err != nil {
			return err
		}
	}
	questions := cfg.project.Policy.Questions(g.sc, g.tables)
	for _, q := range questions {
		if _, err := fmt.Fprintf(cleaner{env.Stdout}, "review: %s in %s\n", q.Column, tablesOf(q, false)); err != nil {
			return err
		}
	}
	links := append(slices.Clone(g.proven), g.unsure...)
	for _, f := range links {
		if _, err := fmt.Fprintf(cleaner{env.Stdout}, "possible relation: %s\n", f); err != nil {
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
		return nil, nil, unknownTable(sc, s)
	}
	key, err := s.Key(table)
	return table, key, err
}

// unknownTable names tables that look similar.
func unknownTable(sc *schema.Schema, wanted seed.Seed) error {
	name := wanted.Table
	s := &stop{what: "There is no table \"" + name + "\", or this user cannot read it.",
		plain: fmt.Errorf("unknown table %q, or this user cannot read it", name)}
	want := strings.TrimSuffix(strings.ToLower(name), "s")
	var near []string
	for _, t := range sc.TableNames() {
		if lower := strings.ToLower(t); len(want) > 2 && strings.Contains(lower, want) || len(lower) > 3 && strings.Contains(want, strings.TrimSuffix(lower, "s")) {
			near = append(near, t)
		}
	}
	const most = 5
	if len(near) > 0 {
		far := func(t string) int { return max(len(t)-len(name), len(name)-len(t)) }
		slices.SortStableFunc(near, func(a, b string) int { return far(a) - far(b) })
		s.next = settings{seed: seed.Seed{Table: near[0], Raw: wanted.Raw}}.exportCommand()
		s.why = "Did you mean one of these?\n  " + strings.Join(near[:min(most, len(near))], "\n  ")
	}
	return s
}

func collect(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, cfg settings, table *schema.Table, key []schema.Value) (*slice.Result, error) {
	res, err := slice.Collect(ctx, sc, snap, table, key, cfg.opts)
	if errors.Is(err, slice.ErrSeedNotFound) {
		key := strings.Join(table.ColumnNames(table.Key), ", ")
		return nil, &stop{what: "There is no such row in " + table.Name + ".", why: "rowpull looked for the given value in the key (" + key + "). Is the id right, and is this the right database?",
			plain: fmt.Errorf("no row in %s has the given key (%s)", table.Name, key)}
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
