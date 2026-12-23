package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
	"github.com/itsumeshp/rowpull/internal/source"
	"github.com/itsumeshp/rowpull/internal/ui"
)

const (
	pickedIDs    = 10
	suggestedIDs = 5
	highestTime  = 2 * time.Second
)

// highest returns the highest ids of a table, or nil if they may not be shown or
// cannot be read quickly. why then says so.
func highest(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, pol *policy.Policy, t *schema.Table, limit int) (ids []string, why string, err error) {
	hidden := pol != nil && len(t.Key) == 1 && pol.Decisions(sc)[schema.ColumnRef{Table: t, Col: t.Key[0]}].Masks()
	switch {
	case len(t.Key) == 0:
		return nil, "This table has no key, so rowpull cannot start from one of its rows.", nil
	case hidden:
		return nil, "rowpull.json or your policy hides the key of this table, so rowpull does not list it.", nil
	case !policy.Listable(sc, t):
		return nil, "rowpull only lists plain number ids, and the key here is " + strings.Join(t.ColumnNames(t.Key), ", ") + ".", nil
	}
	ids, err = snap.Highest(ctx, t, limit, highestTime)
	switch {
	case errors.Is(err, source.ErrTooSlow):
		return nil, "Reading the highest ids took too long.", nil
	case err != nil:
		return nil, "", fmt.Errorf("read the ids of %s: %w", t.Name, err)
	case len(ids) == 0:
		return nil, "The table " + t.Name + " is empty.", nil
	}
	return ids, "", nil
}

// findKey is a query with which somebody can look for a key. Bytes are shown as hex,
// the way in which rowpull reads them.
func findKey(t *schema.Table) string {
	var names []string
	for _, col := range t.Key {
		name := schema.QuoteIdent(t.Columns[col].Name)
		if t.Columns[col].Kind == schema.KindBinary {
			name = "concat('0x', hex(" + name + ")) as " + name
		}
		names = append(names, name)
	}
	return "select " + strings.Join(names, ", ") + " from " + schema.QuoteIdent(t.Name) + " limit 10;"
}

// noRow explains that the record is not there. On a terminal it shows ids that are.
func noRow(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, cfg settings, t *schema.Table) error {
	key := strings.Join(t.ColumnNames(t.Key), ", ")
	s := &stop{what: "There is no such row in " + t.Name + ".", plain: fmt.Errorf("no row in %s has the given key (%s)", t.Name, key)}
	if hex, ok := cfg.seed.AsHex(t); ok {
		next := cfg
		next.seed = hex
		s.next = next.exportCommand()
		if cfg.command == "setup" {
			s.next = next.initCommand()
		}
		s.why = "The key is binary. Write it as hex with 0x in front, or it is read as text."
		s.plain = fmt.Errorf("%w. The key is binary, so write it as hex with 0x in front: %s", s.plain, s.next)
		return s
	}
	if !cfg.terminal {
		return s
	}
	ids, why, err := highest(ctx, snap, sc, cfg.pol, t, suggestedIDs)
	switch {
	case err != nil:
		return err
	case len(ids) == 0:
		s.why = "rowpull looked in the key (" + key + "). " + why
		if len(t.Key) > 0 && !strings.HasSuffix(why, "is empty.") {
			s.why += " Find one in your database:"
			s.example = findKey(t)
		}
		return s
	}
	s.why = "These ids exist, the highest first:\n  " + strings.Join(ids, ", ")
	next := cfg
	next.seed = seed.Seed{Table: t.Name, Raw: ids[0]}
	s.next = next.exportCommand()
	if cfg.command == "setup" {
		s.next = next.initCommand()
	}
	return s
}

