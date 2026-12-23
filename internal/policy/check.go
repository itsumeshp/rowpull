package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// ProblemKind sorts problems by what the user has to do.
type ProblemKind string

// Problem kinds.
const (
	Missing    ProblemKind = "missing" // The column has no entry.
	Undecided  ProblemKind = "review"  // The entry says review.
	Stale      ProblemKind = "stale"   // The entry has no column.
	BadEntry   ProblemKind = "invalid" // The mask does not fit the column.
	BadRelated ProblemKind = "group"   // Related columns disagree.
)

// Problem is one reason why the policy is not complete.
type Problem struct {
	Kind   ProblemKind
	Table  string
	Column string // Empty when the whole table is concerned.
	Detail string
	// Tables lists the tables of a rule. Table is empty then.
	Tables []string
}

// Concerns reports whether the problem is about a table.
func (p Problem) Concerns(table string) bool {
	return p.Table == table || slices.Contains(p.Tables, table)
}

func (p Problem) String() string {
	where := p.Table
	switch {
	case p.Table == "":
		where = "rule " + p.Column
	case p.Column != "":
		where += "." + p.Column
	}
	return fmt.Sprintf("%s: %s: %s", p.Kind, where, p.Detail)
}

// Open reports whether the problem is only that nobody has decided yet. An open
// problem blocks the slices that contain the table. All others block every
// export, because they mean that the policy does not say what its author thinks.
func (p Problem) Open() bool { return p.Kind == Missing || p.Kind == Undecided }

// Check compares the policy with the schema. It reads no rows.
func Check(ctx context.Context, ev mask.Evaluator, s *schema.Schema, p *Policy) ([]Problem, error) {
	var out []Problem
	report := func(kind ProblemKind, table, column, detail string) {
		out = append(out, Problem{Kind: kind, Table: table, Column: column, Detail: detail})
	}
	for _, table := range sortedKeys(p.Tables) {
		t, ok := s.Tables[table]
		if !ok {
			report(Stale, table, "", "the table does not exist or cannot be read, remove the entry")
			continue
		}
		for _, column := range sortedKeys(p.Tables[table]) {
			if i, ok := t.ColumnIndex(column); !ok || t.Columns[i].Name != column {
				report(Stale, table, column, "the column does not exist, remove the entry")
			}
		}
	}
	exists := map[string]bool{}
	for _, t := range s.Tables {
		for _, c := range t.Columns {
			exists[c.Name] = true
		}
	}
	for _, column := range sortedKeys(p.Columns) {
		if !exists[column] {
			report(Stale, "", column, "no table has this column, remove the rule")
		}
	}
	resolved := p.resolve(s)
	decisions := decisionsOf(resolved)
	waiting := map[string][]string{} // Tables that wait for the decision of a rule.
	for _, table := range s.TableNames() {
		t := s.Tables[table]
		_, listed := p.Tables[table]
		for i, c := range t.Columns {
			o := resolved[schema.ColumnRef{Table: t, Col: i}]
			d := o.decision
			switch {
			case !o.decided && c.Generated:
			case o.refused != "":
				report(Missing, table, c.Name, fmt.Sprintf("the rule %s=%s does not cover it, because %s; give the column its own entry",
					c.Name, p.Columns[c.Name].Action, o.refused))
			case !o.decided && !listed && p.hasRule(c.Name):
				report(Missing, table, c.Name, "the table is new and rules do not reach it yet, run 'rowpull policy init' and review it")
			case !o.decided:
				report(Missing, table, c.Name, "no entry, run 'rowpull policy init' and review it")
			case d.Action == mask.Review && o.rule:
				waiting[c.Name] = append(waiting[c.Name], table)
			case d.Action == mask.Review:
				report(Undecided, table, c.Name, "choose keep or a mask")
			default:
				err := mask.Compatible(t, i, d)
				if err == nil {
					err = mask.CheckFixed(ctx, ev, t, i, d)
				}
				if err != nil {
					report(BadEntry, table, c.Name, err.Error())
				}
			}
		}
	}
	for column, tables := range waiting {
		out = append(out, Problem{Kind: Undecided, Column: column, Tables: tables,
			Detail: fmt.Sprintf("choose keep or a mask, once for %d column(s) in %s", len(tables), someTables(tables))})
	}
	for _, m := range s.Morphs {
		ref := schema.ColumnRef{Table: m.Table, Col: m.TypeCol}
		if d, ok := decisions[ref]; ok && d.Masks() {
			report(BadEntry, m.Table.Name, ref.Column().Name, "a polymorphic type column must be keep, or its relation is lost")
		}
	}
	for _, group := range distinctGroups(s) {
		if err := checkGroup(decisions, group); err != nil {
			report(BadRelated, group[0].Table.Name, group[0].Column().Name, err.Error())
		}
	}
	slices.SortStableFunc(out, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.Column, b.Column), cmp.Compare(a.Kind, b.Kind))
	})
	return out, nil
}

