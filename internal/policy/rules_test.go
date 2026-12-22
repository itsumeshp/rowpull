package policy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

func parse(t *testing.T, text string) *Policy {
	t.Helper()
	p, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// keyed adds a key, because the first column of a test table is its key.
func keyed(name string, cols ...schema.Column) *schema.Table {
	return newTable(name, append([]schema.Column{column("id", "int", 0)}, cols...)...)
}

func TestParseRules(t *testing.T) {
	for text, want := range map[string]string{
		`{"version": 1, "tables": {}, "columns": []}`:                         "list is not allowed",
		`{"version": 1, "tables": {}, "columns": "keep"}`:                     "must be an object",
		`{"version": 1, "tables": {}, "columns": {"a": "kepe"}}`:              `columns.a: unknown action "kepe"`,
		`{"version": 1, "tables": {}, "columns": {"a": "keep", "a": "hash"}}`: `duplicate key "columns.a"`,
		`{"version": 1, "columns": {"a": "keep"}}`:                            "required",
	} {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
	p := parse(t, `{"version": 1, "columns": {"b": {"action": "fixed", "value": "x"}, "a": "keep"}, "tables": {"t": {}, "u": {"c": "hash"}}}`)
	data, err := p.Format()
	if err != nil {
		t.Fatal(err)
	}
	again, err := parse(t, string(data)).Format()
	if err != nil || !bytes.Equal(data, again) || !strings.Contains(string(data), `"t": {}`) {
		t.Errorf("does not read back (%v):\n%s", err, data)
	}
}

func TestRules(t *testing.T) {
	at := func(name string) schema.Column { return column(name, "datetime", 0) }
	tables := []*schema.Table{
		keyed("a", at("made_at"), column("label", "varchar", 50)),
		keyed("b", at("made_at"), column("label", "varchar", 50)),
		keyed("c", at("made_at")),
	}
	tests := []struct {
		name, policy string
		extra        *schema.Table
		want         string // Problems as text, joined.
	}{
		{"a rule covers every listed table", `"columns": {"made_at": "keep", "label": "redact"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, nil, ""},
		{"an entry wins", `"columns": {"made_at": "keep", "label": "keep"}, "tables": {"a": {"id": "keep", "label": "review"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, nil,
			"review: a.label"},
		{"review is reported once", `"columns": {"made_at": "review", "label": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, nil,
			"review: rule made_at: choose keep or a mask, once for 3 column(s) in a, b, c"},
		{"unused rule", `"columns": {"made_at": "keep", "label": "keep", "lable": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, nil,
			"stale: rule lable"},
		{"rules need the exact name", `"columns": {"Made_at": "keep", "label": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, nil,
			"stale: rule Made_at"},
		{"new table", `"columns": {"made_at": "keep", "label": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}}`, keyed("new", at("made_at")),
			"missing: new.made_at: the table is new"},
		{"other type", `"columns": {"made_at": "keep", "label": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep"}, "c": {"id": "keep"}, "d": {"id": "keep"}}`,
			keyed("d", column("made_at", "varchar", 200)), "missing: d.made_at: the rule made_at=keep does not cover it, because its type varchar"},
		{"mask that does not fit", `"columns": {"made_at": "email", "label": "keep"}, "tables": {"a": {"id": "keep"}, "b": {"id": "keep", "made_at": "keep"}, "c": {"id": "keep", "made_at": "keep"}}`, nil,
			"invalid: a.made_at"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := tables
			if tt.extra != nil {
				all = append(all[:3:3], tt.extra)
			}
			problems := check(t, newSchema(nil, all...), parse(t, `{"version": 1, `+tt.policy+`}`))
			if tt.want == "" {
				if len(problems) > 0 {
					t.Errorf("got %v", problems)
				}
				return
			}
			if len(problems) == 0 || !strings.Contains(fmt.Sprint(problems), tt.want) {
				t.Errorf("got %v, want %q", problems, tt.want)
			}
		})
	}
}

// "name" is harmless in one table and the name of a person in another.
func TestKeepRuleDoesNotCoverRiskyColumns(t *testing.T) {
	s := newSchema(nil, keyed("colors", column("name", "varchar", 50)), keyed("sizes", column("name", "varchar", 50)),
		keyed("users", column("name", "varchar", 50)))
	p := parse(t, `{"version": 1, "columns": {"name": "keep"}, "tables": {"colors": {"id": "keep"}, "sizes": {"id": "keep"}, "users": {"id": "keep"}}}`)
	problems := check(t, s, p)
	if len(problems) != 1 || !problems[0].Concerns("users") || !problems[0].Open() || !strings.Contains(problems[0].String(), "would suggest person_name") {
		t.Fatalf("got %v", problems)
	}
	if _, ok := p.Decisions(s)[schema.ColumnRef{Table: s.Tables["users"], Col: 1}]; ok {
		t.Error("the last gate would let the column through")
	}
	if got := fmt.Sprint(p.Coverage(s)); got != "[rule: name=keep covers 2 column(s), 1 not covered]" {
		t.Error(got)
	}
	Merge(s, p)
	if d, _ := p.Decision("users", "name"); d.Action != mask.PersonName {
		t.Errorf("init gave %v", d)
	}
	p.set("users", "name", mask.Decision{Action: mask.Keep}) // Reviewed by a person.
	if problems := check(t, s, p); len(problems) > 0 {
		t.Errorf("an entry must win: %v", problems)
	}
}

func TestMergeGroupsUndecidedNames(t *testing.T) {
	at := column("made_at", "datetime", 0)
	s := newSchema(nil, keyed("a", at, column("odd", "varchar", 20)), keyed("b", at), keyed("c", at),
		keyed("d", column("made_at", "varchar", 20)))
	p := New()
	added := fmt.Sprint(Merge(s, p))
	if p.Columns["made_at"].Action != mask.Review || len(p.Columns) != 1 || !strings.Contains(added, "rule made_at: review, one decision for 3 columns") {
		t.Errorf("rules %v, added %s", p.Columns, added)
	}
	for table, column := range map[string]string{"a": "odd", "d": "made_at"} {
		if d, _ := p.Decision(table, column); d.Action != mask.Review {
			t.Errorf("%s.%s has no entry of its own", table, column)
		}
	}
	if again := Merge(s, p); len(again) > 0 {
		t.Errorf("a second run added %v", again)
	}
}

// More new tables than old ones must not change the type that a rule stands for.
func TestNewTablesCannotTurnARule(t *testing.T) {
	at, text := column("made_at", "datetime", 0), column("made_at", "varchar", 200)
	p := parse(t, `{"version": 1, "columns": {"made_at": "keep"}, "tables": {"a": {"id": "keep"}}}`)
	s := newSchema(nil, keyed("a", at), keyed("b", at), keyed("x", text), keyed("y", text), keyed("z", text))
	added := fmt.Sprint(Merge(s, p))
	for _, table := range []string{"x", "y", "z"} {
		if d, _ := p.Decision(table, "made_at"); d.Action != mask.Review {
			t.Errorf("%s: got %v", table, d)
		}
	}
	if !strings.Contains(added, "table b: decided by rules, check that they fit: made_at=keep") {
		t.Error(added)
	}
	if p.Columns["made_at"].Action != mask.Keep || len(p.Tables["a"]) != 1 || len(p.Tables["b"]) != 1 {
		t.Errorf("existing decisions changed: %+v", p)
	}
	if problems := check(t, s, p); len(problems) != 3 {
		t.Errorf("got %v", problems)
	}
}

func TestNewSuggestions(t *testing.T) {
	count := column("number_of_views", "int", 0)
	s := newSchema(nil, keyed("t", column("uuid", "char", 36), count, column("number_of_people", "varchar", 9), column("phone_number", "varchar", 30)))
	p := New()
	Merge(s, p)
	for name, want := range map[string]mask.Action{
		"uuid": mask.UUID, "number_of_views": mask.Keep, "number_of_people": mask.Review, "phone_number": mask.Phone,
	} {
		if d, _ := p.Decision("t", name); d.Action != want {
			t.Errorf("%s: got %s, want %s", name, d.Action, want)
		}
	}
}

func TestAllowLeftovers(t *testing.T) {
	for text, want := range map[string]string{
		`{"version": 1, "tables": {}, "columns": {"a": {"action": "keep", "allow_leftovers": true}}}`: "a rule cannot allow leftovers",
		`{"version": 1, "tables": {"t": {"a": {"action": "hash", "allow_leftovers": true}}}}`:         "only allowed for keep",
		`{"version": 1, "tables": {"t": {"a": {"action": "keep", "allow_leftovers": "yes"}}}}`:        "true or false",
		`{"version": 1, "allow_leftovers": true, "tables": {}}`:                                       "unknown field",
	} {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
	p := parse(t, `{"version": 1, "tables": {"a": {"id": {"action": "keep", "allow_leftovers": true}}, "b": {"id": "keep"}}}`)
	data, err := p.Format()
	if err != nil || !parse(t, string(data)).Tables["a"]["id"].AllowLeftovers || fmt.Sprint(p.Leftovers()) != "[a.id]" {
		t.Errorf("does not read back (%v):\n%s", err, data)
	}
	// A related column follows the decision, and never the exception.
	a, b := newTable("a", column("id", "int", 0)), newTable("b", column("id", "int", 0), column("a_id", "int", 0))
	Merge(newSchema([]*schema.Relation{relate(b, 1, a, 0)}, a, b), p)
	if d, _ := p.Decision("b", "a_id"); d != (mask.Decision{Action: mask.Keep}) {
		t.Errorf("got %+v", d)
	}
}

func TestNameNextToContactData(t *testing.T) {
	text := func(name string) schema.Column { return column(name, "varchar", 100) }
	for _, tt := range []struct {
		table string
		other schema.Column
		want  mask.Action
	}{
		{"signups", text("email"), mask.PersonName}, {"signups", text("phone_number"), mask.PersonName},
		{"signups", column("mobile", "bigint", 0), mask.PersonName}, {"signups", column("date_of_birth", "date", 0), mask.PersonName},
		{"companies", text("contact_email"), mask.PersonName}, // Not needed, but safe.
		{"products", text("sku"), mask.Review}, {"categories", text("slug"), mask.Review}, {"roles", text("guard"), mask.Review},
		{"templates", text("email_subject"), mask.Review}, {"plans", column("has_phone", "tinyint", 0), mask.Review},
		{"plans", column("email_verified_at", "timestamp", 0), mask.Review},
	} {
		table := keyed(tt.table, text("name"), tt.other)
		if got := suggest(schema.ColumnRef{Table: table, Col: 1}); got.Action != tt.want {
			t.Errorf("%s with %s: got %s, want %s", tt.table, tt.other.Name, got.Action, tt.want)
		}
	}
	s := newSchema(nil, keyed("signups", text("name"), text("email")), keyed("colors", text("name")), keyed("sizes", text("name")))
	p := parse(t, `{"version": 1, "columns": {"name": "keep"}, "tables": {"signups": {"id": "keep", "email": "email"}, "colors": {"id": "keep"}, "sizes": {"id": "keep"}}}`)
	if problems := check(t, s, p); len(problems) != 1 || !problems[0].Concerns("signups") {
		t.Errorf("a keep rule must not cover it: %v", problems)
	}
}
