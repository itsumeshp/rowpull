// Package slice collects the rows that belong to one seed row.
//
// It works in two phases, which makes the result independent of visit order:
//
//  1. Down: breadth first from the seed over child relations, limited by depth
//     and by a per parent row child limit. Breadth first means that every row
//     is first met at its smallest depth.
//  2. Up: the full parent closure of everything collected so far. Rows found
//     here never have their children followed.
package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Query asks for the rows of one table that match each of Keys on Cols.
type Query struct {
	Table *schema.Table
	Cols  []int
	Keys  [][]schema.Value
	// TypeCol and TypeValues restrict polymorphic children. They are ignored
	// when TypeValues is empty.
	TypeCol    int
	TypeValues []string
	// Limit is the most rows to return per key, or 0 for all of them.
	Limit int
}

// Fetcher reads rows. The result has one entry per key, in the same order. When
// a limit applies, the choice of rows must be the same on every call.
type Fetcher interface {
	Fetch(ctx context.Context, q Query) ([][]schema.Row, error)
}

// Options bounds the child traversal.
type Options struct {
	Depth       int
	MaxChildren int
}

// Reason says why rows of a table are in the slice.
type Reason struct {
	Text string
	Rows int
	// From is the table whose rows led here, and nil for the seed row itself.
	// Child says that these rows refer to From, and not the other way round.
	From  *schema.Table
	Child bool
}

// TableRows is the part of the slice that belongs to one table.
type TableRows struct {
	Table   *schema.Table
	Rows    []schema.Row
	Reasons []Reason
	// Expanded is set when children of at least one of the rows were looked up.
	Expanded bool
}

// Truncation reports a relation where the child limit cut rows off.
type Truncation struct {
	Relation *schema.Relation
	Parents  int // Parent rows that have more children than the limit.
	Limit    int
}

// Result is a complete slice.
type Result struct {
	Tables      []TableRows
	Truncations []Truncation
	Warnings    []string
	// DepthStopped counts rows at the depth limit whose table has child
	// relations that were therefore not looked up.
	DepthStopped int
	// Masked is set by package mask when it replaced at least one column. The
	// zero value makes the output say that the data is not masked.
	Masked bool
}

// Total returns the number of rows in the slice.
func (r *Result) Total() int {
	n := 0
	for _, t := range r.Tables {
		n += len(t.Rows)
	}
	return n
}

// ErrSeedNotFound means that no row matches the seed key.
var ErrSeedNotFound = errors.New("seed row not found")

type direction int

const (
	asSeed direction = iota
	asChild
	asParent
)

type reason struct {
	dir direction
	rel *schema.Relation
}

type node struct {
	table   *schema.Table
	row     schema.Row
	down    bool // Reached from the seed by child relations only.
	reasons map[reason]bool
}

type walker struct {
	schema  *schema.Schema
	fetch   Fetcher
	opts    Options
	nodes   map[*schema.Table]map[string]*node
	asked   map[*schema.Relation]map[string]bool
	missing map[*schema.Relation]int
	cut     map[*schema.Relation]int
	unknown map[*schema.Morph]map[string]int
	stopped int
	// expanded holds the tables whose rows had their children looked up.
	expanded map[*schema.Table]bool
}

// Collect builds the slice for one seed row.
func Collect(ctx context.Context, s *schema.Schema, f Fetcher, seed *schema.Table, key []schema.Value, opts Options) (*Result, error) {
	if opts.Depth < 0 || opts.MaxChildren < 1 {
		return nil, errors.New("depth must be 0 or more and the child limit must be 1 or more")
	}
	w := &walker{
		schema: s, fetch: f, opts: opts,
		nodes:   map[*schema.Table]map[string]*node{},
		asked:   map[*schema.Relation]map[string]bool{},
		missing: map[*schema.Relation]int{},
		cut:     map[*schema.Relation]int{},
		unknown: map[*schema.Morph]map[string]int{},

		expanded: map[*schema.Table]bool{},
	}
	found, err := w.lookup(ctx, Query{Table: seed, Cols: seed.Key, Keys: [][]schema.Value{key}})
	if err != nil {
		return nil, err
	}
	switch len(found[0]) {
	case 0:
		return nil, ErrSeedNotFound
	case 1:
	default:
		return nil, fmt.Errorf("the seed key matches %d rows in %s", len(found[0]), seed.Name)
	}
	if err := w.walkDown(ctx, w.add(seed, found[0], reason{dir: asSeed})); err != nil {
		return nil, err
	}
	if err := w.walkUp(ctx); err != nil {
		return nil, err
	}
	return w.result(), nil
}