// pick lets somebody who gave only a table choose a record.
func pick(ctx context.Context, cfg *settings, env Env) error {
	pol, _, err := cfg.loadPolicy(env)
	if err != nil {
		return err
	}
	cfg.showHeader(env)
	done := env.UI.Busy("Looking for records")
	defer func() { done() }()
	snap, sc, _, err := connect(ctx, *cfg)
	if err != nil {
		return err
	}
	closed := false
	closeSource := func() {
		if !closed {
			closed = true
			_ = snap.Close() // Read-only, nothing can be lost.
		}
	}
	defer closeSource()
	t, ok := sc.Table(cfg.seed.Table)
	if !ok {
		return unknownTable(sc, cfg.seed)
	}
	_, height := env.UI.Size() // The question has to fit below.
	ids, why, err := highest(ctx, snap, sc, pol, t, min(pickedIDs, max(3, height-9)))
	if err != nil {
		return err
	}
	closeSource() // No transaction waits for the answer.
	done()
	if len(ids) == 0 {
		s := &stop{what: "Which record of " + t.Name + " do you want?", why: why, plain: errors.New("no record was chosen")}
		if len(t.Key) > 0 && !strings.HasSuffix(why, "is empty.") {
			s.why += " Find one in your database:"
			s.example = findKey(t)
			s.next = "rowpull " + t.Name + ":" + strings.Join(t.ColumnNames(t.Key), "=...,") + "=..."
			if len(t.Key) == 1 {
				s.next = "rowpull " + t.Name + ":..."
			}
		}
		return s
	}
	var options []ui.Option
	for i, id := range ids {
		about := "For another one, run: rowpull " + quoteArg(t.Name+":ID")
		if i == 0 {
			about = "The highest id, so probably the newest. " + about
		}
		options = append(options, ui.Option{Label: id, About: about})
	}
	options = append(options, ui.Option{Label: "Cancel", About: "Nothing is written."})
	env.UI.Print(nil)
	at, err := env.UI.Ask(ctx, ui.Menu{Question: "Which " + t.Columns[t.Key[0]].Name + " of " + t.Name + "? The highest are first.", Options: options,
		Page: func() []ui.Line { return append(header(*cfg), nil) }})
	if err != nil {
		return err
	}
	if at == len(ids) {
		return ui.ErrCancelled
	}
	cfg.seed = seed.Seed{Table: t.Name, Raw: ids[at]}
	return nil
}

// near returns table names that somebody may have meant, the best first.
func near(sc *schema.Schema, name string) []string {
	want := schema.NameKey(schema.Words(name))
	type match struct {
		name     string
		distance int
	}
	var found []match
	for _, t := range sc.TableNames() {
		have := schema.NameKey(schema.Words(t))
		d := distance(want, have)
		contains := len(want) > 2 && strings.Contains(have, want) || len(have) > 3 && strings.Contains(want, have)
		if contains || d <= max(1, len(want)/4) {
			found = append(found, match{t, d})
		}
	}
	slices.SortStableFunc(found, func(a, b match) int { return a.distance - b.distance })
	const most = 5
	var out []string
	for _, m := range found[:min(most, len(found))] {
		out = append(out, m.name)
	}
	return out
}

// distance is the number of letters to change, add or remove. Two swapped letters
// count as two.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		before := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			before, row[j+1] = row[j+1], min(before+cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}

// review opens the list of all columns with the decisions that rowpull.json has
// now. Only what is switched changes. It returns the number of changed columns.
func (p *proposal) review(ctx context.Context, cfg settings, env Env) (changed int, err error) {
	ticks := p.decided()
	if len(ticks) == 0 {
		return 0, nil
	}
	var items []ui.Item
	for _, t := range ticks {
		items = append(items, t.item(p.saved(t)+" "+t.why()))
	}
	after, err := chooseTicks(ctx, env, "Your decisions so far. Tick = real value, no tick = hidden.", items, func(items []ui.Item) (out []part) {
		for i, t := range ticks {
			if on := items[i].On; on && !t.on {
				out = addPart(out, realPart(t.care), p.turned(t.q.Refs, on))
			} else if !on && t.on {
				out = addPart(out, hiddenPart, p.turned(t.q.Refs, on))
			}
		}
		return out
	})
	if errors.Is(err, errBack) {
		err = ui.ErrCancelled
	}
	if err != nil {
		return 0, err
	}
	pol := cfg.project.Policy.Clone()
	for i, t := range ticks {
		if t.on == after[i].On {
			continue
		}
		turned := p.turned(t.q.Refs, after[i].On)
		changed += len(turned)
		if left := pol.Change(p.sc, turned, after[i].On); len(left) > 0 {
			return 0, &stop{what: left[0].String() + " cannot be hidden, because no mask fits.", why: "Nothing was saved.",
				plain: fmt.Errorf("no mask fits %s, nothing was saved", left[0])}
		}
	}
	if changed == 0 {
		return 0, nil
	}
	problems, err := worse(ctx, oneOff{cfg.dsn}, p.sc, cfg.project.Policy, pol)
	if err != nil {
		return 0, err
	}
	if len(problems) > 0 {
		return 0, fmt.Errorf("these choices do not fit together, nothing was saved:\n  %s", strings.Join(problems, "\n  "))
	}
	return changed, p.store(ctx, cfg, env, pol, cfg.project.Relations)
}