// Decisions returns the decision for every existing column that has one, from an
// entry or from a rule. Columns that a rule must not cover are left out.
func (p *Policy) Decisions(s *schema.Schema) mask.Decisions { return decisionsOf(p.resolve(s)) }

func decisionsOf(resolved map[schema.ColumnRef]outcome) mask.Decisions {
	out := mask.Decisions{}
	for ref, o := range resolved {
		if o.decided {
			out[ref] = o.decision
		}
	}
	return out
}

func (p *Policy) hasRule(column string) bool {
	_, ok := p.Columns[column]
	return ok
}

// distinctGroups returns every group of related columns once, in a fixed order.
func distinctGroups(s *schema.Schema) [][]schema.ColumnRef {
	groups := s.Groups()
	var out [][]schema.ColumnRef
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for i := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			if g := groups[ref]; len(g) > 0 && g[0] == ref {
				out = append(out, g)
			}
		}
	}
	return out
}

// checkGroup makes sure that related columns stay equal after masking. Columns
// without a decision are left out, they block the export on their own.
func checkGroup(decisions mask.Decisions, group []schema.ColumnRef) error {
	var decided []schema.ColumnRef
	masked := false
	for _, ref := range group {
		if d, ok := decisions[ref]; ok && d.Action != mask.Review {
			decided = append(decided, ref)
			masked = masked || d.Masks()
		}
	}
	if !masked {
		return nil
	}
	first := decided[0]
	for _, ref := range decided {
		if decisions[ref] != decisions[first] {
			return fmt.Errorf("related columns need the same decision, or joins break: %s", describe(decisions, decided))
		}
	}
	if a := decisions[first].Action; !a.Joinable() {
		return fmt.Errorf("%s cannot be used on related columns, use hash, uuid, ip, email, phone or keep: %s", a, describe(decisions, decided))
	}
	// All members count here, decided or not: the limits come from all of them.
	for _, ref := range group {
		if err := sameShape(first, ref); err != nil {
			return err
		}
	}
	return nil
}

// sameShape checks that equal originals in both columns give equal masks.
func sameShape(a, b schema.ColumnRef) error {
	x, y := a.Column(), b.Column()
	var reason string
	switch {
	case x.Kind != y.Kind:
		reason = "their types differ"
	case x.Kind == schema.KindString && x.Collation != y.Collation:
		reason = "their collations differ"
	case x.Kind == schema.KindBinary && (x.DataType != y.DataType || x.Length != y.Length):
		reason = "their binary types differ"
	case x.Kind == schema.KindDecimal && (x.Precision != y.Precision || x.Scale != y.Scale):
		reason = "their precision differs"
	default:
		return nil
	}
	return fmt.Errorf("%s and %s are related but cannot be masked alike, because %s; use keep for both", a, b, reason)
}

func describe(decisions mask.Decisions, refs []schema.ColumnRef) string {
	parts := make([]string, len(refs))
	for i, ref := range refs {
		parts[i] = ref.String() + "=" + string(decisions[ref].Action)
	}
	return strings.Join(parts, ", ")
}

// Errors turns problems into one error, or nil if there are none.
func Errors(problems []Problem) error {
	if len(problems) == 0 {
		return nil
	}
	lines := make([]string, len(problems))
	for i, p := range problems {
		lines[i] = "  " + p.String()
	}
	return errors.New(strings.Join(lines, "\n"))
}
