package schema

// ColumnRef names one column of one table.
type ColumnRef struct {
	Table *Table
	Col   int
}

// String returns table.column.
func (r ColumnRef) String() string { return r.Table.Name + "." + r.Column().Name }

// Column returns the column description.
func (r ColumnRef) Column() Column { return r.Table.Columns[r.Col] }

// Groups finds the columns that relations tie together, directly or through
// other columns. All columns of a group must get the same masked value for the
// same original value, or joins break. Every member maps to the same slice.
// Columns without any relation are not in the result.
//
// A composite relation ties its columns pair by pair.
func (s *Schema) Groups() map[ColumnRef][]ColumnRef {
	root := map[ColumnRef]ColumnRef{}
	var find func(ColumnRef) ColumnRef
	find = func(r ColumnRef) ColumnRef {
		parent, ok := root[r]
		if !ok {
			root[r] = r
			return r
		}
		if parent == r {
			return r
		}
		top := find(parent)
		root[r] = top
		return top
	}
	for _, rel := range s.Relations {
		for i, c := range rel.ChildCols {
			root[find(ColumnRef{rel.Child, c})] = find(ColumnRef{rel.Parent, rel.ParentCols[i]})
		}
	}
	members := map[ColumnRef][]ColumnRef{}
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for i := range t.Columns {
			ref := ColumnRef{t, i}
			if _, ok := root[ref]; ok {
				members[find(ref)] = append(members[find(ref)], ref)
			}
		}
	}
	out := map[ColumnRef][]ColumnRef{}
	for _, list := range members {
		for _, ref := range list {
			out[ref] = list
		}
	}
	return out
}
