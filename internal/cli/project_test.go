package cli

import (
	"regexp"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/seed"
)

func TestFileName(t *testing.T) {
	table := func(name string) *schema.Table { return &schema.Table{Name: name} }
	safe := regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*\.sql$`)
	seen := map[string]string{}
	for _, tt := range []struct{ table, raw, want string }{
		{"orders", "48213", "orders-48213.sql"},
		{"orders", "0a1b-22", "orders-0a1b-22.sql"},
		{"orders", "-1", ""},
		{"files", "../../etc/passwd", ""},
		{"files", "..-..-etc-passwd", ""},
		{"items", "a=1,b=2", ""},
		{"items", "a=1,b=3", ""},
		{"we`ird/ name", "1", ""},
		{"नाम", "नाम", ""},
		{"orders", strings.Repeat("9", 300), ""},
		{"orders", "a\nb", ""},
	} {
		got := fileName(seed.Seed{Table: tt.table, Raw: tt.raw}, table(tt.table), nil)
		if tt.want != "" && got != tt.want || !safe.MatchString(got) || len(got) > 120 {
			t.Errorf("%s:%q gives %q, want %q", tt.table, tt.raw, got, tt.want)
		}
		if other, ok := seen[got]; ok {
			t.Errorf("%q and %q share the name %s", other, tt.raw, got)
		}
		seen[got] = tt.raw
	}
}

func TestQuoteArg(t *testing.T) {
	for in, want := range map[string]string{
		"orders:48213": "orders:48213", "a:b=1,c=2": "a:b=1,c=2", "a:$(x)": "'a:$(x)'", "a:it's": `'a:it'\''s'`,
	} {
		if got := quoteArg(in); got != want {
			t.Errorf("%s gives %s, want %s", in, got, want)
		}
	}
}

func TestListed(t *testing.T) {
	for _, tt := range []struct {
		name     string
		foldCase bool
		want     bool
	}{{"Shop", false, true}, {"shop", false, false}, {"shop", true, true}, {"shop_2", true, false}, {"", true, false}} {
		if got := listed([]string{"Shop", "other"}, tt.name, tt.foldCase); got != tt.want {
			t.Errorf("%q, ignoring case %t: %t", tt.name, tt.foldCase, got)
		}
	}
}

func TestLookup(t *testing.T) {
	id := func(kind schema.Kind) schema.Column { return schema.Column{Name: "id", Kind: kind} }
	one := &schema.Table{Name: "orders", Columns: []schema.Column{id(schema.KindInt)}, Key: []int{0}}
	text := &schema.Table{Name: "orders", Columns: []schema.Column{{Name: "id"}}, Key: []int{0}}
	binary := &schema.Table{Name: "orders", Columns: []schema.Column{id(schema.KindBinary)}, Key: []int{0}}
	two := &schema.Table{Name: "orders", Columns: []schema.Column{id(schema.KindInt), {Name: "n", Kind: schema.KindInt}}, Key: []int{0, 1}}
	masked := mask.Decisions{schema.ColumnRef{Table: text, Col: 0}: {Action: mask.Redact}}
	const list = "select * from `orders` limit 10;"
	for _, tt := range []struct {
		name  string
		table *schema.Table
		raw   string
		by    mask.Decisions
		want  string
	}{
		{"number", one, "48213", nil, "select * from `orders` where `id` = 48213;"},
		{"text", text, "0a1b-22", nil, "select * from `orders` where `id` = '0a1b-22';"},
		{"text with a quote", text, "a' or 1=1", nil, list},
		{"masked key", text, "secret", masked, list},
		{"binary", binary, "0xff", nil, list},
		{"composite", two, "id=1,n=2", nil, list},
	} {
		if got := lookup(seed.Seed{Table: "orders", Raw: tt.raw}, tt.table, tt.by); got != tt.want {
			t.Errorf("%s gives %s, want %s", tt.name, got, tt.want)
		}
	}
}
