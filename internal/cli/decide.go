package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// oneOff connects for each evaluation. While somebody thinks about a question,
// no transaction stays open on the source.
type oneOff struct{ dsn string }

func (o oneOff) Eval(ctx context.Context, t *schema.Table, cols []int, rows [][]schema.Value, exprs []string) ([][]schema.Value, error) {
	snap, err := source.Open(ctx, o.dsn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	return snap.Eval(ctx, t, cols, rows, exprs)
}

// broken lists the problems that are more than a missing decision.
func broken(ctx context.Context, ev mask.Evaluator, sc *schema.Schema, pol *policy.Policy) ([]string, error) {
	problems, err := policy.Check(ctx, ev, sc, pol)
	if err != nil {
		return nil, fmt.Errorf("check policy: %w", err)
	}
	var out []string
	for _, p := range problems {
		if !p.Open() {
			out = append(out, p.String())
		}
	}
	return out, nil
}

// worse lists the problems that a changed policy adds.
func worse(ctx context.Context, ev mask.Evaluator, sc *schema.Schema, before, after *policy.Policy) ([]string, error) {
	old, err := broken(ctx, ev, sc, before)
	if err != nil {
		return nil, err
	}
	now, err := broken(ctx, ev, sc, after)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(now, func(p string) bool { return slices.Contains(old, p) }), nil
}

// proposal is everything that a person sees before the first answer. Nothing of
// it is stored yet.
type proposal struct {
	sc        *schema.Schema
	seed      *schema.Table // Nil when it is about all tables.
	res       *slice.Result // Nil when it is about all tables.
	links     []relations.Finding
	relations relations.Config // With all links.
	base      *policy.Policy   // Unclear columns are still undecided.
	hidden    *policy.Policy   // Unclear columns are masked.
	unclear   []policy.Question
	named     []policy.Question // Masked because of their name, for the first time.
	stuck     []schema.ColumnRef
	added     []schema.ColumnRef // Decided for the first time, and without a question.
	changed   bool               // Something in base is not in the file yet.
	decisions mask.Decisions     // Of hidden.
	examples  [][2]string
	lost      []relations.Finding // Links of the record that lead to no known table.
	shared    []sharing           // Tables that have only a phone or an email in common.
}

// propose reads the slice with all proven links and masks it. It closes the
// connection, so no transaction waits for the user.
func propose(ctx context.Context, cfg settings, env Env) (*proposal, error) {
	g, err := gather(ctx, cfg, env)
	if err != nil {
		return nil, err
	}
	p := &proposal{links: g.proven, lost: g.lost, relations: cfg.project.Relations.Draft(g.proven)}
	trial := *cfg.project
	file := *cfg.project.File
	file.Relations, trial.File = p.relations, &file
	cfg.project = &trial
	snap, sc, _, err := connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	p.sc = sc
	p.base = cfg.project.Policy.Clone()
	added := policy.MergeTables(sc, p.base, g.tables)
	p.changed = len(added) > 0
	// The type column of a link must stay readable, or the link is lost. A new file
	// gets that from MergeTables, one from before the link was known does not.
	current := p.base.Decisions(sc)
	for _, r := range sc.Relations {
		if ref := (schema.ColumnRef{Table: r.Child, Col: r.TypeCol}); r.Polymorphic() && current[ref].Action == mask.Review {
			p.base.Set([]schema.ColumnRef{ref}, mask.Decision{Action: mask.Keep})
			p.changed = true
		}
	}
	p.unclear = p.base.Questions(sc, g.tables)
	p.named = newlyMasked(sc, added)
	if cfg.project.disk != nil {
		p.added = newlyDecided(sc, cfg.project.Policy, p.base, p.named)
	}
	if p.hidden, p.stuck, err = hide(ctx, snap, sc, p.base, p.unclear); err != nil {
		return nil, err
	}
	p.decisions = p.hidden.Decisions(sc)
	if cfg.seed.Table == "" {
		return p, nil
	}
	plan := mask.NewPlan(sc, p.decisions) // Before the first row is read.
	table, key, err := seedKey(sc, cfg.seed)
	if err != nil {
		return nil, err
	}
	p.seed = table
	if p.res, err = collect(ctx, snap, sc, cfg, table, key); err != nil {
		return nil, err
	}
	p.shared = shared(sc, p.relations, p.res, g.unsure)
	if len(p.stuck) == 0 {
		masked, err := plan.Apply(ctx, snap, cfg.masker, p.res)
		if err != nil {
			return nil, fmt.Errorf("nothing was exported: %w", err)
		}
		p.examples = examples(p.res, masked, p.decisions)
	}
	return p, nil
}

// hide masks the columns of all questions. stuck are those that no mask fits.
func hide(ctx context.Context, ev mask.Evaluator, sc *schema.Schema, base *policy.Policy, questions []policy.Question) (*policy.Policy, []schema.ColumnRef, error) {
	out := base.Clone()
	var stuck []schema.ColumnRef
	for _, q := range questions {
		stuck = append(stuck, out.AnswerMask(sc, q)...)
	}
	problems, err := worse(ctx, ev, sc, base, out)
	if err != nil || len(problems) == 0 {
		return out, stuck, err
	}
	// One of them causes it, so go through them one by one.
	out, stuck = base.Clone(), nil
	for _, q := range questions {
		next := out.Clone()
		left := next.AnswerMask(sc, q)
		if problems, err = worse(ctx, ev, sc, out, next); err != nil {
			return nil, nil, err
		}
		if len(problems) > 0 {
			stuck = append(stuck, q.Refs...)
			continue
		}
		out, stuck = next, append(stuck, left...)
	}
	return out, stuck, nil
}

// newlyDecided lists the columns that only after has a final decision for,
// excluding columns that named already asks about.
func newlyDecided(sc *schema.Schema, before, after *policy.Policy, named []policy.Question) []schema.ColumnRef {
	skip := map[schema.ColumnRef]bool{}
	for _, q := range named {
		for _, ref := range q.Refs {
			skip[ref] = true
		}
	}
	old, now := before.Decisions(sc), after.Decisions(sc)
	final := func(d mask.Decision, ok bool) bool { return ok && d.Action != mask.Review }
	var out []schema.ColumnRef
	for _, name := range sc.TableNames() {
		for i := range sc.Tables[name].Columns {
			ref := schema.ColumnRef{Table: sc.Tables[name], Col: i}
			if skip[ref] {
				continue
			}
			was, had := old[ref]
			if is, has := now[ref]; final(is, has) && !final(was, had) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// newlyMasked groups the masks that were chosen by name, so that somebody can
// take one back.
func newlyMasked(sc *schema.Schema, added []policy.Added) []policy.Question {
	groups := sc.Groups()
	isNew := map[schema.ColumnRef]bool{}
	var order []schema.ColumnRef
	for _, a := range added {
		t := sc.Tables[a.Table]
		if t == nil || a.Column == "" || !a.Decision.Masks() {
			continue
		}
		if i, ok := t.ColumnIndex(a.Column); ok {
			ref := schema.ColumnRef{Table: t, Col: i}
			isNew[ref] = true
			order = append(order, ref)
		}
	}
	var out []policy.Question
	at := map[string]int{}
	for _, ref := range order {
		name := ref.Column().Name
		if g := groups[ref]; g != nil {
			// Related columns change together. If one was decided earlier, that stays.
			if g[0] != ref && isNew[g[0]] || slices.ContainsFunc(g, func(r schema.ColumnRef) bool { return !isNew[r] }) {
				continue
			}
			out = append(out, policy.Question{Column: name, Refs: g, Topic: policy.Personal})
			continue
		}
		if i, ok := at[name]; ok {
			out[i].Refs = append(out[i].Refs, ref)
			continue
		}
		at[name] = len(out)
		out = append(out, policy.Question{Column: name, Refs: []schema.ColumnRef{ref}, Topic: policy.Personal})
	}
	slices.SortStableFunc(out, func(a, b policy.Question) int { return strings.Compare(a.Column, b.Column) })
	return out
}

// examples picks masked values that show what hiding means. It returns only values
// that differ from their original.
func examples(original, masked *slice.Result, decisions mask.Decisions) [][2]string {
	const most = 3
	var out [][2]string
	for _, action := range []mask.Action{mask.PersonName, mask.Email, mask.Phone, mask.StreetAddress} {
		if found, ok := example(original, masked, decisions, action); ok && len(out) < most {
			out = append(out, found)
		}
	}
	return out
}

func example(original, masked *slice.Result, decisions mask.Decisions, action mask.Action) ([2]string, bool) {
	for i, t := range masked.Tables {
		for col := range t.Table.Columns {
			ref := schema.ColumnRef{Table: t.Table, Col: col}
			if decisions[ref].Action != action {
				continue
			}
			for n, row := range t.Rows {
				if v := row[col]; v.Valid && v.Data != "" && v.Data != original.Tables[i].Rows[n][col].Data {
					return [2]string{ref.String(), v.Data}, true
				}
			}
		}
	}
	return [2]string{}, false
}

// decide shows the proposal, asks one question, and stores the answer. asked is false
// when there is nothing to ask. Then new columns such as numbers have their decision in
// cfg.project, and it is up to the caller to save it and to show it.
func decide(ctx context.Context, cfg settings, env Env) (p *proposal, asked bool, err error) {
	v := newView(env, cfg.verbose)
	done := v.busy("Following the links of this record")
	p, err = propose(ctx, cfg, env)
	done()
	if err != nil {
		return nil, false, err
	}
	if cfg.project.disk != nil && len(p.unclear)+len(p.named)+len(p.links)+len(p.stuck) == 0 {
		pol, err := p.offerAdded(ctx, cfg, env, p.hidden)
		if err != nil {
			return nil, false, err
		}
		cfg.project.Policy, p.decisions = pol, pol.Decisions(p.sc)
		return p, false, nil
	}
	page := func() []ui.Line {
		columns, rows := env.UI.Size()
		return p.page(cfg, columns, rows)
	}
	env.UI.Print(page()...)

	const (
		all = iota
		settings
		settingsAndDates
		dates
		choose
		cancel
	)
	hideAll := "Hide everything unclear (safest)"
	if len(p.unclear) == 0 || len(cfg.project.Policy.Tables) > 0 {
		hideAll = "Hide these columns (safest)"
	}
	options := []ui.Option{{Label: hideAll, About: "Real: ids, links, numbers, yes/no and fixed lists. Dates move together."}}
	kinds := []int{all}
	hasDates := slices.ContainsFunc(p.unclear, isTime)
	if kept := p.settings(); len(kept) > 0 {
		names := strings.Join(kept[:min(2, len(kept))], ", ")
		if more := len(kept) - 2; more > 0 {
			names += fmt.Sprintf(" and %d more", more)
		}
		label := "Hide personal data, keep " + count(len(kept), "app setting")
		options = append(options, ui.Option{Label: label, About: "Also real: " + names + ". They look like settings, but text can hold anything. d lists them."})
		kinds = append(kinds, settings)
		if hasDates {
			options = append(options, ui.Option{Label: label + " and real dates", About: "As above, and dates such as created_at stay real. Birth dates stay hidden."})
			kinds = append(kinds, settingsAndDates)
		}
	} else if hasDates {
		options = append(options, ui.Option{Label: "Same, but keep real dates", About: "Dates such as created_at stay real. Birth dates stay hidden."})
		kinds = append(kinds, dates)
	}
	options = append(options,
		ui.Option{Label: "Choose columns myself", About: "Opens a list. Ticked columns stay real. Only app data starts ticked."},
		ui.Option{Label: "Cancel", About: "Nothing is written."})
	kinds = append(kinds, choose, cancel)
	menu := ui.Menu{Question: "How do you want to continue?", Options: options, Page: func() []ui.Line { return append(header(cfg), page()...) },
		Details: func() (string, []ui.Line) {
			columns, _ := env.UI.Size()
			return "Details", p.details(columns)
		}}
	for {
		at, err := env.UI.Ask(ctx, menu)
		if err != nil {
			return nil, false, err
		}
		pol, rel := p.hidden.Clone(), p.relations
		switch kinds[at] {
		case cancel:
			return nil, false, ui.ErrCancelled
		case settings:
			p.keepSettings(pol)
		case settingsAndDates:
			p.keepSettings(pol)
			p.keepDates(pol)
		case dates:
			p.keepDates(pol)
		case choose:
			pol, rel, err = p.choose(ctx, cfg, env)
			if errors.Is(err, errBack) {
				menu.Selected = at
				continue
			}
			if err != nil {
				return nil, false, err
			}
		}
		if pol, err = p.settleStuck(ctx, env, pol); err != nil {
			return nil, false, err
		}
		if problems, err := worse(ctx, oneOff{cfg.dsn}, p.sc, p.base, pol); err != nil {
			return nil, false, err
		} else if len(problems) > 0 {
			return nil, false, fmt.Errorf("these choices do not fit together, nothing was saved:\n  %s", strings.Join(problems, "\n  "))
		}
		if pol, err = p.offerAdded(ctx, cfg, env, pol); err != nil {
			return nil, false, err
		}
		p.decisions = pol.Decisions(p.sc)
		return p, true, p.store(ctx, cfg, env, pol, rel)
	}
}

// offerAdded asks about new columns that look personal and would be copied as they are,
// because they are linked to a column that somebody has decided to show.
func (p *proposal) offerAdded(ctx context.Context, cfg settings, env Env, pol *policy.Policy) (*policy.Policy, error) {
	personal := func(pol *policy.Policy) []schema.ColumnRef {
		return slices.DeleteFunc(pol.ShownPersonal(p.sc), func(r schema.ColumnRef) bool { return !slices.Contains(p.added, r) })
	}
	refs := personal(pol)
	if len(refs) == 0 {
		return pol, nil
	}
	trial, file := *cfg.project, *cfg.project.File
	file.Policy, trial.File = pol, &file
	cfg.project = &trial
	if _, err := offerShown(ctx, cfg, env, p.sc, refs); err != nil {
		return nil, err
	}
	if left := personal(file.Policy); len(left) > 0 {
		text := shownText(left)
		return nil, &stop{what: text, why: "No mask fits, so nothing was saved. Decide in " + cfg.project.name + ": " + markAdvice, plain: errors.New(text + " No mask fits, so nothing was saved")}
	}
	return file.Policy, nil
}

// news names the new columns that were decided without a question.
func (p *proposal) news(env Env) []ui.Line {
	const most = 10
	var visible, hidden []string
	for _, ref := range p.added {
		if p.decisions[ref].Masks() {
			hidden = append(hidden, ref.String())
		} else {
			visible = append(visible, ref.String())
		}
	}
	columns, _ := env.UI.Size()
	var out []ui.Line
	for _, group := range []struct {
		names     []string
		one, many string
	}{
		{visible, "is copied with its real values", "are copied with their real values"},
		{hidden, "is hidden, because of an earlier decision", "are hidden, because of earlier decisions"},
	} {
		n := len(group.names)
		if n == 0 {
			continue
		}
		text := group.many
		if n == 1 {
			text = group.one
		}
		out = append(append(out, nil), newView(env, false).marked(ui.Warn, "!", count(n, "new column")+" "+text+":")...)
		for _, name := range group.names[:min(most, n)] {
			for _, line := range wrapped(name, columns-2) {
				out = append(out, append(ui.L("  "), line...))
			}
		}
		if n > most {
			out = append(out, ui.S(ui.Dim, "      + "+count(n-most, "more column")))
		}
	}
	return out
}

func (p *proposal) keepDates(pol *policy.Policy) {
	for _, q := range p.unclear {
		if isTime(q) {
			pol.Answer(q, mask.Decision{Action: mask.Keep})
		}
	}
}

func isTime(q policy.Question) bool {
	return q.Topic == policy.Times && !slices.ContainsFunc(q.Refs, func(r schema.ColumnRef) bool { return r.Column().Kind != schema.KindTemporal })
}

// store saves the answers after it has checked the links against the source. A
// link that does not fit would make the file unusable.
func (p *proposal) store(ctx context.Context, cfg settings, env Env, pol *policy.Policy, rel relations.Config) error {
	oldPolicy, oldRelations := cfg.project.Policy, cfg.project.Relations
	cfg.project.Policy, cfg.project.Relations = pol, rel
	snap, _, _, err := connect(ctx, cfg)
	if err == nil {
		_ = snap.Close() // Read-only, nothing can be lost.
		err = cfg.saveProject(env)
	}
	if err != nil {
		cfg.project.Policy, cfg.project.Relations = oldPolicy, oldRelations
	}
	return err
}

// settleStuck asks about columns that no mask fits. Keeping them is never the
// answer of Enter.
func (p *proposal) settleStuck(ctx context.Context, env Env, pol *policy.Policy) (*policy.Policy, error) {
	var left []schema.ColumnRef
	decisions := pol.Decisions(p.sc)
	for _, ref := range p.stuck {
		if d, ok := decisions[ref]; !ok || d.Action == mask.Review {
			left = append(left, ref)
		}
	}
	if len(left) == 0 {
		return pol, nil
	}
	lines := []ui.Line{nil, {{Style: ui.Warn, Text: "  ! "}, {Text: count(len(left), "column") + " cannot be hidden, because no mask fits:"}}}
	for _, ref := range left {
		lines = append(lines, ui.L("      "+ref.String()+"  ("+ref.Column().DataType+")"))
	}
	env.UI.Print(append(lines, nil)...)
	at, err := env.UI.Ask(ctx, ui.Menu{Question: "Copy their real values?", Options: []ui.Option{
		{Label: "No, cancel", About: "Nothing is written."}, {Label: "Yes, show the real values", About: "The choice is saved in rowpull.json."}}})
	if err != nil {
		return nil, err
	}
	if at == 0 {
		return nil, ui.ErrCancelled
	}
	pol = pol.Clone()
	pol.Set(left, mask.Decision{Action: mask.Keep})
	return pol, nil
}

// page is the screen above the question.
func (p *proposal) page(cfg settings, columns, rows int) []ui.Line {
	var out []ui.Line
	small := rows < 30
	shown := p.examples
	if small {
		shown = shown[:min(2, len(shown))]
	}
	if p.res == nil {
		out = append(out, nil, ui.Line{{Style: ui.Good, Text: "  ✓ "}, {Text: "Read " + count(len(p.sc.Tables), "table")}})
	} else {
		out = append(out, nil, ui.Line{{Style: ui.Good, Text: "  ✓ "}, {Text: "Found " + count(p.res.Total(), "linked row") + " in " + count(len(p.res.Tables), "table")}})
		if !small {
			out = append(out, nil)
		}
		// The rest of the screen, with the question, takes the other lines.
		others := 20 + len(p.examples)
		for _, more := range []bool{len(p.links) > 0, len(p.lost) > 0, len(p.shared) > 0} {
			if more {
				others++
			}
		}
		out = append(out, tree(p.res, p.seed).draw(columns-2, max(3, rows-others))...)
	}
	if n := len(p.links); n > 0 {
		out = append(out, ui.S(ui.Dim, fmt.Sprintf("    also follows %s that MySQL does not know", count(n, "link"))))
	}
	if len(p.lost) > 0 {
		out = append(out, ui.Line{{Style: ui.Warn, Text: "  ! "}, {Text: ui.Cut(lostText(p.lost, false), columns-9) + " (d)"}})
	}
	if len(p.shared) > 0 {
		out = append(out, ui.Line{{Style: ui.Warn, Text: "  ! "}, {Text: "not copied: " + sharedText(p.shared) + " (d)"}})
	}
	total := 0
	if p.res != nil {
		total = maskedColumns(p.res, p.decisions)
	} else {
		for _, d := range p.decisions {
			if d.Masks() {
				total++
			}
		}
	}
	if total == 0 {
		return append(out, nil, ui.L("  No column here looks personal or unclear, so nothing will be hidden."), nil)
	}
	if len(cfg.project.Policy.Tables) > 0 {
		return append(out, append(p.fresh(columns), nil)...)
	}
	title := "Personal and unclear data that will be hidden"
	out = append(out, nil, ui.L("  "+title))
	if !small {
		out = append(out, nil)
	}
	nameWidth := 0
	for _, e := range shown {
		nameWidth = max(nameWidth, min(columns/2-6, ui.Width(ui.Clean(e[0]))))
	}
	for _, e := range shown {
		out = append(out, ui.Line{{Text: "    " + ui.Pad(ui.Cut(e[0], nameWidth), nameWidth)}, {Style: ui.Dim, Text: "  →  "}, {Style: ui.Good, Text: ui.Cut(e[1], columns-nameWidth-12)}})
	}
	if more := total - len(shown); more > 0 && len(shown) > 0 {
		out = append(out, ui.S(ui.Dim, "    + "+count(more, "more column")))
	} else if more > 0 {
		out = append(out, ui.L("    "+count(more, "column")))
	}
	return append(out, nil)
}

// fresh lists what nobody has decided about yet, when there are older decisions.
func (p *proposal) fresh(columns int) []ui.Line {
	const most = 5
	var names []string
	for _, q := range slices.Concat(p.named, p.unclear) {
		for _, ref := range q.Refs {
			names = append(names, ref.String())
		}
	}
	out := []ui.Line{nil, ui.L("  New columns that nobody has decided about. They will be hidden")}
	for _, name := range names[:min(most, len(names))] {
		out = append(out, ui.L("    "+ui.Cut(name, columns-6)))
	}
	if more := len(names) - most; more > 0 {
		out = append(out, ui.S(ui.Dim, "    + "+count(more, "more column")))
	}
	return out
}

// details is the full information behind the first screen.
func (p *proposal) details(columns int) []ui.Line {
	var out []ui.Line
	if p.res != nil {
		out = append(out, ui.L("  Tables"), ui.S(ui.Dim, "  Each table appears once, below a table that led to it."), nil)
		out = append(out, tree(p.res, p.seed).draw(columns-2, 0)...)
		out = append(out, nil)
	}
	if len(p.links) > 0 {
		out = append(out, ui.L("  Links that MySQL does not know"),
			ui.S(ui.Dim, "  Guessed from names. The sampled values exist there, but small"), ui.S(ui.Dim, "  numbers often do by chance, so read the list."), nil)
		for _, f := range p.links {
			out = append(out, wrapped(fmt.Sprintf("%s (%d of %d values)", f, f.Found, f.Checked), columns)...)
		}
		out = append(out, nil)
	}
	if len(p.lost) > 0 {
		out = append(out, ui.L("  Columns that look like links, but no table fits"),
			ui.S(ui.Dim, "  Their rows are not copied. You can add the link to rowpull.json, or"), ui.S(ui.Dim, "  put the column under \"ignore\". See: rowpull help relations"), nil)
		for _, f := range p.lost {
			out = append(out, wrapped(schema.ColumnRef{Table: f.Child, Col: f.Cols[0]}.String(), columns)...)
		}
		out = append(out, nil)
	}
	if len(p.shared) > 0 {
		out = append(out, ui.L("  Not copied: tables that share only a value"), nil)
		for _, text := range sharedList(p.shared) {
			out = append(out, wrapped(text, columns)...)
		}
		out = append(out, nil)
	}
	if kept := p.settings(); len(kept) > 0 {
		out = append(out, ui.L("  App settings, if you choose to keep them"), ui.S(ui.Dim, "  Chosen by name and type. Their values were not looked at."), nil)
		for _, name := range kept {
			out = append(out, ui.L("    "+name))
		}
		out = append(out, nil)
	}
	names := p.sc.TableNames()
	if p.res != nil {
		names = tableNames(p.res)
	}
	out = append(out, ui.L("  Columns, with everything unclear hidden"), nil)
	for _, name := range names {
		t := p.sc.Tables[name]
		var hidden, visible []string
		for i, c := range t.Columns {
			if d := p.decisions[schema.ColumnRef{Table: t, Col: i}]; d.Masks() {
				hidden = append(hidden, c.Name)
			} else {
				visible = append(visible, c.Name)
			}
		}
		out = append(out, ui.L("    "+name))
		for _, group := range []struct {
			title string
			names []string
		}{{"hidden   ", hidden}, {"visible  ", visible}} {
			for i, part := range ui.Wrap(strings.Join(group.names, ", "), columns-18) {
				if i > 0 {
					group.title = "         "
				}
				out = append(out, ui.Line{{Style: ui.Dim, Text: "      " + group.title}, {Text: part}})
			}
		}
	}
	return out
}

// choose opens the list of columns and links.
func (p *proposal) choose(ctx context.Context, cfg settings, env Env) (*policy.Policy, relations.Config, error) {
	groups := p.sc.Groups()
	byCare := map[policy.Care][]tick{}
	for _, q := range p.named {
		byCare[policy.LikelyPersonal] = append(byCare[policy.LikelyPersonal], tick{q: q, care: policy.LikelyPersonal})
	}
	for _, q := range p.unclear {
		joined := groups[q.Refs[0]] != nil
		care := policy.CareFor(q.Refs, joined)
		if q.Personal || q.Topic == policy.Personal {
			care = policy.LikelyPersonal
		}
		// A real value next to a hidden one would break the link between them.
		breaks := slices.ContainsFunc(groups[q.Refs[0]], func(r schema.ColumnRef) bool {
			return p.decisions[r].Masks() && !slices.Contains(q.Refs, r)
		})
		// An unknown name can be personal in any language, so it is never shown by default.
		byCare[care] = append(byCare[care], tick{q: q, care: care, on: care == policy.AppData && !breaks})
	}
	ticks := slices.Concat(byCare[policy.AppData], byCare[policy.CheckFirst], byCare[policy.LikelyPersonal])
	var items []ui.Item
	for _, t := range ticks {
		items = append(items, t.item(t.why()))
	}
	for _, f := range p.links {
		items = append(items, ui.Item{Group: "Links that MySQL does not know (tick = follow)", Name: f.String(), On: true,
			Why: fmt.Sprintf("%d of %d sampled values exist there. Without the link, the rows behind it are missing.", f.Found, f.Checked)})
	}
	if len(items) == 0 {
		return p.hidden, p.relations, nil
	}
	items, err := chooseTicks(ctx, env, "Tick what may be copied with its real value. No tick = hidden.", items, func(items []ui.Item) (out []part) {
		for i, t := range ticks {
			if items[i].On {
				out = addPart(out, realPart(t.care), t.q.Refs)
			}
		}
		return out
	})
	if err != nil {
		return nil, relations.Config{}, err
	}
	pol := p.hidden.Clone()
	for i, t := range ticks {
		if items[i].On { // Only these columns. The same name in a later table is not covered.
			pol.Show(p.sc, t.q.Refs)
		}
	}
	var links []relations.Finding
	rel := cfg.project.Relations
	rel.Ignore = slices.Clone(rel.Ignore)
	for i, f := range p.links {
		if items[len(ticks)+i].On {
			links = append(links, f)
		} else { // Said no, so nobody has to hear about it again.
			rel.Ignore = append(rel.Ignore, relations.Ignore{Table: f.Child.Name, Columns: f.Child.ColumnNames(f.Cols)})
		}
	}
	return pol, rel.Draft(links), nil
}

func typeOf(q policy.Question) string {
	first := q.Refs[0].Column().DataType
	for _, ref := range q.Refs {
		if ref.Column().DataType != first {
			return first + ", ..."
		}
	}
	return first
}

func tablesOf(q policy.Question, all bool) string {
	var names []string
	for _, ref := range q.Refs {
		name := ref.Table.Name
		if ref.Column().Name != q.Column {
			name = ref.String() // Related columns can have different names.
		}
		names = append(names, name)
	}
	if !all && len(names) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:2], ", "), len(names)-2)
	}
	return strings.Join(names, ", ")
}