func (w *walker) lookup(ctx context.Context, q Query) ([][]schema.Row, error) {
	res, err := w.fetch.Fetch(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read rows of %s: %w", q.Table.Name, err)
	}
	if len(res) != len(q.Keys) {
		return nil, fmt.Errorf("read rows of %s: got %d results for %d keys", q.Table.Name, len(res), len(q.Keys))
	}
	return res, nil
}

// add stores the rows returned for one key and returns those that are new for
// this direction.
//
// A table without any key uses the whole row as identity, plus a counter for
// exact duplicates. Any lookup that returns one of the duplicates returns all
// of them, so the counter keeps the right number of copies.
func (w *walker) add(t *schema.Table, rows []schema.Row, why reason) []*node {
	byKey := w.nodes[t]
	if byKey == nil {
		byKey = map[string]*node{}
		w.nodes[t] = byKey
	}
	copies := map[string]int{}
	var fresh []*node
	for _, row := range rows {
		var id string
		if t.KeySource == schema.KeyNone {
			content := schema.KeyString(row)
			copies[content]++
			id = fmt.Sprintf("%d/%s", copies[content], content)
		} else {
			id = schema.KeyString(row.Pick(t.Key))
		}
		n, seen := byKey[id]
		if !seen {
			n = &node{table: t, row: row, reasons: map[reason]bool{}}
			byKey[id] = n
		}
		n.reasons[why] = true
		if why.dir != asParent && !n.down {
			n.down = true
			seen = false
		}
		if !seen {
			fresh = append(fresh, n)
		}
	}
	return fresh
}

func byTable(nodes []*node) map[*schema.Table][]*node {
	out := map[*schema.Table][]*node{}
	for _, n := range nodes {
		out[n.table] = append(out[n.table], n)
	}
	return out
}

func (w *walker) walkDown(ctx context.Context, frontier []*node) error {
	for level := 0; level < w.opts.Depth && len(frontier) > 0; level++ {
		var next []*node
		groups := byTable(frontier)
		for t := range groups {
			w.expanded[t] = true
		}
		for _, rel := range w.schema.Relations {
			var keys [][]schema.Value
			for _, n := range groups[rel.Parent] {
				if k := n.row.Pick(rel.ParentCols); !schema.HasNull(k) {
					keys = append(keys, k)
				}
			}
			if len(keys) == 0 {
				continue
			}
			found, err := w.lookup(ctx, Query{
				Table: rel.Child, Cols: rel.ChildCols, Keys: keys,
				TypeCol: rel.TypeCol, TypeValues: rel.TypeValues,
				Limit: w.opts.MaxChildren + 1, // One extra row shows that there are more.
			})
			if err != nil {
				return err
			}
			for _, rows := range found {
				if len(rows) > w.opts.MaxChildren {
					w.cut[rel]++
					rows = rows[:w.opts.MaxChildren]
				}
				next = append(next, w.add(rel.Child, rows, reason{asChild, rel})...)
			}
		}
		frontier = next
	}
	groups := byTable(frontier)
	for t, nodes := range groups {
		if slices.ContainsFunc(w.schema.Relations, func(r *schema.Relation) bool { return r.Parent == t }) {
			w.stopped += len(nodes)
		}
	}
	return nil
}

