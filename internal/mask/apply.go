package mask

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// Evaluator computes SQL expressions over rows held in memory. MySQL does it in
// production, because only MySQL knows its own collations and functions.
type Evaluator interface {
	Eval(ctx context.Context, t *schema.Table, cols []int, rows [][]schema.Value, exprs []string) ([][]schema.Value, error)
}

// Decisions holds the decision for every stored column.
type Decisions map[schema.ColumnRef]Decision

// Apply returns a masked copy of the slice. The input is not changed. Every
// stored column must have a decision that is not Review, whatever the caller
// has checked before: this is the last gate before values can leave.
func Apply(ctx context.Context, ev Evaluator, m *Masker, s *schema.Schema, decisions Decisions, res *slice.Result) (*slice.Result, error) {
	groups := s.Groups()
	out := *res
	out.Tables = make([]slice.TableRows, len(res.Tables))
	for i, tr := range res.Tables {
		masked, err := maskTable(ctx, ev, m, groups, decisions, tr)
		if err != nil {
			return nil, fmt.Errorf("mask table %s: %w", tr.Table.Name, err)
		}
		out.Tables[i] = tr
		if len(masked) == 0 {
			continue
		}
		out.Tables[i].Rows = masked
		out.Masked = true
		if err := verify(ctx, ev, decisions, out.Tables[i]); err != nil {
			return nil, fmt.Errorf("table %s: %w", tr.Table.Name, err)
		}
	}
	return &out, nil
}

// maskTable returns new rows, or nil if no column of the table is masked.
func maskTable(ctx context.Context, ev Evaluator, m *Masker, groups map[schema.ColumnRef][]schema.ColumnRef, decisions Decisions, tr slice.TableRows) ([]schema.Row, error) {
	t := tr.Table
	rows := make([]schema.Row, len(tr.Rows))
	for i, r := range tr.Rows {
		rows[i] = slices.Clone(r)
	}
	changed := false
	for col, c := range t.Columns {
		if c.Generated {
			continue
		}
		ref := schema.ColumnRef{Table: t, Col: col}
		d, ok := decisions[ref]
		if !ok || d.Action == Review || !d.Action.Known() {
			return nil, fmt.Errorf("column %s has no reviewed decision", c.Name)
		}
		if !d.Masks() {
			continue
		}
		if err := Compatible(t, col, d); err != nil {
			return nil, fmt.Errorf("column %s: %w", c.Name, err)
		}
		changed = true
		l := columnLimits(c)
		for _, other := range groups[ref] {
			o := columnLimits(other.Column())
			l.length, l.max = min(l.length, o.length), min(l.max, o.max)
		}
		inputs, err := inputs(ctx, ev, t, col, d, tr.Rows)
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", c.Name, err)
		}
		for i, r := range tr.Rows {
			v, err := m.value(d, c, l, r[col], inputs[r[col].Data])
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", c.Name, err)
			}
			rows[i][col] = v
		}
	}
	if !changed {
		return nil, nil
	}
	// The rows are in order of the original keys. That order would give away
	// how the hidden values sort, so sort again by what is written.
	slice.SortRows(t, rows)
	return rows, nil
}

