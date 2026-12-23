package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// sharing is a table outside the slice that names the same person by a phone
// number or an email, and by nothing else.
type sharing struct {
	outside, inside schema.ColumnRef
	kind            string
}

// shared finds them by the names and types of columns alone. It reads no row and
// follows nothing. guesses are relations that nothing declares yet.
func shared(sc *schema.Schema, rel relations.Config, res *slice.Result, guesses []relations.Finding) []sharing {
	collected := map[*schema.Table]slice.TableRows{}
	var inside []schema.ColumnRef
	for _, t := range res.Tables {
		collected[t.Table] = t
		// Children of rows that are only there as a parent are left out on purpose, so
		// nothing is missing there.
		for i := range t.Table.Columns {
			ref := schema.ColumnRef{Table: t.Table, Col: i}
			if t.Expanded && policy.Identifier(ref) != "" && slices.ContainsFunc(t.Rows, func(r schema.Row) bool { return r[i].Valid && r[i].Data != "" }) {
				inside = append(inside, ref)
			}
		}
	}
	linked := map[[2]*schema.Table]bool{}
	for _, r := range sc.Relations {
		linked[[2]*schema.Table{r.Child, r.Parent}] = true
	}
	for _, f := range guesses {
		for _, t := range f.Targets {
			linked[[2]*schema.Table{f.Child, t.Table}] = true
		}
	}
	var out []sharing
	for _, name := range sc.TableNames() {
		t := sc.Tables[name]
		if _, ok := collected[t]; ok || slices.Contains([]string{"password_resets", "password_reset_tokens"}, strings.ToLower(name)) {
			continue // Tokens of Laravel, which nobody wants to copy.
		}
		// A table that points to a record of the slice was looked at already.
		followed := slices.ContainsFunc(res.Tables, func(r slice.TableRows) bool {
			return linked[[2]*schema.Table{t, r.Table}] && r.Expanded
		})
		if followed {
			continue
		}
	columns:
		for i := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			kind := policy.Identifier(ref)
			ignored := slices.ContainsFunc(rel.Ignore, func(ig relations.Ignore) bool {
				return strings.EqualFold(ig.Table, name) && slices.ContainsFunc(ig.Columns, func(c string) bool { return strings.EqualFold(c, t.Columns[i].Name) })
			})
			if kind == "" || ignored {
				continue
			}
			for _, in := range inside {
				if policy.Identifier(in) == kind && in.Column().Kind == ref.Column().Kind && !linked[[2]*schema.Table{in.Table, t}] {
					out = append(out, sharing{ref, in, kind})
					break columns // One line for each table.
				}
			}
		}
	}
	return out
}

// sharedText is the short form. Many tables make one sentence.
func sharedText(found []sharing) string {
	var kinds []string
	for _, s := range found {
		if !slices.Contains(kinds, s.kind) {
			kinds = append(kinds, s.kind)
		}
	}
	verb := "share"
	if len(found) == 1 {
		verb = "shares"
	}
	return fmt.Sprintf("%s %s only the %s", count(len(found), "table"), verb, strings.Join(kinds, " or "))
}

// sharedList names each pair, and how to follow the first one.
func sharedList(found []sharing) []string {
	var out []string
	for _, s := range found {
		out = append(out, fmt.Sprintf("%s has the same %s as %s", s.outside, s.kind, s.inside))
	}
	entry, err := json.Marshal(relations.ForeignKey{Table: found[0].outside.Table.Name, Columns: []string{found[0].outside.Column().Name},
		References: relations.Reference{Table: found[0].inside.Table.Name, Columns: []string{found[0].inside.Column().Name}}})
	if err != nil {
		return out
	}
	return append(out, "To copy the first one too, add this to \"foreign_keys\" under \"relations\" in rowpull.json: "+string(entry))
}

func warnShared(found []sharing, v *view) {
	if len(found) == 0 {
		return
	}
	list := sharedList(found)
	if v.ui == nil {
		logf(v.stderr, "warning: %s with this slice, so nothing was copied from there:", sharedText(found))
		for _, line := range list[:min(shownGuesses, len(found))] {
			logf(v.stderr, "  %s", line)
		}
		if more := len(found) - shownGuesses; more > 0 {
			logf(v.stderr, "  and %d more", more)
		}
		logf(v.stderr, "'rowpull help relations' says how to follow or ignore them")
		return
	}
	v.warn("", "Not copied: "+sharedText(found)+" with this record, such as "+found[0].outside.Table.Name+". --verbose shows how to add them.")
	for _, line := range list {
		v.note(line)
	}
}

// wrapped returns text as indented lines of a details screen.
func wrapped(text string, columns int) []ui.Line {
	var out []ui.Line
	for i, part := range ui.Wrap(text, columns-10) {
		indent := "    "
		if i > 0 {
			indent = "      "
		}
		out = append(out, ui.L(indent+part))
	}
	return out
}
