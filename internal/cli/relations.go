package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
)

// shownGuesses is the number of undeclared relations that an export names.
const shownGuesses = 5

// An export reads type columns only to warn, so it does not spend long on it.
const (
	exportQueryTime  = time.Second
	exportTotalTime  = 3 * time.Second
	suggestQueryTime = 10 * time.Second
	suggestTotalTime = 5 * time.Minute
)

func parseRelationsArgs(args []string) (settings, error) {
	cfg := settings{command: "suggest"}
	flags := flag.NewFlagSet("rowpull relations", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.StringVar(&cfg.dsn, "dsn", "", "")
	flags.BoolVar(&cfg.allowOther, "allow-other-database", false, "")
	flags.StringVar(&cfg.relations, "relations", "", "")
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if command != "suggest" || flags.NArg() > 0 {
		return cfg, errors.New("use 'rowpull relations suggest [--relations FILE]'")
	}
	return cfg, nil
}

// typeReader reads the values of type columns within a time budget. Without the
// values fewer relations are recognised, so skipped columns are reported.
type typeReader struct {
	ctx      context.Context
	snap     *source.Snapshot
	perQuery time.Duration
	deadline time.Time
	cache    map[schema.ColumnRef][]string
	skipped  []string
	err      error
}

func newTypeReader(ctx context.Context, snap *source.Snapshot, perQuery, total time.Duration) *typeReader {
	return &typeReader{ctx: ctx, snap: snap, perQuery: perQuery, deadline: time.Now().Add(total), cache: map[schema.ColumnRef][]string{}}
}

func (r *typeReader) values(t *schema.Table, col int) []string {
	ref := schema.ColumnRef{Table: t, Col: col}
	if v, ok := r.cache[ref]; ok || r.err != nil {
		return v
	}
	r.cache[ref] = nil
	left := min(r.perQuery, time.Until(r.deadline))
	if left <= 0 {
		r.skipped = append(r.skipped, ref.String())
		return nil
	}
	v, err := r.snap.Distinct(r.ctx, t, col, relations.MaxTypes+1, left)
	switch {
	case errors.Is(err, source.ErrTooSlow):
		r.skipped = append(r.skipped, ref.String())
	case err != nil:
		r.err = fmt.Errorf("read the types in %s: %w", ref, err)
	}
	r.cache[ref] = v
	return v
}

// detect runs relations.Detect with values from the source.
func (r *typeReader) detect(sc *schema.Schema, rel relations.Config, note func(string)) ([]relations.Finding, error) {
	found := relations.Detect(sc, rel, r.values)
	if r.err != nil {
		return nil, r.err
	}
	if len(r.skipped) > 0 {
		note("note: reading the types in " + strings.Join(r.skipped, ", ") + " took too long, so some relations may not be recognised")
	}
	return found, nil
}

// undeclared returns the findings that can make this slice incomplete, the most
// relevant first: a collected row that refers to something, then tables that
// seem to refer to collected rows. Columns without a table are not among them, see lost.
func undeclared(found []relations.Finding, res *slice.Result) []relations.Finding {
	tables := map[*schema.Table]slice.TableRows{}
	for _, t := range res.Tables {
		tables[t.Table] = t
	}
	rank := func(f relations.Finding) int {
		if t, ok := tables[f.Child]; ok {
			if slices.ContainsFunc(t.Rows, func(r schema.Row) bool { return r[f.Cols[0]].Valid }) {
				return 0
			}
			return 2
		}
		// Children of rows that are only there as a parent are never collected,
		// so nothing is missing because of them.
		if slices.ContainsFunc(f.Targets, func(t relations.Target) bool { return tables[t.Table].Expanded }) {
			return 1
		}
		return -1
	}
	var out []relations.Finding
	for _, f := range found {
		if f.Undeclared() && rank(f) >= 0 {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b relations.Finding) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Status, b.Status))
	})
	return out
}

// lost returns the columns of collected rows that look like links, but no table is
// known for them. Without a value nothing is missing.
func lost(found []relations.Finding, res *slice.Result) []relations.Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f relations.Finding) bool {
		return !f.Lost() || !slices.ContainsFunc(res.Tables, func(t slice.TableRows) bool {
			return t.Table == f.Child && slices.ContainsFunc(t.Rows, func(r schema.Row) bool {
				v := r[f.Cols[0]]
				return v.Valid && v.Data != "" && v.Data != "0" // Many apps store these for "none".
			})
		})
	})
}

// lostText names the columns, all of them or only the first ones.
func lostText(found []relations.Finding, all bool) string {
	var names []string
	for _, f := range found {
		names = append(names, schema.ColumnRef{Table: f.Child, Col: f.Cols[0]}.String())
	}
	if more := len(names) - shownGuesses; more > 0 && !all {
		names = append(names[:shownGuesses], fmt.Sprintf("and %d more", more))
	}
	return looksLike(len(found)) + ", but no table fits: " + strings.Join(names, ", ")
}

