package mask

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// Evaluator computes SQL expressions over rows held in memory. MySQL does it in
// production, because only MySQL knows its own collations and functions.
type Evaluator interface {
	Eval(ctx context.Context, t *schema.Table, cols []int, rows [][]schema.Value, exprs []string) ([][]schema.Value, error)
}

// Apply returns a masked copy of the slice. The input is not changed. The rows
// must have been read after NewPlan. Every stored column must have a decision
// that is not Review, whatever the caller has checked before: this is the last
// gate before values can leave.
func (p *Plan) Apply(ctx context.Context, ev Evaluator, m *Masker, res *slice.Result) (*slice.Result, error) {
	out := *res
	out.Tables = make([]slice.TableRows, len(res.Tables))
	for i, tr := range res.Tables {
		masked, err := p.maskTable(ctx, ev, m, tr)
		if err != nil {
			return nil, fmt.Errorf("mask table %s: %w", tr.Table.Name, err)
		}
		out.Tables[i] = tr
		if masked != nil {
			out.Tables[i].Rows = masked
			out.Masked = true
		}
	}
	return &out, nil
}

// maskTable returns new rows, or nil if no column of the table is masked.
func (p *Plan) maskTable(ctx context.Context, ev Evaluator, m *Masker, tr slice.TableRows) ([]schema.Row, error) {
	t := tr.Table
	for col, c := range t.Columns {
		if c.Generated {
			continue
		}
		d, ok := p.decisions[schema.ColumnRef{Table: t, Col: col}]
		if !ok || d.Action == Review || !d.Action.Known() {
			return nil, fmt.Errorf("column %s has no reviewed decision", c.Name)
		}
		if err := Compatible(t, col, d); err != nil {
			return nil, fmt.Errorf("column %s: %w", c.Name, err)
		}
	}
	tp := p.tables[t]
	if tp == nil {
		return nil, nil // Everything is kept.
	}
	rows := make([]schema.Row, len(tr.Rows))
	for i, r := range tr.Rows {
		if len(r) != len(t.Columns)+len(t.Derived) {
			return nil, errors.New("the rows were read without the values that masking needs")
		}
		rows[i] = slices.Clone(r)
	}
	for _, col := range tp.masked {
		c := t.Columns[col]
		ref := schema.ColumnRef{Table: t, Col: col}
		l := columnLimits(c)
		for _, other := range p.groups[ref] {
			o := columnLimits(other.Column())
			l.length, l.max = min(l.length, o.length), min(l.max, o.max)
		}
		// What is hashed: the value, or for text the sort key of its collation.
		// A foreign key matches 'welcome10' with 'WELCOME10', so both must get
		// the same mask.
		input, hasKey := tp.sortKeys[col]
		if !hasKey {
			input = col
		}
		for i, r := range tr.Rows {
			if r[col].Valid && !r[input].Valid {
				return nil, fmt.Errorf("column %s: MySQL gave no sort key for a value", c.Name)
			}
			v, err := m.value(p.decisions[ref], c, l, r[col], r[input].Data)
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", c.Name, err)
			}
			rows[i][col] = v
		}
	}
	if err := tp.verify(ctx, ev, t, rows); err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i] = rows[i][:len(t.Columns):len(t.Columns)] // Derived values stay here.
	}
	// The rows are in order of the original keys. That order would give away
	// how the hidden values sort, so sort again by what is written.
	slice.SortRows(t, rows)
	return rows, nil
}

// verify checks that masked rows can be loaded. It sends the values of tp.sent
// to the evaluator, and nothing else.
func (tp *tablePlan) verify(ctx context.Context, ev Evaluator, t *schema.Table, rows []schema.Row) error {
	if len(tp.exprs) == 0 {
		return nil
	}
	values := make([][]schema.Value, len(rows))
	for i, r := range rows {
		values[i] = r.Pick(tp.sent)
	}
	got, err := ev.Eval(ctx, t, tp.sent, values, tp.exprs)
	if err != nil {
		return fmt.Errorf("cannot check the masked rows against unique indexes and constraints: %w", err)
	}
	for _, refusal := range tp.refusals {
		if slices.ContainsFunc(got, func(r []schema.Value) bool { return r[refusal.expr] == schema.Text("1") }) {
			return fmt.Errorf("%s, choose another mask", refusal.message)
		}
	}
	for _, idx := range tp.uniques {
		seen := map[string]bool{}
		for i, r := range rows {
			key := make([]schema.Value, len(idx.parts))
			for j, part := range idx.parts {
				if part.derived {
					key[j] = r[part.at]
				} else {
					key[j] = got[i][part.at]
				}
			}
			if schema.HasNull(key) {
				continue // NULL never collides.
			}
			id := schema.KeyString(key)
			if seen[id] {
				return fmt.Errorf("masked values collide in unique index %s, so the slice could not be loaded; use hash on a long enough column, or keep", idx.name)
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
