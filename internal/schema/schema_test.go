package schema

import (
	"slices"
	"testing"
)

func TestTableExpandAndColumnsIn(t *testing.T) {
	table := &Table{
		Name: "users",
		Columns: []Column{
			{Name: "id", Kind: KindInt},
			{Name: "Email", Kind: KindString},
			{Name: "we`ird", Kind: KindString},
			{Name: "Secret", Kind: KindString},
			{Name: "GenOne", Kind: KindString, Generated: true, Expr: "lower(`email`)"},
			{Name: "g2", Kind: KindString, Generated: true, Expr: "concat(`GENONE`, '`secret`', `WE``IRD`)"},
		},
	}

	if got, want := table.Expand("upper(`G2`)"), "upper((concat((lower(`email`)), '`secret`', `WE``IRD`)))"; got != want {
		t.Errorf("Expand = %q, want %q", got, want)
	}
	if got, want := table.ColumnsIn(table.Expand("`g2`")), []int{1, 2}; !slices.Equal(got, want) {
		t.Errorf("ColumnsIn(Expand) = %v, want %v", got, want)
	}

	// Single- and double-quoted string literals must not be scanned or expanded.
	expr := `concat(` + "`EMAIL`" + `, '` + "`GenOne` \\' `secret`" + `', "it''s ` + "`secret`" + `", '` + "`id`" + `')`
	if got, want := table.Expand(expr), expr; got != want {
		t.Errorf("Expand touched quoted literal: %q", got)
	}
	if got, want := table.ColumnsIn(expr), []int{1}; !slices.Equal(got, want) {
		t.Errorf("ColumnsIn(quoted) = %v, want %v", got, want)
	}

	// Escaped quotes and backslashes inside strings, plus repeated references.
	escaped := `concat('x\\', ` + "`email`" + `, 'y''` + "`id`" + `', ` + "`Email`" + `)`
	if got, want := table.ColumnsIn(escaped), []int{1}; !slices.Equal(got, want) {
		t.Errorf("ColumnsIn(escaped) = %v, want %v", got, want)
	}

	// Unclosed quotes or backticks and cyclic synthetic expressions must terminate cleanly.
	for _, odd := range []string{"`email", "'`email`", `"abc`, `'\\`} {
		_ = table.Expand(odd)
		_ = table.ColumnsIn(odd)
	}
	cyclic := &Table{
		Columns: []Column{
			{Name: "a", Generated: true, Expr: "`b`"},
			{Name: "b", Generated: true, Expr: "`a`"},
		},
	}
	_ = cyclic.Expand("`a`")
}