func (w *walker) walkUp(ctx context.Context) error {
	var frontier []*node
	for _, nodes := range w.nodes {
		for _, n := range nodes {
			frontier = append(frontier, n)
		}
	}
	for len(frontier) > 0 {
		if err := w.checkReferences(frontier); err != nil {
			return err
		}
		var next []*node
		groups := byTable(frontier)
		for _, rel := range w.schema.Relations {
			keys := w.parentKeys(rel, groups[rel.Child])
			if len(keys) == 0 {
				continue
			}
			found, err := w.lookup(ctx, Query{Table: rel.Parent, Cols: rel.ParentCols, Keys: keys})
			if err != nil {
				return err
			}
			for _, rows := range found {
				if len(rows) == 0 {
					w.missing[rel]++
				}
				next = append(next, w.add(rel.Parent, rows, reason{asParent, rel})...)
			}
		}
		frontier = next
	}
	return nil
}

// parentKeys returns the parent keys that still have to be read for rel. Each
// key is asked for once, and rows that are already collected are not read again.
func (w *walker) parentKeys(rel *schema.Relation, nodes []*node) [][]schema.Value {
	asked := w.asked[rel]
	if asked == nil {
		asked = map[string]bool{}
		w.asked[rel] = asked
	}
	isKey := rel.Parent.KeySource != schema.KeyNone && slices.Equal(rel.ParentCols, rel.Parent.Key)
	var keys [][]schema.Value
	for _, n := range nodes {
		if rel.Polymorphic() && !w.typeMatches(rel, n.row[rel.TypeCol]) {
			continue
		}
		k := n.row.Pick(rel.ChildCols)
		if schema.HasNull(k) {
			continue // MySQL does not check a foreign key with a NULL part.
		}
		id := schema.KeyString(k)
		if asked[id] {
			continue
		}
		asked[id] = true
		if isKey {
			if parent, ok := w.nodes[rel.Parent][id]; ok {
				parent.reasons[reason{asParent, rel}] = true
				continue
			}
		}
		keys = append(keys, k)
	}
	return keys
}

func (w *walker) typeMatches(rel *schema.Relation, v schema.Value) bool {
	if !v.Valid {
		return false
	}
	for _, m := range w.schema.Morphs {
		if m.Table == rel.Child && m.TypeCol == rel.TypeCol && m.IDCol == rel.ChildCols[0] {
			if t, ok := m.Lookup(v.Data); ok && t == rel.Parent {
				return true
			}
		}
	}
	return false
}

// checkReferences looks for references that no relation can follow.
func (w *walker) checkReferences(nodes []*node) error {
	for _, n := range nodes {
		for _, u := range n.table.Unfollowable {
			if !schema.HasNull(n.row.Pick(u.Cols)) {
				return fmt.Errorf("a row of %s needs a parent in %s (foreign key %s), but that table is in another database or not readable by this user",
					n.table.Name, u.Target, u.Name)
			}
		}
		for _, m := range w.schema.Morphs {
			if m.Table != n.table || !n.row[m.TypeCol].Valid || !n.row[m.IDCol].Valid {
				continue
			}
			value := n.row[m.TypeCol].Data
			if _, ok := m.Lookup(value); !ok {
				if w.unknown[m] == nil {
					w.unknown[m] = map[string]int{}
				}
				w.unknown[m][value]++
			}
		}
	}
	return nil
}

