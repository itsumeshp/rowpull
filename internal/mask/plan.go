package mask

import (
	"slices"
	"strconv"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Decisions holds the decision for every stored column.
type Decisions map[schema.ColumnRef]Decision

// Plan says how to mask each table. It is made before any row is read, because
// it asks the source for sort keys along with the rows. Computing them later
// would mean sending original values back to the server, into its query log.
type Plan struct {
	decisions Decisions
	groups    map[schema.ColumnRef][]schema.ColumnRef
	tables    map[*schema.Table]*tablePlan // Tables with a masked column only.
}

type tablePlan struct {
	masked   []int
	sortKeys map[int]int // Masked text column to the row position of its sort key.

	// The rest is for verify. The evaluator gets the columns in sent, which are
	// masked by then, or kept but part of an expression with a masked column.
	sent     []int
	exprs    []string
	uniques  []uniqueCheck
	refusals []refusal
}

type uniqueCheck struct {
	name  string
	parts []partValue
}

// partValue says where the value of an index part is found: in the row, if the
// source derived it from kept columns, or else in the evaluated expressions.
type partValue struct {
	derived bool
	at      int
}

// refusal is an expression that is 1 for a row that MySQL would not accept.
type refusal struct {
	expr    int
	message string
}

// NewPlan makes the plan and sets Table.Derived on the tables of s. Read rows
// only after that.
func NewPlan(s *schema.Schema, decisions Decisions) *Plan {
	p := &Plan{decisions: decisions, groups: s.Groups(), tables: map[*schema.Table]*tablePlan{}}
	for _, t := range s.Tables {
		t.Derived = nil
		tp := &tablePlan{sortKeys: map[int]int{}}
		for col, c := range t.Columns {
			d, ok := decisions[schema.ColumnRef{Table: t, Col: col}]
			if c.Generated || !ok || !d.Masks() {
				continue
			}
			tp.masked = append(tp.masked, col)
			if c.Kind == schema.KindString && !d.Action.constant() && d.Action != Null {
				tp.sortKeys[col] = derive(t, sortKey(schema.QuoteIdent(c.Name), c.PadSpace))
			}
		}
		if len(tp.masked) > 0 {
			tp.planChecks(t)
			p.tables[t] = tp
		}
	}
	return p
}

// derive adds an expression to the row query and returns its position in a row.
func derive(t *schema.Table, expr string) int {
	at := slices.Index(t.Derived, expr)
	if at < 0 {
		at = len(t.Derived)
		t.Derived = append(t.Derived, expr)
	}
	return len(t.Columns) + at
}

// planChecks finds the unique indexes, CHECK constraints and generated columns
// that depend on a masked column.
func (tp *tablePlan) planChecks(t *schema.Table) {
	touched := func(source string) bool {
		return slices.ContainsFunc(t.ColumnsIn(source), func(c int) bool { return slices.Contains(tp.masked, c) })
	}
	evaluate := func(source, expr string) int {
		for _, c := range t.ColumnsIn(source) {
			if !slices.Contains(tp.sent, c) {
				tp.sent = append(tp.sent, c)
			}
		}
		tp.exprs = append(tp.exprs, expr)
		return len(tp.exprs) - 1
	}
	refuse := func(source, expr, message string) {
		if touched(source) {
			tp.refusals = append(tp.refusals, refusal{evaluate(source, expr), message})
		}
	}

	for _, idx := range t.Uniques {
		if !slices.ContainsFunc(idx.Parts, func(p schema.IndexPart) bool { return touched(partSource(t, p)) }) {
			continue
		}
		check := uniqueCheck{name: idx.Name}
		for _, p := range idx.Parts {
			if source := partSource(t, p); touched(source) {
				check.parts = append(check.parts, partValue{false, evaluate(source, partKey(t, p))})
			} else {
				check.parts = append(check.parts, partValue{true, derive(t, partKey(t, p))})
			}
		}
		tp.uniques = append(tp.uniques, check)
	}
	for _, c := range t.Checks {
		source := t.Expand(c.Expr)
		refuse(source, "("+source+") IS FALSE", "masked values break CHECK constraint "+c.Name)
	}
	for _, c := range t.Columns {
		if !c.Generated {
			continue
		}
		source := "(" + t.Expand(c.Expr) + ")"
		if !c.Nullable {
			refuse(source, source+" IS NULL", "a masked value makes the NOT NULL generated column "+c.Name+" NULL")
		}
		if c.Kind == schema.KindString && c.Enum == nil && c.Length > 0 {
			measure := "LENGTH"
			if strings.HasSuffix(c.DataType, "char") {
				measure = "CHAR_LENGTH"
			}
			refuse(source, measure+"("+source+") > "+strconv.Itoa(c.Length), "a masked value makes the generated column "+c.Name+" too long")
		}
	}
}

// sortKey returns SQL whose results are equal exactly when MySQL considers the
// values equal.
func sortKey(expr string, padSpace bool) string {
	if padSpace {
		expr = "RTRIM(" + expr + ")"
	}
	return "HEX(WEIGHT_STRING(" + expr + "))"
}

// partSource returns the expression behind an index part, using stored columns.
func partSource(t *schema.Table, p schema.IndexPart) string {
	if p.Expr != "" {
		return t.Expand(p.Expr)
	}
	return t.Expand(schema.QuoteIdent(t.Columns[p.Col].Name))
}

func partKey(t *schema.Table, p schema.IndexPart) string {
	expr := "(" + partSource(t, p) + ")"
	if p.Expr == "" && t.Columns[p.Col].Kind == schema.KindFloat {
		expr = "(" + expr + " * 1e0 + 0)" // All digits, and no negative zero.
	}
	if p.Prefix > 0 {
		expr = "LEFT(" + expr + ", " + strconv.Itoa(p.Prefix) + ")"
	}
	// The collation of an expression is not known here. Ignoring trailing
	// spaces is the strict choice: it can only find more collisions.
	pad := true
	if p.Expr == "" {
		c := t.Columns[p.Col]
		pad = c.Kind == schema.KindString && c.PadSpace
	}
	return sortKey("CONCAT("+expr+")", pad)
}