// inputs maps each original value to the text that is hashed. For text columns
// that is the sort key of the collation: a foreign key matches 'welcome10' with
// 'WELCOME10', so both must get the same mask.
func inputs(ctx context.Context, ev Evaluator, t *schema.Table, col int, d Decision, rows []schema.Row) (map[string]string, error) {
	out := map[string]string{}
	var values [][]schema.Value
	for _, r := range rows {
		if _, seen := out[r[col].Data]; r[col].Valid && !seen {
			out[r[col].Data] = r[col].Data
			values = append(values, []schema.Value{r[col]})
		}
	}
	c := t.Columns[col]
	if c.Kind != schema.KindString || d.Action.constant() || d.Action == Null || len(values) == 0 {
		return out, nil
	}
	expr := sortKey(schema.QuoteIdent(c.Name), c.PadSpace)
	keys, err := ev.Eval(ctx, t, []int{col}, values, []string{expr})
	if err != nil {
		return nil, fmt.Errorf("compare values: %w", err)
	}
	for i, v := range values {
		if !keys[i][0].Valid {
			return nil, fmt.Errorf("MySQL gave no sort key for a value")
		}
		out[v[0].Data] = keys[i][0].Data
	}
	return out, nil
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

// verify checks that the masked rows of one table can be loaded: unique indexes,
// CHECK constraints and generated columns that depend on a masked column.
func verify(ctx context.Context, ev Evaluator, decisions Decisions, tr slice.TableRows) error {
	t := tr.Table
	var exprs []string
	var needed []int
	// add plans an expression if it depends on a masked column, or if force is
	// set, and returns its position or -1.
	add := func(source, expr string, force bool) int {
		cols := t.ColumnsIn(source)
		if !force && !slices.ContainsFunc(cols, func(c int) bool { return decisions[schema.ColumnRef{Table: t, Col: c}].Masks() }) {
			return -1
		}
		for _, c := range cols {
			if !slices.Contains(needed, c) {
				needed = append(needed, c)
			}
		}
		exprs = append(exprs, expr)
		return len(exprs) - 1
	}

	uniques := map[string][]int{}
	for _, idx := range t.Uniques {
		var all []string
		for _, p := range idx.Parts {
			all = append(all, partSource(t, p))
		}
		cols := t.ColumnsIn(strings.Join(all, " "))
		if !slices.ContainsFunc(cols, func(c int) bool { return decisions[schema.ColumnRef{Table: t, Col: c}].Masks() }) {
			continue
		}
		for i, p := range idx.Parts {
			uniques[idx.Name] = append(uniques[idx.Name], add(all[i], partKey(t, p), true))
		}
	}
	// Each of these expressions is 1 for a row that MySQL would refuse.
	refusals := map[int]string{}
	for _, c := range t.Checks {
		source := t.Expand(c.Expr)
		if at := add(source, "("+source+") IS FALSE", false); at >= 0 {
			refusals[at] = "masked values break CHECK constraint " + c.Name
		}
	}
	for _, c := range t.Columns {
		if !c.Generated {
			continue
		}
		source := "(" + t.Expand(c.Expr) + ")"
		if !c.Nullable {
			if at := add(source, source+" IS NULL", false); at >= 0 {
				refusals[at] = "a masked value makes the NOT NULL generated column " + c.Name + " NULL"
			}
		}
		if c.Kind == schema.KindString && c.Enum == nil && c.Length > 0 {
			measure := "LENGTH"
			if strings.HasSuffix(c.DataType, "char") {
				measure = "CHAR_LENGTH"
			}
			if at := add(source, measure+"("+source+") > "+strconv.Itoa(c.Length), false); at >= 0 {
				refusals[at] = "a masked value makes the generated column " + c.Name + " too long"
			}
		}
	}
	if len(exprs) == 0 {
		return nil
	}

	rows := make([][]schema.Value, len(tr.Rows))
	for i, r := range tr.Rows {
		rows[i] = r.Pick(needed)
	}
	got, err := ev.Eval(ctx, t, needed, rows, exprs)
	if err != nil {
		return fmt.Errorf("cannot check the masked rows against unique indexes and constraints: %w", err)
	}
	for at, message := range refusals {
		if slices.ContainsFunc(got, func(r []schema.Value) bool { return r[at] == schema.Text("1") }) {
			return fmt.Errorf("%s, choose another mask", message)
		}
	}
	for _, idx := range t.Uniques {
		seen := map[string]bool{}
		for _, r := range got {
			if uniques[idx.Name] == nil {
				break
			}
			key := schema.Row(r).Pick(uniques[idx.Name])
			if schema.HasNull(key) {
				continue // NULL never collides.
			}
			id := schema.KeyString(key)
			if seen[id] {
				return fmt.Errorf("masked values collide in unique index %s, so the slice could not be loaded; use hash on a long enough column, or keep", idx.Name)
			}
			seen[id] = true
		}
	}
	return nil
}

// CheckFixed makes sure that fixed texts survive the charset of their column.
func CheckFixed(ctx context.Context, ev Evaluator, t *schema.Table, col int, d Decision) error {
	c := t.Columns[col]
	if d.Action != Fixed || c.Kind != schema.KindString || d.Value == "" {
		return nil
	}
	expr := "HEX(CONVERT(" + schema.QuoteIdent(c.Name) + " USING utf8mb4))"
	got, err := ev.Eval(ctx, t, []int{col}, [][]schema.Value{{schema.Text(d.Value)}}, []string{expr})
	if err != nil {
		return fmt.Errorf("the fixed value cannot be stored with charset %s: %w", c.Charset, err)
	}
	if !strings.EqualFold(got[0][0].Data, hex.EncodeToString([]byte(d.Value))) {
		return fmt.Errorf("the fixed value has characters that charset %s does not have", c.Charset)
	}
	return nil
}

func parseHex(value string) string {
	b, err := hex.DecodeString(strings.TrimPrefix(value, "0x"))
	if err != nil {
		return "" // Compatible has rejected this already.
	}
	return string(b)
}
