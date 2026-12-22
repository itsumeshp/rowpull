package mask

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

const testKey = "0123456789abcdef0123456789abcdef"

func masker(t *testing.T, key string) *Masker {
	t.Helper()
	m, err := NewMasker(key)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func text(length int) schema.Column {
	return schema.Column{Name: "c", DataType: "varchar", Kind: schema.KindString, Length: length, Nullable: true}
}

func one(t *testing.T, m *Masker, d Decision, c schema.Column, in string) string {
	t.Helper()
	v, err := m.value(d, c, columnLimits(c), schema.Text(in), in)
	if err != nil {
		t.Fatal(err)
	}
	return v.Data
}

func TestKeyRules(t *testing.T) {
	_, err := NewMasker("short-secret")
	if err == nil || strings.Contains(err.Error(), "short-secret") {
		t.Errorf("a short key must fail without being shown: %v", err)
	}
	d, c := Decision{Action: Hash}, text(50)
	if one(t, masker(t, testKey), d, c, "x") != one(t, masker(t, testKey), d, c, "x") {
		t.Error("the same key gave different results")
	}
	if one(t, masker(t, testKey), d, c, "x") == one(t, masker(t, testKey+"!"), d, c, "x") {
		t.Error("different keys gave the same result")
	}
	if one(t, masker(t, ""), d, c, "x") == one(t, masker(t, ""), d, c, "x") {
		t.Error("two random keys gave the same result")
	}
}

func TestShapes(t *testing.T) {
	m := masker(t, testKey)
	tests := []struct {
		action  Action
		lengths []int
		pattern string
	}{
		{Email, []int{22, 30, 190}, `^u[a-z2-7]{8,16}@example\.test$`},
		{PersonName, []int{6, 14, 15, 100}, `^[A-Z][a-z]+( [A-Z][a-z]+)?$`},
		{Phone, []int{10, 14, 20}, `^\+999\d{6,10}$`},
		{StreetAddress, []int{20, 190}, `^\d{1,3} [A-Z][a-z]+ Street$`},
		{Redact, []int{1, 9, 10, 100}, `^(x|\[redacted\])$`},
		{Hash, []int{1, 2, 26, 100}, `^[a-z2-7]{1,26}$`},
	}
	for _, tt := range tests {
		for _, length := range tt.lengths {
			c, d := text(length), Decision{Action: tt.action}
			if err := Compatible(&schema.Table{Columns: []schema.Column{c}}, 0, d); err != nil {
				t.Errorf("%s with length %d: %v", tt.action, length, err)
				continue
			}
			for i := range 200 {
				out := one(t, m, d, c, strconv.Itoa(i))
				if len(out) > length || !regexp.MustCompile(tt.pattern).MatchString(out) {
					t.Fatalf("%s with length %d gave %q", tt.action, length, out)
				}
			}
			if out := one(t, m, d, c, ""); out != "" {
				t.Errorf("%s changed an empty text to %q", tt.action, out)
			}
			if v, _ := m.value(d, c, columnLimits(c), schema.Value{}, ""); v.Valid {
				t.Errorf("%s changed NULL", tt.action)
			}
		}
	}
}

func TestHashNumbersStayInRange(t *testing.T) {
	m := masker(t, testKey)
	for _, c := range []schema.Column{
		{DataType: "tinyint", Kind: schema.KindInt}, {DataType: "tinyint", Kind: schema.KindInt, Unsigned: true},
		{DataType: "mediumint", Kind: schema.KindInt}, {DataType: "bigint", Kind: schema.KindInt},
		{DataType: "bigint", Kind: schema.KindInt, Unsigned: true}, {DataType: "bit", Kind: schema.KindBit, Length: 1},
		{DataType: "bit", Kind: schema.KindBit, Length: 64}, {DataType: "decimal", Kind: schema.KindDecimal, Precision: 5, Scale: 2},
	} {
		limit := columnLimits(c).max
		for i := range 500 {
			n, err := strconv.ParseUint(one(t, m, Decision{Action: Hash}, c, strconv.Itoa(i)), 10, 64)
			if err != nil || n < 1 || n > limit {
				t.Fatalf("%+v: got %d, limit %d, %v", c, n, limit, err)
			}
		}
	}
	if got := intMax(schema.Column{DataType: "mediumint"}); got != 8388607 {
		t.Errorf("mediumint max = %d", got)
	}
	if got := intMax(schema.Column{DataType: "bigint", Unsigned: true}); got != math.MaxUint64 {
		t.Errorf("bigint unsigned max = %d", got)
	}
}

func TestDateShift(t *testing.T) {
	m := masker(t, testKey)
	d := Decision{Action: DateShift, MaxDays: 5}
	col := func(typ string) schema.Column { return schema.Column{DataType: typ, Kind: schema.KindTemporal} }
	start := time.Date(2024, 2, 27, 0, 0, 0, 0, time.UTC)
	for i := range 100 {
		in := start.AddDate(0, 0, i)
		out, err := time.Parse(time.DateOnly, one(t, m, d, col("date"), in.Format(time.DateOnly)))
		moved := out.Sub(in).Hours() / 24
		if err != nil || moved == 0 || math.Abs(moved) > 5 {
			t.Fatalf("moved by %v days, %v", moved, err)
		}
	}
	for in, want := range map[string]string{
		"2024-05-01 10:11:12.120000": `^2024-0[45]-\d\d \d\d:\d\d:\d\d\.\d{6}$`,
		"2024-05-01 10:11:12.000":    `^2024-0[45]-\d\d \d\d:\d\d:\d\d\.000$`,
		"0000-00-00 00:00:00":        `^0000-00-00 00:00:00$`,
		"2023-00-17 01:02:03.5":      `^0000-00-00 00:00:00$`,
		"9999-12-31 23:59:59":        `^9999-12-\d\d \d\d:\d\d:\d\d$`,
	} {
		if out := one(t, m, d, col("datetime"), in); !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("%s became %s", in, out)
		}
	}
	for i := range 100 {
		in := start.Add(time.Duration(i) * time.Hour)
		text := one(t, m, d, col("datetime"), in.Format(time.DateTime)+".123456")
		out, err := time.Parse(time.DateTime, text)
		moved := out.Sub(in).Abs()
		if err != nil || moved < 24*time.Hour || moved > 5*24*time.Hour+time.Second || strings.HasSuffix(text, in.Format("15:04:05")+".123456") {
			t.Fatalf("%v became %s, moved by %v, %v", in, text, moved, err)
		}
	}
	for _, in := range []string{"1970-01-01 00:00:01", "2038-01-19 03:14:07.999999"} {
		at, err := time.Parse("2006-01-02 15:04:05", one(t, m, d, col("timestamp"), in))
		if err != nil || !inRange(col("timestamp"), at) {
			t.Errorf("%s left the range of TIMESTAMP: %v, %v", in, at, err)
		}
	}
}

