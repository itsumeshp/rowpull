package dump

import (
	"bytes"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

func TestLiteral(t *testing.T) {
	tests := []struct {
		kind schema.Kind
		in   schema.Value
		want string
	}{
		{schema.KindString, schema.Value{}, "NULL"},
		{schema.KindString, schema.Text("NULL"), "'NULL'"},
		{schema.KindString, schema.Text(""), "''"},
		{schema.KindString, schema.Text("a'b\"c\\d\x00\n\r\x1a😀"), `'a\'b"c\\d\0\n\r\Z😀'`},
		{schema.KindJSON, schema.Text(`{"a": "\n"}`), `'{"a": "\\n"}'`},
		{schema.KindInt, schema.Text("18446744073709551615"), "18446744073709551615"},
		{schema.KindDecimal, schema.Text("-0.10"), "-0.10"},
		{schema.KindFloat, schema.Text("0.10000000149011612"), "1.0000000149011612e-01"},
		{schema.KindFloat, schema.Text("-0"), "-0e+00"},
		{schema.KindBinary, schema.Text("\x00\xff'"), "x'00ff27'"},
		{schema.KindBinary, schema.Text(""), "x''"},
		{schema.KindTemporal, schema.Text("0000-00-00"), "'0000-00-00'"},
	}
	for _, tt := range tests {
		got, err := Literal(tt.kind, tt.in)
		if err != nil || got != tt.want {
			t.Errorf("Literal(%v, %q) = %s, %v, want %s", tt.kind, tt.in.Data, got, err, tt.want)
		}
	}
	for _, kind := range []schema.Kind{schema.KindInt, schema.KindFloat, schema.KindUnsupported} {
		_, err := Literal(kind, schema.Text("1); DROP"))
		if err == nil || strings.Contains(err.Error(), "DROP") {
			t.Errorf("kind %v: got %v, want an error without the value", kind, err)
		}
	}
}

func TestWriteSplitsStatementsAndSkipsGenerated(t *testing.T) {
	tb := &schema.Table{Name: "a`b", Columns: []schema.Column{
		{Name: "id", Kind: schema.KindInt}, {Name: "gen", Kind: schema.KindInt, Generated: true},
	}}
	tr := slice.TableRows{Table: tb}
	for range maxStatementRows + 1 {
		tr.Rows = append(tr.Rows, schema.Row{schema.Text("1"), schema.Text("2")})
	}
	var buf bytes.Buffer
	if err := Write(&buf, &slice.Result{Tables: []slice.TableRows{tr}}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "INSERT INTO `a``b` (`id`) VALUES\n(1)"); n != 2 {
		t.Errorf("got %d INSERT statements, want 2", n)
	}
}
