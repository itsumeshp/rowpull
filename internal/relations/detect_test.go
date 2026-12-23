package relations

import (
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// build makes a schema from "table: column, column". A column named *type is
// text, "column!" is part of the key and "column=text" is text.
func build(lines ...string) *schema.Schema {
	s := &schema.Schema{Tables: map[string]*schema.Table{}}
	for _, line := range lines {
		name, cols, _ := strings.Cut(line, ": ")
		t := &schema.Table{Name: name, KeySource: schema.KeyPrimary}
		for i, col := range strings.Split(cols, ", ") {
			col, isKey := strings.CutSuffix(col, "!")
			col, isText := strings.CutSuffix(col, "=text")
			c := schema.Column{Name: col, Kind: schema.KindInt, DataType: "bigint"}
			if isText || strings.HasSuffix(col, "type") {
				c.Kind, c.DataType = schema.KindString, "varchar"
			}
			if isKey {
				t.Key = append(t.Key, i)
			}
			t.Columns = append(t.Columns, c)
		}
		s.Tables[name] = t
	}
	return s
}

func fixed(values map[string][]string) Values {
	return func(t *schema.Table, col int) []string { return values[t.Name+"."+t.Columns[col].Name] }
}

func list(found []Finding) string {
	lines := make([]string, len(found))
	for i, f := range found {
		lines[i] = f.String() + " " + f.Status.String()
	}
	return strings.Join(lines, "\n")
}

func TestDetect(t *testing.T) {
	tests := []struct {
		name   string
		tables []string
		values map[string][]string
		want   []string
	}{
		{"plural and irregular names", []string{"people: id!", "categories: id!", "posts: id!, person_id, category_id"}, nil,
			[]string{"posts(person_id) -> people(id) clear", "posts(category_id) -> categories(id) clear"}},
		{"role in front of the name", []string{"users: id!", "messages: id!, from_user_id"}, nil,
			[]string{"messages(from_user_id) -> users(id) likely"}},
		{"users in other roles", []string{"users: id!", "posts: id!, created_by, updated_by, owned_by, author_id, assigned_to"}, nil,
			[]string{"posts(created_by) -> users(id) clear", "posts(updated_by) -> users(id) clear", "posts(owned_by) -> users(id) clear",
				"posts(author_id) -> users(id) clear", "posts(assigned_to) -> users(id) clear"}},
		{"text is not a user", []string{"users: id!", "posts: id!, created_by=text"}, nil, []string{"posts(created_by) -> ? no target"}},
		{"by without an action", []string{"users: id!", "posts: id!, order_by, sort_by, group_by, divided_by, order_by_id, approved_by, deleted_by_id"}, nil,
			[]string{"posts(order_by_id) -> ? no target", "posts(approved_by) -> users(id) clear", "posts(deleted_by_id) -> users(id) clear"}},
		{"pivot", []string{"roles: id!", "users: id!", "role_user: role_id!, user_id!"}, nil,
			[]string{"role_user(role_id) -> roles(id) clear", "role_user(user_id) -> users(id) clear"}},
		{"self reference", []string{"folders: id!, parent_id"}, nil, []string{"folders(parent_id) -> folders(id) likely"}},
		{"own key", []string{"posts: post_id!, title=text"}, nil, nil},
		{"ambiguous", []string{"groups: id!", "default_groups: id!", "default_items: id!, group_id"}, nil,
			[]string{"default_items(group_id) -> default_groups(id) or groups(id) ambiguous"}},
		{"prefix of the child", []string{"oauth_clients: id!", "oauth_tokens: id!, client_id"}, nil,
			[]string{"oauth_tokens(client_id) -> oauth_clients(id) likely"}},
		{"external ids", []string{"users: id!, external_auth_id=text, stripe_id=text", "tokens: id!, token_id=text, client_id"}, nil,
			[]string{"tokens(token_id) -> ? no target", "tokens(client_id) -> users(id) likely",
				"users(external_auth_id) -> ? no target", "users(stripe_id) -> ? no target"}},
		{"people without a table of their own", []string{"users: id!", "invoices: id!, customer_id, member_id=text, buyer_id", "activity_log: id!, causer_id"}, nil,
			[]string{"activity_log(causer_id) -> users(id) clear", "invoices(customer_id) -> users(id) likely", "invoices(member_id) -> ? no target",
				"invoices(buyer_id) -> users(id) likely"}},
		{"people with a table of their own", []string{"users: id!", "customers: id!", "invoices: id!, customer_id"}, nil,
			[]string{"invoices(customer_id) -> customers(id) clear"}},
		{"references", []string{"orders: id!", "invoices: id!, order_ref, batch_ref, invoice_ref, stripe_ref", "logs: id!, order_ref=text"}, nil,
			[]string{"invoices(order_ref) -> orders(id) likely", "invoices(batch_ref) -> ? no target", "invoices(stripe_ref) -> ? no target", "logs(order_ref) -> ? no target"}},
		{"key with the end of the table name", []string{"wp_posts: post_id!, title=text", "order_items: order_id!, line_no"}, nil,
			[]string{"order_items(order_id) -> ? no target"}},
		{"type without an id", []string{"files: id!, mime_type"}, nil, nil},
		{"typed table", []string{"entities: id!, type!", "tags: id!, entity_id, entity_type", "drafts: id!, page_id, shelf_id"},
			map[string][]string{"entities.type": {"page", "book"}},
			[]string{"drafts(page_id) -> entities(id) clear", "drafts(shelf_id) -> ? no target", "tags(entity_id, entity_type) -> entities(id, type) clear"}},
		{"typed table by its values", []string{"entities: id!, type!", "views: id!, viewable_id, viewable_type"},
			map[string][]string{"entities.type": {"page", "book"}, "views.viewable_type": {"page"}},
			[]string{"views(viewable_id, viewable_type) -> entities(id, type) clear"}},
		{"polymorphic", []string{"posts: id!", "videos: id!", "likes: id!, likeable_id, likeable_type"},
			map[string][]string{"likes.likeable_type": {`App\Models\Post`, "video"}},
			[]string{"likes(likeable_id, likeable_type) -> posts(id) or videos(id) clear"}},
		{"polymorphic without rows", []string{"posts: id!", "likes: id!, likeable_id, likeable_type"}, nil,
			[]string{"likes(likeable_id, likeable_type) -> ? unknown"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, want := list(Detect(build(tt.tables...), Config{}, fixed(tt.values))), strings.Join(tt.want, "\n"); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// Only a column that could be a link of this database is worth a warning.
func TestLost(t *testing.T) {
	s := build("users: id!, name=text", "tokens: id!, token_id=text, stripe_id=text, user_stripe_id=text, stripe_ref=text, national_id=text, "+
		"batch_id, order_ref=text, member_id=text, created_by=text")
	var lost []string
	for _, f := range Detect(s, Config{}, nil) {
		if f.Lost() {
			lost = append(lost, f.Child.Columns[f.Cols[0]].Name)
		}
	}
	if got := strings.Join(lost, " "); got != "batch_id order_ref member_id" {
		t.Errorf("got %s", got)
	}
	c := Config{Ignore: []Ignore{{Table: "tokens", Columns: []string{"batch_id", "order_ref", "member_id"}}}}
	for _, f := range Detect(s, c, nil) {
		if f.Lost() {
			t.Errorf("%s is ignored", f)
		}
	}
}

func TestDetectSkipsWhatIsExplained(t *testing.T) {
	c, err := Parse([]byte(`{
		"foreign_keys": [{"table": "posts", "columns": ["user_id"], "references": {"table": "users", "columns": ["id"]}}],
		"polymorphic": [{"table": "posts", "type_column": "item_type", "id_column": "item_id", "types": {"user": "users"}}],
		"ignore": [{"table": "posts", "columns": ["editor_id", "owned_by"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	s := build("users: id!", "posts: id!, user_id, item_id, item_type, editor_id, owned_by")
	if err := c.Apply(s); err != nil {
		t.Fatal(err)
	}
	if got := Detect(s, c, nil); len(got) != 0 {
		t.Errorf("got %s", list(got))
	}
}

func TestIgnoreIsChecked(t *testing.T) {
	fk := `"foreign_keys": [{"table": "posts", "columns": ["user_id"], "references": {"table": "users", "columns": ["id"]}}], `
	for text, want := range map[string]string{
		`{"ignore": [{"table": "nope", "columns": ["id"]}]}`:                 `ignore[0]: unknown table "nope"`,
		`{"ignore": [{"table": "posts", "columns": ["nope"]}]}`:              `ignore[0]`,
		`{` + fk + `"ignore": [{"table": "posts", "columns": ["user_id"]}]}`: "part of a relation",
	} {
		c, err := Parse([]byte(text))
		if err == nil {
			err = c.Apply(build("users: id!", "posts: id!, user_id"))
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\ngot %v, want %q", text, err, want)
		}
	}
}

// A column that only looks like a type column must not show its data.
func TestStrangeTypeValuesAreHidden(t *testing.T) {
	found := Detect(build("posts: id!", "likes: id!, likeable_id, likeable_type"), Config{},
		fixed(map[string][]string{"likes.likeable_type": {"post", "Ann Smith, 12 High Street", "ghost"}}))
	if len(found) != 1 || found[0].Status != Likely || !slices.Equal(found[0].Unmapped, []string{"ghost"}) {
		t.Fatalf("got %+v", found)
	}
	if text := found[0].String() + found[0].Note; strings.Contains(text, "Ann") {
		t.Errorf("shows data: %s", text)
	}
}

func TestDraft(t *testing.T) {
	s := build("users: id!", "groups: id!", "default_groups: id!", "posts: id!", "default_items: id!, group_id, user_id, stripe_id, liked_id, liked_type")
	old := Config{Ignore: []Ignore{{Table: "posts", Columns: []string{"id"}}}}
	found := Detect(s, old, fixed(map[string][]string{"default_items.liked_type": {"post"}}))
	draft := old.Draft(found)
	// The ambiguous and the external id are left to the user.
	if len(draft.ForeignKeys) != 1 || draft.ForeignKeys[0].Columns[0] != "user_id" ||
		len(draft.Polymorphic) != 1 || draft.Polymorphic[0].Types["post"] != "posts" || len(draft.Ignore) != 1 {
		t.Errorf("got %+v", draft)
	}
	if err := draft.Apply(s); err != nil {
		t.Errorf("the draft does not apply: %v", err)
	}
}

func TestWeigh(t *testing.T) {
	for _, tt := range []struct {
		evidence Evidence
		want     Status
	}{{Evidence{0, 0}, Clear}, {Evidence{9, 10}, Clear}, {Evidence{1, 10}, Doubtful}} {
		f := Detect(build("users: id!", "posts: id!, user_id"), Config{}, nil)[0]
		if f.Weigh([]Evidence{tt.evidence}); f.Status != tt.want {
			t.Errorf("%+v: got %s", tt.evidence, f.Status)
		}
	}
}
