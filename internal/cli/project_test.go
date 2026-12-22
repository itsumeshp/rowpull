package cli

import (
	"regexp"
	"strings"
	"testing"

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
