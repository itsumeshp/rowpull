package slice

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// memory is a Fetcher over plain Go data.
type memory map[*schema.Table][]schema.Row

func (m memory) Fetch(_ context.Context, q Query) ([][]schema.Row, error) {
	out := make([][]schema.Row, len(q.Keys))
	for i, key := range q.Keys {
		for _, row := range m[q.Table] {
			if !slices.Equal(row.Pick(q.Cols), key) {
				continue
			}
			if len(q.TypeValues) > 0 && !slices.Contains(q.TypeValues, row[q.TypeCol].Data) {
				continue
			}
			if q.Limit == 0 || len(out[i]) < q.Limit {
				out[i] = append(out[i], row)
			}
		}
	}
	return out, nil
}

func table(name string, cols ...string) *schema.Table {
	t := &schema.Table{Name: name, Engine: "InnoDB", Key: []int{0}, KeySource: schema.KeyPrimary}
	for _, c := range cols {
		t.Columns = append(t.Columns, schema.Column{Name: c, Kind: schema.KindInt})
	}
	return t
}

// row turns numbers into values. A negative number means NULL.
func row(nums ...int) schema.Row {
	r := make(schema.Row, len(nums))
	for i, n := range nums {
		if n >= 0 {
			r[i] = schema.Text(strconv.Itoa(n))
		}
	}
	return r
}

func fk(child *schema.Table, col int, parent *schema.Table) *schema.Relation {
	return &schema.Relation{Child: child, ChildCols: []int{col}, Parent: parent, ParentCols: []int{0}}
}

func newSchema(rels []*schema.Relation, tables ...*schema.Table) *schema.Schema {
	s := &schema.Schema{Tables: map[string]*schema.Table{}, Relations: rels}
	for _, t := range tables {
		s.Tables[t.Name] = t
	}
	return s
}