// settleLeftovers asks what to do with visible columns that hold hidden values or
// personal data, and stores the answer.
func settleLeftovers(ctx context.Context, cfg settings, env Env, sc *schema.Schema, left *leftoverError) error {
	type item struct {
		column   schema.ColumnRef
		texts    []string
		kept     bool
		leftover bool // It holds hidden values.
		personal bool // Its values are personal by their format.
	}
	var found []item
	for _, f := range left.findings {
		found = append(found, item{column: f.Column, kept: f.Action == mask.Keep, leftover: true,
			texts: []string{fmt.Sprintf("%s shows a value of %s in %s", f.Column, strings.Join(f.Sources, ", "), count(f.Rows, "row"))}})
	}
	for _, s := range left.shapes {
		at := slices.IndexFunc(found, func(f item) bool { return f.column == s.Column })
		if at < 0 {
			at = len(found)
			found = append(found, item{column: s.Column, kept: true})
		}
		found[at].personal = true
		found[at].texts = append(found[at].texts, fmt.Sprintf("%s holds %s", s.Column, shapeKinds(s)))
	}
	lines := []ui.Line{nil, {{Style: ui.Warn, Text: "  ! CHECK THIS   "}, {Text: left.title()}}, nil}
	columns, rows := env.UI.Size()
	room := max(3, rows-16)
	seen := 0 // The columns that are on the screen.
	groups := sc.Groups()
	pol := cfg.project.Policy
	hidden := pol.Clone()
	canHide := true
	fits := true
	for i, f := range found {
		var text []ui.Line
		for _, t := range f.texts {
			for _, part := range ui.Wrap(t, columns-6) {
				text = append(text, ui.L("    "+part))
			}
		}
		if fits = fits && len(text) <= room || i == 0; fits {
			lines = append(lines, text...)
			room -= len(text)
			seen++
		}
		refs := []schema.ColumnRef{f.column}
		if g := groups[f.column]; g != nil {
			refs = g
		}
		if !f.kept || len(hidden.AnswerMask(sc, policy.Question{Column: f.column.Column().Name, Refs: refs})) > 0 {
			canHide = false
		}
	}
	if more := len(found) - seen; more > 0 {
		lines = append(lines, ui.S(ui.Dim, fmt.Sprintf("    + %d more. If you leave these readable, you are asked about the others next.", more)))
	}
	if canHide {
		problems, err := worse(ctx, oneOff{cfg.dsn}, sc, pol, hidden)
		if err != nil {
			return err
		}
		canHide = len(problems) == 0
	}
	lines = append(lines, nil)
	env.UI.Print(lines...)
	it := "this column"
	if len(found) > 1 {
		it = "these columns"
	}
	var options []ui.Option
	if canHide {
		options = append(options, ui.Option{Label: "Hide " + it + " too (recommended)", About: "Safe. The choice is saved in rowpull.json."})
	} else {
		options = append(options, ui.Option{Label: "Cancel", About: "rowpull has no mask that fits. Change the column in rowpull.json, or allow it."})
	}
	canAllow := !slices.ContainsFunc(found, func(f item) bool { return !f.kept })
	if canAllow {
		options = append(options, ui.Option{Label: "Leave it readable", About: "The real values go into the copy. Choose this only if they are harmless."})
	}
	if canHide {
		options = append(options, ui.Option{Label: "Cancel", About: "Nothing is written."})
	}
	at, err := env.UI.Ask(ctx, ui.Menu{Question: "What should happen with " + it + "?", Options: options,
		Page: func() []ui.Line { return append(header(cfg), lines...) }})
	if err != nil {
		return err
	}
	switch label := options[at].Label; {
	case label == "Cancel":
		return ui.ErrCancelled
	case strings.HasPrefix(label, "Hide"):
		cfg.project.Policy = hidden
	default:
		allowed := pol.Clone()
		for _, f := range found[:seen] { // Nobody can accept what is not on the screen.
			d, _ := pol.Decision(f.column.Table.Name, f.column.Column().Name)
			allowed.Set([]schema.ColumnRef{f.column}, mask.Decision{Action: mask.Keep,
				AllowLeftovers: d.AllowLeftovers || f.leftover, Personal: d.Personal || f.personal})
		}
		cfg.project.Policy = allowed
	}
	if err := cfg.saveProject(env); err != nil {
		cfg.project.Policy = pol
		return err
	}
	return nil
}
