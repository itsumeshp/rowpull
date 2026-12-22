package mask

import (
	"encoding/hex"
	"regexp"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/schema"
)

func TestUUID(t *testing.T) {
	const lower, upper = "0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6071", "0190A5B2-7C3D-7E4F-8A1B-2C3D4E5F6071"
	dashed := `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`
	plain := `^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`
	m, d := masker(t, testKey), Decision{Action: UUID}
	for _, tt := range []struct {
		name    string
		length  int
		in      string
		pattern string
		upper   bool
	}{
		{"dashes", 36, lower, dashed, false},
		{"wide column", 255, lower, dashed, false},
		{"upper case", 36, upper, dashed, true},
		{"mixed case", 36, "0190A5b2" + lower[8:], dashed, false},
		{"no letters", 36, "01900000-0000-7000-8000-000000000000", dashed, false},
		{"no dashes", 32, strings.ReplaceAll(lower, "-", ""), plain, false},
		{"no dashes in a wide column", 36, strings.ReplaceAll(upper, "-", ""), plain, true},
		{"trailing space", 40, strings.ReplaceAll(lower, "-", "") + " ", plain, false},
		{"not a UUID", 36, "Ann Smith", dashed, false},
		{"not a UUID in a narrow column", 32, "ANN SMITH", plain, false},
		{"ULID", 36, "01ARZ3NDEKTSV4RRFFQ69G5FAV", dashed, false},
	} {
		out := one(t, m, d, text(tt.length), tt.in)
		if tt.upper != (out == strings.ToUpper(out)) || !regexp.MustCompile(tt.pattern).MatchString(strings.ToLower(out)) {
			t.Errorf("%s: %q became %q", tt.name, tt.in, out)
		}
		if out != one(t, masker(t, testKey), d, text(tt.length), tt.in) {
			t.Errorf("%s: the same key gave different results", tt.name)
		}
		if strings.EqualFold(out, tt.in) || out == one(t, masker(t, ""), d, text(tt.length), tt.in) {
			t.Errorf("%s: the result does not depend on the key", tt.name)
		}
	}
	if out := one(t, m, d, text(36), ""); out != "" {
		t.Errorf("empty text became %q", out)
	}
	if v, _ := m.value(d, text(36), limits{length: 36}, schema.Value{}, ""); v.Valid {
		t.Error("NULL changed")
	}
	raw := one(t, m, d, schema.Column{DataType: "binary", Kind: schema.KindBinary, Length: 16}, "\x01\x90 not a uuid")
	if !regexp.MustCompile(plain).MatchString(hex.EncodeToString([]byte(raw))) {
		t.Errorf("binary gave %x", raw)
	}
	// Related columns of 32 and 36 characters agree on a value that is no UUID.
	if v, err := m.value(d, text(36), limits{length: 32}, schema.Text("odd"), "odd"); err != nil || v.Data != one(t, m, d, text(32), "odd") {
		t.Errorf("got %v, %v", v, err)
	}
}

func TestUUIDCompatible(t *testing.T) {
	for _, tt := range []struct {
		dataType string
		kind     schema.Kind
		length   int
		ok       bool
	}{
		{"char", schema.KindString, 36, true}, {"char", schema.KindString, 32, true}, {"text", schema.KindString, 65535, true},
		{"char", schema.KindString, 26, false}, {"binary", schema.KindBinary, 16, true}, {"varbinary", schema.KindBinary, 16, true},
		{"binary", schema.KindBinary, 36, false}, {"binary", schema.KindBinary, 8, false}, {"bigint", schema.KindInt, 0, false},
	} {
		c := schema.Column{Name: "uuid", DataType: tt.dataType, Kind: tt.kind, Length: tt.length}
		if err := Compatible(&schema.Table{Columns: []schema.Column{c}}, 0, Decision{Action: UUID}); (err == nil) != tt.ok {
			t.Errorf("%s(%d): %v", tt.dataType, tt.length, err)
		}
	}
}
