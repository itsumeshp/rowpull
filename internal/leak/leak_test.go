package leak

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

func col(name, dataType string) schema.Column {
	return schema.Column{Name: name, DataType: dataType, Kind: schema.KindOf(dataType), Length: 255, Nullable: true}
}

// find masks one value and looks for it in one kept value.
func find(from schema.Column, a mask.Action, original string, to schema.Column, kept string) *Report {
	src := &schema.Table{Name: "src", Columns: []schema.Column{from}}
	dst := &schema.Table{Name: "dst", Columns: []schema.Column{to}}
	res := func(v string) *slice.Result {
		return &slice.Result{Tables: []slice.TableRows{
			{Table: src, Rows: []schema.Row{{schema.Text(v)}}}, {Table: dst, Rows: []schema.Row{{schema.Text(kept)}}}}}
	}
	return Check(res(original), res(""), mask.Decisions{
		{Table: src, Col: 0}: {Action: a}, {Table: dst, Col: 0}: {Action: mask.Keep}})
}

const (
	id    = "0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6071"
	idHex = "0190a5b27c3d7e4f8a1b2c3d4e5f6071"
)

func TestFinds(t *testing.T) {
	raw := "\x01\x90\xa5\xb2\x7c\x3d\x7e\x4f\x8a\x1b\x2c\x3d\x4e\x5f\x60\x71"
	for _, tt := range []struct {
		name     string
		action   mask.Action
		original string
		kind     string
		kept     string
		want     bool
	}{
		{"name", mask.PersonName, "Ann Smith", "varchar", "ANN  SMITH", true},
		{"name in text", mask.PersonName, "Ann Smith", "text", "Call Ann Smith, please", true},
		{"name in a path", mask.PersonName, "Ann Smith", "varchar", "cards/ann-smith_2.jpg", true},
		{"name with marks", mask.PersonName, "राहुल शर्मा", "text", "श्री राहुल शर्मा जी", true},
		{"part of a longer name", mask.PersonName, "Ann Smith", "varchar", "Joann Smithson", false},
		{"single name", mask.PersonName, "Priya", "varchar", "Priya", false},
		{"short name", mask.PersonName, "Al Po", "varchar", "Al Po", false},
		{"role", mask.PersonName, "Super Admin", "varchar", "super admin", false},
		{"city", mask.Fixed, "New Delhi", "varchar", "New Delhi", false},
		{"status", mask.Redact, "active", "varchar", "active", false},
		{"one", mask.Hash, "1", "int", "1", false},
		{"date", mask.Redact, "2024-01-15", "date", "2024-01-15", false},
		{"written date", mask.Redact, "10 January 2024", "text", "on 10 January 2024", false},
		{"address", mask.StreetAddress, "12, High Street", "text", "to 12 High Street.", true},
		{"passport", mask.Hash, "M1234567", "text", "passport m1234567 seen", true},
		{"longer code", mask.Hash, "M1234567", "text", "M12345678", false},
		{"ip", mask.Hash, "203.0.113.9", "text", "from 203.0.113.9:443", true},
		{"loopback", mask.Hash, "127.0.0.1", "text", "127.0.0.1", false},
		{"email", mask.Email, "Ann@Corp.test", "text", "mailto:ann@corp.test.", true},
		{"email in a query", mask.Email, "ann@corp.test", "text", "https://x.test/?mail=ann@corp.test&a=1", true},
		{"other email", mask.Email, "ann@corp.test", "text", "joann@corp.test, ann@corp.test.example, x.ann@corp.test", false},
		{"email in JSON", mask.Email, "ann@corp.test", "json", `{"a": [{"b": "ann\u0040corp.test"}]}`, true},
		{"email in JSON in JSON", mask.Email, "ann@corp.test", "text", `{"a": "{\"b\": \"ann\\u0040corp.test\"}"}`, true},
		{"email as a JSON key", mask.Email, "ann@corp.test", "json", `{"ann\u0040corp.test": 1}`, true},
		{"address in JSON", mask.StreetAddress, "12 High\nStreet", "json", `{"a": "12 High\nStreet"}`, true},
		{"email in bytes", mask.Email, "ann@corp.test", "blob", "\xff\x00ann@corp.test\x00\x01", true},
		{"phone with a country code", mask.Phone, "9876543210", "varchar", "+91 98765 43210", true},
		{"phone with a country code, glued", mask.Phone, "9876543210", "varchar", "919876543210", true},
		{"phone without its country code", mask.Phone, "+91 98765-43210", "varchar", "9876543210", true},
		{"phone with a trunk zero", mask.Phone, "+44 20 7946 0958", "text", "call (020) 7946.0958 now", true},
		{"phone with typographic dashes", mask.Phone, "9876543210", "text", "98765\u201143210", true},
		{"phone as a number", mask.Phone, "+919876543210", "bigint", "9876543210", true},
		{"phone as a JSON number", mask.Phone, "9876543210", "json", `{"p": 919876543210}`, true},
		{"other phone with the same end", mask.Phone, "9876543210", "varchar", "9176543210", false},
		{"digits of a longer number", mask.Phone, "9876543210", "varchar", "1234598765432109", false},
		{"short phone", mask.Phone, "555-1234", "varchar", "555-1234", false},
		{"dummy phone", mask.Phone, "0000000000", "varchar", "0000000000", false},
		{"uuid in a path", mask.UUID, id, "varchar", "https://x.test/avatars/" + strings.ToUpper(id) + ".png", true},
		{"uuid without dashes", mask.UUID, id, "varchar", "a_" + idHex + "_b", true},
		{"uuid as bytes", mask.UUID, id, "binary", raw, true},
		{"uuid inside bytes", mask.UUID, id, "blob", "ab" + raw + "c", true},
		{"other uuid", mask.UUID, id, "varchar", id[:35] + "2", false},
		{"empty uuid", mask.UUID, "00000000-0000-0000-0000-000000000000", "varchar", "00000000-0000-0000-0000-000000000000", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := find(col("c", "varchar"), tt.action, tt.original, col("k", tt.kind), tt.kept)
			if got := len(r.Blocking()) > 0; got != tt.want {
				t.Errorf("found %v, want %v", got, tt.want)
			}
			if tt.want && (r.Findings[0].Column.String() != "dst.k" || r.Findings[0].Sources[0] != "src.c" || r.Findings[0].Rows != 1) {
				t.Errorf("got %v", r.Findings)
			}
			if common, other, _ := r.Totals(); r.Compared+common+other != 1 {
				t.Errorf("the value is not counted: %+v", r)
			}
		})
	}
	if r := find(col("c", "binary"), mask.UUID, raw, col("k", "text"), "x "+id); len(r.Findings) != 1 {
		t.Error("a binary uuid is not found in text")
	}
	if r := find(col("c", "bigint"), mask.Hash, "9876543210", col("k", "text"), "+91 98765 43210"); len(r.Findings) != 1 {
		t.Error("a numeric phone is not found in text")
	}
	if r := find(col("c", "date"), mask.DateShift, "1990-05-12", col("k", "date"), "1990-05-12"); len(r.Findings) != 0 || r.Skipped[0].Uncompared != 1 {
		t.Errorf("a date must be counted and not compared: %+v", r)
	}
}