func TestCompatible(t *testing.T) {
	table := &schema.Table{
		Columns: []schema.Column{
			0:  {Name: "short", DataType: "varchar", Kind: schema.KindString, Length: 5},
			1:  {Name: "uni", DataType: "varchar", Kind: schema.KindString, Length: 50},
			2:  {Name: "n", DataType: "tinyint", Kind: schema.KindInt},
			3:  {Name: "e", DataType: "enum", Kind: schema.KindString, Length: 9, Enum: []string{"a", "b'c"}},
			4:  {Name: "j", DataType: "json", Kind: schema.KindJSON},
			5:  {Name: "b", DataType: "binary", Kind: schema.KindBinary, Length: 2},
			6:  {Name: "d", DataType: "date", Kind: schema.KindTemporal},
			7:  {Name: "ts", DataType: "timestamp", Kind: schema.KindTemporal},
			8:  {Name: "dec", DataType: "decimal", Kind: schema.KindDecimal, Precision: 4, Scale: 2},
			9:  {Name: "gen", DataType: "varchar", Kind: schema.KindString, Length: 50, Generated: true, Expr: "lower(`uni`)"},
			10: {Name: "p", DataType: "point", Kind: schema.KindGeometry, Nullable: true},
			11: {Name: "t", DataType: "time", Kind: schema.KindTemporal},
			12: {Name: "y", DataType: "year", Kind: schema.KindInt},
			13: {Name: "f", DataType: "float", Kind: schema.KindFloat},
		},
		Uniques: []schema.Index{{Name: "u", Parts: []schema.IndexPart{{Col: 9}}}},
	}
	fixed := func(v string) Decision { return Decision{Action: Fixed, Value: v} }
	act := func(a Action) Decision { return Decision{Action: a} }
	shift := Decision{Action: DateShift, MaxDays: 10}
	good := []struct {
		col int
		d   Decision
	}{
		{0, act(Hash)}, {0, act(Redact)}, {0, fixed("ééééé")}, {1, act(Email)}, {2, act(Hash)}, {2, fixed("-128")},
		{3, fixed("b'c")}, {3, act(Keep)}, {4, act(Redact)}, {4, fixed("[1]")}, {5, fixed("0x00ff")}, {5, act(Hash)},
		{6, shift}, {6, fixed("2024-02-29")}, {7, shift}, {8, fixed("-99.99")}, {8, act(Hash)}, {10, act(Null)},
		{11, fixed("-838:59:59")}, {12, fixed("2155")}, {13, fixed("1e30")}, {0, act(Review)},
	}
	for _, g := range good {
		if err := Compatible(table, g.col, g.d); err != nil {
			t.Errorf("%s with %+v: %v", table.Columns[g.col].Name, g.d, err)
		}
	}
	bad := []struct {
		col int
		d   Decision
	}{
		{0, act(Email)}, {0, act(PersonName)}, {0, act(Phone)}, {0, act(StreetAddress)}, {0, fixed("SECRET")}, {0, act(Null)},
		{1, act(Redact)}, {1, fixed("SECRET")}, // A generated unique column depends on it.
		{2, act(Email)}, {2, act(Redact)}, {2, fixed("128")}, {2, fixed("SECRET")}, {2, shift},
		{3, act(Hash)}, {3, act(Redact)}, {3, fixed("SECRET")}, {4, act(Hash)}, {4, fixed("SECRET")},
		{5, fixed("SECRET")}, {5, fixed("0x000000")}, {6, act(Hash)}, {6, fixed("2023-02-29")}, {6, Decision{Action: DateShift}},
		{6, Decision{Action: DateShift, MaxDays: 100000}}, {7, fixed("2039-01-01 00:00:00")}, {8, fixed("100")}, {8, fixed("1.234")},
		{9, act(Hash)}, {9, act(Keep)}, {10, act(Redact)}, {10, fixed("SECRET")}, {11, shift}, {11, fixed("839:00:00")},
		{12, act(Hash)}, {12, fixed("1900")}, {13, act(Hash)}, {13, fixed("1e39")},
	}
	for _, b := range bad {
		err := Compatible(table, b.col, b.d)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s with %+v: got %v, want an error without the value", table.Columns[b.col].Name, b.d, err)
		}
	}
}

