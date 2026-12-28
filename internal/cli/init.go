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
	fs.BoolVar(&cfg.allowOther, "allow-other-database", false, "")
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
		if cfg.seed, err = parseSeed(seeds[0]); err != nil {
			return cfg, err
		}
	}
	return cfg, checkLimits(cfg.opts)
}

// runSetup is 'rowpull init'. On a terminal it is the first half of an export.
func runSetup(ctx context.Context, cfg settings, env Env) error {
	created := cfg.project.disk == nil
	name := shorten(env.Dir, cfg.project.path)
	if env.UI != nil {
		var err error
		if cfg.masker, err = mask.NewMasker(cfg.maskKey); err != nil {
			return err
		}
		cfg.showHeader(env)
		initial := cfg.project.Policy.Clone()
		older, err := offerHiding(ctx, cfg, env)
		if err != nil {
			return err
		}
		cfg.pol = cfg.project.Policy
		p, asked, err := decide(ctx, cfg, env)
		if err != nil {
			return err
		}
		saved := ""
		if !asked { // Nothing to ask, so this is about changing a decision.
			env.UI.Print(p.news(env)...)
			n, err := p.review(ctx, cfg, env)
			if err != nil {
				return err
			}
			changed := countChanged(initial, cfg.project.Policy, p)
			saved = "   " + count(changed, "decision") + " changed"
			if len(p.added) > 0 {
				saved = "   " + count(len(p.added), "decision") + " added, " + count(changed, "decision") + " changed"
			}
			if n == 0 && (cfg.project.database != "" || older > 0 || p.changed) { // Nothing else was saved.
				if err := cfg.saveProject(env); err != nil {
					return err
				}
			}
		} else if len(p.added) > 0 {
			env.UI.Print(p.news(env)...)
			saved = "   " + count(len(p.added), "decision") + " added"
			if changed := len(initial.Changed(p.sc, cfg.project.Policy)); changed > 0 {
				saved += ", " + count(changed, "decision") + " changed"
			}
		}
		env.UI.Print(nil, ui.Line{{Style: ui.Good, Text: "  ✓ SAVED   "}, {Style: ui.Accent, Text: name}, {Text: saved}}, nil)
		if !asked && len(p.lost) > 0 { // The first screen shows it otherwise.
			v := newView(env, cfg.verbose)
			v.warn("", lostText(p.lost, false)+". Their rows are not copied.")
			env.UI.Print(append(v.lines, nil)...)
		}
		if cfg.seed.Table != "" {
			env.UI.PrintWhole(ui.Line{{Text: "  Next:  "}, {Style: ui.Accent, Text: cfg.exportCommand()}}, nil)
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
	if err := cfg.saveProject(env); err != nil {
		return err
	}
	return reportSetup(cfg, env, g, added)
}

// countChanged returns the net number of existing decisions changed from initial, plus
// any newly added decisions that were then changed in review.
func countChanged(initial, current *policy.Policy, p *proposal) int {
	changed := len(initial.Changed(p.sc, current))
	now := current.Decisions(p.sc)
	for _, ref := range p.added {
		if now[ref] != p.decisions[ref] {
			changed++
		}
	}
	return changed
}

func (c settings) initCommand() string {
	if c.seed.Table == "" {
		return "rowpull init"
	}
	return "rowpull init " + strings.TrimPrefix(c.exportCommand(), "rowpull ")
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
	lost   []relations.Finding // Links of the record that lead to no known table.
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
			g.lost = lost(found, res)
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
	v := newView(env, false)
	if len(g.lost) > 0 {
		v.warn("warning: "+lostText(g.lost, false)+". Their rows are not copied.", "")
	}
	pol := cfg.project.Policy
	warnOld(pol.MovedBirths(g.sc), pol.ShownPersonal(g.sc), cfg, v)
	logf(env.Stderr, "wrote %s. %d column name(s) are undecided and block exports, %d possible relation(s) were not added. "+
		"Run '%s' in a terminal to decide, or edit the file.", shorten(env.Dir, cfg.project.path), len(questions), len(links), cfg.initCommand())
	return nil
}

const (
	birthWhy = " All dates move by the same number of days now, so one known date gives the others away."
	// markAdvice says how to change a file by hand.
	markAdvice = `Use a mask. If the real values are wanted, write {"action": "keep", "personal": true}.`
)

// warnOld tells what older versions decided and a new file would not: dates of birth that
// are only moved, and personal columns that are copied as they are.
func warnOld(births, shown []schema.ColumnRef, cfg settings, v *view) {
	warn := func(text, byHand string) {
		if cfg.usesProject() || cfg.command == "setup" {
			byHand = "To change it, run in a terminal: " + settings{seed: cfg.seed}.initCommand()
		}
		v.warn("warning: "+text+" "+byHand, text+" "+byHand)
	}
	if len(births) > 0 {
		warn(birthText(births)+birthWhy, "Use null or a fixed date.")
	}
	if len(shown) > 0 {
		warn(shownText(shown), markAdvice)
	}
}

func birthText(moved []schema.ColumnRef) string {
	if len(moved) == 1 {
		return "A date of birth is moved, not hidden: " + someColumns(moved) + "."
	}
	return fmt.Sprintf("%d dates of birth are moved, not hidden: %s.", len(moved), someColumns(moved))
}

func shownText(shown []schema.ColumnRef) string {
	if len(shown) == 1 {
		return "1 column looks personal, but is copied as it is: " + someColumns(shown) + "."
	}
	return fmt.Sprintf("%d columns look personal, but are copied as they are: %s.", len(shown), someColumns(shown))
}

// someColumns names the first columns and counts the others.
func someColumns(refs []schema.ColumnRef) string {
	const most = 3
	var names []string
	for _, ref := range refs[:min(most, len(refs))] {
		names = append(names, ref.String())
	}
	if more := len(refs) - most; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(names, ", ")
}

// offerHiding asks whether to hide what older versions did not. The answers are stored
// together with the others. It returns the number of changed columns.
func offerHiding(ctx context.Context, cfg settings, env Env) (int, error) {
	if cfg.project.disk == nil {
		return 0, nil
	}
	done := env.UI.Busy("Reading the tables")
	snap, sc, _, err := connect(ctx, cfg)
	if err == nil {
		_ = snap.Close() // Read-only, nothing can be lost. No transaction waits for the answers.
	}
	done()
	if err != nil {
		return 0, err
	}
	births, err := offerBirths(ctx, cfg, env, sc)
	if err != nil {
		return 0, err
	}
	shown, err := offerShown(ctx, cfg, env, sc, cfg.project.Policy.ShownPersonal(sc))
	return births + shown, err
}

// offerBirths asks about dates of birth that are only moved.
func offerBirths(ctx context.Context, cfg settings, env Env, sc *schema.Schema) (int, error) {
	pol := cfg.project.Policy
	hidden, moved, err := hideOld(ctx, cfg, env, sc, pol.MovedBirths(sc))
	if err != nil || len(moved) == 0 {
		return 0, err
	}
	it, become := "it", "It becomes"
	if len(moved) > 1 {
		it, become = "them", "They become"
	}
	at, err := askOld(ctx, cfg, env, []string{birthText(moved) + birthWhy}, ui.Menu{Question: "Hide " + it + " completely?", Options: []ui.Option{
		{Label: "Yes, hide " + it + " (recommended)", About: become + " empty, or 2000-01-01 where a column needs a value. Saved with the rest."},
		{Label: "No, leave " + it + " as before", About: "Every export will warn about it."}}})
	if err != nil || at != 0 {
		return 0, err
	}
	cfg.project.Policy = hidden
	return len(pol.Changed(sc, hidden)), nil
}

// offerShown asks about these personal columns, which are copied as they are. A no is stored as
// well, so that nobody is asked again.
func offerShown(ctx context.Context, cfg settings, env Env, sc *schema.Schema, refs []schema.ColumnRef) (int, error) {
	pol := cfg.project.Policy
	hidden, shown, err := hideOld(ctx, cfg, env, sc, refs)
	if err != nil || len(shown) == 0 {
		return 0, err
	}
	texts := []string{shownText(shown)}
	linked := slices.DeleteFunc(pol.Changed(sc, hidden), func(r schema.ColumnRef) bool { return slices.Contains(shown, r) })
	if len(linked) > 0 {
		texts = append(texts, "Hiding also changes what is linked to them: "+someColumns(linked)+".")
	}
	it, get := "it", "It gets"
	if len(shown) > 1 {
		it, get = "them", "They get"
	}
	// The text names only some of them, and the answer is about all.
	details := func() (string, []ui.Line) {
		columns, _ := env.UI.Size()
		parts := []part{{title: "Columns that look personal"}}
		for _, ref := range shown {
			parts[0].names = append(parts[0].names, ref.String())
		}
		if len(linked) > 0 {
			parts = addPart(parts, "Linked to them, so hidden together with them", linked)
		}
		return "All columns", confirmDetails(parts, columns)
	}
	at, err := askOld(ctx, cfg, env, texts, ui.Menu{Question: "Hide " + it + "?", Details: details, Options: []ui.Option{
		{Label: "Yes, hide " + it + " (recommended)", About: get + " made-up or empty values. Saved with the rest."},
		{Label: "No, show " + it, About: "The real values are copied. Your answer is saved, so nobody asks again."}}})
	if err != nil {
		return 0, err
	}
	if at != 0 {
		hidden = pol.Clone()
		hidden.Show(sc, shown)
	}
	cfg.project.Policy = hidden
	return len(pol.Changed(sc, hidden)), nil
}

// askOld shows the texts above a question.
func askOld(ctx context.Context, cfg settings, env Env, texts []string, menu ui.Menu) (int, error) {
	page := func() []ui.Line {
		v := newView(env, false)
		for _, text := range texts {
			v.warn("", text)
		}
		return append(append([]ui.Line{nil}, v.lines...), nil)
	}
	env.UI.Print(page()...)
	menu.Page = func() []ui.Line { return append(header(cfg), page()...) }
	return env.UI.Ask(ctx, menu)
}

// hideOld returns a policy that hides the columns, and the columns that it hides. What
// cannot be hidden, or does not fit to the other decisions, is left out.
func hideOld(ctx context.Context, cfg settings, env Env, sc *schema.Schema, refs []schema.ColumnRef) (*policy.Policy, []schema.ColumnRef, error) {
	if len(refs) == 0 {
		return nil, nil, nil
	}
	defer env.UI.Busy("Checking the columns")()
	try := func(from *policy.Policy, refs []schema.ColumnRef) (*policy.Policy, []schema.ColumnRef, error) {
		next := from.Clone()
		next.Hide(sc, refs)
		left := append(next.MovedBirths(sc), next.ShownPersonal(sc)...)
		hidden := slices.DeleteFunc(slices.Clone(refs), func(r schema.ColumnRef) bool { return slices.Contains(left, r) })
		problems, err := worse(ctx, oneOff{cfg.dsn}, sc, from, next)
		if err != nil || len(problems) > 0 {
			return from, nil, err
		}
		return next, hidden, nil
	}
	pol := cfg.project.Policy
	out, hidden, err := try(pol, refs)
	if err != nil || len(hidden) > 0 {
		return out, hidden, err
	}
	// One of them causes it, so go through them one by one.
	for _, ref := range refs {
		next, done, err := try(out, []schema.ColumnRef{ref})
		if err != nil {
			return nil, nil, err
		}
		out, hidden = next, append(hidden, done...)
	}
	return out, hidden, nil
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
	plain := fmt.Sprintf("unknown table %q, or this user cannot read it", wanted.Table)
	s := &stop{what: "There is no table \"" + wanted.Table + "\", or this user cannot read it."}
	if names := near(sc, wanted.Table); len(names) > 0 {
		s.why = "Did you mean one of these?\n  " + strings.Join(names, "\n  ")
		s.next = settings{seed: seed.Seed{Table: names[0], Raw: wanted.Raw}}.exportCommand()
		plain += ". Similar tables: " + strings.Join(names, ", ")
	}
	s.plain = errors.New(plain)
	return s
}

func collect(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, cfg settings, table *schema.Table, key []schema.Value) (*slice.Result, error) {
	res, err := slice.Collect(ctx, sc, snap, table, key, cfg.opts)
	if errors.Is(err, slice.ErrSeedNotFound) {
		return nil, noRow(ctx, snap, sc, cfg, table)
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