func (w *walker) result() *Result {
	res := &Result{DepthStopped: w.stopped}
	for t, nodes := range w.nodes {
		if len(nodes) == 0 {
			continue
		}
		tr := TableRows{Table: t, Expanded: w.expanded[t]}
		counts := map[string]Reason{}
		for _, n := range nodes {
			tr.Rows = append(tr.Rows, n.row)
			for why := range n.reasons {
				// Rows found going down are explained by that alone. Nearly all
				// of them are also a parent of something else in the slice.
				if n.down && why.dir == asParent {
					continue
				}
				text := why.text()
				r := counts[text]
				r.Text, r.Rows = text, r.Rows+1
				switch why.dir {
				case asChild:
					r.From, r.Child = why.rel.Parent, true
				case asParent:
					r.From = why.rel.Child
				}
				counts[text] = r
			}
		}
		SortRows(t, tr.Rows)
		for _, r := range counts {
			tr.Reasons = append(tr.Reasons, r)
		}
		slices.SortFunc(tr.Reasons, func(a, b Reason) int { return cmp.Compare(a.Text, b.Text) })
		res.Tables = append(res.Tables, tr)
	}
	slices.SortFunc(res.Tables, func(a, b TableRows) int { return cmp.Compare(a.Table.Name, b.Table.Name) })
	for rel, n := range w.cut {
		res.Truncations = append(res.Truncations, Truncation{Relation: rel, Parents: n, Limit: w.opts.MaxChildren})
	}
	slices.SortFunc(res.Truncations, func(a, b Truncation) int {
		return cmp.Compare(a.Relation.Label(), b.Relation.Label())
	})
	res.Warnings = w.warnings(res)
	return res
}

func (r reason) text() string {
	switch r.dir {
	case asChild:
		return "child via " + r.rel.Label()
	case asParent:
		return "parent via " + r.rel.Label()
	default:
		return "seed row"
	}
}

func (w *walker) warnings(res *Result) []string {
	var out []string
	for rel, n := range w.missing {
		out = append(out, fmt.Sprintf("%d reference(s) in %s point to rows that do not exist in the source", n, rel.Label()))
	}
	for m, values := range w.unknown {
		for value, n := range values {
			out = append(out, fmt.Sprintf("type %s in %s.%s is not in the relations file, %d row(s) keep an unresolved reference",
				showType(value), m.Table.Name, m.Table.Columns[m.TypeCol].Name, n))
		}
	}
	for _, t := range res.Tables {
		name := t.Table.Name
		if t.Table.KeySource == schema.KeyNone {
			out = append(out, fmt.Sprintf("table %s has no primary or unique key, rows are identified by their full content", name))
		}
		if t.Table.HasInsertTrigger {
			out = append(out, fmt.Sprintf("table %s has an INSERT trigger, which can change data while the slice is loaded", name))
		}
		if !strings.EqualFold(t.Table.Engine, "InnoDB") {
			out = append(out, fmt.Sprintf("table %s uses engine %s, so its rows are not covered by the consistent snapshot", name, t.Table.Engine))
		}
	}
	slices.Sort(out)
	return out
}

// showType prints a type value only if it looks like a class or alias name, so
// a wrong type_column cannot leak real data into the logs.
func showType(value string) string {
	if schema.LooksLikeTypeName(value) {
		return "'" + value + "'"
	}
	return "(value hidden, it does not look like a type name)"
}

// SortRows orders rows by key, or by all columns if the table has no key.
func SortRows(t *schema.Table, rows []schema.Row) {
	slices.SortFunc(rows, func(a, b schema.Row) int { return compareRows(t, a, b) })
}

func compareRows(t *schema.Table, a, b schema.Row) int {
	cols := t.Key
	if t.KeySource == schema.KeyNone {
		cols = make([]int, len(t.Columns))
		for i := range cols {
			cols[i] = i
		}
	}
	for _, c := range cols {
		if d := compareValues(t.Columns[c].Kind, a[c], b[c]); d != 0 {
			return d
		}
	}
	return 0
}

func compareValues(kind schema.Kind, a, b schema.Value) int {
	if !a.Valid || !b.Valid {
		switch {
		case a.Valid:
			return 1
		case b.Valid:
			return -1
		}
		return 0
	}
	if kind == schema.KindInt || kind == schema.KindBit {
		x, okX := new(big.Int).SetString(a.Data, 10)
		y, okY := new(big.Int).SetString(b.Data, 10)
		if okX && okY {
			return x.Cmp(y)
		}
	}
	return strings.Compare(a.Data, b.Data)
}