// noEval fails the test when masking sends anything although nothing has to be
// verified.
type noEval struct{ t *testing.T }

func (n noEval) Eval(context.Context, *schema.Table, []int, [][]schema.Value, []string) ([][]schema.Value, error) {
	n.t.Error("a value was sent to the source for no reason")
	return nil, errors.New("unexpected")
}

func TestApply(t *testing.T) {
	name := text(50)
	name.Name = "name"
	table := &schema.Table{Name: "t", Key: []int{0}, KeySource: schema.KeyPrimary, Columns: []schema.Column{name, text(50)}}
	s := &schema.Schema{Tables: map[string]*schema.Table{"t": table}}
	// read stands in for the source, which adds the sort keys to each row.
	read := func() *slice.Result {
		var rows []schema.Row
		for _, r := range [][2]string{{"Ann", "1"}, {"ann", "2"}, {"bob", "3"}} {
			row := schema.Row{schema.Text(r[0]), schema.Text(r[1])}
			for range table.Derived {
				row = append(row, schema.Text(strings.ToLower(r[0])))
			}
			rows = append(rows, row)
		}
		return &slice.Result{Tables: []slice.TableRows{{Table: table, Rows: rows}}}
	}
	first, second := schema.ColumnRef{Table: table, Col: 0}, schema.ColumnRef{Table: table, Col: 1}
	ctx := context.Background()

	for name, d := range map[string]Decisions{
		"missing":        {first: {Action: Hash}},
		"review":         {first: {Action: Hash}, second: {Action: Review}},
		"unknown action": {first: {Action: Hash}, second: {Action: "rot13"}},
	} {
		plan := NewPlan(s, d)
		if _, err := plan.Apply(ctx, noEval{t}, masker(t, testKey), read()); err == nil || !strings.Contains(err.Error(), "no reviewed decision") {
			t.Errorf("%s: Apply is the last gate and must refuse, got %v", name, err)
		}
	}

	table.Derived = nil
	unprepared := read()
	plan := NewPlan(s, Decisions{first: {Action: Hash}, second: {Action: Keep}})
	if _, err := plan.Apply(ctx, noEval{t}, masker(t, testKey), unprepared); err == nil {
		t.Error("rows that were read before the plan have no sort keys and must be refused")
	}
	res := read()
	out, err := plan.Apply(ctx, noEval{t}, masker(t, testKey), res)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Masked || res.Masked || res.Tables[0].Rows[0][0].Data != "Ann" {
		t.Error("Apply must return a masked copy and leave its input alone")
	}
	rows := out.Tables[0].Rows
	byID := map[string]string{}
	for i, r := range rows {
		byID[r[1].Data] = r[0].Data
		if len(r) != 2 {
			t.Error("derived values must not stay in the masked rows")
		}
		if i > 0 && rows[i-1][0].Data > r[0].Data {
			t.Error("rows must be in order of the masked key, the old order leaks information")
		}
	}
	if byID["1"] != byID["2"] || byID["1"] == byID["3"] {
		t.Errorf("values that are equal by collation must stay equal: %v", byID)
	}

	plan = NewPlan(s, Decisions{first: {Action: Keep}, second: {Action: Keep}})
	kept, err := plan.Apply(ctx, noEval{t}, masker(t, testKey), read())
	if err != nil || kept.Masked {
		t.Errorf("a policy that keeps everything must not claim to mask: %v, %v", kept.Masked, err)
	}
}
