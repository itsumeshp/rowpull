package load

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/dump"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// Foreign key checks are off during a load, because tables can refer to each
// other in circles. So MySQL neither refuses nor cascades a change of a value
// that other rows refer to. Keys never change, but a foreign key can also refer
// to another column, such as a unique code.

// references returns the foreign keys of the local database, and the relations
// of the source that also fit it.
func (t *Target) references(declared []*schema.Relation) []*schema.Relation {
	out := slices.Clone(t.schema.Relations)
	seen := map[string]bool{}
	for _, r := range out {
		seen[r.Label()] = true
	}
	for _, r := range declared {
		child, okChild := t.schema.Tables[r.Child.Name]
		parent, okParent := t.schema.Tables[r.Parent.Name]
		if !okChild || !okParent || seen[r.Label()] {
			continue
		}
		local := *r
		local.Child, local.Parent = child, parent
		var ok [3]bool
		local.ChildCols, ok[0] = sameColumns(child, r.Child, r.ChildCols)
		local.ParentCols, ok[1] = sameColumns(parent, r.Parent, r.ParentCols)
		ok[2] = true
		if r.Polymorphic() {
			local.TypeCol, ok[2] = child.ColumnIndex(r.Child.Columns[r.TypeCol].Name)
		}
		if ok == [3]bool{true, true, true} {
			out = append(out, &local)
		}
	}
	return out
}

// sameColumns translates column positions from one version of a table to another.
func sameColumns(to, from *schema.Table, cols []int) ([]int, bool) {
	out := make([]int, len(cols))
	for i, c := range cols {
		var ok bool
		if out[i], ok = to.ColumnIndex(from.Columns[c].Name); !ok {
			return nil, false
		}
	}
	return out, true
}

// CheckReferences fails if the choice for existing rows would leave a reference
// that points to nothing. It changes nothing.
func (t *Target) CheckReferences(ctx context.Context, res *slice.Result, plan *Plan, existing Existing, declared []*schema.Relation) error {
	tables := map[string]slice.TableRows{}
	for _, tr := range res.Tables {
		tables[tr.Table.Name] = tr
	}
	for _, rel := range t.references(declared) {
		parent, ok := tables[rel.Parent.Name]
		if !ok || len(parent.Table.Key) == 0 {
			continue
		}
		rows, err := t.changing(ctx, parent, plan, rel)
		if err != nil {
			return fmt.Errorf("compare %s: %w", rel.Parent.Name, t.clean(err))
		}
		child, inSlice := tables[rel.Child.Name]
		for _, i := range rows {
			if existing == Skip {
				if inSlice && plan.needs(child, parent, rel, i) {
					return fmt.Errorf("new rows use a value of %s that your local row does not have, so %s would point to nothing. "+
						"Use --existing replace, or correct the local row", describe(rel.Parent, rel.ParentCols), describe(rel.Child, rel.ChildCols))
				}
				continue
			}
			outside, err := t.outside(ctx, parent, child, plan, rel, i)
			if err != nil {
				return fmt.Errorf("look for rows that use %s: %w", rel.Parent.Name, t.clean(err))
			}
			if outside > 0 {
				return fmt.Errorf("replacing a row would change %s, but %d other local row(s) in %s use the old value and would point to nothing. "+
					"Use --existing skip, or correct these rows first", describe(rel.Parent, rel.ParentCols), outside, describe(rel.Child, rel.ChildCols))
			}
		}
	}
	return nil
}

func describe(t *schema.Table, cols []int) string {
	return t.Name + "(" + strings.Join(t.ColumnNames(cols), ", ") + ")"
}

