package cli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// branch is a table in the picture of a slice.
type branch struct {
	table    *schema.Table
	rows     int
	child    bool // Its rows refer to the table above.
	branches []*branch
}

// tree arranges the tables by how they were reached from the seed. Each table
// appears once, below a table that really led to it. When several did, the one
// closest to the seed is used, so the picture is true but not complete.
func tree(res *slice.Result, seed *schema.Table) *branch {
	made := map[*schema.Table]*branch{seed: {table: seed}}
	for _, t := range res.Tables {
		if t.Table == seed {
			made[seed].rows = len(t.Rows)
		}
	}
	for level := []*branch{made[seed]}; len(level) > 0; {
		var next []*branch
		for _, above := range level {
			for _, t := range res.Tables {
				if made[t.Table] != nil {
					continue
				}
				i := slices.IndexFunc(t.Reasons, func(r slice.Reason) bool { return r.From == above.table && r.Child })
				if i < 0 {
					i = slices.IndexFunc(t.Reasons, func(r slice.Reason) bool { return r.From == above.table })
				}
				if i < 0 {
					continue
				}
				b := &branch{table: t.Table, rows: len(t.Rows), child: t.Reasons[i].Child}
				made[t.Table] = b
				above.branches = append(above.branches, b)
				next = append(next, b)
			}
			// What belongs to a row comes before what it only refers to.
			slices.SortStableFunc(above.branches, func(a, b *branch) int {
				if a.child != b.child {
					if a.child {
						return -1
					}
					return 1
				}
				return cmp.Or(cmp.Compare(b.size(), a.size()), cmp.Compare(b.rows, a.rows), cmp.Compare(a.table.Name, b.table.Name))
			})
		}
		level = next
	}
	return made[seed]
}

// size is the number of tables in a branch.
func (b *branch) size() int {
	n := 1
	for _, c := range b.branches {
		n += c.size()
	}
	return n
}

// rowsOf puts tables that lead nowhere else side by side, as many as fit.
func rowsOf(leaves []*branch, columns int) [][]*branch {
	var out [][]*branch
	used := columns
	for _, c := range leaves {
		w := ui.Width(ui.Clean(c.table.Name)) + len(fmt.Sprintf(" %d, ", c.rows))
		if used+w > columns {
			out, used = append(out, nil), 0
		}
		out[len(out)-1] = append(out[len(out)-1], c)
		used += w
	}
	return out
}

// draw returns at most limit lines, 0 for all. The last one then says how many
// tables are not shown.
func (b *branch) draw(columns, limit int) []ui.Line {
	var out []ui.Line
	var tables []int // How many tables each line shows.
	var walk func(b *branch, first, rest string)
	walk = func(b *branch, first, rest string) {
		line := ui.Line{{Style: ui.Dim, Text: first}}
		used, shown := ui.Width(first), 0
		// A chain of single branches fits into one line.
		for {
			name := ui.Clean(b.table.Name)
			rows := fmt.Sprintf(" %d", b.rows)
			line = line.Add(ui.Plain, name).Add(ui.Accent, rows)
			used, shown = used+ui.Width(name+rows), shown+1
			if len(b.branches) != 1 {
				break
			}
			next := b.branches[0]
			const link = " ── "
			if used+ui.Width(link)+ui.Width(ui.Clean(next.table.Name))+8 > columns {
				break
			}
			line = line.Add(ui.Dim, link)
			used += ui.Width(link)
			b = next
		}
		out, tables = append(out, line), append(tables, shown)
		var leaves []*branch
		var deep []*branch
		for _, c := range b.branches {
			if len(c.branches) == 0 {
				leaves = append(leaves, c)
			} else {
				deep = append(deep, c)
			}
		}
		rows := rowsOf(leaves, columns-ui.Width(rest)-3)
		for i, c := range deep {
			if i == len(deep)-1 && len(rows) == 0 {
				walk(c, rest+"└─ ", rest+"   ")
			} else {
				walk(c, rest+"├─ ", rest+"│  ")
			}
		}
		for i, row := range rows {
			corner := "├─ "
			if i == len(rows)-1 {
				corner = "└─ "
			}
			line := ui.Line{{Style: ui.Dim, Text: rest + corner}}
			for n, c := range row {
				if n > 0 {
					line = line.Add(ui.Dim, ", ")
				}
				line = line.Add(ui.Plain, ui.Clean(c.table.Name)).Add(ui.Accent, fmt.Sprintf(" %d", c.rows))
			}
			out, tables = append(out, line), append(tables, len(row))
		}
	}
	walk(b, "    ", "    ")
	if limit > 0 && len(out) > limit {
		hidden := 0
		for _, n := range tables[limit-1:] {
			hidden += n
		}
		out = append(out[:limit-1:limit-1], ui.S(ui.Dim, fmt.Sprintf("    + %s", count(hidden, "more table"))))
	}
	return out
}