func TestReport(t *testing.T) {
	people := &schema.Table{Name: "people", Columns: []schema.Column{col("first_name", "varchar"), col("last_name", "varchar"), col("label", "varchar")}}
	logs := &schema.Table{Name: "logs", Columns: []schema.Column{col("who", "varchar"), col("note", "varchar")}}
	res := func(people1, people2 schema.Row) *slice.Result {
		return &slice.Result{Tables: []slice.TableRows{{Table: people, Rows: []schema.Row{people1, people2}},
			{Table: logs, Rows: []schema.Row{{schema.Text("Smith, Ann"), schema.Text("Ann Smith")}, {schema.Text("ann smith"), {}}, {schema.Text("Bob"), {}}}}}}
	}
	row := func(v ...string) (r schema.Row) {
		for _, s := range v {
			r = append(r, schema.Text(s))
		}
		return r
	}
	d := mask.Decisions{
		{Table: people, Col: 0}: {Action: mask.PersonName}, {Table: people, Col: 1}: {Action: mask.PersonName},
		{Table: people, Col: 2}: {Action: mask.Fixed, Value: "Ann Smith"}, {Table: logs, Col: 0}: {Action: mask.Keep},
		{Table: logs, Col: 1}: {Action: mask.Keep, AllowLeftovers: true}}
	r := Check(res(row("Ann", "Smith", "x"), row("Bob", "Jones", "y")), res(row("A", "B", "Ann Smith"), row("C", "D", "Ann Smith")), d)
	want := "[logs.note (keep): 1 row(s) with an original of people.first_name with last_name" +
		" logs.who (keep): 2 row(s) with an original of people.first_name with last_name" +
		" people.label (fixed): 2 row(s) with an original of people.first_name with last_name]"
	if got := fmt.Sprint(r.Findings); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if b := r.Blocking(); len(b) != 2 || b[0].Column.String() != "logs.who" {
		t.Errorf("blocking: %v", b)
	}
}