// changing returns the rows of the slice whose local version has another value in
// a column that rel refers to. MySQL compares, because it knows the collations.
func (t *Target) changing(ctx context.Context, parent slice.TableRows, plan *Plan, rel *schema.Relation) ([]int, error) {
	var cols []int
	unknown := false
	for _, local := range rel.ParentCols {
		c, ok := parent.Table.ColumnIndex(rel.Parent.Columns[local].Name)
		switch {
		case rel.Parent.Columns[local].Generated:
			unknown = true // It follows other columns, so assume that it changes.
		case ok && !slices.Contains(parent.Table.Key, c):
			cols = append(cols, c)
		}
	}
	if len(cols) == 0 && !unknown {
		return nil, nil
	}
	var parts []string
	var out []int
	flush := func() error {
		if len(parts) == 0 {
			return nil
		}
		err := t.numbers(ctx, strings.Join(parts, " UNION ALL "), func(i int) { out = append(out, i) })
		parts = nil
		return err
	}
	for i, row := range parent.Rows {
		if !plan.existing[parent.Table][i] {
			continue
		}
		where, err := match("p", parent.Table, row)
		if err != nil {
			return nil, err
		}
		if !unknown {
			same, err := equal("p", parent.Table, cols, row)
			if err != nil {
				return nil, err
			}
			where += " AND NOT (" + same + ")"
		}
		parts = append(parts, fmt.Sprintf("(SELECT %d FROM DUAL WHERE EXISTS (SELECT 1 FROM %s p WHERE %s))", i, schema.QuoteIdent(parent.Table.Name), where))
		if len(parts) == batchSize {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	return out, flush()
}

// outside counts local rows that use the old value of parent row i and keep it.
// Rows that the load replaces as well get the value of the source.
func (t *Target) outside(ctx context.Context, parent, child slice.TableRows, plan *Plan, rel *schema.Relation, i int) (int, error) {
	where, err := match("p", parent.Table, parent.Rows[i])
	if err != nil {
		return 0, err
	}
	conditions := []string{where}
	for n, c := range rel.ChildCols {
		conditions = append(conditions, "c."+schema.QuoteIdent(rel.Child.Columns[c].Name)+" = p."+schema.QuoteIdent(rel.Parent.Columns[rel.ParentCols[n]].Name))
	}
	if rel.Polymorphic() {
		values := make([]string, len(rel.TypeValues))
		for n, v := range rel.TypeValues {
			if values[n], err = dump.Literal(rel.Child.Columns[rel.TypeCol].Kind, schema.Text(v)); err != nil {
				return 0, err
			}
		}
		conditions = append(conditions, "c."+schema.QuoteIdent(rel.Child.Columns[rel.TypeCol].Name)+" IN ("+strings.Join(values, ", ")+")")
	}
	text := "SELECT COUNT(*) FROM " + schema.QuoteIdent(rel.Child.Name) + " c JOIN " + schema.QuoteIdent(rel.Parent.Name) + " p ON " + strings.Join(conditions, " AND ")
	total := 0
	if err := t.numbers(ctx, text, func(n int) { total = n }); err != nil || total == 0 {
		return 0, err
	}
	if child.Table == nil || len(child.Table.Key) == 0 {
		return total, nil // These rows are never replaced.
	}
	if _, ok := sameColumns(child.Table, rel.Child, rel.ChildCols); !ok {
		return total, nil // Only the local table has the column, so it keeps its value.
	}
	var keys []string
	flush := func() error {
		if len(keys) == 0 {
			return nil
		}
		err := t.numbers(ctx, text+" AND ("+strings.Join(keys, " OR ")+")", func(n int) { total -= n })
		keys = nil
		return err
	}
	for n, row := range child.Rows {
		if !plan.existing[child.Table][n] {
			continue
		}
		key, err := match("c", child.Table, row)
		if err != nil {
			return 0, err
		}
		if keys = append(keys, "("+key+")"); len(keys) == batchSize {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	return total, flush()
}

// needs reports whether a new row of the slice refers to the value that parent
// row i has in the slice.
func (p *Plan) needs(child, parent slice.TableRows, rel *schema.Relation, i int) bool {
	childCols, okChild := sameColumns(child.Table, rel.Child, rel.ChildCols)
	parentCols, okParent := sameColumns(parent.Table, rel.Parent, rel.ParentCols)
	if !okChild || !okParent {
		return false
	}
	typeCol := 0
	if rel.Polymorphic() {
		var ok bool
		if typeCol, ok = child.Table.ColumnIndex(rel.Child.Columns[rel.TypeCol].Name); !ok {
			return false
		}
	}
	same := func(a, b schema.Value) bool {
		return a.Valid && b.Valid && strings.EqualFold(strings.TrimRight(a.Data, " "), strings.TrimRight(b.Data, " "))
	}
	for n, row := range child.Rows {
		if p.existing[child.Table][n] {
			continue
		}
		if rel.Polymorphic() && !slices.ContainsFunc(rel.TypeValues, func(v string) bool { return same(row[typeCol], schema.Text(v)) }) {
			continue
		}
		all := true
		for k, c := range childCols {
			all = all && same(row[c], parent.Rows[i][parentCols[k]])
		}
		if all {
			return true
		}
	}
	return false
}
