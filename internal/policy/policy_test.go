package policy

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

func TestParseRejects(t *testing.T) {
	wrap := func(s string) string { return `{"version": 1, "tables": {"t": {"c": ` + s + `}}}` }
	tests := map[string]string{
		``:                              "invalid JSON",
		`{"version": 1, "tables": {}`:   "invalid JSON",
		`[]`:                            "list is not allowed",
		`{"version": 1, "tables": {}}x`: "extra content",
		`{"tables": {}}`:                "required",
		`{"version": 1}`:                "required",
		`{"version": 2, "tables": {}}`:  "version must be 1",
		`{"version": 1, "tables": {}, "Tables": {}}`:                       `unknown field "Tables"`,
		`{"version": 1, "tables": {}, "tables": {}}`:                       `duplicate key "tables"`,
		`{"version": 1, "tables": {"t": {}, "t": {}}}`:                     `duplicate key "tables.t"`,
		`{"version": 1, "tables": {"t": {"c": "keep", "c": "hash"}}}`:      `duplicate key "tables.t.c"`,
		`{"version": 1, "tables": {"t": {"c": "keep", "\u0063": "hash"}}}`: `duplicate key`,
		`{"version": 1, "tables": {"t": "keep"}}`:                          "must be an object",
		wrap(`"kepe"`):                         `unknown action "kepe"`,
		wrap(`"KEEP"`):                         "unknown action",
		wrap(`true`):                           "action name or an object",
		wrap(`null`):                           "action name or an object",
		wrap(`{}`):                             `"action" is missing`,
		wrap(`{"action": "keep", "why": "x"}`): `unknown field "why"`,
		wrap(`{"action": "keep", "action": "hash"}`): "duplicate key",
		wrap(`"fixed"`):                                   `"value" is required`,
		wrap(`{"action": "fixed", "value": 5}`):           "must be a string",
		wrap(`{"action": "keep", "value": "x"}`):          "not allowed",
		wrap(`{"action": "hash", "max_days": 5}`):         "only allowed for date_shift",
		wrap(`{"action": "date_shift", "max_days": 1.5}`): "whole number",
	}
	for text, want := range tests {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
}

func TestFormatReadsBack(t *testing.T) {
	p := New()
	p.set("we`ird \"t\"", "ünï", mask.Decision{Action: mask.Fixed, Value: "a\"\\\n<b>"})
	p.set("t", "d", mask.Decision{Action: mask.DateShift, MaxDays: 7})
	p.set("t", "c", mask.Decision{Action: mask.Keep})
	data, err := p.Format()
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(data)
	if err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	text, err := again.Format()
	if err != nil || !bytes.Equal(text, data) || again.Tables["we`ird \"t\""]["ünï"].Value != "a\"\\\n<b>" {
		t.Errorf("changed on the way:\n%s\n%s", data, text)
	}
}

func column(name, dataType string, length int) schema.Column {
	return schema.Column{Name: name, DataType: dataType, Kind: schema.KindOf(dataType), Length: length, Nullable: true, Precision: 10, Scale: 2}
}

func newTable(name string, cols ...schema.Column) *schema.Table {
	return &schema.Table{Name: name, Key: []int{0}, KeySource: schema.KeyPrimary, Columns: cols}
}

func TestSuggestions(t *testing.T) {
	tests := []struct {
		table, column, dataType string
		length                  int
		want                    mask.Action
	}{
		{"users", "email", "varchar", 190, mask.Email},
		{"users", "backupEmailAddress", "varchar", 190, mask.Email},
		{"users", "email", "varchar", 12, mask.Hash},
		{"users", "email_verified_at", "timestamp", 0, mask.Review},
		{"users", "name", "varchar", 100, mask.PersonName},
		{"crm_contacts", "name", "varchar", 100, mask.PersonName},
		{"products", "name", "varchar", 100, mask.Review},
		{"categories", "name", "varchar", 100, mask.Review},
		{"orders", "firstName", "varchar", 100, mask.PersonName},
		{"orders", "recipient_name", "varchar", 100, mask.PersonName},
		{"products", "product_name", "varchar", 100, mask.Review},
		{"orders", "phone_number", "varchar", 20, mask.Phone},
		{"orders", "mobile", "bigint", 0, mask.Hash},
		{"users", "is_phone_verified", "tinyint", 0, mask.Review},
		{"orders", "shipping_address", "text", 65535, mask.StreetAddress},
		{"addresses", "line1", "varchar", 190, mask.StreetAddress},
		{"addresses", "city", "varchar", 190, mask.Review},
		{"visits", "ip_address", "varchar", 45, mask.IP},
		{"visits", "last_ip", "varbinary", 16, mask.IP},
		{"visits", "ip", "varchar", 12, mask.Hash},
		{"visits", "ip", "int", 0, mask.Hash},
		{"visits", "user_agent", "varchar", 200, mask.Hash},
		{"visits", "description", "varchar", 45, mask.Review},
		{"users", "date_of_birth", "date", 0, mask.Null},
		{"users", "birth_year", "smallint", 0, mask.Null},
		{"users", "password", "varchar", 255, mask.Redact},
		{"users", "APIToken", "varchar", 80, mask.Redact},
		{"users", "token", "binary", 32, mask.Hash},
		{"users", "token", "blob", 65535, mask.Redact},
		{"orders", "currency", "char", 3, mask.Keep},
		{"orders", "currency_code", "varchar", 3, mask.Keep},
		{"orders", "currency", "varchar", 10, mask.Review},
		{"orders", "user_currency", "char", 3, mask.Review},
		{"countries", "name", "varchar", 100, mask.Keep},
		{"countries", "name", "text", 65535, mask.Review},
		{"country", "phone_code", "varchar", 10, mask.Keep},
		{"languages", "iso_code", "char", 2, mask.Keep},
		{"countries", "capital", "varchar", 100, mask.Review},
		{"user_countries", "name", "varchar", 100, mask.Review},
		{"users", "country", "varchar", 100, mask.Review},
		{"users", "aadhaar", "bigint", 0, mask.Hash},
		{"users", "salary", "decimal", 0, mask.Review},
		{"users", "gender", "enum", 1, mask.Review},
		{"users", "status", "enum", 7, mask.Keep},
		{"users", "account_ref", "int", 0, mask.Review},
		{"orders", "tax", "decimal", 0, mask.Keep},
		{"orders", "is_paid", "tinyint", 0, mask.Keep},
		{"orders", "created_at", "datetime", 0, mask.Review},
		{"orders", "note", "text", 65535, mask.Redact},
		{"orders", "meta", "json", 0, mask.Review},
		{"orders", "file", "blob", 65535, mask.Review},
		{"orders", "uuid", "char", 36, mask.UUID},
		{"orders", "UUID", "char", 32, mask.UUID},
		{"orders", "guid", "binary", 16, mask.UUID},
		{"orders", "uuid", "varchar", 26, mask.Hash},
		{"orders", "uuid", "varbinary", 36, mask.Hash},
		{"orders", "ulid", "char", 26, mask.Hash},
	}
	for _, tt := range tests {
		c := column(tt.column, tt.dataType, tt.length)
		if tt.dataType == "enum" {
			c.Kind, c.Enum = schema.KindString, []string{"a"}
		}
		table := newTable(tt.table, column("id", "bigint", 0), c)
		if got := suggest(schema.ColumnRef{Table: table, Col: 1}); got.Action != tt.want {
			t.Errorf("%s.%s %s: got %s, want %s", tt.table, tt.column, tt.dataType, got.Action, tt.want)
		}
	}
}

// A table that says something about people is no plain list of countries.
func TestReferenceTablesWithPeople(t *testing.T) {
	for _, tt := range []struct {
		column, dataType string
		want             mask.Action
	}{
		{"user_id", "bigint", mask.Review}, {"support_email", "varchar", mask.PersonName}, {"contact_phone", "varchar", mask.PersonName},
		{"user_code", "varchar", mask.Review}, {"phone_code", "varchar", mask.Keep}, {"full_name", "varchar", mask.Keep}, {"latitude", "decimal", mask.Keep},
	} {
		table := newTable("languages", column("id", "bigint", 0), column("name", "varchar", 50), column(tt.column, tt.dataType, 50))
		if got := suggest(schema.ColumnRef{Table: table, Col: 1}); got.Action != tt.want {
			t.Errorf("with %s: got %s, want %s", tt.column, got.Action, tt.want)
		}
	}
}

func TestBirthMasks(t *testing.T) {
	for _, tt := range []struct {
		column, dataType string
		length           int
		want             mask.Decision
	}{
		{"dob", "date", 0, mask.Decision{Action: mask.Fixed, Value: "2000-01-01"}},
		{"birthday", "datetime", 0, mask.Decision{Action: mask.Fixed, Value: "2000-01-01 00:00:00"}},
		{"date_of_birth", "timestamp", 0, mask.Decision{Action: mask.Fixed, Value: "2000-01-01 00:00:00"}},
		{"date_of_birth", "varchar", 20, mask.Decision{Action: mask.Fixed, Value: "2000-01-01"}},
		{"date_of_birth", "varchar", 8, mask.Decision{Action: mask.Redact}},
		{"birth_year", "year", 0, mask.Decision{Action: mask.Fixed, Value: "2000"}},
		{"birth_place", "varchar", 50, mask.Decision{Action: mask.Redact}},
		{"birth_count", "int", 0, mask.Decision{Action: mask.Review}},
	} {
		c := column(tt.column, tt.dataType, tt.length)
		for _, nullable := range []bool{true, false} {
			c.Nullable = nullable
			table := newTable("people", column("id", "bigint", 0), c)
			ref := schema.ColumnRef{Table: table, Col: 1}
			want := tt.want
			if nullable && want.Masks() {
				want = mask.Decision{Action: mask.Null}
			}
			got := suggest(ref)
			if got != want || got.Masks() && Fits([]schema.ColumnRef{ref}, got) != nil {
				t.Errorf("%s %s, nullable %v: got %+v, want %+v", tt.column, tt.dataType, nullable, got, want)
			}
			if d, _ := MaskFor(newSchema(nil, table), []schema.ColumnRef{ref}); got.Masks() && d != got || d.Action == mask.DateShift {
				t.Errorf("%s %s, nullable %v: MaskFor gives %+v", tt.column, tt.dataType, nullable, d)
			}
		}
	}
}

func TestMovedBirths(t *testing.T) {
	fixed := column("date_of_birth", "date", 0)
	fixed.Nullable = false
	s := newSchema(nil, newTable("users", column("id", "bigint", 0), column("dob", "date", 0), column("created_at", "datetime", 0)),
		newTable("staff", column("id", "bigint", 0), column("date_of_birth", "date", 0)), newTable("guests", column("id", "bigint", 0), fixed))
	p, moved := New(), mask.Decision{Action: mask.DateShift, MaxDays: 90}
	for _, name := range s.TableNames() {
		p.set(name, "id", mask.Decision{Action: mask.Keep})
	}
	p.set("users", "dob", moved)
	p.set("users", "created_at", moved)
	p.Columns["date_of_birth"] = moved
	refs := p.MovedBirths(s)
	if fmt.Sprint(refs) != "[guests.date_of_birth staff.date_of_birth users.dob]" {
		t.Fatalf("got %v", refs)
	}
	p.HideBirths(s, refs)
	if left := p.MovedBirths(s); len(left) != 0 || p.Tables["users"]["created_at"] != moved || p.Tables["users"]["dob"].Action != mask.Null {
		t.Errorf("left %v, %+v", left, p.Tables)
	}
	want := mask.Decision{Action: mask.Fixed, Value: "2000-01-01"} // Fits both tables.
	if p.Columns["date_of_birth"] != want {
		t.Errorf("the rule is %+v", p.Columns["date_of_birth"])
	}
}

// One answer for equal names must not empty the short binary column.
func TestBinaryColumnsGetTheirOwnMask(t *testing.T) {
	s := newSchema(nil, newTable("a", column("id", "bigint", 0), column("digest", "binary", 20)),
		newTable("b", column("id", "bigint", 0), column("digest", "blob", 65535)))
	p := New()
	Merge(s, p)
	for _, q := range p.Questions(s, nil) {
		p.AnswerMask(s, q)
	}
	if a, b := p.Tables["a"]["digest"].Action, p.Tables["b"]["digest"].Action; a != mask.Hash || b != mask.Redact {
		t.Errorf("binary %s, blob %s", a, b)
	}
}

func relate(child *schema.Table, col int, parent *schema.Table, parentCol int) *schema.Relation {
	return &schema.Relation{Child: child, ChildCols: []int{col}, Parent: parent, ParentCols: []int{parentCol}}
}

func newSchema(rels []*schema.Relation, tables ...*schema.Table) *schema.Schema {
	s := &schema.Schema{Tables: map[string]*schema.Table{}, Relations: rels}
	for _, t := range tables {
		s.Tables[t.Name] = t
	}
	return s
}

func TestGroupSuggestions(t *testing.T) {
	users := newTable("users", column("id", "bigint", 0), column("email", "varchar", 190), column("national_id", "varchar", 20))
	logins := newTable("logins", column("id", "bigint", 0), column("email", "varchar", 100), column("shipping_address_id", "bigint", 0), column("who", "varchar", 20))
	coupons := newTable("coupons", column("code", "varchar", 20), column("coupon_code", "varchar", 20))
	s := newSchema([]*schema.Relation{
		relate(logins, 1, users, 1), relate(logins, 2, users, 0), relate(logins, 3, users, 2), relate(coupons, 1, coupons, 0),
	}, users, logins, coupons)
	p := New()
	Merge(s, p)
	want := map[string]map[string]mask.Action{
		"users":   {"id": mask.Keep, "email": mask.Email, "national_id": mask.Hash},
		"logins":  {"id": mask.Keep, "email": mask.Email, "shipping_address_id": mask.Keep, "who": mask.Hash},
		"coupons": {"code": mask.Keep, "coupon_code": mask.Keep},
	}
	for table, columns := range want {
		for name, action := range columns {
			if got := p.Tables[table][name].Action; got != action {
				t.Errorf("%s.%s: got %s, want %s", table, name, got, action)
			}
		}
	}
	if problems := check(t, s, p); len(problems) != 0 {
		t.Errorf("suggestions must be consistent: %v", problems)
	}

	// A new column follows the decision that its group already has.
	p = New()
	p.set("users", "email", mask.Decision{Action: mask.Hash})
	Merge(s, p)
	if got := p.Tables["logins"]["email"].Action; got != mask.Hash {
		t.Errorf("logins.email: got %s, want hash like users.email", got)
	}
}

func TestMergeKeepsDecisions(t *testing.T) {
	s := newSchema(nil, newTable("users", column("id", "bigint", 0), column("email", "varchar", 190), column("fresh", "text", 65535)))
	p := New()
	p.set("users", "email", mask.Decision{Action: mask.Keep}) // Unwise, but decided.
	p.set("users", "gone", mask.Decision{Action: mask.Hash})
	p.set("old", "x", mask.Decision{Action: mask.Keep})
	before := maps.Clone(p.Tables["users"])
	added := Merge(s, p)
	if fmt.Sprint(added) != fmt.Sprint([]Added{
		{Table: "users", Column: "id", Decision: mask.Decision{Action: mask.Keep}},
		{Table: "users", Column: "fresh", Decision: mask.Decision{Action: mask.Review}},
	}) {
		t.Errorf("added %v", added)
	}
	for name, d := range before {
		if p.Tables["users"][name] != d {
			t.Errorf("the decision for %s changed", name)
		}
	}
	if again := Merge(s, p); len(again) != 0 {
		t.Errorf("a second merge added %v", again)
	}
	if got := kinds(check(t, s, p)); got != "stale old. review users.fresh stale users.gone" {
		t.Errorf("problems: %s", got)
	}
}

func check(t *testing.T, s *schema.Schema, p *Policy) []Problem {
	t.Helper()
	problems, err := Check(context.Background(), nil, s, p) // No fixed text, so no evaluator.
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func kinds(problems []Problem) string {
	var out []string
	for _, p := range problems {
		out = append(out, string(p.Kind)+" "+p.Table+"."+p.Column)
	}
	return strings.Join(out, " ")
}

func TestCheckGroups(t *testing.T) {
	a := newTable("a", column("id", "varchar", 30), column("self", "varchar", 30))
	b := newTable("b", column("id", "bigint", 0), column("a_id", "varchar", 30))
	s := newSchema([]*schema.Relation{relate(a, 1, a, 0), relate(b, 1, a, 0)}, a, b)
	policy := func(id, self, ref mask.Action) *Policy {
		p := New()
		p.set("a", "id", mask.Decision{Action: id})
		p.set("a", "self", mask.Decision{Action: self})
		p.set("b", "id", mask.Decision{Action: mask.Keep})
		p.set("b", "a_id", mask.Decision{Action: ref})
		return p
	}
	tests := []struct {
		name string
		p    *Policy
		want string
	}{
		{"all kept", policy(mask.Keep, mask.Keep, mask.Keep), ""},
		{"all hashed", policy(mask.Hash, mask.Hash, mask.Hash), ""},
		{"all uuid but too short", policy(mask.UUID, mask.UUID, mask.UUID), "invalid a.id invalid a.self invalid b.a_id"},
		{"parent only", policy(mask.Hash, mask.Keep, mask.Keep), "group a.id"},
		{"child only", policy(mask.Keep, mask.Keep, mask.Hash), "group a.id"},
		{"self reference left out", policy(mask.Hash, mask.Keep, mask.Hash), "group a.id"},
		{"different masks", policy(mask.Hash, mask.Hash, mask.Email), "group a.id"},
		{"mask that loses identity", policy(mask.PersonName, mask.PersonName, mask.PersonName), "group a.id"},
		{"null in a relation", policy(mask.Null, mask.Null, mask.Null), "group a.id"},
		{"one undecided", policy(mask.Hash, mask.Hash, mask.Review), "review b.a_id"},
	}
	for _, tt := range tests {
		if got := kinds(check(t, s, tt.p)); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}

	b.Columns[1].Collation = "utf8mb4_bin"
	if got := kinds(check(t, s, policy(mask.Hash, mask.Hash, mask.Hash))); got != "group a.id" {
		t.Errorf("different collations: got %q", got)
	}
	b.Columns[1] = column("a_id", "bigint", 0)
	if got := kinds(check(t, s, policy(mask.Hash, mask.Hash, mask.Hash))); got != "group a.id" {
		t.Errorf("different types: got %q", got)
	}
}

func TestPolymorphicTypeMustBeKept(t *testing.T) {
	notes := newTable("notes", column("id", "bigint", 0), column("kind", "varchar", 50))
	s := newSchema(nil, notes)
	s.Morphs = []*schema.Morph{{Table: notes, TypeCol: 1, IDCol: 0}}
	p := New()
	Merge(s, p)
	if got := p.Tables["notes"]["kind"].Action; got != mask.Keep {
		t.Errorf("suggested %s", got)
	}
	p.set("notes", "kind", mask.Decision{Action: mask.Hash})
	if got := kinds(check(t, s, p)); got != "invalid notes.kind" {
		t.Errorf("got %q", got)
	}
}

func TestNearMatchIsNotAMatch(t *testing.T) {
	s := newSchema(nil, newTable("users", column("id", "bigint", 0)))
	p := New()
	p.set("users", "ID", mask.Decision{Action: mask.Keep})
	if got := kinds(check(t, s, p)); got != "stale users.ID missing users.id" {
		t.Errorf("got %q", got)
	}
}
