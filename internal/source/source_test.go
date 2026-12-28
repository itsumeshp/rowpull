package source

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

func TestBind(t *testing.T) {
	intCol := schema.Column{Name: "id", DataType: "bigint", Kind: schema.KindInt}
	dec52 := schema.Column{Name: "d", DataType: "decimal", Kind: schema.KindDecimal, Precision: 5, Scale: 2}
	dec44 := schema.Column{Name: "d", DataType: "decimal", Kind: schema.KindDecimal, Precision: 4, Scale: 4}
	flt := schema.Column{Name: "f", DataType: "double", Kind: schema.KindFloat}
	bin := schema.Column{Name: "b", DataType: "binary", Kind: schema.KindBinary}

	tests := []struct {
		name string
		col  schema.Column
		val  schema.Value
		want any
		ok   bool
	}{
		{"null", intCol, schema.Value{}, nil, false},
		{"signed int64", intCol, schema.Text("-9223372036854775808"), int64(math.MinInt64), true},
		{"uint64", intCol, schema.Text("18446744073709551615"), uint64(math.MaxUint64), true},
		{"huge int", intCol, schema.Text("18446744073709551616"), nil, false},
		{"bad int", intCol, schema.Text("12x"), nil, false},
		{"float", flt, schema.Text("0.5"), 0.5, true},
		{"float NaN", flt, schema.Text("NaN"), nil, false},
		{"float +Inf", flt, schema.Text("Inf"), nil, false},
		{"float -Inf", flt, schema.Text("-Inf"), nil, false},
		{"decimal fits", dec52, schema.Text("-999.99"), "-999.99", true},
		{"decimal rounds", dec52, schema.Text("1.234"), nil, false},
		{"decimal overflows", dec52, schema.Text("1000.00"), nil, false},
		{"decimal(4,4) zero", dec44, schema.Text("0"), "0.0000", true},
		{"decimal(4,4) max", dec44, schema.Text("0.9999"), "0.9999", true},
		{"decimal(4,4) min", dec44, schema.Text("-0.9999"), "-0.9999", true},
		{"decimal(4,4) clamps if sent", dec44, schema.Text("1.0000"), nil, false},
		{"decimal(4,4) negative overflow", dec44, schema.Text("-1.0000"), nil, false},
		{"binary hex", bin, schema.Text("\x00\xff"), "00FF", true},
		{"string", schema.Column{Kind: schema.KindString}, schema.Text("abc"), "abc", true},
		{"json cannot be key", schema.Column{Kind: schema.KindJSON}, schema.Text("{}"), nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := bind(tt.col, tt.val)
			if ok != tt.ok || ok && got != tt.want {
				t.Errorf("bind(%+v, %+v) = (%#v, %v), want (%#v, %v)", tt.col, tt.val, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestBuildQueryAndSelectExpr(t *testing.T) {
	tbl := &schema.Table{
		Name:      "items",
		Key:       []int{0},
		KeySource: schema.KeyPrimary,
		Derived:   []string{"HEX(`code`)"},
		Columns: []schema.Column{
			{Name: "id", DataType: "bigint", Kind: schema.KindInt},
			{Name: "code", DataType: "varbinary", Kind: schema.KindBinary},
			{Name: "price", DataType: "decimal", Kind: schema.KindDecimal, Precision: 6, Scale: 2},
			{Name: "weight", DataType: "float", Kind: schema.KindFloat},
			{Name: "flags", DataType: "bit", Kind: schema.KindBit, Length: 4},
			{Name: "kind", DataType: "varchar", Kind: schema.KindString},
		},
	}
	q := slice.Query{
		Table:      tbl,
		Cols:       []int{1, 2},
		Keys:       [][]schema.Value{{schema.Text("\x01\x02"), schema.Text("12.30")}, {schema.Text("x"), schema.Text("10000.00")}},
		TypeCol:    5,
		TypeValues: []string{"A", "B"},
		Limit:      10,
	}
	sqlText, args, err := buildQuery(q, 0, len(q.Keys))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"t.`weight` * 1e0",
		"CAST(t.`flags` AS UNSIGNED)",
		"HEX(`code`)",
		"t.`code` = UNHEX(?)",
		"t.`price` = CAST(? AS DECIMAL(6,2))",
		"t.`kind` IN (?, ?)",
		"ORDER BY t.`id` LIMIT 10",
	} {
		if !strings.Contains(sqlText, want) {
			t.Errorf("missing %q in:\n%s", want, sqlText)
		}
	}
	// The second key overflows DECIMAL(6,2), so only the first SELECT is emitted.
	if strings.Contains(sqlText, "UNION ALL") {
		t.Errorf("unexpected second branch in:\n%s", sqlText)
	}
	wantArgs := []any{"0102", "12.30", "A", "B"}
	if !slices.Equal(args, wantArgs) {
		t.Errorf("args = %#v, want %#v", args, wantArgs)
	}

	// All unmatchable keys produce an empty query string.
	emptySQL, emptyArgs, err := buildQuery(q, 1, 2)
	if err != nil || emptySQL != "" || len(emptyArgs) != 0 {
		t.Errorf("got (%q, %v, %v), want empty", emptySQL, emptyArgs, err)
	}

	// Unsupported column types fail cleanly without returning SQL.
	bad := &schema.Table{Name: "t", Columns: []schema.Column{{Name: "u", DataType: "mystery", Kind: schema.KindUnsupported}}}
	if _, err := selectExpr(bad, bad.Columns[0]); err == nil {
		t.Error("expected error for unsupported column type")
	}
}

func TestTypedParamAndBindAny(t *testing.T) {
	tests := []struct {
		col  schema.Column
		want string
	}{
		{schema.Column{Kind: schema.KindString, Charset: "utf8mb4", Collation: "utf8mb4_0900_ai_ci"}, "CONVERT(? USING utf8mb4) COLLATE utf8mb4_0900_ai_ci"},
		{schema.Column{Kind: schema.KindInt, Unsigned: false}, "CAST(? AS SIGNED)"},
		{schema.Column{Kind: schema.KindInt, Unsigned: true}, "CAST(? AS UNSIGNED)"},
		{schema.Column{Kind: schema.KindInt, DataType: "year"}, "CAST(? AS UNSIGNED)"},
		{schema.Column{Kind: schema.KindBit}, "CAST(? AS UNSIGNED)"},
		{schema.Column{Kind: schema.KindFloat}, "CAST(? AS DOUBLE)"},
		{schema.Column{Kind: schema.KindJSON}, "CAST(? AS JSON)"},
		{schema.Column{Kind: schema.KindGeometry}, "UNHEX(?)"},
		{schema.Column{Kind: schema.KindTemporal, DataType: "date"}, "CAST(? AS DATE)"},
		{schema.Column{Kind: schema.KindTemporal, DataType: "time"}, "CAST(? AS TIME(6))"},
		{schema.Column{Kind: schema.KindTemporal, DataType: "datetime"}, "CAST(? AS DATETIME(6))"},
		{schema.Column{Kind: schema.KindDecimal, Precision: 10, Scale: 3}, "CAST(? AS DECIMAL(10,3))"},
	}
	for _, tt := range tests {
		if got := typedParam(tt.col); got != tt.want {
			t.Errorf("typedParam(%+v) = %q, want %q", tt.col, got, tt.want)
		}
	}
	if v, ok := bindAny(schema.Column{Kind: schema.KindJSON}, schema.Text(`{"a":1}`)); !ok || v != `{"a":1}` {
		t.Errorf("bindAny(json) = (%v, %v)", v, ok)
	}
	if v, ok := bindAny(schema.Column{Kind: schema.KindGeometry}, schema.Text("\x01\x02")); !ok || v != "0102" {
		t.Errorf("bindAny(geometry) = (%v, %v)", v, ok)
	}
}

func TestCleanAndInspectError(t *testing.T) {
	s := &Snapshot{password: "hunter2"}

	// Password is redacted from arbitrary driver/network errors.
	if got := s.clean(errors.New("dial error with hunter2 inside")); got == nil || strings.Contains(got.Error(), "hunter2") || !strings.Contains(got.Error(), "***") {
		t.Errorf("clean(password) = %v", got)
	}

	// Safe MySQL error passes through; other MySQL errors hide their message.
	safe := &mysql.MySQLError{Number: 1045, SQLState: [5]byte{'2', '8', '0', '0', '0'}, Message: "Access denied"}
	if got := s.clean(safe); !errors.Is(got, safe) {
		t.Errorf("safe error was altered: %v", got)
	}
	unsafe := &mysql.MySQLError{Number: 1062, SQLState: [5]byte{'2', '3', '0', '0', '0'}, Message: "Duplicate entry 'secret@example.test'"}
	if got := s.clean(unsafe); got == nil || strings.Contains(got.Error(), "secret@example.test") || !strings.Contains(got.Error(), "MySQL error 1062") {
		t.Errorf("unsafe error leaked message: %v", got)
	}

	// Timeout error maps to ErrTooSlow in inspectError.
	timeout := &mysql.MySQLError{Number: 3024, SQLState: [5]byte{'H', 'Y', '0', '0', '0'}, Message: "Query execution was interrupted"}
	if got := s.inspectError(timeout); !errors.Is(got, ErrTooSlow) {
		t.Errorf("inspectError(3024) = %v, want ErrTooSlow", got)
	}
}