// warnUndeclared tells the user that the slice may be incomplete. With strict it
// returns an error instead of only a warning.
func warnUndeclared(ctx context.Context, snap *source.Snapshot, sc *schema.Schema, rel relations.Config, res *slice.Result, strict bool, advice string, v *view) error {
	found, err := newTypeReader(ctx, snap, exportQueryTime, exportTotalTime).detect(sc, rel, v.note)
	if err != nil {
		return err
	}
	warnShared(shared(sc, rel, res, found), v)
	open, missing := undeclared(found, res), lost(found, res)
	if len(missing) > 0 {
		text := lostText(missing, v.verbose) + ". Their rows are not here."
		short := text
		if len(missing) > shownGuesses && !v.verbose {
			short += " --verbose lists them."
		}
		v.warn("warning: "+text+` "ignore" in the relations silences a column.`, short)
	}
	if len(open) > 0 {
		warnOpen(open, advice, v)
	}
	if strict && len(open)+len(missing) > 0 {
		var parts []string
		if len(open) > 0 {
			parts = append(parts, fmt.Sprintf("%d possible relation(s) of this slice are neither declared nor ignored", len(open)))
		}
		if len(missing) > 0 {
			parts = append(parts, fmt.Sprintf("%d column(s) look like links without a table", len(missing)))
		}
		return errors.New("--strict-relations: " + strings.Join(parts, ", and ") + ", nothing was exported")
	}
	return nil
}

func warnOpen(open []relations.Finding, advice string, v *view) {
	shown := shownGuesses
	if v.ui != nil && v.verbose {
		shown = len(open)
	}
	lines := []string{fmt.Sprintf("warning: this slice may be INCOMPLETE. %d column(s) look like relations that nothing declares, and they were not followed:", len(open))}
	for _, f := range open[:min(shown, len(open))] {
		lines = append(lines, "  "+f.String())
	}
	if more := len(open) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("  and %d more", more))
	}
	if v.ui == nil {
		for _, line := range append(lines, advice) {
			logf(v.stderr, "%s", line)
		}
	} else {
		text := " to other tables, but nothing declares them, so their rows are not here. --verbose lists them."
		if len(open) == 1 {
			text = " to another table, but nothing declares it, so its rows are not here. --verbose shows it."
		}
		v.warn("", "Maybe incomplete: "+looksLike(len(open))+text)
		if v.verbose {
			for _, line := range lines[1:] {
				v.note(strings.TrimSpace(line))
			}
		}
	}
}

func looksLike(n int) string {
	if n == 1 {
		return "1 column looks like a link"
	}
	return fmt.Sprintf("%d columns look like links", n)
}

// runSuggest prints the list to stderr and the draft to stdout, so that the draft
// can be sent to a file.
func runSuggest(ctx context.Context, cfg settings, env Env) error {
	stdout, stderr := env.Stdout, env.Stderr
	snap, sc, rel, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	// A column that the user cannot read would be missing without any sign.
	if err := snap.CheckReadable(ctx, sc); err != nil {
		return err
	}
	reader := newTypeReader(ctx, snap, suggestQueryTime, suggestTotalTime)
	found, err := reader.detect(sc, rel, func(text string) { logf(stderr, "%s", text) })
	if err != nil {
		return err
	}
	for i := range found {
		if err := weigh(ctx, snap, &found[i], reader.deadline); err != nil {
			return err
		}
	}
	for _, group := range []struct {
		title string
		in    []relations.Status
	}{
		{"In the draft below. These are guesses, check each one:", []relations.Status{relations.Clear, relations.Likely}},
		{"Not in the draft, you have to decide. Declare or ignore each one:", []relations.Status{relations.Doubtful, relations.Ambiguous, relations.Unknown}},
		{"No table fits. An export warns if a copied row has a value there, except for ids of other systems:", []relations.Status{relations.NoTarget}},
	} {
		lines := describeFindings(found, group.in)
		if len(lines) == 0 {
			continue
		}
		if _, err := fmt.Fprintf(stderr, "%s\n%s\n", group.title, strings.Join(lines, "")); err != nil {
			return err
		}
	}
	open := 0
	for _, f := range found {
		if f.Undeclared() {
			open++
		}
	}
	logf(stderr, "%d possible relation(s) are neither declared nor ignored", open)
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(rel.Draft(found))
}

func describeFindings(found []relations.Finding, statuses []relations.Status) []string {
	var lines []string
	for _, f := range found {
		if !slices.Contains(statuses, f.Status) {
			continue
		}
		line := "  " + f.String() + "  [" + f.Status.String()
		if f.Note != "" {
			line += ": " + f.Note
		}
		line += "]\n"
		if len(f.Unmapped) > 0 {
			line += "      types without a table: " + strings.Join(f.Unmapped, ", ") + "\n"
		}
		lines = append(lines, line)
	}
	return lines
}

// weigh compares a guess with the data.
func weigh(ctx context.Context, snap *source.Snapshot, f *relations.Finding, deadline time.Time) error {
	evidence := make([]relations.Evidence, len(f.Targets))
	for i, to := range f.Targets {
		ref := source.Reference{Child: f.Child, ChildCols: f.Cols[:len(to.Cols)], Parent: to.Table, ParentCols: to.Cols}
		if f.Types != nil {
			ref.TypeCol = f.Cols[1]
			for value, t := range f.Types {
				if t == to.Table {
					ref.TypeValues = append(ref.TypeValues, value)
				}
			}
		}
		left := min(suggestQueryTime, time.Until(deadline))
		if left <= 0 {
			break
		}
		var err error
		evidence[i].Found, evidence[i].Checked, err = snap.Sample(ctx, ref, left)
		if err != nil && !errors.Is(err, source.ErrTooSlow) {
			return fmt.Errorf("check %s: %w", f, err)
		}
	}
	if len(f.Targets) > 0 {
		f.Weigh(evidence)
	}
	return nil
}
