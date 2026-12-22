package seed

import (
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
)

func table(key ...int) *schema.Table {
	return &schema.Table{
		Name: "t", Key: key, KeySource: schema.KeyPrimary,
		Columns: []schema.Column{
			{Name: "id", Kind: schema.KindInt}, {Name: "code", Kind: schema.KindString},
			{Name: "raw", Kind: schema.KindBinary}, {Name: "other", Kind: schema.KindString},
		},
	}
}

func TestParse(t *testing.T) {
	for _, bad := range []string{"", "orders", ":1", "orders:"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) must fail", bad)
		}
	}
	s, err := Parse("t:a:b,c=d")
	if err != nil || s.Table != "t" || s.Raw != "a:b,c=d" {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestKey(t *testing.T) {
	tests := []struct {
		name string
		key  []int
		raw  string
		want []string // nil means an error.
	}{
		{"integer", []int{0}, "0042", []string{"42"}},
		{"big unsigned", []int{0}, "18446744073709551615", []string{"18446744073709551615"}},
		{"not a number", []int{0}, "SECRET", nil},
		{"composite syntax on a simple key", []int{0}, "id=SECRET", nil},
		{"text is taken as it is", []int{1}, `a,b=c\d:e`, []string{`a,b=c\d:e`}},
		{"hex", []int{2}, "0x00ff", []string{"\x00\xff"}},
		{"bad hex", []int{2}, "0xZZ", nil},
		{"composite", []int{0, 1}, "id=1,code=x", []string{"1", "x"}},
		{"composite in any order", []int{0, 1}, `CODE=a\,b\\=c,id=1`, []string{"1", `a,b\=c`}},
		{"composite without names", []int{0, 1}, "SECRET,x", nil},
		{"composite with one value", []int{0, 1}, "SECRET", nil},
		{"composite missing a column", []int{0, 1}, "id=1", nil},
		{"composite repeated column", []int{0, 1}, "id=1,id=2,code=SECRET", nil},
		{"composite unknown column", []int{0, 1}, "id=1,code=x,SECRET=1", nil},
		{"composite with a non key column", []int{0, 1}, "id=1,code=x,other=SECRET", nil},
		{"composite bad escape", []int{0, 1}, `id=1,code=SECRET\x`, nil},
		{"no key", nil, "SECRET", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Seed{Table: "t", Raw: tt.raw}.Key(table(tt.key...))
			if tt.want == nil {
				if err == nil {
					t.Fatal("want an error")
				}
				if strings.Contains(err.Error(), "SECRET") {
					t.Errorf("error shows the value: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var data []string
			for _, v := range got {
				data = append(data, v.Data)
			}
			if !slices.Equal(data, tt.want) {
				t.Errorf("got %q, want %q", data, tt.want)
			}
		})
	}
}