func collect(t *testing.T, s *schema.Schema, m memory, seed *schema.Table, id int, opts Options) *Result {
	t.Helper()
	res, err := Collect(context.Background(), s, m, seed, row(id), opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// ids lists the slice as "table:key" strings.
func ids(res *Result) []string {
	var out []string
	for _, t := range res.Tables {
		for _, r := range t.Rows {
			out = append(out, t.Table.Name+":"+r[0].Data)
		}
	}
	slices.Sort(out)
	return out
}

func want(t *testing.T, res *Result, expected ...string) {
	t.Helper()
	slices.Sort(expected)
	if got := ids(res); !slices.Equal(got, expected) {
		t.Errorf("got  %v\nwant %v", got, expected)
	}
}

func TestParentsNeverExpandChildren(t *testing.T) {
	users, orders := table("users", "id"), table("orders", "id", "user_id")
	s := newSchema([]*schema.Relation{fk(orders, 1, users)}, users, orders)
	m := memory{users: {row(1), row(2)}, orders: {row(10, 1), row(11, 1), row(12, 2)}}
	want(t, collect(t, s, m, orders, 10, Options{Depth: 5, MaxChildren: 100}), "orders:10", "users:1")
}

func TestCyclesTerminate(t *testing.T) {
	a, b := table("a", "id", "b_id"), table("b", "id", "a_id", "self")
	s := newSchema([]*schema.Relation{fk(a, 1, b), fk(b, 1, a), fk(b, 2, b)}, a, b)
	m := memory{a: {row(1, 1), row(2, 2)}, b: {row(1, 2, 1), row(2, 1, 3), row(3, -1, 2)}}
	for _, depth := range []int{0, 1, 50} {
		want(t, collect(t, s, m, a, 1, Options{Depth: depth, MaxChildren: 10}), "a:1", "a:2", "b:1", "b:2", "b:3")
	}
}

// home 7 is a parent of the seed (users.home) and also its child (homes.user).
// Its own children must be followed whichever way it is met first.
func TestRowReachedBothWaysIsExpanded(t *testing.T) {
	users, homes, visits := table("users", "id", "home"), table("homes", "id", "user"), table("visits", "id", "home")
	rels := []*schema.Relation{fk(users, 1, homes), fk(homes, 1, users), fk(visits, 1, homes)}
	m := memory{users: {row(1, 7)}, homes: {row(7, 1)}, visits: {row(20, 7)}}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		s := newSchema([]*schema.Relation{rels[order[0]], rels[order[1]], rels[order[2]]}, users, homes, visits)
		want(t, collect(t, s, m, users, 1, Options{Depth: 2, MaxChildren: 10}), "users:1", "homes:7", "visits:20")
	}
}

// Row b:1 is met at depth 1 directly and at depth 2 through c. The smaller
// depth must win, so its child d:1 at depth 2 belongs to the slice.
func TestSmallestDepthWins(t *testing.T) {
	a, b, c, d := table("a", "id"), table("b", "id", "a", "c"), table("c", "id", "a"), table("d", "id", "b")
	rels := []*schema.Relation{fk(b, 2, c), fk(d, 1, b), fk(c, 1, a), fk(b, 1, a)}
	m := memory{a: {row(1)}, b: {row(1, 1, 1)}, c: {row(1, 1)}, d: {row(1, 1)}}
	res := collect(t, newSchema(rels, a, b, c, d), m, a, 1, Options{Depth: 2, MaxChildren: 10})
	want(t, res, "a:1", "b:1", "c:1", "d:1")
}

func TestTruncationIsReported(t *testing.T) {
	a, b := table("a", "id"), table("b", "id", "a")
	s := newSchema([]*schema.Relation{fk(b, 1, a)}, a, b)
	m := memory{a: {row(1)}, b: {row(1, 1), row(2, 1), row(3, 1)}}

	res := collect(t, s, m, a, 1, Options{Depth: 1, MaxChildren: 2})
	want(t, res, "a:1", "b:1", "b:2")
	if len(res.Truncations) != 1 || res.Truncations[0].Parents != 1 || res.Truncations[0].Limit != 2 {
		t.Errorf("truncations = %+v", res.Truncations)
	}
	res = collect(t, s, m, a, 1, Options{Depth: 1, MaxChildren: 3})
	if len(res.Truncations) != 0 {
		t.Errorf("exactly the limit is not a truncation: %+v", res.Truncations)
	}
	if res = collect(t, s, m, a, 1, Options{Depth: 0, MaxChildren: 1}); res.DepthStopped != 1 {
		t.Errorf("DepthStopped = %d, want 1", res.DepthStopped)
	}
}

func TestKeylessRowsKeepDuplicates(t *testing.T) {
	a, b, log := table("a", "id"), table("b", "id", "a"), table("log", "a", "b")
	log.Key, log.KeySource = nil, schema.KeyNone
	s := newSchema([]*schema.Relation{fk(b, 1, a), fk(log, 0, a), fk(log, 1, b)}, a, b, log)
	m := memory{a: {row(1)}, b: {row(5, 1)}, log: {row(1, 5), row(1, 5), row(1, -1)}}
	// The duplicates are reachable through both a and b, and must stay two.
	res := collect(t, s, m, a, 1, Options{Depth: 2, MaxChildren: 10})
	want(t, res, "a:1", "b:5", "log:1", "log:1", "log:1")
}

func TestCompositeKeyWithNullPartIsNotFollowed(t *testing.T) {
	p, c := table("p", "x", "y"), table("c", "id", "x", "y")
	p.Key = []int{0, 1}
	rel := &schema.Relation{Child: c, ChildCols: []int{1, 2}, Parent: p, ParentCols: []int{0, 1}}
	s := newSchema([]*schema.Relation{rel}, p, c)
	m := memory{p: {row(1, 1), row(1, 2)}, c: {row(1, 1, 2), row(2, 1, -1)}}
	res := collect(t, s, m, c, 1, Options{MaxChildren: 1})
	if len(res.Tables) != 2 || len(res.Tables[1].Rows) != 1 || res.Tables[1].Rows[0][1].Data != "2" {
		t.Errorf("wrong composite parent: %+v", res.Tables)
	}
	want(t, collect(t, s, m, c, 2, Options{MaxChildren: 1}), "c:2")
}

func TestPolymorphic(t *testing.T) {
	posts, videos := table("posts", "id"), table("videos", "id")
	notes := table("notes", "id", "type", "target")
	morph := &schema.Morph{Table: notes, TypeCol: 1, IDCol: 2, Types: map[string]*schema.Table{"Post": posts, "Video": videos}}
	rel := func(p *schema.Table, v string) *schema.Relation {
		return &schema.Relation{Child: notes, ChildCols: []int{2}, Parent: p, ParentCols: []int{0}, TypeCol: 1, TypeValues: []string{v}}
	}
	s := newSchema([]*schema.Relation{rel(posts, "Post"), rel(videos, "Video")}, posts, videos, notes)
	s.Morphs = []*schema.Morph{morph}
	note := func(id int, typ string, target int) schema.Row {
		r := row(id, 0, target)
		r[1] = schema.Text(typ)
		return r
	}
	m := memory{
		posts: {row(1)}, videos: {row(1)},
		notes: {note(1, "Post", 1), note(2, "Video", 1), note(3, "Gone", 1), note(4, "a b@c.test", 1), note(5, "Post", 99)},
	}
	opts := Options{Depth: 1, MaxChildren: 10}
	want(t, collect(t, s, m, posts, 1, opts), "posts:1", "notes:1")
	want(t, collect(t, s, m, notes, 2, opts), "videos:1", "notes:2")

	for id, text := range map[int]string{3: "'Gone'", 4: "value hidden", 5: "do not exist"} {
		res := collect(t, s, m, notes, id, opts)
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], text) || strings.Contains(res.Warnings[0], "@") {
			t.Errorf("note %d: warnings = %q, want one with %q", id, res.Warnings, text)
		}
	}
}

