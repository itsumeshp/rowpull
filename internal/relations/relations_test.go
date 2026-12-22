package relations

import (
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
)

func newSchema() *schema.Schema {
	users := &schema.Table{Name: "users", Key: []int{0}, KeySource: schema.KeyPrimary,
		Columns: []schema.Column{{Name: "id", Kind: schema.KindInt}}}
	notes := &schema.Table{Name: "notes", Key: []int{0}, KeySource: schema.KeyPrimary,
		Columns: []schema.Column{{Name: "id", Kind: schema.KindInt}, {Name: "type", Kind: schema.KindString},
			{Name: "target", Kind: schema.KindInt}, {Name: "user_id", Kind: schema.KindInt}}}
	pair := &schema.Table{Name: "pair", Key: []int{0, 1}, KeySource: schema.KeyPrimary,
		Columns: []schema.Column{{Name: "a", Kind: schema.KindInt}, {Name: "b", Kind: schema.KindInt}}}
	return &schema.Schema{Tables: map[string]*schema.Table{"users": users, "notes": notes, "pair": pair}}
}

func TestApply(t *testing.T) {
	c, err := Parse([]byte(`{
		"foreign_keys": [
			{"table": "notes", "columns": ["user_id"], "references": {"table": "users", "columns": ["id"]}},
			{"table": "notes", "columns": ["user_id"], "references": {"table": "users", "columns": ["id"]}}],
		"polymorphic": [{"table": "notes", "type_column": "type", "id_column": "target",
			"types": {"App\\Models\\User": "users", "user": "users", "note": "notes"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	s := newSchema()
	if err := c.Apply(s); err != nil {
		t.Fatal(err)
	}
	// One plain relation (the repeat is ignored) and one per polymorphic target.
	if len(s.Relations) != 3 || len(s.Morphs) != 1 {
		t.Fatalf("got %d relations and %d morphs", len(s.Relations), len(s.Morphs))
	}
	if got := s.Relations[2].TypeValues; len(got) != 2 || got[0] != `App\Models\User` {
		t.Errorf("type values = %q", got)
	}
}

func TestInvalid(t *testing.T) {
	tests := map[string]string{
		`{`:                   "invalid JSON",
		`{} {}`:               "extra content",
		`{"foreign_key": []}`: "unknown field",
		`{"foreign_keys": [{"table": "nope", "columns": ["id"], "references": {"table": "users", "columns": ["id"]}}]}`:     `unknown table "nope"`,
		`{"foreign_keys": [{"table": "notes", "columns": ["nope"], "references": {"table": "users", "columns": ["id"]}}]}`:  `unknown column "nope"`,
		`{"foreign_keys": [{"table": "notes", "columns": [], "references": {"table": "users", "columns": ["id"]}}]}`:        "no columns",
		`{"foreign_keys": [{"table": "pair", "columns": ["a", "b"], "references": {"table": "users", "columns": ["id"]}}]}`: "cannot reference",
		`{"polymorphic": [{"table": "notes", "type_column": "id", "id_column": "target", "types": {"x": "users"}}]}`:        "not a text column",
		`{"polymorphic": [{"table": "notes", "type_column": "type", "id_column": "target"}]}`:                               "types is empty",
		`{"polymorphic": [{"table": "notes", "type_column": "type", "id_column": "target", "types": {"x": "nope"}}]}`:       "unknown table",
		`{"polymorphic": [{"table": "notes", "type_column": "type", "id_column": "target", "types": {"x": "pair"}}]}`:       "one column key",
	}
	for text, want := range tests {
		c, err := Parse([]byte(text))
		if err == nil {
			err = c.Apply(newSchema())
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
}