func TestEncrypted(t *testing.T) {
	iv := base64.StdEncoding.EncodeToString(make([]byte, 16))
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	good := encode(`{"iv":"` + iv + `","value":"bWFkZSB1cA==","mac":"00ff","tag":""}`)
	for value, want := range map[string]bool{
		good: true, encode(`{"iv":"` + iv + `","value":"bWFkZSB1cA=="}` + strings.Repeat(" ", 9)): false,
		encode(`{"alg":"HS256","typ":"JWT","more":"0123456789012345678901234567890"}`): false,
		"eyJ": false, "": false, strings.Repeat("ey", 40): false,
	} {
		if isEncrypted(value) != want {
			t.Errorf("%q: want %v", value, want)
		}
	}
	r := find(col("c", "text"), mask.Hash, good, col("k", "text"), "x")
	if _, _, encrypted := r.Totals(); encrypted != 1 || r.Compared != 0 {
		t.Errorf("an encrypted value must not count as looked for: %+v", r)
	}
}

// 50,000 rows with a masked name, email and phone, against as many kept texts.
func BenchmarkCheck(b *testing.B) {
	t := &schema.Table{Name: "t", Columns: []schema.Column{col("name", "varchar"), col("email", "varchar"), col("phone", "varchar"), col("kept", "json")}}
	res := &slice.Result{Tables: []slice.TableRows{{Table: t}}}
	for i := range 50000 {
		res.Tables[0].Rows = append(res.Tables[0].Rows, schema.Row{schema.Text(fmt.Sprintf("Ann Smith%d", i)), schema.Text(fmt.Sprintf("a%d@corp.test", i)),
			schema.Text(fmt.Sprint(9000000000 + i)), schema.Text(`{"text": "Ann bought something and Smith paid 1234567890 for it", "mail": "shop@corp.test"}`)})
	}
	d := mask.Decisions{{Table: t, Col: 0}: {Action: mask.PersonName}, {Table: t, Col: 1}: {Action: mask.Email}, {Table: t, Col: 2}: {Action: mask.Phone}}
	b.ResetTimer()
	for range b.N {
		Check(res, res, d)
	}
}

// Each part alone is too common to look for, so the pair must be known by its short names too.
func TestShortNameParts(t *testing.T) {
	for _, names := range [][2]string{{"fname", "lname"}, {"f_name", "l_name"}} {
		people := &schema.Table{Name: "people", Columns: []schema.Column{col(names[0], "varchar"), col(names[1], "varchar")}}
		logs := &schema.Table{Name: "logs", Columns: []schema.Column{col("note", "varchar")}}
		res := func(first, last string) *slice.Result {
			return &slice.Result{Tables: []slice.TableRows{
				{Table: people, Rows: []schema.Row{{schema.Text(first), schema.Text(last)}}},
				{Table: logs, Rows: []schema.Row{{schema.Text("Call Ann Smith, please")}}}}}
		}
		r := Check(res("Ann", "Smith"), res("Bopa", "Kiro"), mask.Decisions{
			{Table: people, Col: 0}: {Action: mask.PersonName}, {Table: people, Col: 1}: {Action: mask.PersonName}, {Table: logs, Col: 0}: {Action: mask.Keep}})
		if len(r.Blocking()) != 1 {
			t.Errorf("%v: got %v, want the note", names, r.Findings)
		}
	}
}
