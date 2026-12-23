package cli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/itsumeshp/rowpull/internal/load"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// summary counts what is in the result.
func summary(res *slice.Result, decisions mask.Decisions) string {
	rows := count(res.Total(), "row")
	if !res.Masked {
		return rows + ", NOTHING hidden"
	}
	return rows + ", " + count(maskedColumns(res, decisions), "column") + " hidden"
}

// limits says in one line how safe the result is.
func (v *view) limits(res *slice.Result, policy bool) {
	switch {
	case res.Masked:
		v.aside("Hidden is not anonymous. Visible columns are real and can still identify people.")
	case policy:
		v.warn("", "Nothing is hidden: rowpull.json or your policy hides no column of these tables. This is REAL data.")
	default:
		v.warn("", "UNMASKED: this is REAL data. Treat it like the source database.")
	}
}

// showDone is the last screen of an export. path is empty when the SQL went to a
// pipe or a redirected file.
func showDone(cfg settings, env Env, v *view, res *slice.Result, decisions mask.Decisions, policy bool, path string) {
	name := "SQL written to the standard output"
	if path != "" {
		name = shorten(env.Dir, path)
	}
	env.UI.Print(nil)
	env.UI.PrintWhole(ui.Line{{Style: ui.Good, Text: "  ✓ DONE   "}, {Style: ui.Accent, Text: name}, {Text: "   " + summary(res, decisions)}})
	v.limits(res, policy)
	if cfg.decided {
		v.aside("Your choices are saved in " + cfg.project.name + ". The next export asks nothing.")
	}
	if path != "" && cfg.out == "" {
		if line := ignoreLine(env, path); line != "" {
			v.aside("Keep it out of git. Add this line to .gitignore: " + line)
		}
	}
	v.flush()
	if !cfg.load {
		env.UI.PrintWhole(nil, ui.L("  Next: load it into your local database"), ui.S(ui.Accent, "        "+cfg.exportCommand()+" --load"))
	}
	if cfg.usesProject() {
		env.UI.PrintWhole(ui.L("  Change what is hidden:"), ui.S(ui.Accent, "        "+cfg.initCommand()))
	}
	env.UI.Print(nil)
}

// exportCommand is the short command for the record.
func (c settings) exportCommand() string {
	return strings.TrimSuffix("rowpull "+quoteArg(c.seed.Table+":"+c.seed.Raw), ":")
}