func TestErrors(t *testing.T) {
	a := table("a", "id", "other")
	s := newSchema(nil, a)
	m := memory{a: {row(1, 5), row(2, -1)}}
	opts := Options{Depth: 1, MaxChildren: 1}
	if _, err := Collect(context.Background(), s, m, a, row(9), opts); !errors.Is(err, ErrSeedNotFound) {
		t.Errorf("missing seed: %v", err)
	}
	a.Unfollowable = []schema.Unfollowable{{Name: "fk", Cols: []int{1}, Target: "elsewhere.t"}}
	if _, err := Collect(context.Background(), s, m, a, row(1), opts); err == nil || !strings.Contains(err.Error(), "elsewhere.t") {
		t.Errorf("unreadable parent: %v", err)
	}
	if _, err := Collect(context.Background(), s, m, a, row(2), opts); err != nil {
		t.Errorf("a NULL reference to an unreadable parent is fine: %v", err)
	}
}

// TestRandomGraphs compares Collect with a direct recursive reading of the
// rules, on random graphs with cycles, and with every order shuffled.
func TestRandomGraphs(t *testing.T) {
	for i := range uint64(300) {
		rng := rand.New(rand.NewPCG(i, 1))
		var tables []*schema.Table
		for n := range 4 {
			tables = append(tables, table(fmt.Sprintf("t%d", n), "id", "x", "y"))
		}
		var rels []*schema.Relation
		for _, tb := range tables {
			rels = append(rels, fk(tb, 1, tables[rng.IntN(4)]), fk(tb, 2, tables[rng.IntN(4)]))
		}
		m := memory{}
		for _, tb := range tables {
			for id := range 12 {
				ref := func() int { return rng.IntN(20) - 8 } // Often NULL.
				m[tb] = append(m[tb], row(id, ref(), ref()))
			}
		}
		opts := Options{Depth: rng.IntN(4), MaxChildren: 1 + rng.IntN(3)}
		expected := reference(m, rels, tables[0], opts)

		var first *Result
		for range 4 {
			rng.Shuffle(len(rels), func(a, b int) { rels[a], rels[b] = rels[b], rels[a] })
			res := collect(t, newSchema(slices.Clone(rels), tables...), m, tables[0], 0, opts)
			if got := ids(res); !slices.Equal(got, expected) {
				t.Fatalf("graph %d %+v:\ngot  %v\nwant %v", i, opts, got, expected)
			}
			if first == nil {
				first = res
			} else if !reflect.DeepEqual(first, res) {
				t.Fatalf("graph %d: result or report depends on the order", i)
			}
		}
	}
}

func reference(m memory, rels []*schema.Relation, seed *schema.Table, opts Options) []string {
	type ref struct {
		t  *schema.Table
		id string
	}
	find := func(r ref) (schema.Row, bool) {
		for _, row := range m[r.t] {
			if row[0].Data == r.id {
				return row, true
			}
		}
		return nil, false
	}
	seen := map[ref]bool{}
	var down func(r ref, left int)
	down = func(r ref, left int) {
		seen[r] = true
		if left == 0 {
			return
		}
		for _, rel := range rels {
			taken := 0
			for _, row := range m[rel.Child] {
				if rel.Parent == r.t && row[rel.ChildCols[0]] == schema.Text(r.id) && taken < opts.MaxChildren {
					taken++
					down(ref{rel.Child, row[0].Data}, left-1)
				}
			}
		}
	}
	down(ref{seed, "0"}, opts.Depth)
	for grown := true; grown; {
		grown = false
		for r := range seen {
			row, _ := find(r)
			for _, rel := range rels {
				p := ref{rel.Parent, row[rel.ChildCols[0]].Data}
				if _, ok := find(p); rel.Child == r.t && row[rel.ChildCols[0]].Valid && ok && !seen[p] {
					seen[p], grown = true, true
				}
			}
		}
	}
	var out []string
	for r := range seen {
		out = append(out, r.t.Name+":"+r.id)
	}
	slices.Sort(out)
	return out
}
