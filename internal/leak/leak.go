// Package leak looks for originals of masked columns in the rows that are about
// to be written. A policy can mask customers.email and still keep a copy of the
// address in some JSON column. It works on rows in memory and sends nothing.
package leak

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// Finding is a written column that holds originals of masked columns. It never
// contains a value.
type Finding struct {
	Column  schema.ColumnRef
	Action  mask.Action
	Rows    int
	Sources []string // The masked columns.
	Allowed bool     // The policy accepts it.
}

func (f Finding) String() string {
	return fmt.Sprintf("%s (%s): %d row(s) with an original of %s", f.Column, f.Action, f.Rows, strings.Join(f.Sources, ", "))
}

// Skipped counts the different originals of a column that were not looked for.
type Skipped struct {
	Column     string
	Common     int // Too short or too common.
	Uncompared int // Dates and small numbers.
	Encrypted  int // Nobody here knows what they say.
}

// Report is the result of Check.
type Report struct {
	Findings []Finding
	Compared int // Different originals that were looked for.
	Skipped  []Skipped
}

// Blocking returns the findings that the policy does not accept.
func (r *Report) Blocking() []Finding {
	return slices.DeleteFunc(slices.Clone(r.Findings), func(f Finding) bool { return f.Allowed })
}

// Totals returns how many originals were not looked for.
func (r *Report) Totals() (common, uncompared, encrypted int) {
	for _, s := range r.Skipped {
		common += s.Common
		uncompared += s.Uncompared
		encrypted += s.Encrypted
	}
	return common, uncompared, encrypted
}

// Check compares every value of written with the originals of the masked columns
// in original. Both hold the same tables.
func Check(original, written *slice.Result, decisions mask.Decisions) *Report {
	r := &Report{}
	x := newIndex()
	var sources []string
	for _, tr := range original.Tables {
		t := tr.Table
		for col, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: col}
			d := decisions[ref]
			if c.Generated || !d.Masks() {
				continue
			}
			source := len(sources)
			sources = append(sources, ref.String())
			skipped := Skipped{Column: ref.String()}
			seen := map[string]bool{}
			for _, row := range tr.Rows {
				v := row[col]
				if !v.Valid || v.Data == "" || seen[v.Data] {
					continue
				}
				seen[v.Data] = true
				if isEncrypted(v.Data) {
					skipped.Encrypted++
					continue
				}
				switch f := classify(c, d.Action, v.Data); f {
				case common:
					skipped.Common++
				case uncompared:
					skipped.Uncompared++
				default:
					r.Compared++
					x.add(f, v.Data, source)
				}
			}
			if skipped.Common+skipped.Uncompared+skipped.Encrypted > 0 {
				r.Skipped = append(r.Skipped, skipped)
			}
		}
		if first, last, ok := nameParts(t, decisions); ok {
			source := len(sources)
			sources = append(sources, fmt.Sprintf("%s.%s with %s", t.Name, t.Columns[first].Name, t.Columns[last].Name))
			for _, row := range tr.Rows {
				a, b := strings.TrimSpace(row[first].Data), strings.TrimSpace(row[last].Data)
				if a == "" || b == "" {
					continue
				}
				for _, full := range []string{a + " " + b, b + " " + a} {
					if classifyText(mask.PersonName, full) == phrase {
						x.add(phrase, full, source)
					}
				}
			}
		}
	}

	for _, tr := range written.Tables {
		for col, c := range tr.Table.Columns {
			if c.Generated {
				continue // MySQL computes it from the columns that are checked.
			}
			ref := schema.ColumnRef{Table: tr.Table, Col: col}
			f := Finding{Column: ref, Action: decisions[ref].Action, Allowed: decisions[ref].AllowLeftovers}
			for _, row := range tr.Rows {
				if !row[col].Valid || row[col].Data == "" {
					continue
				}
				hits := map[int]bool{}
				x.search(c.Kind, row[col].Data, hits)
				if len(hits) > 0 {
					f.Rows++
				}
				for s := range hits {
					if !slices.Contains(f.Sources, sources[s]) {
						f.Sources = append(f.Sources, sources[s])
					}
				}
			}
			if f.Rows > 0 {
				slices.Sort(f.Sources)
				r.Findings = append(r.Findings, f)
			}
		}
	}
	slices.SortFunc(r.Findings, func(a, b Finding) int { return cmp.Compare(a.Column.String(), b.Column.String()) })
	return r
}

// nameParts finds masked first and last names. Each alone is too common, but
// together they are the full name that other tables copy.
func nameParts(t *schema.Table, decisions mask.Decisions) (first, last int, ok bool) {
	first, last = -1, -1
	for i, c := range t.Columns {
		if c.Kind != schema.KindString || !decisions[schema.ColumnRef{Table: t, Col: i}].Masks() {
			continue
		}
		switch strings.Join(schema.Words(c.Name), "") {
		case "firstname", "fname", "givenname", "forename":
			first = i
		case "lastname", "lname", "familyname", "surname":
			last = i
		}
	}
	return first, last, first >= 0 && last >= 0
}