// decided makes a row for each column of the slice that has a decision. Columns with
// the same name share a row if type, group and decision to show or hide are the same.
func (p *proposal) decided() []tick {
	names := p.sc.TableNames()
	if p.res != nil {
		names = tableNames(p.res)
	}
	groups := p.sc.Groups()
	var ticks []tick
	rows := map[string]int{}
	seen := map[schema.ColumnRef]bool{}
	for _, name := range names {
		t := p.sc.Tables[name]
		for i, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			d, ok := p.decisions[ref]
			// Visible keys and links stay out: without them the rows do not fit together.
			if !ok || c.Generated || seen[ref] || !d.Masks() && (groups[ref] != nil || slices.Contains(t.Key, i)) {
				continue
			}
			row := tick{q: policy.Question{Column: c.Name, Refs: []schema.ColumnRef{ref}, Topic: policy.TopicFor(ref)}, on: !d.Masks()}
			if g := groups[ref]; g != nil { // They change together, and with nothing else.
				row.q.Refs, row.q.Topic = g, policy.Keys
				row.care = policy.CareFor(g, true)
				for _, r := range g {
					seen[r] = true
				}
				ticks = append(ticks, row)
				continue
			}
			row.care = policy.CareFor(row.q.Refs, false)
			key := fmt.Sprintf("%s\x00%s\x00%d\x00%t", c.Name, policy.Family(c), row.care, row.on)
			if at, ok := rows[key]; ok {
				ticks[at].q.Refs = append(ticks[at].q.Refs, ref)
				continue
			}
			rows[key] = len(ticks)
			ticks = append(ticks, row)
		}
	}
	slices.SortStableFunc(ticks, func(a, b tick) int {
		return cmp.Or(cmp.Compare(a.care, b.care), cmp.Compare(a.q.Column, b.q.Column))
	})
	return ticks
}

// saved says what rowpull.json does with a row now.
func (p *proposal) saved(t tick) string {
	if t.on {
		return "Real now."
	}
	var masks []string
	for _, ref := range t.q.Refs {
		if d := p.decisions[ref]; d.Masks() && !slices.Contains(masks, string(d.Action)) {
			masks = append(masks, string(d.Action))
		}
	}
	return "Hidden now with " + strings.Join(masks, " or ") + "."
}

// turned returns the columns that are not yet as wanted.
func (p *proposal) turned(refs []schema.ColumnRef, on bool) []schema.ColumnRef {
	var out []schema.ColumnRef
	for _, ref := range refs {
		if d, ok := p.decisions[ref]; !ok || d.Masks() == on {
			out = append(out, ref)
		}
	}
	return out
}

// isSetting reports whether 'keep app settings' covers a question.
func isSetting(q policy.Question) bool { return q.Setting && !q.Personal }

// keepSettings shows the columns of the settings. A rule keeps hiding the name in
// tables that come later, because there it can mean something else.
func (p *proposal) keepSettings(pol *policy.Policy) {
	for _, q := range p.unclear {
		if isSetting(q) {
			pol.Set(q.Refs, mask.Decision{Action: mask.Keep})
		}
	}
}

// settings lists the columns that 'keep app settings' covers.
func (p *proposal) settings() []string {
	inSlice := map[string]bool{}
	if p.res != nil {
		for _, name := range tableNames(p.res) {
			inSlice[name] = true
		}
	}
	var out []string
	for _, q := range p.unclear {
		if !isSetting(q) {
			continue
		}
		for _, ref := range q.Refs {
			if p.res == nil || inSlice[ref.Table.Name] {
				out = append(out, ref.String())
			}
		}
	}
	return out
}