// loadScreen shows the target, asks, and writes the slice into it.
func loadScreen(ctx context.Context, cfg settings, env Env, v *view, target *load.Target, table *schema.Table, res *slice.Result, declared []*schema.Relation, related bool, decisions mask.Decisions, policy bool) error {
	done := v.busy("Checking your local database")
	defer func() { done() }()
	plan, err := target.Prepare(ctx, res)
	if err != nil {
		return fmt.Errorf("nothing was loaded: %w", err)
	}
	existing := cfg.existing
	choose := plan.Existing > 0 && existing == load.Refuse
	check := func() error {
		if err := target.CheckReferences(ctx, res, plan, existing, declared); err != nil {
			return fmt.Errorf("nothing was loaded: %w", err)
		}
		return nil
	}
	if !choose {
		if err := check(); err != nil {
			return err
		}
	}
	done()

	field := func(name, value string) ui.Line {
		return ui.Line{{Text: "    " + ui.Pad(name, 14)}, {Style: ui.Accent, Text: value}}
	}
	lines := []ui.Line{nil, ui.S(ui.Warn, "  This will WRITE into"), nil,
		field("database", target.Database),
		field("server", target.Address()),
		field("calls itself", target.Host+", MySQL "+target.Version),
		field("data", summary(res, decisions))}
	if plan.Existing > 0 {
		columns, _ := env.UI.Size()
		name := "already there"
		for _, part := range ui.Wrap(count(plan.Existing, "row")+" with the same key: "+strings.Join(plan.Tables, ", "), columns-20) {
			lines = append(lines, field(name, part))
			name = ""
		}
	}
	v.aside("Check the name. A tunnel can make a remote server look local, and rowpull cannot see that.")
	if related {
		v.warn("", "This server shares replication history with the source. It can be a replica of it, or a copy.")
	}
	v.limits(res, policy)
	lines = append(append(lines, nil), v.lines...)
	v.lines = nil
	env.UI.Print(lines...)

	if choose || !cfg.yes {
		about := func(text string, e load.Existing) string {
			text = plan.Counts(e).String() + ". " + text
			if triggers := strings.Join(plan.Triggers(e), ", "); triggers != "" {
				text += " Your triggers on " + triggers + " will run, and what they write to tables without transactions stays even if the load fails."
			}
			return text
		}
		options := []ui.Option{{Label: "Cancel", About: "Nothing is loaded."}}
		modes := []load.Existing{load.Refuse}
		if choose {
			options = append(options,
				ui.Option{Label: "Load, and keep my local rows", About: about("Adds only what is missing.", load.Skip)},
				ui.Option{Label: "Load, and overwrite my local rows", About: about("Your versions of the replaced rows are lost. There is no undo.", load.Replace)})
			modes = append(modes, load.Skip, load.Replace)
		} else {
			text := "All or nothing: if one row fails, none stays."
			if existing == load.Replace && plan.Existing > 0 {
				text = "Your versions of the replaced rows are lost. There is no undo."
			}
			options = append(options, ui.Option{Label: "Load " + count(res.Total(), "row") + " into " + target.Database, About: about(text, existing)})
			modes = append(modes, existing)
		}
		env.UI.Print(nil)
		at, err := env.UI.Ask(ctx, ui.Menu{Question: "Write into " + target.Database + " at " + target.Address() + "?", Options: options,
			Page: func() []ui.Line { return append(append(header(cfg), lines...), nil) }})
		if err != nil {
			return err
		}
		if at == 0 {
			return ui.ErrCancelled
		}
		existing = modes[at]
		if choose {
			if err := check(); err != nil {
				return err
			}
		}
	} else if triggers := strings.Join(plan.Triggers(existing), ", "); triggers != "" {
		v.warn("", "Your triggers on "+triggers+" will run. What they write to tables without transactions stays even if the load fails.")
		v.flush()
	}
	done = v.busy("Loading")
	counts, err := target.Load(ctx, res, plan, existing, declared)
	done()
	if err != nil {
		return loadStopped(err, strings.Join(plan.Triggers(existing), ", "), cfg, target)
	}
	env.UI.Print(nil, ui.Line{{Style: ui.Good, Text: "  ✓ LOADED   "}, {Style: ui.Accent, Text: target.Database}, {Text: "   " + counts.String()}}, nil)
	env.UI.Print(ui.L("  See it:  database " + target.Database + " at " + target.Address()))
	env.UI.PrintWhole(ui.S(ui.Accent, "           "+lookup(cfg.seed, table, decisions)), nil)
	return nil
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// lookup is the query that shows the loaded record. It names the key only if it is
// one simple value that the policy did not mask: a masked key is not in the copy, and
// the original must not be shown.
func lookup(s seed.Seed, table *schema.Table, decisions mask.Decisions) string {
	query := "select * from " + schema.QuoteIdent(table.Name)
	if len(table.Key) != 1 || !plainKey.MatchString(s.Raw) ||
		decisions[schema.ColumnRef{Table: table, Col: table.Key[0]}].Masks() {
		return query + " limit 10;"
	}
	column := table.Columns[table.Key[0]]
	value := "'" + s.Raw + "'"
	switch column.Kind {
	case schema.KindInt:
		value = s.Raw
	case schema.KindBit, schema.KindBinary:
		return query + " limit 10;" // The text on the command line is not how SQL writes it.
	}
	return query + " where " + schema.QuoteIdent(column.Name) + " = " + value + ";"
}

// loadStopped is loadError for the terminal.
func loadStopped(err error, triggers string, cfg settings, target *load.Target) error {
	s := &stop{plain: loadError(err, triggers, cfg, target), what: "The load failed. Its rows were rolled back.", why: err.Error()}
	switch {
	case errors.Is(err, load.ErrCommitUnknown):
		s.what = "The connection broke at the last moment. The rows may be there or not."
		s.why = "Look at table " + cfg.seed.Table + " in " + target.Database + " before you try again.\n" + err.Error()
	case triggers != "":
		s.what = "The load failed. Its rows were rolled back, but not everything may be."
		s.why = "What your triggers on " + triggers + " wrote to tables without transactions may remain.\n" + err.Error()
	case errors.Is(err, context.Canceled):
		return s.plain // An interrupt, and it is certain that nothing stayed.
	}
	return s
}
